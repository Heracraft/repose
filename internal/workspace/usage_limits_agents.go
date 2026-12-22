package workspace

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

// How codex, agy, gemini, opencode and pi say that the account's limit ended a
// turn. Each reads a field the CLI sets. Where a CLI sends only a sentence, the
// turn stays a plain error, except for the two of gemini's below.

// ---------- codex ----------

type codexRateLimitWindow struct {
	UsedPercent  float64 `json:"usedPercent"`
	DurationMins int64   `json:"windowDurationMins"`
	ResetsAt     int64   `json:"resetsAt"`
}

// codexRateLimitSnapshot is one quota of the account. "codex" is the plan's
// own; any other id belongs to a single model.
type codexRateLimitSnapshot struct {
	LimitID   string                `json:"limitId"`
	LimitName string                `json:"limitName"`
	Reached   string                `json:"rateLimitReachedType"`
	Primary   *codexRateLimitWindow `json:"primary"`
	Secondary *codexRateLimitWindow `json:"secondary"`
	Credits   *struct {
		HasCredits bool `json:"hasCredits"`
	} `json:"credits"`
}

func (s codexRateLimitSnapshot) windows() []UsageWindow {
	var out []UsageWindow
	for _, w := range []*codexRateLimitWindow{s.Primary, s.Secondary} {
		if w == nil {
			continue
		}
		name, model := "other", ""
		switch {
		case s.LimitID != "" && s.LimitID != "codex":
			name, model = "model", s.LimitName
		case w.DurationMins == 300:
			name = "five_hour"
		case w.DurationMins == 10080:
			name = "weekly"
		}
		out = append(out, UsageWindow{Window: name, Model: model, UsedPercent: w.UsedPercent, ResetsAt: unixToRFC3339(w.ResetsAt)})
	}
	return out
}

// codexRateLimits is what the app-server last said about the account.
type codexRateLimits struct {
	byID   map[string]codexRateLimitSnapshot
	latest string
}

// merge takes a sparse update: a window it leaves out keeps its last value.
func (l *codexRateLimits) merge(params json.RawMessage) bool {
	var ev struct {
		RateLimits *codexRateLimitSnapshot `json:"rateLimits"`
	}
	if json.Unmarshal(params, &ev) != nil || ev.RateLimits == nil {
		return false
	}
	next := *ev.RateLimits
	prev := l.byID[next.LimitID]
	if next.Primary == nil {
		next.Primary = prev.Primary
	}
	if next.Secondary == nil {
		next.Secondary = prev.Secondary
	}
	if next.Credits == nil {
		next.Credits = prev.Credits
	}
	if l.byID == nil {
		l.byID = make(map[string]codexRateLimitSnapshot)
	}
	l.byID[next.LimitID] = next
	l.latest = next.LimitID
	return true
}

// credits reports whether the account pays on past a full plan.
func (l *codexRateLimits) credits() bool {
	c := l.byID["codex"].Credits
	return c != nil && c.HasCredits
}

func (l *codexRateLimits) windows() []UsageWindow {
	var out []UsageWindow
	for _, s := range l.byID {
		out = append(out, s.windows()...)
	}
	sortUsageWindows(out)
	return out
}

// limit names the window that is full. With two, the one that lifts last is
// the one the person waits for. The process serves every thread, so the newest
// quota it heard of can be another thread's: only a full one counts.
func (l *codexRateLimits) limit() *UsageLimit {
	limit := &UsageLimit{Agent: AgentCodex, Window: "other"}
	windows := l.byID[l.latest].windows()
	if !slices.ContainsFunc(windows, func(w UsageWindow) bool { return w.UsedPercent >= 100 }) {
		windows = l.windows()
	}
	if strings.Contains(l.byID[l.latest].Reached, "credits_depleted") {
		return &UsageLimit{Agent: AgentCodex, Window: "credits"}
	}
	for _, w := range windows {
		if w.UsedPercent >= 100 && (limit.Window == "other" || w.ResetsAt > limit.ResetsAt) {
			limit.Window, limit.Model, limit.ResetsAt = w.Window, w.Model, w.ResetsAt
		}
	}
	return limit
}

