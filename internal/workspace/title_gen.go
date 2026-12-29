package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	defaultTitleGenTimeout        = 20 * time.Second
	maxConcurrentTitleGenerations = 4
	maxTitlePromptInputChars      = 2000
	maxTitleRegenContextChars     = 4000
	maxGeneratedTitleRunes        = 72
	titleGenInitialHeader         = "Generate a title for this Workspace thread so the user can recognize it weeks later."
	titleGenRegenerateHeader      = "Regenerate the title for this Workspace thread so the user can recognize it weeks later."
)

var (
	errThreadNoMessages = errors.New("thread has no messages to title yet")
	titleCodeFenceRe    = regexp.MustCompile("(?s)^```(?:json)?\\s*(.*?)\\s*```$")
	titleLabelRe        = regexp.MustCompile(`(?i)^(?:#+\s*|title\s*:\s*|thread\s+title\s*:\s*)`)
	titleTrailPuncRe    = regexp.MustCompile(`[.\s:;!]+$`)
	modelVersionNumRe   = regexp.MustCompile(`\d+`)
)

// buildInitialThreadTitlePrompt constructs a compact single-shot prompt that
// reduces the opening user request to a concise subject + outcome title and
// signals needsRefinement when the opening message is too vague.
func buildInitialThreadTitlePrompt(projectTitle, userPrompt string, attachmentNames []string) string {
	var b strings.Builder
	b.WriteString(titleGenInitialHeader)
	b.WriteString("\nReturn ONLY raw JSON: {\"title\":\"...\",\"needsRefinement\":false}. No markdown fences. Read-only: do NOT call tools.\n")
	b.WriteString("Rules: 3-7 words (<60 chars), subject + desired outcome; discard meta/tool/model/PR instructions; do not claim completion or copy-truncate; set needsRefinement=true only if the subject is unknown.")
	if pt := strings.TrimSpace(projectTitle); pt != "" {
		b.WriteString(" Avoid repeating project name (")
		b.WriteString(pt)
		b.WriteString("), quotes, labels, or trailing punctuation.\n")
	} else {
		b.WriteString(" Avoid quotes, labels, or trailing punctuation.\n")
	}

	if len(attachmentNames) > 0 {
		b.WriteString("\nAttached files:\n")
		for _, name := range attachmentNames {
			if n := strings.TrimSpace(name); n != "" {
				b.WriteString("- ")
				b.WriteString(n)
				b.WriteByte('\n')
			}
		}
	}

	b.WriteString("\nUser message:\n")
	b.WriteString(truncateMiddleUTF8(strings.TrimSpace(userPrompt), maxTitlePromptInputChars))
	return b.String()
}

// buildRegenerateThreadTitlePrompt constructs a compact prompt that synthesizes
// a durable title across the thread's turn history.
func buildRegenerateThreadTitlePrompt(previousTitle, projectTitle string, turns []Turn) string {
	var b strings.Builder
	b.WriteString(titleGenRegenerateHeader)
	b.WriteString("\nReturn ONLY raw JSON: {\"title\":\"...\",\"needsRefinement\":false}. No markdown fences. Read-only: do NOT call tools.\n")
	if prev := strings.TrimSpace(previousTitle); prev != "" {
		prevJSON, _ := json.Marshal(prev)
		b.WriteString("Previous title: ")
		b.Write(prevJSON)
		b.WriteString(".\n")
	}
	b.WriteString("Rules: find the durable subject and outcome across USER messages (resolve vague refs via ASSISTANT/EDITED); 3-7 words (<60 chars); no workflow/CI/PR state or completion claims.")
	if pt := strings.TrimSpace(projectTitle); pt != "" {
		b.WriteString(" Avoid repeating project name (")
		b.WriteString(pt)
		b.WriteString("), PR numbers, quotes, labels, or trailing punctuation.\n")
	} else {
		b.WriteString(" Avoid PR numbers, quotes, labels, or trailing punctuation.\n")
	}

	b.WriteString("\nThread contents:\n")
	b.WriteString(formatThreadTitleHistory(turns, maxTitleRegenContextChars))
	return b.String()
}

