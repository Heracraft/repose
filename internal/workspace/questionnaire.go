package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	maxQuestionnaireQuestions = 24
	maxQuestionnaireOptions   = 32
	maxQuestionTextLen        = 2000
	maxQuestionOptionLen      = 400
	maxQuestionOtherTextLen   = 4000
)

// ErrApprovalAlreadyResolved is returned when a mid-turn approval or
// questionnaire has already been decided (used by HTTP handlers to emit 409).
var ErrApprovalAlreadyResolved = errors.New("approval already resolved")

func isMidTurnApprovalKind(kind string) bool {
	return kind == "tool_exec" || kind == "questionnaire"
}

func cloneQuestionItems(items []QuestionItem) []QuestionItem {
	if len(items) == 0 {
		return nil
	}
	out := make([]QuestionItem, len(items))
	for i, it := range items {
		cp := it
		if len(it.Options) > 0 {
			cp.Options = make([]QuestionOption, len(it.Options))
			copy(cp.Options, it.Options)
		}
		out[i] = cp
	}
	return out
}

func cloneQuestionAnswers(answers map[string]QuestionAnswer) map[string]QuestionAnswer {
	if len(answers) == 0 {
		return nil
	}
	out := make(map[string]QuestionAnswer, len(answers))
	for k, v := range answers {
		cp := QuestionAnswer{OtherText: v.OtherText}
		if len(v.Selected) > 0 {
			cp.Selected = make([]string, len(v.Selected))
			copy(cp.Selected, v.Selected)
		}
		out[k] = cp
	}
	return out
}

func clonePendingApproval(ap PendingApproval) PendingApproval {
	cp := ap
	if len(ap.Options) > 0 {
		cp.Options = cloneSlice(ap.Options)
	}
	cp.Questions = cloneQuestionItems(ap.Questions)
	cp.Answers = cloneQuestionAnswers(ap.Answers)
	return cp
}

var recommendedPrefixRe = regexp.MustCompile(`(?i)^\s*(?:\(recommended\)|\[recommended\])\s*`)
var recommendedSuffixRe = regexp.MustCompile(`(?i)\s*(?:\(recommended\)|\[recommended\])\s*$`)

// parseRecommendedLabel extracts a "(Recommended)" prefix or suffix from an
// option label while returning the cleaned display label.
func parseRecommendedLabel(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	if recommendedPrefixRe.MatchString(trimmed) {
		cleaned := strings.TrimSpace(recommendedPrefixRe.ReplaceAllString(trimmed, ""))
		if cleaned != "" {
			return cleaned, true
		}
		return trimmed, true
	}
	if recommendedSuffixRe.MatchString(trimmed) {
		cleaned := strings.TrimSpace(recommendedSuffixRe.ReplaceAllString(trimmed, ""))
		if cleaned != "" {
			return cleaned, true
		}
		return trimmed, true
	}
	return trimmed, false
}

// ---------- ACP elicitation/create (agy, gemini, opencode) ----------

type acpSchemaFieldMeta struct {
	QuestionID string
	OtherKey   string
	Multi      bool
	IsBoolean  bool
}

type acpElicitationParsed struct {
	SessionID  string
	ToolCallID string
	Mode       string
	Message    string
	Questions  []QuestionItem
	FieldMeta  map[string]acpSchemaFieldMeta
}

type jsonObjectEntry struct {
	Key string
	Raw json.RawMessage
}

// decodeOrderedJSONObject decodes a JSON object preserving member order so
// multi-question forms appear in the exact order the agent emitted them.
func decodeOrderedJSONObject(raw json.RawMessage) ([]jsonObjectEntry, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("expected JSON object")
	}
	var entries []jsonObjectEntry
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := kTok.(string)
		if !ok {
			return nil, errors.New("expected string key")
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, err
		}
		entries = append(entries, jsonObjectEntry{Key: key, Raw: val})
	}
	return entries, nil
}

type acpChoiceEntry struct {
	Const       json.RawMessage `json:"const"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
}

type acpPropertySchema struct {
	Type        string           `json:"type"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Enum        []any            `json:"enum"`
	EnumNames   []string         `json:"enumNames"`
	OneOf       []acpChoiceEntry `json:"oneOf"`
	AnyOf       []acpChoiceEntry `json:"anyOf"`
	Items       *struct {
		Type      string           `json:"type"`
		Enum      []any            `json:"enum"`
		EnumNames []string         `json:"enumNames"`
		OneOf     []acpChoiceEntry `json:"oneOf"`
		AnyOf     []acpChoiceEntry `json:"anyOf"`
	} `json:"items"`
}

