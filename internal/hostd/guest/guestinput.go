package guest

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/msglink"
	"github.com/heracraft/repose/internal/triggerrun"
)

// Everything a guest sends over vsock is written by whoever is root in that
// guest, not necessarily by guestd. Before any of it reaches the api, a log
// line or a metric label, hostd bounds it here: kinds come from fixed sets,
// names are short tokens, free text is valid UTF-8 without control
// characters and capped, and each guest's notifications pass a token bucket
// (DECISIONS I-445).

// Caps on guest-sent fields. The summary and question text caps are the
// ones docs/interfaces/grpc-hostd.md gives; the rest are generous for what
// guestd sends (agent names like "opencode", tmux window names).
const (
	capSummary = 1024
	capText    = 1024
	capAgent   = 32
	capWindow  = 64
	// capAgentID bounds AgentProc.agent_id and terminal: a window name
	// and its "herdr:" prefix (I-1676).
	capAgentID    = capWindow + 8
	capOption     = 64
	capOptions    = 3
	capComm       = 16
	capProcs      = 128
	capAgentProcs = 32
)

// Notify rate: a burst of notifyBurst, refilled one every notifyEvery. An
// agent turn produces one or two notifications and guestd sends each
// warning kind at most once per 10 minutes, so a guest within its rights
// never meets this limit.
const (
	notifyBurst = 30
	notifyEvery = 2 * time.Second
)

// guestAgentKinds are the AgentEvent kinds a guest may send
// (docs/interfaces/grpc-hostd.md). Platform kinds such as billing_stopped
// are the api's to raise, never a guest's. agent_done is `repose-notify
// --done` (DECISIONS I-688).
// agent_prompted is the record that a `repose say` reached the agent's
// terminal (DECISIONS I-1144): it notifies nobody and its summary is the
// sender's name, never the message.
// agent_not_prompted is a `repose say` that waited for a turn's end and
// was dropped without going in (DECISIONS I-1764); its summary is the
// sentence the sender reads.
var guestAgentKinds = map[string]bool{"completed": true, "needs_input": true, "error": true, "agent_message": true, "agent_done": true, "agent_prompted": true, "agent_not_prompted": true}

// guestWarningKinds are the Warning kinds guestd sends
// (docs/interfaces/vsock-guestd.md). Any other becomes guestOtherWarning.
var guestWarningKinds = map[string]bool{
	"disk_high": true, "inotify_exhausted": true, "docker_down": true, "freeze_timeout": true,
	"store_path_missing": true, "oom": true, "tmux_down": true,
	// herdr_down: herdr's socket refused on a herdr project (I-507).
	"herdr_down": true,
}

const guestOtherWarning = "guest_other"

// questionStates are the states a guest-side close may carry; empty is an
// open question.
var questionStates = map[string]bool{"": true, "cancelled": true, "expired": true}

// questionReasons are the reasons a guest-side close may carry (DECISIONS
// I-690); any other becomes "", a plain close.
var questionReasons = map[string]bool{"terminal": true, "withdrawn": true, "interrupted": true, "asker_gone": true}

// agentStates are the agent states guestd reports in a sample. running is
// an agent with no turn hooks whose process is alive (I-694).
var agentStates = map[string]bool{"working": true, "idle": true, "needs_input": true, "unknown": true, "running": true}

// guestAgents are the names guestd reports an agent or a sender by.
var guestAgents = map[string]bool{"claude": true, "opencode": true, "codex": true, "gemini": true, "agy": true, "pi": true, "shell": true}

// sayStates are the states guestd answers SayToAgent with.
var sayStates = map[string]bool{"delivered": true, "waiting": true}

// logWord is word when it is one of known, "other" for anything else. A
// machine's root can answer any text where guestd answers one of a few
// words, and no log line carries it (DECISIONS I-2685).
func logWord(known map[string]bool, word string) string {
	if known[word] {
		return word
	}
	return "other"
}

// cleanText makes s valid UTF-8 with no control characters other than
// newline and tab, and at most n bytes, cut on a rune boundary.
func cleanText(s string, n int) string {
	s = strings.ToValidUTF8(s, "?")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	return cutRunes(s, n)
}

// cleanLine is cleanText with newlines and tabs dropped too: a window name
// or a question option is one line.
func cleanLine(s string, n int) string {
	return cleanText(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		return r
	}, s), n)
}

func cutRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// cleanToken keeps an agent name: lower-case letters, digits, '-' and '_',
// at most n bytes. Anything else is "unknown"; empty stays empty.
func cleanToken(s string, n int) string {
	if s == "" {
		return ""
	}
	if len(s) > n {
		return "unknown"
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return "unknown"
		}
	}
	return s
}

// cleanComm keeps a process name as the kernel shows it, at most 16 bytes of
// printable text; a name with nothing printable left is "?".
func cleanComm(s string) string {
	s = cleanLine(s, capComm)
	if strings.TrimSpace(s) == "" {
		return "?"
	}
	return s
}

// capTriggerName is a trigger's name, and capTriggerReason a gate's last
// line of stderr (DECISIONS I-1262).
const (
	capTriggerName   = 32
	capTriggerReason = 200
)

// cleanAgentEvent bounds a guest's AgentEvent; ok is false for a kind a
// guest may not send.
func cleanAgentEvent(guestID, agent, kind, summary, window string) (*hostdv1.AgentEvent, bool) {
	if !guestAgentKinds[kind] {
		return nil, false
	}
	return &hostdv1.AgentEvent{
		GuestId: guestID, Agent: cleanToken(agent, capAgent), Kind: kind,
		Summary: cleanText(summary, capSummary), TmuxWindow: cleanLine(window, capWindow),
	}, true
}

// triggerRunStates and triggerReasons bound a guest's TriggerRun
// (DECISIONS I-1256). A gate's own last line of stderr is the one reason
// that is free text; it is tenant content, bounded like a summary and
// never logged.
// capDedupeKey bounds the provider's own event id a run was admitted on.
const capDedupeKey = 128

// cleanTriggerRun bounds a guest's TriggerRun; ok is false for a run id
// that is not a uuid or a state a guest may not send.
func cleanTriggerRun(guestID string, t *guestdv1.TriggerRun) (*hostdv1.TriggerRunEvent, bool) {
	if _, err := uuid.Parse(t.GetRunId()); err != nil || !triggerrun.GuestStates[t.GetState()] {
		return nil, false
	}
	reason := t.GetReason()
	if reason != "" && !triggerrun.Reason(reason) {
		// Anything that is not one of the enum words is read as a gate's
		// line, which is tenant content and bounded as such.
		reason = cleanText(reason, capTriggerReason)
	}
	source := t.GetSource()
	if !triggerrun.Sources[source] {
		source = ""
	}
	ev := &hostdv1.TriggerRunEvent{
		GuestId: guestID, RunId: t.GetRunId(),
		Trigger: cleanToken(t.GetTrigger(), capTriggerName),
		State:   t.GetState(), Reason: reason,
		Summary:      cleanText(t.GetSummary(), capSummary),
		Window:       cleanLine(t.GetWindow(), capWindow),
		DedupeKey:    cleanLine(t.GetDedupeKey(), capDedupeKey),
		Source:       source,
		PayloadBytes: t.GetPayloadBytes(),
		StartedUnix:  t.GetStartedUnix(),
		FinishedUnix: t.GetFinishedUnix(),
	}
	ev.LinkUrl, ev.LinkLabel = cleanLink(t.GetLinkUrl(), t.GetLinkLabel())
	// A duplicate's link to the run that let its event in (I-1898): a run
	// id or nothing, since the api stores it as one.
	if id, err := uuid.Parse(t.GetDuplicateOf()); err == nil && id.String() == t.GetDuplicateOf() {
		ev.DuplicateOf = t.GetDuplicateOf()
	}
	if ev.Trigger == "" {
		return nil, false
	}
	return ev, true
}

// cleanQuestion bounds a guest's Question; ok is false for an id that is not
// a uuid or a state a guest may not send.
func cleanQuestion(guestID string, id, agent, window, text string, options []string, timeoutS uint32, st, reason, secret string) (*hostdv1.AgentQuestion, bool) {
	if _, err := uuid.Parse(id); err != nil || !questionStates[st] {
		return nil, false
	}
	// A secret question names the secret and offers no options (I-929); a
	// name the api would not store, or options beside one, is not a
	// question this guest could have asked.
	if secret != "" && (!questionSecret.MatchString(secret) || len(options) > 0) {
		return nil, false
	}
	if st == "" || !questionReasons[reason] {
		reason = ""
	}
	var opts []string
	for _, o := range options {
		if len(opts) == capOptions {
			break
		}
		if o = cleanLine(o, capOption); o != "" {
			opts = append(opts, o)
		}
	}
	return &hostdv1.AgentQuestion{
		GuestId: guestID, QuestionId: id, Agent: cleanToken(agent, capAgent), TmuxWindow: cleanLine(window, capWindow),
		Text: cleanText(text, capText), Options: opts, TimeoutS: timeoutS, State: st, Reason: reason, Secret: secret,
	}, true
}