func formatThreadTitleHistory(turns []Turn, maxChars int) string {
	if len(turns) == 0 || maxChars <= 0 {
		return ""
	}
	formatOne := func(i int, t Turn) string {
		var buf strings.Builder
		if p := collapseInlineWhitespace(t.Prompt, 600); p != "" {
			fmt.Fprintf(&buf, "USER (turn %d): %s\n", i+1, p)
		}
		if len(t.Attachments) > 0 {
			names := make([]string, 0, len(t.Attachments))
			for _, a := range t.Attachments {
				if n := collapseInlineWhitespace(a.Name, 80); n != "" {
					names = append(names, n)
				}
			}
			if len(names) > 0 {
				fmt.Fprintf(&buf, "ATTACHMENTS: %s\n", joinEditedFilesBounded(names, 240))
			}
		}
		if edited := joinEditedFilesBounded(t.EditedFiles, 240); edited != "" {
			fmt.Fprintf(&buf, "EDITED: %s\n", edited)
		}
		if a := collapseInlineWhitespace(t.AssistantMD, 500); a != "" {
			fmt.Fprintf(&buf, "ASSISTANT: %s\n", a)
		}
		return buf.String()
	}

	// Keep the opening turn (when it fits) plus as many newest turns as fit
	// within maxChars, operating on turn boundaries in O(budget) without ever
	// slicing mid-word or across UTF-8 runes.
	const marker = "\n[...]\n\n"
	firstEntry := formatOne(0, turns[0])
	if len(turns) == 1 {
		return truncateMiddleUTF8(firstEntry, maxChars)
	}

	// Walk newest-first for the tail.
	tailBudget := maxChars
	includeFirst := false
	firstMax := maxChars / 4
	if firstEntry != "" && firstMax >= 120 && maxChars-firstMax-len(marker) >= 256 {
		includeFirst = true
		if len(firstEntry) > firstMax {
			firstEntry = truncateMiddleUTF8(firstEntry, firstMax)
		}
		tailBudget = maxChars - len(firstEntry) - len(marker)
	}

	var tailParts []string
	used := 0
	omitted := false
	for i := len(turns) - 1; i >= 0; i-- {
		if includeFirst && i == 0 {
			break
		}
		entry := formatOne(i, turns[i])
		if entry == "" {
			continue
		}
		sep := 0
		if len(tailParts) > 0 {
			sep = 1
		}
		if len(tailParts) > 0 && used+sep+len(entry) > tailBudget {
			omitted = true
			break
		}
		if len(tailParts) == 0 && len(entry) > tailBudget {
			entry = truncateMiddleUTF8(entry, tailBudget)
		}
		tailParts = append(tailParts, entry)
		used += sep + len(entry)
	}

	var out strings.Builder
	out.Grow(maxChars)
	if includeFirst {
		out.WriteString(firstEntry)
		if omitted {
			out.WriteString(marker)
		} else if len(tailParts) > 0 {
			out.WriteByte('\n')
		}
	}
	for i := len(tailParts) - 1; i >= 0; i-- {
		if i < len(tailParts)-1 {
			out.WriteByte('\n')
		}
		out.WriteString(tailParts[i])
	}
	return out.String()
}

type generatedTitlePayload struct {
	Title           string `json:"title"`
	NeedsRefinement bool   `json:"needsRefinement"`
}

// parseGeneratedThreadTitle decodes a JSON or plain-text model reply and
// applies T3-Code-style sanitization and placeholder rejection.
func parseGeneratedThreadTitle(raw string) (title string, needsRefinement bool, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, false
	}

	if m := titleCodeFenceRe.FindStringSubmatch(trimmed); m != nil {
		trimmed = strings.TrimSpace(m[1])
	}

	// Prefer JSON payload (either whole string or embedded object).
	if p, parsed := decodeTitleJSON(trimmed); parsed {
		sanitized := sanitizeGeneratedTitle(p.Title)
		if sanitized == "" {
			return "", false, false
		}
		return sanitized, p.NeedsRefinement, true
	}

	// Fallback: plain text single-line reply.
	sanitized := sanitizeGeneratedTitle(trimmed)
	if sanitized == "" {
		return "", false, false
	}
	return sanitized, false, true
}

func decodeTitleJSON(s string) (generatedTitlePayload, bool) {
	var p generatedTitlePayload
	if strings.HasPrefix(s, "{") && json.Unmarshal([]byte(s), &p) == nil && strings.TrimSpace(p.Title) != "" {
		return p, true
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		var embedded generatedTitlePayload
		if json.Unmarshal([]byte(s[start:end+1]), &embedded) == nil && strings.TrimSpace(embedded.Title) != "" {
			return embedded, true
		}
	}
	return generatedTitlePayload{}, false
}

func sanitizeGeneratedTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Take first non-empty line.
	firstLine := ""
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			firstLine = line
			break
		}
	}
	if firstLine == "" {
		return ""
	}
	s = titleLabelRe.ReplaceAllString(firstLine, "")
	s = strings.TrimSpace(s)
	// Strip matching outer bold/quote/backtick wrappers.
	for i := 0; i < 3; i++ {
		prev := s
		if strings.HasPrefix(s, "**") && strings.HasSuffix(s, "**") && len(s) > 4 {
			s = strings.TrimSpace(s[2 : len(s)-2])
		}
		if len(s) >= 2 {
			first, last := s[0], s[len(s)-1]
			if (first == '"' && last == '"') || (first == '\'' && last == '\'') || (first == '`' && last == '`') {
				s = strings.TrimSpace(s[1 : len(s)-1])
			}
		}
		if s == prev {
			break
		}
	}
	s = collapseSpaces(s)
	s = strings.TrimSpace(titleTrailPuncRe.ReplaceAllString(s, ""))
	if s == "" {
		return ""
	}

	lower := strings.ToLower(s)
	switch lower {
	case "title", "new thread", "untitled", "untitled thread", "thread", "conversation", "chat", "none", "null", "n/a":
		return ""
	}
	if strings.HasPrefix(lower, "{") || strings.HasPrefix(lower, "```") {
		return ""
	}

	runes := []rune(s)
	if len(runes) > maxGeneratedTitleRunes {
		cut := string(runes[:maxGeneratedTitleRunes-1])
		if sp := strings.LastIndex(cut, " "); sp > maxGeneratedTitleRunes/2 {
			cut = cut[:sp]
		}
		s = strings.TrimSpace(cut) + "…"
	}
	return s
}

// modelVersionTuple extracts leading semantic version components from a model
// ID (excluding 8-digit YYYYMMDD date stamps from major/minor comparison so
// e.g. claude-haiku-5-5 ranks ahead of claude-haiku-4-5-20251001).
func modelVersionTuple(id string) (ver []int, date int) {
	raw := modelVersionNumRe.FindAllString(id, -1)
	for _, tok := range raw {
		n, err := strconv.Atoi(tok)
		if err != nil {
			continue
		}
		if len(tok) == 8 && n >= 20200101 && n <= 20991231 {
			if n > date {
				date = n
			}
			continue
		}
		ver = append(ver, n)
	}
	return ver, date
}

func isNewerModelID(candidate, best string) bool {
	cVer, cDate := modelVersionTuple(candidate)
	bVer, bDate := modelVersionTuple(best)
	maxLen := len(cVer)
	if len(bVer) > maxLen {
		maxLen = len(bVer)
	}
	for i := 0; i < maxLen; i++ {
		cv, bv := 0, 0
		if i < len(cVer) {
			cv = cVer[i]
		}
		if i < len(bVer) {
			bv = bVer[i]
		}
		if cv != bv {
			return cv > bv
		}
	}
	if cDate != bDate {
		return cDate > bDate
	}
	return false
}

func pickNewestMatchingModel(models []AgentModelOption, match func(lowerID string) bool) string {
	best := ""
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if !match(strings.ToLower(id)) {
			continue
		}
		if best == "" || isNewerModelID(id, best) {
			best = id
		}
	}
	return best
}