func rawConstString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		return s
	}
	return string(trimmed)
}

func extractSchemaOptions(choices []acpChoiceEntry, enumVals []any, enumNames []string) []QuestionOption {
	var out []QuestionOption
	if len(choices) > 0 {
		for _, c := range choices {
			if len(out) >= maxQuestionnaireOptions {
				break
			}
			val := rawConstString(c.Const)
			rawLabel := strings.TrimSpace(c.Title)
			if rawLabel == "" {
				rawLabel = val
			}
			if val == "" {
				val = rawLabel
			}
			if val == "" {
				continue
			}
			label, rec := parseRecommendedLabel(rawLabel)
			out = append(out, QuestionOption{
				Value:       truncateUTF8(val, maxQuestionOptionLen),
				Label:       truncateUTF8(label, maxQuestionOptionLen),
				Description: truncateUTF8(strings.TrimSpace(c.Description), maxQuestionOptionLen),
				Recommended: rec,
			})
		}
		return out
	}
	for i, ev := range enumVals {
		if len(out) >= maxQuestionnaireOptions {
			break
		}
		val := fmt.Sprint(ev)
		rawLabel := val
		if i < len(enumNames) && strings.TrimSpace(enumNames[i]) != "" {
			rawLabel = enumNames[i]
		}
		label, rec := parseRecommendedLabel(rawLabel)
		if label == "" {
			continue
		}
		out = append(out, QuestionOption{
			Value:       truncateUTF8(val, maxQuestionOptionLen),
			Label:       truncateUTF8(label, maxQuestionOptionLen),
			Recommended: rec,
		})
	}
	return out
}

var qNumRe = regexp.MustCompile(`^q(\d+)$`)