// codexErrorKind reads codexErrorInfo: a name, or {name: {httpStatusCode}}.
func codexErrorKind(raw json.RawMessage) (kind string, status int) {
	if json.Unmarshal(raw, &kind) == nil {
		return kind, 0
	}
	var obj map[string]struct {
		Status int `json:"httpStatusCode"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		for name, v := range obj {
			return name, v.Status
		}
	}
	return "", 0
}

// codexLimitKind reports whether codex names the account's limit, and whether
// that is a spend limit, which no clock lifts.
func codexLimitKind(kind string) (limited, spend bool) {
	switch kind {
	case "usageLimitExceeded":
		return true, false
	case "apiKeySpendLimitExceeded", "projectSpendLimitExceeded", "organizationSpendLimitExceeded":
		return true, true
	}
	return false, false
}

func isBusyStatus(status int) bool {
	return status == 429 || (status >= 500 && status < 600)
}

// ---------- opencode and gemini ----------

// opencodeLimits are the names opencode gives a provider's refusal for quota.
// It retries a rate limit by itself and calls that provider.rate-limit.
var opencodeLimits = map[string]string{
	"provider.quota":              "other",
	"provider.free-limit":         "other",
	"provider.go-limit":           "other",
	"provider.budget-limit":       "other",
	"provider.model-budget-limit": "model",
}

// geminiDailyQuota is gemini's own constant. geminiQuotaReset is the text
// gemini itself looks for to tell a spent quota from a busy server: over ACP a
// 429 has a code and a message, and nothing else.
const (
	geminiDailyQuota = "You have exhausted your daily quota on this model"
	geminiQuotaReset = "quota will reset after"
)

// acpUsageLimit reads the error that ended a prompt.
func acpUsageLimit(agent AgentKind, err error) *UsageLimit {
	var rpcErr *acpRPCError
	if !errors.As(err, &rpcErr) {
		return nil
	}
	switch agent {
	case AgentOpenCode:
		var data struct {
			ErrorName string `json:"errorName"`
		}
		_ = json.Unmarshal(rpcErr.Data, &data)
		if window := opencodeLimits[data.ErrorName]; window != "" {
			return &UsageLimit{Agent: agent, Window: window}
		}
	case AgentGemini:
		if rpcErr.Code != 429 {
			return nil
		}
		if strings.Contains(rpcErr.Message, geminiDailyQuota) {
			return &UsageLimit{Agent: agent, Window: "model"}
		}
		if strings.Contains(strings.ToLower(rpcErr.Message), geminiQuotaReset) {
			return &UsageLimit{Agent: agent, Window: "other", ResetsAt: geminiResetsAt(rpcErr.Message, time.Now())}
		}
	}
	return nil
}

var geminiQuotaResetRe = regexp.MustCompile(`(?i)quota will reset after ((?:\d+h)?(?:\d+m)?(?:\d+s)?)`)

// geminiResetsAt reads the wait gemini puts in its own message, "1h2m3s".
func geminiResetsAt(message string, now time.Time) string {
	m := geminiQuotaResetRe.FindStringSubmatch(message)
	if m == nil {
		return ""
	}
	wait, err := time.ParseDuration(m[1])
	if err != nil || wait <= 0 {
		return ""
	}
	return wallRFC3339(now.Add(wait))
}

// acpErrorText is the agent's sentence for a failed request. gemini and
// opencode put it in the error itself; their stderr is a log that outlives the
// request, so it only counts when the error says nothing.
func acpErrorText(agent AgentKind, stderr string, err error) string {
	var rpcErr *acpRPCError
	if (agent == AgentGemini || agent == AgentOpenCode) && errors.As(err, &rpcErr) {
		msg, _, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(rpcErr.Message, "Internal error:")), "\n")
		if msg = strings.TrimSpace(msg); msg != "" && msg != "Internal error" && msg != "Internal service failure" {
			if formatACPError("", err) == acpNotSignedInMessage {
				return formatACPErrorForAgent(agent, "", err)
			}
			return truncateUTF8(msg, 320)
		}
	}
	return formatACPErrorForAgent(agent, stderr, err)
}

// ---------- agy ----------

// The model families agy counts apart (its own /usage names them "Gemini
// Models" and "Claude and GPT models").
const (
	agyFamilyGemini = "gemini"
	agyFamilyOthers = "claude_gpt"
)

func agyFamily(model string) string {
	low := strings.ToLower(model)
	if strings.Contains(low, "claude") || strings.Contains(low, "gpt") {
		return agyFamilyOthers
	}
	return agyFamilyGemini
}

var agyQuotaResetRe = regexp.MustCompile(`\bquotaResetTimeStamp:(\S+?)[\s\]]`)

// agyErrorSentence cuts the provider's sentence out of agy's
// "Error 429, Message: ..., Status: ...".
func agyErrorSentence(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), agyExecutorError))
	if _, msg, ok := strings.Cut(raw, ", Message: "); ok {
		raw, _, _ = strings.Cut(msg, ", Status: ")
	}
	return strings.TrimSpace(raw)
}

// agyUsageLimit reads the message agy sends in place of a reply when a request
// failed. A reply can hold the same words, so the caller passes only one that
// no usage_update followed: agy sends that after each model call.
func agyUsageLimit(message string) *UsageLimit {
	if !strings.HasPrefix(strings.TrimSpace(message), agyExecutorError) ||
		!strings.Contains(message, "Status: RESOURCE_EXHAUSTED") || !strings.Contains(message, "reason:QUOTA_EXHAUSTED") {
		return nil
	}
	limit := &UsageLimit{Agent: AgentAgy, Window: "other"}
	if m := agyQuotaResetRe.FindStringSubmatch(message); m != nil {
		if at, err := time.Parse(time.RFC3339, m[1]); err == nil {
			limit.ResetsAt = at.UTC().Format(time.RFC3339)
		}
	}
	return limit
}

// ---------- pi ----------

// piLimitCodes are the provider codes pi does not try again on because the
// account is out, not the server busy.
var piLimitCodes = map[string]bool{
	"insufficient_quota":                        true,
	"GoUsageLimitError":                         true,
	"FreeUsageLimitError":                       true,
	"subscription_sharing_usage_limit_exceeded": true,
	"subscription_sharing_workplace_individual_usage_limit_exceeded": true,
}

// piUsageLimit reads the provider's error body in pi's errorMessage,
// "429: {...}", and returns its sentence.
func piUsageLimit(raw string) (*UsageLimit, string) {
	body := parseProviderError(raw)
	if !piLimitCodes[body.Code] && !piLimitCodes[body.Type] {
		return nil, ""
	}
	return &UsageLimit{Agent: AgentPi, Window: "other"}, body.Message
}

var piErrorStatusRe = regexp.MustCompile(`^(\d{3})\b`)

// isPiBusyError reports whether pi waits for a server that said it was busy,
// and not for a lost connection.
func isPiBusyError(raw string) bool {
	m := piErrorStatusRe.FindStringSubmatch(strings.TrimSpace(raw))
	return m != nil && (m[1] == "429" || m[1][0] == '5')
}

// providerError is the body of a provider's refusal, bare or under "error".
type providerError struct {
	Message string
	Type    string
	Code    string
}

func parseProviderError(raw string) providerError {
	i := strings.IndexByte(raw, '{')
	if i < 0 {
		return providerError{}
	}
	type fields struct {
		Message string `json:"message"`
		Type    string `json:"type"`
		Code    any    `json:"code"` // some providers send a number
	}
	var body struct {
		fields
		Error *fields `json:"error"`
	}
	if json.NewDecoder(strings.NewReader(raw[i:])).Decode(&body) != nil {
		return providerError{}
	}
	f := body.fields
	if body.Error != nil {
		f = *body.Error
	}
	code, _ := f.Code.(string)
	return providerError{Message: strings.TrimSpace(f.Message), Type: f.Type, Code: code}
}