// pickFastestTitleModel selects the newest fast/lightweight model for an agent
// from its catalog, respecting provider boundaries for multi-provider agents.
func pickFastestTitleModel(agent AgentKind, models []AgentModelOption, currentModel string) string {
	cur := strings.TrimSpace(currentModel)
	switch agent {
	case AgentClaude:
		if best := pickNewestMatchingModel(models, func(low string) bool {
			return strings.Contains(low, "haiku")
		}); best != "" {
			return best
		}
		// Claude CLI resolves the "haiku" alias to the latest fast Haiku even
		// when the local model catalog has not been populated yet.
		return "haiku"

	case AgentAgy:
		tiers := []func(string) bool{
			func(low string) bool { return strings.Contains(low, "flash-lite") },
			func(low string) bool { return strings.Contains(low, "flash") },
			func(low string) bool { return strings.Contains(low, "hydrogen-low") },
			func(low string) bool { return strings.Contains(low, "helium-low") },
			func(low string) bool { return strings.Contains(low, "carbon-low") },
			func(low string) bool { return strings.Contains(low, "gemini") && strings.HasSuffix(low, "-low") },
			func(low string) bool { return strings.Contains(low, "haiku") },
		}
		for _, tier := range tiers {
			if best := pickNewestMatchingModel(models, tier); best != "" {
				return best
			}
		}

	case AgentGemini:
		tiers := []func(string) bool{
			func(low string) bool { return strings.Contains(low, "flash-lite") },
			func(low string) bool { return strings.Contains(low, "flash") },
			func(low string) bool { return strings.Contains(low, "lite") },
		}
		for _, tier := range tiers {
			if best := pickNewestMatchingModel(models, tier); best != "" {
				return best
			}
		}

	case AgentCodex:
		tiers := []func(string) bool{
			func(low string) bool { return strings.Contains(low, "nano") },
			func(low string) bool { return strings.Contains(low, "mini") },
			func(low string) bool { return strings.Contains(low, "spark") },
			func(low string) bool { return strings.Contains(low, "sol") },
		}
		for _, tier := range tiers {
			if best := pickNewestMatchingModel(models, tier); best != "" {
				return best
			}
		}

	case AgentOpenCode, AgentPi:
		// Keep fast-model lookup within the thread's active provider so we never
		// select a model whose provider has no credentials configured.
		provPrefix := ""
		if prov, _, ok := strings.Cut(cur, "/"); ok && prov != "" {
			provPrefix = strings.ToLower(prov) + "/"
		}
		inProvider := func(low string) bool {
			return provPrefix == "" || strings.HasPrefix(low, provPrefix)
		}
		for _, pat := range []string{"flash-lite", "flash", "haiku", "mini", "nano"} {
			if best := pickNewestMatchingModel(models, func(low string) bool {
				return inProvider(low) && strings.Contains(low, pat)
			}); best != "" {
				return best
			}
		}
	}
	return cur
}

// pickTitleGenModel selects a fast, lightweight model for the thread's agent
// without blocking on cold CLI model discovery probes.
func (r *ThreadRunner) pickTitleGenModel(ctx context.Context, agent AgentKind, currentModel string) string {
	agent = normalizeAsideAgent(agent)
	if agent == "" {
		agent = AgentClaude
	}
	var models []AgentModelOption
	if r != nil && r.models != nil {
		agents := r.models.Snapshot()
		if len(agents) == 0 {
			// Kick off non-blocking discovery in the background so future title
			// calls have the catalog without stalling this title on CLI probes.
			bgCtx := r.bgCtx
			if bgCtx == nil {
				bgCtx = context.Background()
			}
			go func() {
				pCtx, cancel := context.WithTimeout(bgCtx, 15*time.Second)
				defer cancel()
				_ = r.models.DiscoverSWR(pCtx)
			}()
		}
		for _, opt := range agents {
			if opt.Kind == agent {
				models = opt.Models
				break
			}
		}
	}
	if chosen := pickFastestTitleModel(agent, models, currentModel); chosen != "" {
		return chosen
	}
	if m := strings.TrimSpace(currentModel); m != "" {
		return m
	}
	return r.defaultModel(ctx, agent)
}