// parseACPElicitationRequest parses an ACP `elicitation/create` params payload
// (such as agy's `ask_question` form schema) into a unified questionnaire.
func parseACPElicitationRequest(raw json.RawMessage) (acpElicitationParsed, error) {
	var env struct {
		SessionID       string `json:"sessionId"`
		ToolCallID      string `json:"toolCallId"`
		Mode            string `json:"mode"`
		Message         string `json:"message"`
		RequestedSchema struct {
			Type       string          `json:"type"`
			Properties json.RawMessage `json:"properties"`
			Required   []string        `json:"required"`
		} `json:"requestedSchema"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return acpElicitationParsed{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(env.Mode))
	if mode != "" && mode != "form" {
		return acpElicitationParsed{
			SessionID: env.SessionID,
			Mode:      mode,
			Message:   strings.TrimSpace(env.Message),
		}, fmt.Errorf("unsupported elicitation mode %q", mode)
	}

	requiredSet := make(map[string]bool, len(env.RequestedSchema.Required))
	for _, r := range env.RequestedSchema.Required {
		requiredSet[r] = true
	}

	entries, err := decodeOrderedJSONObject(env.RequestedSchema.Properties)
	if err != nil || len(entries) == 0 {
		return acpElicitationParsed{
			SessionID: env.SessionID,
			Mode:      "form",
			Message:   strings.TrimSpace(env.Message),
		}, errors.New("elicitation requestedSchema has no properties")
	}

	// Index keys so `<id>_other` pairs cleanly with `<id>`.
	hasKey := make(map[string]bool, len(entries))
	for _, e := range entries {
		hasKey[e.Key] = true
	}
	otherPaired := make(map[string]bool)
	for _, e := range entries {
		if strings.HasSuffix(e.Key, "_other") {
			base := strings.TrimSuffix(e.Key, "_other")
			if base != "" && hasKey[base] {
				otherPaired[e.Key] = true
			}
		}
	}

	// If all non-paired keys follow q1, q2, ... numbering, sort numerically so
	// q10 stays after q9 even if an upstream serializer sorted keys lexically.
	var primaryEntries []jsonObjectEntry
	allQNum := true
	for _, e := range entries {
		if otherPaired[e.Key] {
			continue
		}
		if !qNumRe.MatchString(e.Key) {
			allQNum = false
		}
		primaryEntries = append(primaryEntries, e)
	}
	if allQNum && len(primaryEntries) > 1 {
		sort.SliceStable(primaryEntries, func(i, j int) bool {
			mi := qNumRe.FindStringSubmatch(primaryEntries[i].Key)
			mj := qNumRe.FindStringSubmatch(primaryEntries[j].Key)
			ni, _ := strconv.Atoi(mi[1])
			nj, _ := strconv.Atoi(mj[1])
			return ni < nj
		})
	}

	parsed := acpElicitationParsed{
		SessionID:  env.SessionID,
		ToolCallID: env.ToolCallID,
		Mode:       "form",
		Message:    strings.TrimSpace(env.Message),
		FieldMeta:  make(map[string]acpSchemaFieldMeta),
	}

	for _, e := range primaryEntries {
		if len(parsed.Questions) >= maxQuestionnaireQuestions {
			break
		}
		var prop acpPropertySchema
		if err := json.Unmarshal(e.Raw, &prop); err != nil {
			continue
		}
		prompt := strings.TrimSpace(prop.Title)
		if prompt == "" {
			prompt = strings.TrimSpace(prop.Description)
		}
		if prompt == "" {
			prompt = e.Key
		}

		otherKey := e.Key + "_other"
		allowOther := otherPaired[otherKey]
		multi := false
		isBool := false
		var opts []QuestionOption

		switch strings.ToLower(strings.TrimSpace(prop.Type)) {
		case "array":
			multi = true
			if prop.Items != nil {
				choices := prop.Items.AnyOf
				if len(choices) == 0 {
					choices = prop.Items.OneOf
				}
				opts = extractSchemaOptions(choices, prop.Items.Enum, prop.Items.EnumNames)
			}
		case "boolean":
			isBool = true
			opts = []QuestionOption{
				{Value: "true", Label: "Yes"},
				{Value: "false", Label: "No"},
			}
		default:
			choices := prop.OneOf
			if len(choices) == 0 {
				choices = prop.AnyOf
			}
			opts = extractSchemaOptions(choices, prop.Enum, prop.EnumNames)
			if len(opts) == 0 {
				// Pure free-text field.
				allowOther = true
			}
		}

		meta := acpSchemaFieldMeta{
			QuestionID: e.Key,
			Multi:      multi,
			IsBoolean:  isBool,
		}
		if otherPaired[otherKey] {
			meta.OtherKey = otherKey
		}
		parsed.FieldMeta[e.Key] = meta

		parsed.Questions = append(parsed.Questions, QuestionItem{
			ID:          e.Key,
			Question:    truncateUTF8(prompt, maxQuestionTextLen),
			MultiSelect: multi,
			Options:     opts,
			AllowOther:  allowOther,
			Required:    requiredSet[e.Key],
		})
	}

	if len(parsed.Questions) == 0 {
		return parsed, errors.New("elicitation schema yielded no questions")
	}
	return parsed, nil
}

// buildACPElicitationResult serializes structured user answers back into the
// exact ACP `elicitation/create` response shape (`{action, content}`).
func buildACPElicitationResult(parsed acpElicitationParsed, answers map[string]QuestionAnswer, cancelled bool) map[string]any {
	if cancelled || len(answers) == 0 {
		return map[string]any{"action": "cancel"}
	}
	content := make(map[string]any, len(parsed.Questions))
	for _, q := range parsed.Questions {
		ans, ok := answers[q.ID]
		if !ok {
			continue
		}
		meta := parsed.FieldMeta[q.ID]
		other := strings.TrimSpace(ans.OtherText)

		if meta.IsBoolean {
			if len(ans.Selected) > 0 {
				content[q.ID] = strings.EqualFold(ans.Selected[0], "true") || strings.EqualFold(ans.Selected[0], "yes")
			}
			continue
		}

		if q.MultiSelect {
			if len(ans.Selected) > 0 {
				sel := make([]string, len(ans.Selected))
				copy(sel, ans.Selected)
				if other != "" && meta.OtherKey == "" {
					sel = append(sel, other)
				}
				content[q.ID] = sel
			} else if other != "" && meta.OtherKey == "" {
				content[q.ID] = []string{other}
			}
			if other != "" && meta.OtherKey != "" {
				content[meta.OtherKey] = other
			}
			continue
		}

		// Single-select or pure free-text.
		if len(q.Options) == 0 {
			if other != "" {
				content[q.ID] = other
			} else if len(ans.Selected) > 0 {
				content[q.ID] = ans.Selected[0]
			}
			continue
		}

		if other != "" && meta.OtherKey != "" {
			// When the user writes in a custom answer on a paired single-select
			// question, populate `<id>_other` (and also include `<id>` only if selected).
			if len(ans.Selected) > 0 {
				content[q.ID] = ans.Selected[0]
			}
			content[meta.OtherKey] = other
		} else if len(ans.Selected) > 0 {
			content[q.ID] = ans.Selected[0]
		} else if other != "" {
			content[q.ID] = other
		}
	}
	if len(content) == 0 {
		return map[string]any{"action": "cancel"}
	}
	return map[string]any{
		"action":  "accept",
		"content": content,
	}
}

// ---------- Claude Code AskUserQuestion ----------

// parseClaudeAskUserQuestion parses Claude Code's AskUserQuestion tool input
// into unified QuestionItems. Every AskUserQuestion supports custom "Other" text.
func parseClaudeAskUserQuestion(rawInput json.RawMessage) ([]QuestionItem, error) {
	var payload struct {
		Questions []struct {
			Header      string `json:"header"`
			Question    string `json:"question"`
			MultiSelect bool   `json:"multiSelect"`
			Options     []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(rawInput, &payload); err != nil {
		return nil, err
	}
	if len(payload.Questions) == 0 {
		return nil, errors.New("AskUserQuestion payload has no questions")
	}

	items := make([]QuestionItem, 0, min(len(payload.Questions), maxQuestionnaireQuestions))
	for i, q := range payload.Questions {
		if len(items) >= maxQuestionnaireQuestions {
			break
		}
		prompt := strings.TrimSpace(q.Question)
		if prompt == "" {
			prompt = strings.TrimSpace(q.Header)
		}
		if prompt == "" {
			continue
		}
		id := fmt.Sprintf("q%d", i+1)
		opts := make([]QuestionOption, 0, min(len(q.Options), maxQuestionnaireOptions))
		for _, o := range q.Options {
			if len(opts) >= maxQuestionnaireOptions {
				break
			}
			rawLabel := strings.TrimSpace(o.Label)
			if rawLabel == "" {
				continue
			}
			label, rec := parseRecommendedLabel(rawLabel)
			opts = append(opts, QuestionOption{
				Value:       truncateUTF8(rawLabel, maxQuestionOptionLen),
				Label:       truncateUTF8(label, maxQuestionOptionLen),
				Description: truncateUTF8(strings.TrimSpace(o.Description), maxQuestionOptionLen),
				Recommended: rec,
			})
		}
		items = append(items, QuestionItem{
			ID:          id,
			Header:      truncateUTF8(strings.TrimSpace(q.Header), 80),
			Question:    truncateUTF8(prompt, maxQuestionTextLen),
			MultiSelect: q.MultiSelect,
			Options:     opts,
			AllowOther:  true,
			Required:    true,
		})
	}
	if len(items) == 0 {
		return nil, errors.New("AskUserQuestion yielded no valid questions")
	}
	return items, nil
}

// questionGoneText is what the person reads when they answer a question whose
// agent no longer waits.
const questionGoneText = "The agent that asked this has stopped, so your answer did not reach it. Tell it in the thread."

// questionDismissedText is what an agent reads when the person closes its
// question. No answer is not consent.
const questionDismissedText = "The person closed the question without an answer. That is not a yes. Take the choice that can be undone, or leave that part out, and say which you did."

// buildClaudeAskUserQuestionResponse constructs Claude Code's control_response
// for AskUserQuestion, preserving origInput fields alongside `updatedInput.answers`.
func buildClaudeAskUserQuestionResponse(
	requestID string,
	origInput json.RawMessage,
	items []QuestionItem,
	answers map[string]QuestionAnswer,
	cancelled bool,
) []byte {
	if cancelled || len(answers) == 0 {
		return buildClaudeControlResponse(requestID, false, origInput, questionDismissedText)
	}
	updatedInput := make(map[string]any)
	if len(bytes.TrimSpace(origInput)) > 0 {
		_ = json.Unmarshal(origInput, &updatedInput)
	}

	ansMap := make(map[string]string, len(items))
	for _, q := range items {
		ans, ok := answers[q.ID]
		if !ok {
			continue
		}
		formatted := formatSingleQuestionAnswer(q, ans, false)
		if formatted == "" {
			continue
		}
		// Claude Code keys AskUserQuestion answers by question text.
		ansMap[q.Question] = formatted
	}
	updatedInput["answers"] = ansMap

	payload := map[string]any{
		"type": "control_response",
		"response": map[string]any{
			"subtype":    "success",
			"request_id": requestID,
			"response": map[string]any{
				"behavior":           "allow",
				"updatedInput":       updatedInput,
				"updatedPermissions": []any{},
			},
		},
	}
	b, _ := json.Marshal(payload)
	return b
}

// ---------- Codex item/tool/requestUserInput ----------

type codexUserInputParsed struct {
	ThreadID  string
	TurnID    string
	ItemID    string
	Questions []QuestionItem
}

func parseCodexUserInputRequest(raw json.RawMessage) (codexUserInputParsed, error) {
	var payload struct {
		ThreadID  string `json:"threadId"`
		TurnID    string `json:"turnId"`
		ItemID    string `json:"itemId"`
		Questions []struct {
			ID             string `json:"id"`
			Header         string `json:"header"`
			Question       string `json:"question"`
			Prompt         string `json:"prompt"`
			MultiSelect    bool   `json:"multiSelect"`
			IsMultiSelect  bool   `json:"isMultiSelect"`
			IsOther        *bool  `json:"isOther"`
			IsOtherAllowed *bool  `json:"isOtherAllowed"`
			Options        []struct {
				Label       string `json:"label"`
				Description string `json:"description"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return codexUserInputParsed{}, err
	}
	out := codexUserInputParsed{
		ThreadID: payload.ThreadID,
		TurnID:   payload.TurnID,
		ItemID:   payload.ItemID,
	}
	for i, q := range payload.Questions {
		if len(out.Questions) >= maxQuestionnaireQuestions {
			break
		}
		id := strings.TrimSpace(q.ID)
		if id == "" {
			id = fmt.Sprintf("q%d", i+1)
		}
		prompt := strings.TrimSpace(firstNonEmpty(q.Question, q.Prompt, q.Header))
		if prompt == "" {
			continue
		}
		allowOther := true
		if q.IsOther != nil {
			allowOther = *q.IsOther
		} else if q.IsOtherAllowed != nil {
			allowOther = *q.IsOtherAllowed
		}
		opts := make([]QuestionOption, 0, min(len(q.Options), maxQuestionnaireOptions))
		for _, o := range q.Options {
			if len(opts) >= maxQuestionnaireOptions {
				break
			}
			rawLabel := strings.TrimSpace(o.Label)
			if rawLabel == "" {
				continue
			}
			label, rec := parseRecommendedLabel(rawLabel)
			opts = append(opts, QuestionOption{
				Value:       truncateUTF8(rawLabel, maxQuestionOptionLen),
				Label:       truncateUTF8(label, maxQuestionOptionLen),
				Description: truncateUTF8(strings.TrimSpace(o.Description), maxQuestionOptionLen),
				Recommended: rec,
			})
		}
		if len(opts) == 0 {
			allowOther = true
		}
		out.Questions = append(out.Questions, QuestionItem{
			ID:          id,
			Header:      truncateUTF8(strings.TrimSpace(q.Header), 80),
			Question:    truncateUTF8(prompt, maxQuestionTextLen),
			MultiSelect: q.MultiSelect || q.IsMultiSelect,
			Options:     opts,
			AllowOther:  allowOther,
			Required:    true,
		})
	}
	if len(out.Questions) == 0 {
		return out, errors.New("requestUserInput payload has no questions")
	}
	return out, nil
}