// cleanLink is a guest's `--link` as internal/msglink checks it (DECISIONS
// I-931); one that fails is dropped, and the event or question goes on
// without it.
func cleanLink(rawURL, label string) (string, string) {
	l, err := msglink.Check(rawURL, label)
	if err != nil {
		return "", ""
	}
	return l.URL, l.Label
}

// questionSecret is a secret name a question may ask for: the api's rule.
var questionSecret = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// cleanWarning turns a guest's Warning into the HostWarning hostd forwards.
// The detail is rebuilt by hostd from the numbers and the process name the
// known kinds carry, so no guest-written sentence reaches the api's log.
// guest_id names the guest; an `oom` warning's process, kills and
// whole_machine are what the api tells the owner with (DECISIONS I-1943).
func cleanWarning(guestID string, w *guestdv1.Warning) *hostdv1.HostWarning {
	kind, detail := w.GetKind(), w.GetDetail()
	out := "guest " + guestID
	if !guestWarningKinds[kind] {
		return &hostdv1.HostWarning{Kind: guestOtherWarning, Detail: out, GuestId: guestID}
	}
	hw := &hostdv1.HostWarning{Kind: kind, GuestId: guestID}
	var a, b int
	switch kind {
	case "disk_high":
		if _, err := fmt.Sscanf(detail, "root filesystem is %d percent full", &a); err == nil {
			out += fmt.Sprintf(": root filesystem is %d percent full", a)
		}
	case "inotify_exhausted":
		if _, err := fmt.Sscanf(detail, "inotify instances %d of %d", &a, &b); err == nil {
			out += fmt.Sprintf(": inotify instances %d of %d", a, b)
		} else if _, err := fmt.Sscanf(detail, "inotify watches %d of %d", &a, &b); err == nil {
			out += fmt.Sprintf(": inotify watches %d of %d", a, b)
		}
	case "oom":
		// A process name is one of the fields a log line may carry
		// (docs/ops/OBSERVABILITY.md). A newer guestd sends it bare in
		// process and detail; an older one sent "the kernel killed
		// <comm>" as the detail, which read "killed the kernel kille"
		// once prefixed and cut (I-1943).
		name := w.GetProcess()
		if name == "" {
			name = strings.TrimPrefix(detail, "the kernel killed ")
			if strings.HasPrefix(name, "the kernel ") {
				name = ""
			}
		}
		hw.Process = cleanProcess(name)
		if hw.Process != "" {
			out += ": killed " + hw.Process
		} else {
			out += ": out of memory"
		}
		hw.Kills = min(w.GetKills(), maxKills)
		hw.WholeMachine = w.GetWholeMachine()
	}
	hw.Detail = out
	return hw
}

// maxKills bounds an OOM warning's kill count: guestd keeps at most 4096
// kill times, so anything above is not guestd's.
const maxKills = 4096

// capProcess is a process name as the kernel keeps it (comm, 15 bytes).
const capProcess = 15

// cleanProcess keeps a process name to [A-Za-z0-9._-] and capProcess
// bytes; "" when nothing is left. It is what the owner's notice names
// (I-1943), so nothing a guest wrote passes but a name.
func cleanProcess(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < capProcess; i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
			b.WriteByte(c)
		}
	}
	return b.String()
}