func (r *ThreadRunner) runTitleGeneration(ctx context.Context, machine string, agent AgentKind, currentModel, workDir, prompt string) (title string, needsRefinement bool, err error) {
	if r.titleSem != nil {
		select {
		case r.titleSem <- struct{}{}:
			defer func() { <-r.titleSem }()
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}

	timeout := r.titleGenTimeout
	if timeout <= 0 {
		timeout = defaultTitleGenTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	agent = normalizeAsideAgent(agent)
	if agent == "" {
		agent = AgentClaude
	}
	model := r.pickTitleGenModel(runCtx, agent, currentModel)
	homeDir := ""
	if r.scanner != nil {
		homeDir = r.scanner.homeDir
	}
	spec := asideRunSpec{
		Agent:   agent,
		Model:   model,
		WorkDir: workDir,
		HomeDir: homeDir,
		Prompt:  prompt,
	}

	if r.titleExecFn != nil {
		res, execErr := r.titleExecFn(runCtx, spec)
		if execErr != nil {
			return "", false, execErr
		}
		t, refine, ok := parseGeneratedThreadTitle(res.AnswerMD)
		if !ok {
			return "", false, errors.New("could not parse generated thread title")
		}
		return t, refine, nil
	}
	if !r.fleet.IsLocal(machine) || r.simulateLocal {
		return "", false, nil
	}

	// Fast path: reuse a warm stripped worker (Claude stream-json / AGY ACP).
	var lookPath func(string) (string, error)
	if r.titleWorkers != nil {
		lookPath = r.titleWorkers.lookPath
		if res, werr := r.titleWorkers.Run(runCtx, spec); werr == nil {
			if t, refine, ok := parseGeneratedThreadTitle(res.AnswerMD); ok {
				return t, refine, nil
			}
		} else if runCtx.Err() != nil {
			return "", false, runCtx.Err()
		}
	}

	// Fallback / non-warm agents: stripped zero-MCP, zero-hook one-shot CLI.
	res, err := execTitleCLI(runCtx, spec, lookPath)
	if err != nil {
		return "", false, err
	}
	t, refine, ok := parseGeneratedThreadTitle(res.AnswerMD)
	if !ok {
		return "", false, errors.New("could not parse generated thread title")
	}
	return t, refine, nil
}

// maybeGenerateInitialTitle asynchronously replaces the immediate placeholder
// title on a new thread with a concise LLM-generated title. It never overwrites
// a manually set or renamed title.
func (r *ThreadRunner) maybeGenerateInitialTitle(machine, threadID, expectedTitle, userPrompt string, atts []AttachmentRef) {
	if r == nil {
		return
	}
	promptText := strings.TrimSpace(userPrompt)
	if promptText == "" && len(atts) == 0 {
		return
	}

	k := threadKey(machine, threadID)
	r.mu.Lock()
	if r.closed || r.deleted[k] || r.titleManual[k] || r.titleGenInFlight[k] {
		r.mu.Unlock()
		return
	}
	td, ok := r.managed[k]
	if !ok || td == nil || td.Title != expectedTitle {
		r.mu.Unlock()
		return
	}
	if r.accountLimitedLocked(machine, threadAgent(td), td.Model) {
		r.titleNeedsRefine[k] = true // the first turn that works names the thread
		r.mu.Unlock()
		return
	}
	r.titleGenInFlight[k] = true
	agent := td.Agent
	model := td.Model
	workDir := td.Worktree
	baseCtx := r.bgCtx
	r.mu.Unlock()

	clearInFlight := func() {
		r.mu.Lock()
		delete(r.titleGenInFlight, k)
		r.mu.Unlock()
	}

	if baseCtx == nil {
		baseCtx = context.Background()
	}
	attNames := make([]string, 0, len(atts))
	for _, a := range atts {
		if n := strings.TrimSpace(a.Name); n != "" {
			attNames = append(attNames, n)
		}
	}
	projectTitle := machine
	if workDir != "" {
		projectTitle = filepath.Base(workDir)
	}
	genPrompt := buildInitialThreadTitlePrompt(projectTitle, promptText, attNames)

	newTitle, needsRefine, err := r.runTitleGeneration(baseCtx, machine, agent, model, workDir, genPrompt)
	if err != nil || newTitle == "" {
		clearInFlight()
		return
	}

	sum, applied := r.applyGeneratedTitle(machine, threadID, expectedTitle, newTitle, needsRefine, false)
	shouldRefineNow := false
	if applied && needsRefine {
		r.mu.Lock()
		delete(r.titleGenInFlight, k)
		cur := r.managed[k]
		if cur != nil && cur.Status != "working" && cur.Status != "needs_you" && len(cur.Turns) > 0 && r.titleNeedsRefine[k] && !r.titleManual[k] && !r.closed && !r.deleted[k] {
			delete(r.titleNeedsRefine, k)
			shouldRefineNow = true
		}
		r.mu.Unlock()
	} else {
		clearInFlight()
	}
	if shouldRefineNow {
		r.maybeRefineThreadTitle(machine, threadID, sum.Title)
	}
}

// maybeRefineThreadTitle runs once after a turn completes when initial title
// generation flagged needsRefinement=true (e.g. vague opening prompt).
func (r *ThreadRunner) maybeRefineThreadTitle(machine, threadID, expectedTitle string) {
	if r == nil {
		return
	}
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if r.closed || r.deleted[k] || r.titleManual[k] || r.titleGenInFlight[k] {
		r.mu.Unlock()
		return
	}
	td, ok := r.managed[k]
	if !ok || td == nil || td.Title != expectedTitle || len(td.Turns) == 0 {
		r.mu.Unlock()
		return
	}
	r.titleGenInFlight[k] = true
	agent := td.Agent
	model := td.Model
	workDir := td.Worktree
	turns := cloneTurnsForTitle(td.Turns)
	baseCtx := r.bgCtx
	r.mu.Unlock()

	defer func() {
		r.mu.Lock()
		delete(r.titleGenInFlight, k)
		r.mu.Unlock()
	}()

	if baseCtx == nil {
		baseCtx = context.Background()
	}
	projectTitle := machine
	if workDir != "" {
		projectTitle = filepath.Base(workDir)
	}
	genPrompt := buildRegenerateThreadTitlePrompt(expectedTitle, projectTitle, turns)

	newTitle, _, err := r.runTitleGeneration(baseCtx, machine, agent, model, workDir, genPrompt)
	if err != nil || newTitle == "" {
		return
	}

	r.applyGeneratedTitle(machine, threadID, expectedTitle, newTitle, false, false)
}

// RegenerateThreadTitle regenerates a thread's title on demand from its full
// conversation history and returns the updated ThreadSummary.
func (r *ThreadRunner) RegenerateThreadTitle(ctx context.Context, machine, threadID string) (ThreadSummary, error) {
	td, err := r.ensureManagedThread(ctx, machine, threadID)
	if err != nil {
		return ThreadSummary{}, err
	}
	k := threadKey(machine, threadID)

	r.mu.Lock()
	cur, ok := r.managed[k]
	if !ok || cur == nil {
		r.mu.Unlock()
		return ThreadSummary{}, errThreadNotFound
	}
	if len(cur.Turns) == 0 {
		r.mu.Unlock()
		return ThreadSummary{}, errThreadNoMessages
	}
	agent := cur.Agent
	model := cur.Model
	workDir := cur.Worktree
	prevTitle := cur.Title
	turns := cloneTurnsForTitle(cur.Turns)
	r.mu.Unlock()

	projectTitle := machine
	if workDir != "" {
		projectTitle = filepath.Base(workDir)
	}
	genPrompt := buildRegenerateThreadTitlePrompt(prevTitle, projectTitle, turns)

	newTitle, _, err := r.runTitleGeneration(ctx, machine, agent, model, workDir, genPrompt)
	if err != nil {
		return ThreadSummary{}, err
	}
	if newTitle == "" {
		// Simulated/remote fallback: preserve clean title derived from first prompt.
		if firstPrompt := strings.TrimSpace(turns[0].Prompt); firstPrompt != "" {
			newTitle = cleanThreadTitle(firstPrompt)
		}
	}
	if newTitle == "" {
		r.mu.Lock()
		var sum ThreadSummary
		if latest, exists := r.managed[k]; exists && latest != nil {
			sum = latest.ThreadSummary
		} else if td != nil {
			sum = td.ThreadSummary
		}
		r.mu.Unlock()
		return sum, nil
	}

	sum, applied := r.applyGeneratedTitle(machine, threadID, prevTitle, newTitle, false, true)
	if !applied {
		r.mu.Lock()
		if latest, exists := r.managed[k]; exists && latest != nil {
			sum = latest.ThreadSummary
		}
		r.mu.Unlock()
	}
	return sum, nil
}

func (r *ThreadRunner) applyGeneratedTitle(machine, threadID, expectedTitle, newTitle string, needsRefine, forceManual bool) (ThreadSummary, bool) {
	k := threadKey(machine, threadID)
	r.mu.Lock()
	if r.deleted[k] {
		r.mu.Unlock()
		return ThreadSummary{}, false
	}
	if !forceManual && r.titleManual[k] {
		r.mu.Unlock()
		return ThreadSummary{}, false
	}
	td, ok := r.managed[k]
	if !ok || td == nil {
		r.mu.Unlock()
		return ThreadSummary{}, false
	}
	if !forceManual && td.Title != expectedTitle {
		r.mu.Unlock()
		return ThreadSummary{}, false
	}
	if needsRefine {
		r.titleNeedsRefine[k] = true
	} else {
		delete(r.titleNeedsRefine, k)
	}
	if forceManual {
		delete(r.titleManual, k)
	}
	if td.Title == newTitle {
		sum := td.ThreadSummary
		r.mu.Unlock()
		return sum, true
	}
	td.Title = newTitle
	r.markPersistDirtyLocked(machine, threadID)
	summary := td.ThreadSummary
	r.mu.Unlock()

	if r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "thread.updated",
			Machine:  machine,
			ThreadID: threadID,
			Payload:  summary,
		})
	}
	return summary, true
}

func cloneTurnsForTitle(turns []Turn) []Turn {
	out := make([]Turn, len(turns))
	for i, t := range turns {
		out[i] = Turn{
			ID:          t.ID,
			Index:       t.Index,
			Prompt:      t.Prompt,
			AssistantMD: t.AssistantMD,
			EditedFiles: cloneSlice(t.EditedFiles),
			Attachments: normalizeAttachmentRefs(t.Attachments),
		}
	}
	return out
}