func buildCodexUserInputResponse(items []QuestionItem, answers map[string]QuestionAnswer, cancelled bool) map[string]any {
	ansMap := make(map[string]any, len(items))
	if !cancelled {
		for _, q := range items {
			ans, ok := answers[q.ID]
			if !ok {
				continue
			}
			var vals []string
			for _, sel := range ans.Selected {
				if trimmed := strings.TrimSpace(sel); trimmed != "" {
					vals = append(vals, trimmed)
				}
			}
			if other := strings.TrimSpace(ans.OtherText); other != "" {
				vals = append(vals, other)
			}
			if len(vals) > 0 {
				ansMap[q.ID] = map[string]any{"answers": vals}
			}
		}
	}
	return map[string]any{"answers": ansMap}
}

// ---------- Validation & Display Summaries ----------

func normalizeAndValidateQuestionnaireAnswers(
	items []QuestionItem,
	raw map[string]QuestionAnswer,
) (map[string]QuestionAnswer, error) {
	if len(items) == 0 {
		return nil, errors.New("questionnaire has no questions")
	}
	if len(raw) == 0 {
		return nil, errors.New("answers are required")
	}

	cleaned := make(map[string]QuestionAnswer, len(items))
	answeredCount := 0

	for _, q := range items {
		in, ok := raw[q.ID]
		if !ok {
			if q.Required {
				return nil, fmt.Errorf("question %q requires an answer", q.ID)
			}
			continue
		}
		allowedVals := make(map[string]string, len(q.Options)*2)
		for _, o := range q.Options {
			allowedVals[o.Value] = o.Value
			if o.Label != "" {
				allowedVals[o.Label] = o.Value
			}
		}

		var sel []string
		seen := make(map[string]bool)
		for _, s := range in.Selected {
			trimmed := strings.TrimSpace(s)
			if trimmed == "" {
				continue
			}
			if len(q.Options) > 0 {
				mapped, valid := allowedVals[trimmed]
				if !valid {
					return nil, fmt.Errorf("invalid option for question %q", q.ID)
				}
				trimmed = mapped
			}
			if seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			sel = append(sel, truncateUTF8(trimmed, maxQuestionOptionLen))
		}
		if !q.MultiSelect && len(sel) > 1 {
			return nil, fmt.Errorf("question %q accepts only one selection", q.ID)
		}

		trimmedOther := strings.TrimSpace(in.OtherText)
		if trimmedOther != "" && !q.AllowOther && len(q.Options) > 0 {
			return nil, fmt.Errorf("question %q does not accept custom text", q.ID)
		}
		other := truncateUTF8(trimmedOther, maxQuestionOtherTextLen)

		if len(sel) == 0 && other == "" {
			if q.Required {
				return nil, fmt.Errorf("question %q requires an answer", q.ID)
			}
			continue
		}
		cleaned[q.ID] = QuestionAnswer{
			Selected:  sel,
			OtherText: other,
		}
		answeredCount++
	}

	if answeredCount == 0 {
		return nil, errors.New("provide at least one answer")
	}
	return cleaned, nil
}