// cleanSignals bounds the guest-reported part of a sample. The counts are
// numbers and pass as they are; the agent list is capped and its strings
// cleaned, and the last input time is held to the host's clock.
func cleanSignals(in *hostdv1.GuestSignals, now time.Time) *hostdv1.GuestSignals {
	out := &hostdv1.GuestSignals{}
	if in == nil {
		return out
	}
	out.SshSessions, out.TmuxClients, out.DockerContainers = in.SshSessions, in.TmuxClients, in.DockerContainers
	// last_input_unix (I-1272) is a time the guest writes, and a guest is
	// the tenant's: one in the future would make the api read the owner
	// as present for as long as it liked, which is a tenant holding its
	// own notifications back. The host's clock is the ceiling.
	if u := in.GetLastInputUnix(); u > 0 {
		out.LastInputUnix = min(u, uint64(now.Unix()))
	}
	for _, a := range in.Agents {
		if len(out.Agents) == capAgentProcs {
			break
		}
		if a == nil {
			continue
		}
		st := a.State
		if !agentStates[st] {
			st = "unknown"
		}
		p := &hostdv1.AgentProc{Agent: cleanToken(a.Agent, capAgent), TmuxWindow: cleanLine(a.TmuxWindow, capWindow), State: st,
			AgentId: cleanAgentID(a.AgentId), Terminal: cleanTerminal(a.Terminal)}
		// An agent with no terminal carries when it started and whether
		// guestd holds its inbox (I-1784). The start is the guest's
		// clock, so the host's is its ceiling, as for last_input_unix.
		if p.TmuxWindow == "" {
			p.StartedUnix, p.Inbox = min(a.GetStartedUnix(), uint64(now.Unix())), a.GetInbox()
		}
		out.Agents = append(out.Agents, p)
	}
	return out
}

// cleanProcs caps the process list and cleans each name. guestd sends its
// top 50 by CPU, the watched names below them, then the next by CPU up to
// this cap (DECISIONS I-1826).
func cleanProcs(in []*hostdv1.ProcSample) []*hostdv1.ProcSample {
	out := make([]*hostdv1.ProcSample, 0, min(len(in), capProcs))
	for _, p := range in {
		if len(out) == capProcs {
			break
		}
		if p == nil {
			continue
		}
		out = append(out, &hostdv1.ProcSample{Comm: cleanComm(p.Comm), CpuNsDelta: p.CpuNsDelta, RssBytes: p.RssBytes})
	}
	return out
}

// bucket is a token bucket on the guest's notifications, read and written
// only by the guest's monitor goroutine.
type bucket struct {
	tokens  float64
	last    time.Time
	dropped int
}

// take reports whether one notification may pass at now.
func (b *bucket) take(now time.Time) bool {
	if b.last.IsZero() {
		b.tokens, b.last = notifyBurst, now
	}
	if el := now.Sub(b.last); el > 0 {
		b.tokens += float64(el) / float64(notifyEvery)
		if b.tokens > notifyBurst {
			b.tokens = notifyBurst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// openQuestions is the set of question ids a guest's monitor passed as
// open, for I-690's free close. It is bounded: past openQuestionsCap ids
// the expired go first, and an open that still finds no room is not
// recorded, so its close takes a token.
type openQuestions map[string]time.Time

const (
	openQuestionsCap = 512
	// openQuestionTTL is the longest a question stays open in guestd
	// (questions.MaxTimeout) plus the time guestd keeps re-sending its
	// close (questions.Keep).
	openQuestionTTL = 24*time.Hour + 10*time.Minute
)

func (o *openQuestions) open(id string, now time.Time) {
	if *o == nil {
		*o = openQuestions{}
	}
	if len(*o) >= openQuestionsCap {
		for k, at := range *o {
			if now.Sub(at) > openQuestionTTL {
				delete(*o, k)
			}
		}
		if len(*o) >= openQuestionsCap {
			return
		}
	}
	(*o)[id] = now
}

// close reports whether id was passed as open and not closed since, and
// forgets it, so only its first close is free.
func (o *openQuestions) close(id string, now time.Time) bool {
	at, ok := (*o)[id]
	if !ok {
		return false
	}
	delete(*o, id)
	return now.Sub(at) <= openQuestionTTL
}

// opaqueAgentID is guestd's id for an agent process (sample.WireID): a
// keyed hash, never the process number.
var opaqueAgentID = regexp.MustCompile(`^a[0-9a-f]{16}$`)

// cleanAgentID keeps an AgentProc.agent_id (DECISIONS I-1676) only in a
// form guestd sends: its opaque id, or a terminal where it knows no
// process. Anything else is dropped, so a guest cannot put a pid, or
// anything else about its processes, in front of the api this way.
func cleanAgentID(id string) string {
	if opaqueAgentID.MatchString(id) {
		return id
	}
	return cleanTerminal(id)
}

// cleanTerminal keeps "tmux:<window>" or "herdr:<key>", one line,
// bounded; anything else is "".
func cleanTerminal(t string) string {
	if !strings.HasPrefix(t, "tmux:") && !strings.HasPrefix(t, "herdr:") {
		return ""
	}
	if strings.ContainsAny(t, "\n\t") {
		return ""
	}
	return cleanLine(t, capAgentID)
}