func formatSingleQuestionAnswer(q QuestionItem, ans QuestionAnswer, useDisplayLabel bool) string {
	labelByVal := make(map[string]string, len(q.Options))
	for _, o := range q.Options {
		if useDisplayLabel && o.Label != "" {
			labelByVal[o.Value] = o.Label
		} else {
			labelByVal[o.Value] = o.Value
		}
	}
	parts := make([]string, 0, len(ans.Selected)+1)
	for _, v := range ans.Selected {
		if lbl, ok := labelByVal[v]; ok && lbl != "" {
			parts = append(parts, lbl)
		} else if strings.TrimSpace(v) != "" {
			parts = append(parts, strings.TrimSpace(v))
		}
	}
	if other := strings.TrimSpace(ans.OtherText); other != "" {
		parts = append(parts, other)
	}
	return strings.Join(parts, ", ")
}

func formatQuestionnaireSummary(items []QuestionItem, answers map[string]QuestionAnswer) string {
	if len(items) == 0 || len(answers) == 0 {
		return ""
	}
	if len(items) == 1 {
		if ans, ok := answers[items[0].ID]; ok {
			return truncateUTF8(formatSingleQuestionAnswer(items[0], ans, true), 400)
		}
		return ""
	}
	parts := make([]string, 0, len(items))
	for i, q := range items {
		ans, ok := answers[q.ID]
		if !ok {
			continue
		}
		val := formatSingleQuestionAnswer(q, ans, true)
		if val == "" {
			continue
		}
		tag := q.Header
		if tag == "" {
			tag = fmt.Sprintf("Q%d", i+1)
		}
		parts = append(parts, fmt.Sprintf("%s: %s", tag, val))
	}
	return truncateUTF8(strings.Join(parts, " · "), 600)
}
