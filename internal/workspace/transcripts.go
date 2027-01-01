package workspace

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxToolOutputLen    = 16 << 10
	maxTranscriptCache  = 128
	activeModWindow     = 25 * time.Second
	maxSubagentSubsteps = 20
)

var (
	customTitlePrefixRe = regexp.MustCompile(`^\[[^\]]{1,64}\]\s+`)
	userRequestTagRe    = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)
	systemBlockStripRe  = regexp.MustCompile(`(?s)<(?:system-reminder|local-command-caveat|local-command-stdout|command-name|command-message|command-args|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|USER_INFORMATION|SYSTEM_MESSAGE|repose-workspace-context)>.*?</(?:system-reminder|local-command-caveat|local-command-stdout|command-name|command-message|command-args|ADDITIONAL_METADATA|USER_SETTINGS_CHANGE|USER_INFORMATION|SYSTEM_MESSAGE|repose-workspace-context)>`)
	cdPrefixRe          = regexp.MustCompile(`^\s*cd\s+([^\s;&|]+)`)
)

type cachedTranscript struct {
	mtimeNano int64
	size      int64
	summary   ThreadSummary
	valid     bool
}

// TranscriptScanner reads real Claude Code, Antigravity, and Codex JSONL
// transcripts on the local machine with mtime+size caching.
type TranscriptScanner struct {
	homeDir  string
	models   *ModelDiscovery
	redactor *WorkspaceRedactor

	mu    sync.Mutex
	cache map[string]cachedTranscript
}

func NewTranscriptScanner(homeDir string) *TranscriptScanner {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return &TranscriptScanner{
		homeDir: homeDir,
		cache:   make(map[string]cachedTranscript),
	}
}

// SetModelDiscovery attaches a shared ModelDiscovery instance scoped to the
// same homeDir so transcript scanning and thread creation share cached models.
func (ts *TranscriptScanner) SetModelDiscovery(models *ModelDiscovery) {
	if ts == nil {
		return
	}
	ts.mu.Lock()
	ts.models = models
	ts.mu.Unlock()
}

// SetRedactor attaches a WorkspaceRedactor (with optional SecretsDir needles)
// to scrub imported local transcripts on read.
func (ts *TranscriptScanner) SetRedactor(red *WorkspaceRedactor) {
	if ts == nil {
		return
	}
	ts.mu.Lock()
	ts.redactor = red
	ts.cache = make(map[string]cachedTranscript)
	ts.mu.Unlock()
}

// Invalidate clears the mtime+size summary cache so the next scan re-parses from disk.
func (ts *TranscriptScanner) Invalidate() {
	ts.mu.Lock()
	ts.cache = make(map[string]cachedTranscript)
	ts.mu.Unlock()
}

// SnapshotMtimes returns a lightweight map of threadID -> "mtimeNano:size"
// without parsing transcript contents, used by the background watcher to
// detect real disk changes with zero churn.
func (ts *TranscriptScanner) SnapshotMtimes() map[string]string {
	files := ts.discoverFiles()
	out := make(map[string]string, len(files))
	for _, f := range files {
		out[f.id] = fmt.Sprintf("%d:%d", f.mtime.UnixNano(), f.size)
	}
	return out
}

// HasLocalFile reports whether id corresponds to a real transcript file on disk.
func (ts *TranscriptScanner) HasLocalFile(id string) bool {
	p, _ := ts.findFileByID(id)
	return p != ""
}

type transcriptFile struct {
	agent AgentKind
	id    string
	path  string
	mtime time.Time
	size  int64
}

func (ts *TranscriptScanner) discoverFiles() []transcriptFile {
	var all []transcriptFile

	// Claude Code: ~/.claude/projects/*/*.jsonl
	for _, fm := range recentFilesGlob(filepath.Join(ts.homeDir, ".claude", "projects", "*", "*.jsonl"), 18) {
		id := strings.TrimSuffix(filepath.Base(fm.path), ".jsonl")
		all = append(all, transcriptFile{agent: AgentClaude, id: id, path: fm.path, mtime: fm.mtime, size: fm.size})
	}

	// Antigravity: ~/.gemini/antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl
	// Also check ~/.gemini/antigravity-cli/brain/*/transcript.jsonl
	agyPatterns := []string{
		filepath.Join(ts.homeDir, ".gemini", "antigravity-cli", "brain", "*", ".system_generated", "logs", "transcript.jsonl"),
		filepath.Join(ts.homeDir, ".gemini", "antigravity-cli", "brain", "*", "transcript.jsonl"),
	}
	seenAgy := make(map[string]bool)
	for _, pat := range agyPatterns {
		for _, fm := range recentFilesGlob(pat, 16) {
			id := agyIDFromPath(fm.path)
			if id == "" || seenAgy[id] {
				continue
			}
			seenAgy[id] = true
			all = append(all, transcriptFile{agent: AgentAgy, id: id, path: fm.path, mtime: fm.mtime, size: fm.size})
		}
	}

	// Codex: ~/.codex/sessions/*/*/*/*.jsonl
	for _, fm := range recentFilesGlob(filepath.Join(ts.homeDir, ".codex", "sessions", "*", "*", "*", "*.jsonl"), 12) {
		id := codexIDFromPath(fm.path)
		all = append(all, transcriptFile{agent: AgentCodex, id: id, path: fm.path, mtime: fm.mtime, size: fm.size})
	}

	sort.Slice(all, func(i, j int) bool {
		return all[i].mtime.After(all[j].mtime)
	})
	if len(all) > 36 {
		all = all[:36]
	}
	return all
}

// ScanLocalSummaries returns summaries for recent local transcripts with
// resolved git worktree/branch and accurate context token counts.
func (ts *TranscriptScanner) ScanLocalSummaries(machine string, worktrees []Worktree, defaultRepo string) []ThreadSummary {
	files := ts.discoverFiles()
	now := time.Now()
	out := make([]ThreadSummary, 0, len(files))

	for _, f := range files {
		sum, ok := ts.cachedSummary(f, func() (ThreadSummary, bool) {
			detail, err := ts.parseFile(f.agent, f.id, f.path, machine, worktrees, defaultRepo, false)
			if err != nil || detail.TurnCount == 0 || !hasUserPrompt(detail.Turns) {
				return ThreadSummary{}, false
			}
			if isAutomatedSubagentThread(detail.Turns) || isAutomatedSubagentPrompt(detail.Title) {
				return ThreadSummary{}, false
			}
			return detail.ThreadSummary, true
		})
		if !ok {
			continue
		}
		sum.UpdatedAt = f.mtime.UTC().Format(time.RFC3339)
		if now.Sub(f.mtime) < activeModWindow {
			sum.Status = "working"
			sum.Bucket = BucketActive
			sum.StatusLine = "Active in terminal"
		} else if sum.Status == "" || sum.Status == "working" {
			sum.Status = "idle"
			if sum.Settled {
				sum.Bucket = BucketSettled
			} else {
				sum.Bucket = BucketReady
			}
			sum.StatusLine = ""
		}
		out = append(out, sum)
	}
	return normalizeThreadSummaries(dedupeLocalSummaries(out))
}

func dedupeLocalSummaries(list []ThreadSummary) []ThreadSummary {
	if len(list) <= 1 {
		return list
	}
	const maxIdleZeroDups = 2
	seenTotal := make(map[string]int, len(list))
	kept := make([]ThreadSummary, 0, len(list))

	for _, sum := range list {
		key := strings.ToLower(strings.TrimSpace(sum.Title))
		isIdleZero := sum.Status == "idle" &&
			sum.Bucket != BucketActive &&
			sum.Bucket != BucketNeedsYou &&
			!sum.Pinned &&
			sum.DiffAdditions == 0 &&
			sum.DiffDeletions == 0

		if key != "" && isIdleZero && seenTotal[key] >= maxIdleZeroDups {
			continue
		}
		if key != "" {
			seenTotal[key]++
		}
		kept = append(kept, sum)
	}

	// Disambiguate remaining kept threads that share the exact same title.
	titleCounts := make(map[string]int, len(kept))
	firstDate := make(map[string]string, len(kept))
	for _, sum := range kept {
		key := strings.ToLower(strings.TrimSpace(sum.Title))
		if key == "" {
			continue
		}
		titleCounts[key]++
		if _, exists := firstDate[key]; !exists {
			if t, err := time.Parse(time.RFC3339, sum.UpdatedAt); err == nil {
				firstDate[key] = t.UTC().Format("Jan 2")
			}
		}
	}

	titleIdx := make(map[string]int, len(kept))
	usedTitles := make(map[string]bool, len(kept))
	for i := range kept {
		key := strings.ToLower(strings.TrimSpace(kept[i].Title))
		if key == "" || titleCounts[key] <= 1 {
			usedTitles[strings.ToLower(kept[i].Title)] = true
			continue
		}
		idx := titleIdx[key]
		titleIdx[key] = idx + 1
		if idx == 0 {
			usedTitles[strings.ToLower(kept[i].Title)] = true
			continue
		}

		suffix := ""
		if t, err := time.Parse(time.RFC3339, kept[i].UpdatedAt); err == nil {
			day := t.UTC().Format("Jan 2")
			if day != firstDate[key] {
				suffix = day
			} else {
				suffix = t.UTC().Format("15:04 UTC")
			}
		}
		candidate := kept[i].Title
		if suffix != "" {
			candidate = fmt.Sprintf("%s (%s)", kept[i].Title, suffix)
		}
		if usedTitles[strings.ToLower(candidate)] || candidate == kept[i].Title {
			candidate = fmt.Sprintf("%s (%s)", kept[i].Title, shortID(kept[i].ID))
		}
		kept[i].Title = candidate
		usedTitles[strings.ToLower(candidate)] = true
	}

	return kept
}

// LoadLocalDetail loads full turns for one local transcript by thread ID.
func (ts *TranscriptScanner) LoadLocalDetail(machine, id string, worktrees []Worktree, defaultRepo string) (ThreadDetail, bool) {
	path, agent := ts.findFileByID(id)
	if path == "" {
		return ThreadDetail{}, false
	}
	st, err := os.Stat(path)
	if err != nil {
		return ThreadDetail{}, false
	}
	live := time.Since(st.ModTime()) < activeModWindow
	detail, err := ts.parseFile(agent, id, path, machine, worktrees, defaultRepo, live)
	if err != nil {
		return ThreadDetail{}, false
	}
	detail.UpdatedAt = st.ModTime().UTC().Format(time.RFC3339)
	if live {
		detail.Status = "working"
		detail.Bucket = BucketActive
		detail.StatusLine = "Active in terminal"
	} else {
		detail.Status = "idle"
		detail.Bucket = BucketReady
	}
	return detail, true
}

func (ts *TranscriptScanner) findFileByID(id string) (string, AgentKind) {
	if !isSafeThreadID(id) {
		return "", ""
	}
	if matches, _ := filepath.Glob(filepath.Join(ts.homeDir, ".claude", "projects", "*", id+".jsonl")); len(matches) > 0 {
		return matches[0], AgentClaude
	}
	p1 := filepath.Join(ts.homeDir, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs", "transcript.jsonl")
	if _, err := os.Stat(p1); err == nil {
		return p1, AgentAgy
	}
	p2 := filepath.Join(ts.homeDir, ".gemini", "antigravity-cli", "brain", id, "transcript.jsonl")
	if _, err := os.Stat(p2); err == nil {
		return p2, AgentAgy
	}
	if matches, _ := filepath.Glob(filepath.Join(ts.homeDir, ".codex", "sessions", "*", "*", "*", "*"+id+".jsonl")); len(matches) > 0 {
		return matches[0], AgentCodex
	}
	return "", ""
}

func (ts *TranscriptScanner) cachedSummary(f transcriptFile, parse func() (ThreadSummary, bool)) (ThreadSummary, bool) {
	mtimeNano := f.mtime.UnixNano()
	ts.mu.Lock()
	if c, ok := ts.cache[f.path]; ok && c.mtimeNano == mtimeNano && c.size == f.size {
		ts.mu.Unlock()
		return c.summary, c.valid
	}
	ts.mu.Unlock()

	sum, valid := parse()

	ts.mu.Lock()
	if len(ts.cache) >= maxTranscriptCache {
		ts.cache = make(map[string]cachedTranscript, maxTranscriptCache/2)
	}
	ts.cache[f.path] = cachedTranscript{
		mtimeNano: mtimeNano,
		size:      f.size,
		summary:   sum,
		valid:     valid,
	}
	ts.mu.Unlock()
	return sum, valid
}

func (ts *TranscriptScanner) parseFile(agent AgentKind, id, path, machine string, worktrees []Worktree, defaultRepo string, live bool) (ThreadDetail, error) {
	f, err := os.Open(path)
	if err != nil {
		return ThreadDetail{}, err
	}
	defer func() { _ = f.Close() }()

	// If Claude project path encodes a worktree directory, use it as fallback CWD.
	hintCWD := ""
	if agent == AgentClaude {
		hintCWD = inferClaudeProjectDirCWD(filepath.Base(filepath.Dir(path)), worktrees)
	}

	ts.mu.Lock()
	models := ts.models
	redactor := ts.redactor
	ts.mu.Unlock()

	var (
		detail ThreadDetail
		perr   error
	)
	switch agent {
	case AgentClaude:
		detail, perr = parseClaudeTranscript(f, id, machine, ts.homeDir, hintCWD, worktrees, defaultRepo, live, models)
	case AgentAgy:
		detail, perr = parseAgyTranscript(f, id, machine, ts.homeDir, worktrees, defaultRepo, live, models)
	case AgentCodex:
		detail, perr = parseCodexTranscript(f, id, machine, ts.homeDir, worktrees, defaultRepo, live, models)
	default:
		return ThreadDetail{}, fmt.Errorf("unsupported agent %q", agent)
	}
	if perr != nil {
		return ThreadDetail{}, perr
	}
	if redactor != nil {
		for i := range detail.Turns {
			detail.Turns[i] = redactor.ScrubTurn(detail.Turns[i], true)
		}
	}
	return detail, nil
}

// ---------- Claude Code Transcript Parser ----------

type claudeEntry struct {
	Type                 string          `json:"type"`
	Subtype              string          `json:"subtype"`
	IsSidechain          bool            `json:"isSidechain"`
	ParentToolUseID      string          `json:"parentToolUseID"`
	ParentToolUseIDSnake string          `json:"parent_tool_use_id"`
	AgentID              string          `json:"agentId"`
	IsMeta               bool            `json:"isMeta"`
	IsCompactSummary     bool            `json:"isCompactSummary"`
	IsAPIError           bool            `json:"isApiErrorMessage"`
	IsAPIErrorSnake      bool            `json:"is_api_error_message"`
	SessionID            string          `json:"sessionId"`
	CWD                  string          `json:"cwd"`
	Timestamp            string          `json:"timestamp"`
	UUID                 string          `json:"uuid"`
	DurationMs           int64           `json:"durationMs"`
	AITitle              string          `json:"aiTitle"`
	CustomTitle          string          `json:"customTitle"`
	Summary              string          `json:"summary"`
	Message              json.RawMessage `json:"message"`
}

type claudeContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

func (u claudeUsage) contextTotal() int64 {
	return u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
}

type claudeAssistantMsg struct {
	ID      string               `json:"id"`
	Model   string               `json:"model"`
	Content []claudeContentBlock `json:"content"`
	Usage   claudeUsage          `json:"usage"`
}

// ParseClaudeTranscript parses a Claude Code JSONL stream into structured Turns.
// Context tokens reflect ONLY the latest API call's window usage per turn
// (never summing cache_read across round trips).
func ParseClaudeTranscript(r io.Reader, id, machine, homeDir, hintCWD string, worktrees []Worktree, defaultRepo string, live bool) (ThreadDetail, error) {
	return parseClaudeTranscript(r, id, machine, homeDir, hintCWD, worktrees, defaultRepo, live, nil)
}

func parseClaudeTranscript(r io.Reader, id, machine, homeDir, hintCWD string, worktrees []Worktree, defaultRepo string, live bool, models *ModelDiscovery) (ThreadDetail, error) {
	br := bufio.NewReaderSize(r, 256<<10)

	var (
		rawCWD       = hintCWD
		model        string
		aiTitle      string
		customTitle  string
		summaryTitle string
		firstPrompt  string
		updatedAt    time.Time

		turns      []Turn
		curTurn    *Turn
		stepLoc    = make(map[string][2]int) // callID -> [turnIdx, stepIdx]
		substepLoc = make(map[string][3]int) // child callID -> [turnIdx, stepIdx, substepIdx]
		msgOut     = make(map[string]int64)  // per-turn msgID -> max output_tokens
		msgCtx     = make(map[string]int64)  // per-turn msgID -> max context tokens
		lastMsg    string
		turnOpen   bool
		turnTS     string
		lineNum    int
	)

	findParentSubagent := func(parentID string) (int, int, bool) {
		if parentID != "" {
			if loc, ok := stepLoc[parentID]; ok && loc[0] < len(turns) && loc[1] < len(turns[loc[0]].Steps) {
				return loc[0], loc[1], true
			}
		}
		if curTurn != nil && len(turns) > 0 {
			ti := len(turns) - 1
			for si := len(turns[ti].Steps) - 1; si >= 0; si-- {
				if turns[ti].Steps[si].Kind == "subagent" {
					return ti, si, true
				}
			}
		}
		return -1, -1, false
	}

	finalizeTurn := func(durationMs int64, endTS string) {
		if !turnOpen || curTurn == nil {
			return
		}
		var outSum int64
		for _, v := range msgOut {
			outSum += v
		}
		if lastMsg != "" {
			if c := msgCtx[lastMsg]; c > 0 {
				curTurn.ContextTokens = c
			}
		}
		curTurn.OutputTokens = outSum
		if durationMs > 0 {
			curTurn.DurationMs = durationMs
		} else if curTurn.DurationMs == 0 && turnTS != "" && endTS != "" {
			curTurn.DurationMs = tsDiffMs(turnTS, endTS)
		}
		curTurn.Streaming = false
		turnOpen = false
		msgOut = make(map[string]int64)
		msgCtx = make(map[string]int64)
		lastMsg = ""
	}

	ensureTurn := func(ts string) *Turn {
		if curTurn != nil {
			return curTurn
		}
		turns = append(turns, Turn{
			ID:          fmt.Sprintf("turn-%d", len(turns)+1),
			Index:       len(turns),
			CreatedAt:   fallbackStr(ts, time.Now().UTC().Format(time.RFC3339)),
			Steps:       []ToolStep{},
			EditedFiles: []string{},
		})
		curTurn = &turns[len(turns)-1]
		turnOpen = true
		turnTS = ts
		return curTurn
	}

	for {
		line, truncated, err := readJSONLine(br)
		if !truncated && len(line) > 0 {
			lineNum++
			var e claudeEntry
			if json.Unmarshal(line, &e) == nil {
				parentToolID := firstNonEmpty(e.ParentToolUseID, e.ParentToolUseIDSnake)
				if e.IsSidechain || parentToolID != "" {
					// Correlate sidechain/subagent child steps into their parent subagent ToolStep.
					ti, si, ok := findParentSubagent(parentToolID)
					if ok {
						parent := &turns[ti].Steps[si]
						worktreeRoot, _ := ResolveWorktreeForPath(rawCWD, worktrees)
						if worktreeRoot == "" {
							worktreeRoot = defaultRepo
						}
						switch e.Type {
						case "assistant":
							var msg claudeAssistantMsg
							if json.Unmarshal(e.Message, &msg) == nil {
								for bi, b := range msg.Content {
									switch b.Type {
									case "thinking":
										if thought := strings.TrimSpace(b.Thinking); thought != "" {
											child := ToolStep{
												ID:     fmt.Sprintf("subthink-%d-%d", lineNum, bi),
												Kind:   "think",
												Label:  "Thought",
												Output: captureToolOutput(thought, maxToolOutputLen),
												Status: "ok",
											}
											appendSubstepCapped(parent, child)
										}
									case "tool_use":
										callID := fallbackStr(b.ID, fmt.Sprintf("subcall-%d-%d", lineNum, bi))
										var inputMap map[string]any
										_ = json.Unmarshal(b.Input, &inputMap)
										child := buildSemanticToolStep(callID, b.Name, inputMap, string(b.Input), worktreeRoot, homeDir, live)
										if idx, added := appendSubstepCapped(parent, child); added {
											substepLoc[callID] = [3]int{ti, si, idx}
										}
									}
								}
							}
						case "user":
							var msg struct {
								Content json.RawMessage `json:"content"`
							}
							if json.Unmarshal(e.Message, &msg) == nil && len(msg.Content) > 0 && msg.Content[0] == '[' {
								var blocks []claudeContentBlock
								if json.Unmarshal(msg.Content, &blocks) == nil {
									for _, b := range blocks {
										if b.Type != "tool_result" {
											continue
										}
										if sloc, exists := substepLoc[b.ToolUseID]; exists &&
											sloc[0] < len(turns) &&
											sloc[1] < len(turns[sloc[0]].Steps) &&
											sloc[2] < len(turns[sloc[0]].Steps[sloc[1]].Substeps) {
											sub := &turns[sloc[0]].Steps[sloc[1]].Substeps[sloc[2]]
											sub.Output = captureToolOutput(extractToolResultText(b.Content), maxToolOutputLen)
											if b.IsError {
												sub.Status = "error"
											} else {
												sub.Status = "ok"
											}
										}
									}
								}
							}
						}
					}
					goto nextLine
				}

				if e.SessionID != "" && id == "" {
					id = e.SessionID
				}
				if e.CWD != "" {
					rawCWD = e.CWD
				}
				if t, perr := time.Parse(time.RFC3339Nano, e.Timestamp); perr == nil {
					updatedAt = t
				}

				switch e.Type {
				case "ai-title":
					if s := strings.TrimSpace(e.AITitle); s != "" {
						aiTitle = s
					}
				case "custom-title":
					if s := strings.TrimSpace(e.CustomTitle); s != "" {
						customTitle = s
					}
				case "summary":
					if s := strings.TrimSpace(e.Summary); s != "" && summaryTitle == "" {
						summaryTitle = s
					}
				case "system":
					if e.Subtype == "turn_duration" {
						finalizeTurn(e.DurationMs, e.Timestamp)
					}

				case "user":
					if e.IsMeta || e.IsCompactSummary || len(e.Message) == 0 {
						break
					}
					var msg struct {
						Content json.RawMessage `json:"content"`
					}
					if json.Unmarshal(e.Message, &msg) != nil || len(msg.Content) == 0 {
						break
					}
					var texts []string
					switch msg.Content[0] {
					case '"':
						var s string
						if json.Unmarshal(msg.Content, &s) == nil {
							texts = append(texts, s)
						}
					case '[':
						var blocks []claudeContentBlock
						if json.Unmarshal(msg.Content, &blocks) == nil {
							for _, b := range blocks {
								switch b.Type {
								case "tool_result":
									if loc, ok := stepLoc[b.ToolUseID]; ok && loc[0] < len(turns) && loc[1] < len(turns[loc[0]].Steps) {
										st := &turns[loc[0]].Steps[loc[1]]
										st.Output = captureToolOutput(extractToolResultText(b.Content), maxToolOutputLen)
										if b.IsError {
											st.Status = "error"
										} else {
											st.Status = "ok"
										}
										if st.Kind == "subagent" {
											st.SubagentStatus = st.Status
										}
									}
								case "text":
									texts = append(texts, b.Text)
								}
							}
						}
					}
					var parts []string
					for _, t := range texts {
						if c := cleanUserPromptText(t); c != "" {
							parts = append(parts, c)
						}
					}
					if len(parts) == 0 {
						break
					}
					prompt := strings.Join(parts, "\n\n")
					if isInterruptOrInjected(prompt) {
						if strings.HasPrefix(prompt, "[Request interrupted") {
							finalizeTurn(0, e.Timestamp)
						}
						break
					}
					finalizeTurn(0, e.Timestamp)
					if firstPrompt == "" {
						firstPrompt = prompt
					}
					turns = append(turns, Turn{
						ID:          fallbackStr(e.UUID, fmt.Sprintf("turn-%d", len(turns)+1)),
						Index:       len(turns),
						Prompt:      prompt,
						CreatedAt:   fallbackStr(e.Timestamp, time.Now().UTC().Format(time.RFC3339)),
						Steps:       []ToolStep{},
						EditedFiles: []string{},
					})
					curTurn = &turns[len(turns)-1]
					turnOpen = true
					turnTS = e.Timestamp

				case "assistant":
					var msg claudeAssistantMsg
					if json.Unmarshal(e.Message, &msg) != nil {
						break
					}
					t := ensureTurn(e.Timestamp)
					if msg.Model != "" && msg.Model != "<synthetic>" {
						model = msg.Model
					}
					// Track latest message context window size (never sum cache_read across messages!)
					// and max output tokens per distinct API message ID.
					msgKey := fallbackStr(msg.ID, fmt.Sprintf("l%d", lineNum))
					if ctxTok := msg.Usage.contextTotal(); ctxTok > 0 {
						if ctxTok > msgCtx[msgKey] {
							msgCtx[msgKey] = ctxTok
						}
						lastMsg = msgKey
						t.ContextTokens = msgCtx[msgKey]
					}
					if msg.Usage.OutputTokens > msgOut[msgKey] {
						msgOut[msgKey] = msg.Usage.OutputTokens
					}

					worktreeRoot, _ := ResolveWorktreeForPath(rawCWD, worktrees)
					if worktreeRoot == "" {
						worktreeRoot = defaultRepo
					}

					for bi, b := range msg.Content {
						switch b.Type {
						case "thinking":
							if thought := strings.TrimSpace(b.Thinking); thought != "" {
								t.Steps = append(t.Steps, ToolStep{
									ID:     fmt.Sprintf("think-%d-%d", lineNum, bi),
									Kind:   "think",
									Label:  "Thought",
									Output: captureToolOutput(thought, maxToolOutputLen),
									Status: "ok",
								})
							}

						case "tool_use":
							callID := fallbackStr(b.ID, fmt.Sprintf("call-%d-%d", lineNum, bi))
							var inputMap map[string]any
							_ = json.Unmarshal(b.Input, &inputMap)
							step := buildSemanticToolStep(callID, b.Name, inputMap, string(b.Input), worktreeRoot, homeDir, live)
							if loc, exists := stepLoc[callID]; exists && loc[0] < len(turns) && loc[1] < len(turns[loc[0]].Steps) {
								prev := turns[loc[0]].Steps[loc[1]]
								if prev.Output != "" {
									step.Output = prev.Output
									step.Status = prev.Status
									if step.Kind == "subagent" {
										step.SubagentStatus = prev.Status
									}
								}
								if len(prev.Substeps) > 0 {
									step.Substeps = prev.Substeps
								}
								turns[loc[0]].Steps[loc[1]] = step
							} else {
								stepLoc[callID] = [2]int{len(turns) - 1, len(t.Steps)}
								t.Steps = append(t.Steps, step)
							}
							if step.FilePath != "" && (step.Kind == "edit" || step.Kind == "write") {
								t.EditedFiles = appendUnique(t.EditedFiles, step.FilePath)
							}

						case "text":
							txt := strings.TrimSpace(b.Text)
							if isPlaceholderAssistantText(txt) {
								continue
							}
							if t.AssistantMD == "" {
								t.AssistantMD = txt
							} else if t.AssistantMD != txt && !strings.HasSuffix(t.AssistantMD, txt) {
								t.AssistantMD += "\n\n" + txt
							}
						}
					}
				}
			}
		}
	nextLine:
		if err != nil {
			break
		}
	}

	if !live {
		finalizeTurn(0, "")
		for i := range turns {
			for j := range turns[i].Steps {
				if turns[i].Steps[j].Status == "running" {
					turns[i].Steps[j].Status = "ok"
				}
				if turns[i].Steps[j].Kind == "subagent" && turns[i].Steps[j].SubagentStatus == "running" {
					turns[i].Steps[j].SubagentStatus = turns[i].Steps[j].Status
				}
				for k := range turns[i].Steps[j].Substeps {
					if turns[i].Steps[j].Substeps[k].Status == "running" {
						turns[i].Steps[j].Substeps[k].Status = "ok"
					}
				}
			}
		}
	} else if curTurn != nil {
		// Compute running output sum for live turn without closing it.
		var outSum int64
		for _, v := range msgOut {
			outSum += v
		}
		curTurn.OutputTokens = outSum
		curTurn.Streaming = true
	}

	return finalizeThreadDetail(id, machine, AgentClaude, model, rawCWD, pickTitle(customTitle, aiTitle, summaryTitle, firstPrompt), updatedAt, turns, worktrees, defaultRepo, live, models), nil
}

// ---------- Antigravity Transcript Parser ----------

func ParseAgyTranscript(r io.Reader, convID, machine, homeDir string, worktrees []Worktree, defaultRepo string, live bool) (ThreadDetail, error) {
	return parseAgyTranscript(r, convID, machine, homeDir, worktrees, defaultRepo, live, nil)
}

func parseAgyTranscript(r io.Reader, convID, machine, homeDir string, worktrees []Worktree, defaultRepo string, live bool, models *ModelDiscovery) (ThreadDetail, error) {
	br := bufio.NewReaderSize(r, 256<<10)

	var (
		rawCWD       string
		model        string
		firstPrompt  string
		updatedAt    time.Time
		turns        []Turn
		curTurn      *Turn
		pendingSteps [][2]int
		subagentLoc  = make(map[string][2]int) // subagent/call ID -> [turnIdx, stepIdx]
		turnStartTS  string
	)

	for {
		line, truncated, err := readJSONLine(br)
		if !truncated && len(line) > 0 {
			var rec struct {
				StepIndex        int    `json:"step_index"`
				Type             string `json:"type"`
				Status           string `json:"status"`
				CreatedAt        string `json:"created_at"`
				Model            string `json:"model"`
				InputTokens      int64  `json:"input_tokens"`
				OutputTokens     int64  `json:"output_tokens"`
				Thinking         string `json:"thinking"`
				Thought          string `json:"thought"`
				Content          string `json:"content"`
				SubagentID       string `json:"subagent_id"`
				ParentToolCallID string `json:"parent_tool_call_id"`
				ToolCalls        []struct {
					ID   string         `json:"id"`
					Name string         `json:"name"`
					Args map[string]any `json:"args"`
				} `json:"tool_calls"`
			}
			if json.Unmarshal(line, &rec) == nil {
				if t, perr := time.Parse(time.RFC3339Nano, rec.CreatedAt); perr == nil {
					updatedAt = t
				}

				switch rec.Type {
				case "USER_INPUT":
					pendingSteps = nil
					if curTurn != nil {
						curTurn.Streaming = false
					}
					if rawCWD == "" {
						rawCWD = extractAgyRawCWD(rec.Content)
					}
					prompt := extractAgyUserPrompt(rec.Content)
					if prompt != "" {
						if firstPrompt == "" {
							firstPrompt = prompt
						}
						turns = append(turns, Turn{
							ID:          fmt.Sprintf("agy-turn-%d", rec.StepIndex),
							Index:       len(turns),
							Prompt:      prompt,
							CreatedAt:   fallbackStr(rec.CreatedAt, time.Now().UTC().Format(time.RFC3339)),
							Steps:       []ToolStep{},
							EditedFiles: []string{},
						})
						curTurn = &turns[len(turns)-1]
						turnStartTS = rec.CreatedAt
					}

				case "PLANNER_RESPONSE":
					if curTurn == nil {
						turns = append(turns, Turn{
							ID:          fmt.Sprintf("agy-turn-%d", rec.StepIndex),
							Index:       len(turns),
							CreatedAt:   fallbackStr(rec.CreatedAt, time.Now().UTC().Format(time.RFC3339)),
							Steps:       []ToolStep{},
							EditedFiles: []string{},
						})
						curTurn = &turns[len(turns)-1]
						turnStartTS = rec.CreatedAt
					}
					if rec.Model != "" {
						model = rec.Model
					}
					// Latest turn context window usage (never sum across tool loops).
					if rec.InputTokens > 0 {
						curTurn.ContextTokens = rec.InputTokens
					}
					curTurn.OutputTokens += rec.OutputTokens

					parentKey := firstNonEmpty(rec.ParentToolCallID, rec.SubagentID)
					var parentStep *ToolStep
					if parentKey != "" {
						if loc, ok := subagentLoc[parentKey]; ok && loc[0] < len(turns) && loc[1] < len(turns[loc[0]].Steps) {
							parentStep = &turns[loc[0]].Steps[loc[1]]
						} else {
							for si := len(curTurn.Steps) - 1; si >= 0; si-- {
								if curTurn.Steps[si].Kind == "subagent" {
									parentStep = &curTurn.Steps[si]
									break
								}
							}
						}
					}

					if thought := strings.TrimSpace(firstNonEmpty(rec.Thinking, rec.Thought)); thought != "" {
						thinkStep := ToolStep{
							ID:     fmt.Sprintf("agy-think-%d", rec.StepIndex),
							Kind:   "think",
							Label:  "Thought",
							Output: captureToolOutput(thought, maxToolOutputLen),
							Status: "ok",
						}
						if parentStep != nil {
							appendSubstepCapped(parentStep, thinkStep)
						} else {
							curTurn.Steps = append(curTurn.Steps, thinkStep)
						}
					}

					for ti, tc := range rec.ToolCalls {
						normArgs := normalizeAgyArgs(tc.Args)
						if rawCWD == "" {
							rawCWD = inferRawCWDFromArgs(normArgs, worktrees)
						}
						wtRoot, _ := ResolveWorktreeForPath(rawCWD, worktrees)
						if wtRoot == "" {
							wtRoot = defaultRepo
						}
						callID := fallbackStr(tc.ID, fmt.Sprintf("agy-%d-%d", rec.StepIndex, ti))
						step := buildSemanticToolStep(callID, tc.Name, normArgs, "", wtRoot, homeDir, live)
						if parentStep != nil {
							appendSubstepCapped(parentStep, step)
							continue
						}
						stepIdx := len(curTurn.Steps)
						pendingSteps = append(pendingSteps, [2]int{len(turns) - 1, stepIdx})
						if step.Kind == "subagent" {
							subagentLoc[callID] = [2]int{len(turns) - 1, stepIdx}
							if sid := strMapVal(normArgs, "subagent_id", "id"); sid != "" {
								subagentLoc[sid] = [2]int{len(turns) - 1, stepIdx}
							}
						}
						curTurn.Steps = append(curTurn.Steps, step)
						if step.FilePath != "" && (step.Kind == "edit" || step.Kind == "write") {
							curTurn.EditedFiles = appendUnique(curTurn.EditedFiles, step.FilePath)
						}
					}

					if parentStep == nil {
						if txt := strings.TrimSpace(rec.Content); !isPlaceholderAssistantText(txt) {
							if curTurn.AssistantMD == "" {
								curTurn.AssistantMD = txt
							} else {
								curTurn.AssistantMD += "\n\n" + txt
							}
						}
						if len(rec.ToolCalls) == 0 && turnStartTS != "" && rec.CreatedAt != "" {
							curTurn.DurationMs = tsDiffMs(turnStartTS, rec.CreatedAt)
						}
					}

				case "GENERIC":
					cleanedOut, isErr := cleanAgyGenericOutput(rec.Content)
					if len(pendingSteps) > 0 {
						loc := pendingSteps[0]
						pendingSteps = pendingSteps[1:]
						if loc[0] < len(turns) && loc[1] < len(turns[loc[0]].Steps) {
							st := &turns[loc[0]].Steps[loc[1]]
							st.Output = captureToolOutput(cleanedOut, maxToolOutputLen)
							if isErr || rec.Status == "ERROR" || rec.Status == "FAILED" {
								st.Status = "error"
							} else {
								st.Status = "ok"
							}
							if st.Kind == "subagent" {
								st.SubagentStatus = st.Status
							}
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}

	if !live {
		for i := range turns {
			turns[i].Streaming = false
			for j := range turns[i].Steps {
				if turns[i].Steps[j].Status == "running" {
					turns[i].Steps[j].Status = "ok"
				}
				if turns[i].Steps[j].Kind == "subagent" && turns[i].Steps[j].SubagentStatus == "running" {
					turns[i].Steps[j].SubagentStatus = turns[i].Steps[j].Status
				}
				for k := range turns[i].Steps[j].Substeps {
					if turns[i].Steps[j].Substeps[k].Status == "running" {
						turns[i].Steps[j].Substeps[k].Status = "ok"
					}
				}
			}
		}
	}

	return finalizeThreadDetail(convID, machine, AgentAgy, model, rawCWD, cleanThreadTitle(firstPrompt), updatedAt, turns, worktrees, defaultRepo, live, models), nil
}

// ---------- Codex Transcript Parser ----------

func ParseCodexTranscript(r io.Reader, id, machine, homeDir string, worktrees []Worktree, defaultRepo string, live bool) (ThreadDetail, error) {
	return parseCodexTranscript(r, id, machine, homeDir, worktrees, defaultRepo, live, nil)
}

func parseCodexTranscript(r io.Reader, id, machine, homeDir string, worktrees []Worktree, defaultRepo string, live bool, models *ModelDiscovery) (ThreadDetail, error) {
	br := bufio.NewReaderSize(r, 256<<10)

	var (
		rawCWD      string
		model       string
		firstPrompt string
		updatedAt   time.Time
		turns       []Turn
		curTurn     *Turn
		stepLoc     = make(map[string][2]int)
		lineNum     int
	)

	ensureTurn := func(ts string) *Turn {
		if curTurn != nil {
			return curTurn
		}
		turns = append(turns, Turn{
			ID:          fmt.Sprintf("cx-turn-%d", len(turns)+1),
			Index:       len(turns),
			CreatedAt:   fallbackStr(ts, time.Now().UTC().Format(time.RFC3339)),
			Steps:       []ToolStep{},
			EditedFiles: []string{},
		})
		curTurn = &turns[len(turns)-1]
		return curTurn
	}

	for {
		line, truncated, err := readJSONLine(br)
		if !truncated && len(line) > 0 {
			lineNum++
			var env struct {
				Timestamp string          `json:"timestamp"`
				Type      string          `json:"type"`
				Payload   json.RawMessage `json:"payload"`
			}
			if json.Unmarshal(line, &env) == nil {
				if t, perr := time.Parse(time.RFC3339Nano, env.Timestamp); perr == nil {
					updatedAt = t
				}
				switch env.Type {
				case "session_meta":
					var sm struct {
						ID  string `json:"id"`
						CWD string `json:"cwd"`
					}
					if json.Unmarshal(env.Payload, &sm) == nil {
						if sm.ID != "" {
							id = sm.ID
						}
						if sm.CWD != "" {
							rawCWD = sm.CWD
						}
					}

				case "event_msg":
					var ev struct {
						Type           string `json:"type"`
						DurationMs     int64  `json:"duration_ms"`
						ThreadSettings struct {
							Model string `json:"model"`
							CWD   string `json:"cwd"`
						} `json:"thread_settings"`
						Info struct {
							LastTokenUsage struct {
								InputTokens       int64 `json:"input_tokens"`
								CachedInputTokens int64 `json:"cached_input_tokens"`
								OutputTokens      int64 `json:"output_tokens"`
							} `json:"last_token_usage"`
						} `json:"info"`
						Item struct {
							Type    string `json:"type"`
							ID      string `json:"id"`
							Content []struct {
								Text string `json:"text"`
							} `json:"content"`
						} `json:"item"`
					}
					if json.Unmarshal(env.Payload, &ev) == nil {
						switch ev.Type {
						case "thread_settings_applied":
							if ev.ThreadSettings.Model != "" {
								model = ev.ThreadSettings.Model
							}
							if ev.ThreadSettings.CWD != "" {
								rawCWD = ev.ThreadSettings.CWD
							}
						case "token_count":
							if curTurn != nil {
								ctxTok := ev.Info.LastTokenUsage.InputTokens + ev.Info.LastTokenUsage.CachedInputTokens
								if ctxTok > 0 {
									curTurn.ContextTokens = ctxTok
								}
								if ev.Info.LastTokenUsage.OutputTokens > 0 {
									curTurn.OutputTokens += ev.Info.LastTokenUsage.OutputTokens
								}
							}
						case "item_completed":
							if ev.Item.Type == "UserMessage" {
								var parts []string
								for _, c := range ev.Item.Content {
									if s := strings.TrimSpace(c.Text); s != "" {
										parts = append(parts, s)
									}
								}
								txt := strings.Join(parts, "\n")
								if txt != "" {
									if firstPrompt == "" {
										firstPrompt = txt
									}
									turns = append(turns, Turn{
										ID:          fallbackStr(ev.Item.ID, fmt.Sprintf("cx-turn-%d", len(turns)+1)),
										Index:       len(turns),
										Prompt:      txt,
										CreatedAt:   fallbackStr(env.Timestamp, time.Now().UTC().Format(time.RFC3339)),
										Steps:       []ToolStep{},
										EditedFiles: []string{},
									})
									curTurn = &turns[len(turns)-1]
								}
							}
						case "task_complete":
							if curTurn != nil && ev.DurationMs > 0 {
								curTurn.DurationMs = ev.DurationMs
							}
						}
					}

				case "response_item":
					var ri struct {
						Type    string `json:"type"`
						Role    string `json:"role"`
						CallID  string `json:"call_id"`
						Name    string `json:"name"`
						Input   string `json:"input"`
						Args    string `json:"arguments"`
						Content []struct {
							Text string `json:"text"`
						} `json:"content"`
						Output json.RawMessage `json:"output"`
					}
					if json.Unmarshal(env.Payload, &ri) == nil {
						wtRoot, _ := ResolveWorktreeForPath(rawCWD, worktrees)
						if wtRoot == "" {
							wtRoot = defaultRepo
						}
						switch ri.Type {
						case "custom_tool_call", "function_call":
							t := ensureTurn(env.Timestamp)
							rawIn := fallbackStr(ri.Input, ri.Args)
							var inMap map[string]any
							_ = json.Unmarshal([]byte(rawIn), &inMap)
							cid := fallbackStr(ri.CallID, fmt.Sprintf("cx-call-%d", lineNum))
							step := buildSemanticToolStep(cid, ri.Name, inMap, rawIn, wtRoot, homeDir, live)
							stepLoc[cid] = [2]int{len(turns) - 1, len(t.Steps)}
							t.Steps = append(t.Steps, step)
							if step.FilePath != "" && (step.Kind == "edit" || step.Kind == "write") {
								t.EditedFiles = appendUnique(t.EditedFiles, step.FilePath)
							}
						case "custom_tool_call_output", "function_call_output":
							if loc, ok := stepLoc[ri.CallID]; ok && loc[0] < len(turns) && loc[1] < len(turns[loc[0]].Steps) {
								turns[loc[0]].Steps[loc[1]].Output = captureToolOutput(extractToolResultText(ri.Output), maxToolOutputLen)
								turns[loc[0]].Steps[loc[1]].Status = "ok"
							}
						case "message":
							if ri.Role == "assistant" {
								t := ensureTurn(env.Timestamp)
								var parts []string
								for _, c := range ri.Content {
									if s := strings.TrimSpace(c.Text); !isPlaceholderAssistantText(s) {
										parts = append(parts, s)
									}
								}
								if txt := strings.Join(parts, "\n\n"); txt != "" {
									if t.AssistantMD == "" {
										t.AssistantMD = txt
									} else {
										t.AssistantMD += "\n\n" + txt
									}
								}
							}
						}
					}
				}
			}
		}
		if err != nil {
			break
		}
	}

	return finalizeThreadDetail(id, machine, AgentCodex, model, rawCWD, cleanThreadTitle(firstPrompt), updatedAt, turns, worktrees, defaultRepo, live, models), nil
}

func finalizeThreadDetail(id, machine string, agent AgentKind, model, rawCWD, title string, updatedAt time.Time, turns []Turn, worktrees []Worktree, defaultRepo string, live bool, models *ModelDiscovery) ThreadDetail {
	if turns == nil {
		turns = []Turn{}
	}
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}

	// Longest-prefix match against discovered worktrees!
	wtPath, branch := ResolveWorktreeForPath(rawCWD, worktrees)
	if wtPath == "" && rawCWD != "" {
		wtPath = filepath.Clean(expandHome(rawCWD))
		if len(worktrees) > 0 {
			for _, wt := range worktrees {
				if filepath.Clean(wt.Path) == wtPath {
					branch = wt.Branch
					break
				}
			}
		}
	}
	if wtPath == "" {
		wtPath, branch = ResolveWorktreeForPath(defaultRepo, worktrees)
		if wtPath == "" {
			wtPath = defaultRepo
		}
	}
	if branch == "" {
		branch = "main"
	}
	if model == "" {
		if models != nil {
			model = models.DefaultModelFast(agent)
		} else {
			model = defaultModelForAgent(agent)
		}
	}
	if title == "" {
		title = fmt.Sprintf("%s thread %s", agentLabel(agent), shortID(id))
	}

	var latestCtx, totalOut int64
	var diffAdd, diffDel int
	for i := range turns {
		turns[i].Index = i
		if isPlaceholderAssistantText(turns[i].AssistantMD) {
			turns[i].AssistantMD = ""
		}
		if turns[i].ContextTokens > 0 {
			latestCtx = turns[i].ContextTokens
		}
		totalOut += turns[i].OutputTokens
		for _, st := range turns[i].Steps {
			if st.Kind == "edit" || st.Kind == "write" {
				a, d := estimateEditLines(st.OldString, st.NewString)
				diffAdd += a
				diffDel += d
			}
		}
	}

	status := "idle"
	bucket := BucketReady
	if live {
		status = "working"
		bucket = BucketActive
	}

	return normalizeThreadDetail(ThreadDetail{
		ThreadSummary: ThreadSummary{
			ID:            id,
			Machine:       machine,
			Title:         title,
			Agent:         agent,
			Model:         model,
			Worktree:      wtPath,
			Branch:        branch,
			AccessMode:    AccessFull,
			Bucket:        bucket,
			Status:        status,
			DiffAdditions: diffAdd,
			DiffDeletions: diffDel,
			TurnCount:     len(turns),
			ContextTokens: latestCtx,
			OutputTokens:  totalOut,
			UpdatedAt:     updatedAt.UTC().Format(time.RFC3339),
		},
		Turns:            turns,
		Queue:            []QueuedMessage{},
		PendingApprovals: []PendingApproval{},
	})
}

// ---------- Semantic Tool Step Builder ----------

func buildSemanticToolStep(callID, name string, inputMap map[string]any, rawInput, worktreeRoot, homeDir string, live bool) ToolStep {
	strVal := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := inputMap[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}
	rawStrVal := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := inputMap[k]; ok {
				if s, ok := v.(string); ok {
					return s
				}
			}
		}
		return ""
	}
	intVal := func(keys ...string) int {
		for _, k := range keys {
			if v, ok := inputMap[k]; ok {
				switch n := v.(type) {
				case float64:
					return int(n)
				case int:
					return n
				case int64:
					return int(n)
				}
			}
		}
		return 0
	}

	status := "ok"
	if live {
		status = "running"
	}
	step := ToolStep{
		ID:     "step-" + callID,
		Kind:   "other",
		Label:  humanizeToolName(name),
		Status: status,
	}

	lower := strings.ToLower(name)
	switch {
	case lower == "read" || lower == "read_file" || lower == "view_file":
		p := strVal("file_path", "Path", "AbsolutePath", "path")
		rel := relativizeToolPath(p, worktreeRoot, homeDir)
		step.Kind = "read"
		step.FilePath = rel
		startLine := intVal("StartLine", "start_line", "offset")
		endLine := intVal("EndLine", "end_line")
		if limit := intVal("limit"); limit > 0 && endLine == 0 {
			if startLine <= 0 {
				startLine = 1
			}
			endLine = startLine + limit - 1
		}
		step.StartLine = startLine
		step.EndLine = endLine
		if rel != "" {
			step.Label = "Read " + rel
		} else {
			step.Label = "Read file"
		}

	case lower == "edit" || lower == "multiedit" || lower == "edit_file" || lower == "replace_file_content" || lower == "multi_replace_file_content" || lower == "sed_file" || lower == "patch" || lower == "apply_patch":
		p := strVal("file_path", "Path", "TargetFile", "path")
		rel := relativizeToolPath(p, worktreeRoot, homeDir)
		step.Kind = "edit"
		step.FilePath = rel
		step.OldString = captureToolOutput(rawStrVal("old_string", "Target", "TargetContent", "old_str"), maxToolOutputLen)
		step.NewString = captureToolOutput(rawStrVal("new_string", "Replacement", "ReplacementContent", "new_str"), maxToolOutputLen)
		if rel != "" {
			step.Label = "Edit " + rel
		} else {
			step.Label = "Edit file"
		}

	case lower == "write" || lower == "write_file" || lower == "write_to_file":
		p := strVal("file_path", "Path", "TargetFile", "path")
		rel := relativizeToolPath(p, worktreeRoot, homeDir)
		step.Kind = "write"
		step.FilePath = rel
		step.NewString = captureToolOutput(rawStrVal("content", "Content", "CodeContent"), maxToolOutputLen)
		if rel != "" {
			step.Label = "Write " + rel
		} else {
			step.Label = "Write file"
		}

	case lower == "bash" || lower == "run_command" || lower == "exec" || lower == "shell" || lower == "shell_command":
		cmd := strVal("command", "CommandLine", "cmd")
		if cmd == "" && rawInput != "" && !strings.HasPrefix(strings.TrimSpace(rawInput), "{") {
			cmd = strings.TrimSpace(rawInput)
		}
		step.Kind = "bash"
		fullCmd := captureToolOutput(cmd, maxToolOutputLen)
		step.Command = fullCmd
		step.Detail = fullCmd
		if summary := strVal("toolSummary", "description"); summary != "" {
			step.Summary = RedactSecrets(summary)
			step.Label = "Run " + captureToolOutput(summary, 96)
		} else if cmd != "" {
			oneLine := strings.Join(strings.Fields(RedactSecrets(cmd)), " ")
			step.Label = "Run " + truncateUTF8(oneLine, 96)
		} else {
			step.Label = "Run shell command"
		}

	case lower == "grep" || lower == "grep_search" || lower == "glob" || lower == "find_by_name" || lower == "ls" || lower == "list_dir" || lower == "websearch" || lower == "search_web" || lower == "webfetch" || lower == "read_url_content":
		step.Kind = "search"
		if pat := strVal("pattern", "Query", "query", "Pattern"); pat != "" {
			step.Detail = pat
			if p := relativizeToolPath(strVal("path", "SearchPath", "DirectoryPath"), worktreeRoot, homeDir); p != "" {
				step.FilePath = p
				step.Label = fmt.Sprintf("Search %q in %s", truncateUTF8(pat, 40), p)
			} else {
				step.Label = fmt.Sprintf("Search %q", truncateUTF8(pat, 56))
			}
		} else if u := strVal("url", "Url"); u != "" {
			step.Detail = u
			step.Label = "Fetch " + truncateUTF8(u, 64)
		} else if p := relativizeToolPath(strVal("path", "DirectoryPath", "Path"), worktreeRoot, homeDir); p != "" {
			step.FilePath = p
			step.Detail = p
			step.Label = "List " + p
		} else {
			step.Label = "Search files"
		}

	case strings.Contains(lower, "browser") || strings.Contains(lower, "playwright") || strings.Contains(lower, "chrome-devtools"):
		step.Kind = "browser"
		step.Label = "Browser " + humanizeToolName(name)
		if u := strVal("url", "URL"); u != "" {
			step.Detail = u
		}

	case strings.Contains(lower, "grant") || strings.Contains(lower, "connector"):
		step.Kind = "grant"
		step.Label = "Connector " + humanizeToolName(name)

	case lower == "todowrite" || lower == "update_steps" || lower == "task_boundary":
		step.Kind = "think"
		step.Label = "Update plan checklist"

	case lower == "task" || lower == "invoke_subagent" || lower == "agent" || lower == "subagent":
		step.Kind = "subagent"
		role := strVal("subagent_type", "TypeName", "role", "agent_type", "type", "Role", "name")
		if role == "" {
			role = "subagent"
		}
		step.SubagentRole = strings.ToLower(truncateUTF8(role, 32))
		step.SubagentStatus = status
		if sid := strVal("subagent_id", "agent_id", "conversationId", "id"); sid != "" {
			step.SubagentID = sid
		}
		if prompt := strVal("Prompt", "prompt", "task", "Task"); prompt != "" {
			step.Detail = truncateUTF8(prompt, maxToolOutputLen)
		}
		if desc := strVal("description", "Role", "task", "Task", "Prompt", "prompt", "name"); desc != "" {
			step.Label = truncateUTF8(strings.Join(strings.Fields(desc), " "), 72)
		} else {
			step.Label = "Run " + step.SubagentRole + " subagent"
		}

	case strings.HasPrefix(lower, "mcp__"):
		parts := strings.SplitN(name, "__", 3)
		if len(parts) == 3 {
			step.Label = fmt.Sprintf("%s: %s", parts[1], humanizeToolName(parts[2]))
		}
	}

	return step
}

// appendSubstepCapped attaches or updates child inside parent.Substeps, enforcing
// the max 2-level depth cap (flattening nested subagent children with a role prefix)
// and capping total substeps per subagent to maxSubagentSubsteps.
func appendSubstepCapped(parent *ToolStep, child ToolStep) (int, bool) {
	if parent == nil {
		return -1, false
	}
	// Enforce max 2 levels: flatten nested subagent steps into plain child steps.
	if child.Kind == "subagent" {
		if child.SubagentRole != "" && !strings.HasPrefix(strings.ToLower(child.Label), strings.ToLower(child.SubagentRole)+":") {
			child.Label = child.SubagentRole + ": " + child.Label
		}
		child.Kind = "other"
		child.Substeps = nil
	} else {
		child.Substeps = nil
	}

	for i := range parent.Substeps {
		if parent.Substeps[i].ID == child.ID {
			parent.Substeps[i] = child
			return i, true
		}
	}
	if len(parent.Substeps) >= maxSubagentSubsteps {
		return -1, false
	}
	parent.Substeps = append(parent.Substeps, child)
	return len(parent.Substeps) - 1, true
}

func strMapVal(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func humanizeToolName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "Tool step"
	}
	if idx := strings.LastIndex(s, "___"); idx >= 0 {
		s = s[idx+3:]
	}
	s = strings.ReplaceAll(s, "_", " ")
	s = strings.ReplaceAll(s, "-", " ")
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return "Tool step"
	}
	fields[0] = strings.ToUpper(fields[0][:1]) + fields[0][1:]
	return strings.Join(fields, " ")
}

func relativizeToolPath(p, worktreeRoot, homeDir string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	cleanP := filepath.Clean(expandHome(p))
	if worktreeRoot != "" {
		cleanWT := filepath.Clean(worktreeRoot)
		if rel, err := filepath.Rel(cleanWT, cleanP); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return shortenPathForDisplay(p, homeDir)
}

func estimateEditLines(oldStr, newStr string) (adds, dels int) {
	if oldStr == "" && newStr == "" {
		return 0, 0
	}
	oldLines := splitLines(oldStr)
	newLines := splitLines(newStr)
	if len(oldLines) == 0 {
		return len(newLines), 0
	}
	if len(newLines) == 0 {
		return 0, len(oldLines)
	}
	oldSet := make(map[string]int, len(oldLines))
	for _, l := range oldLines {
		oldSet[l]++
	}
	for _, l := range newLines {
		if oldSet[l] > 0 {
			oldSet[l]--
		} else {
			adds++
		}
	}
	for _, rem := range oldSet {
		dels += rem
	}
	return adds, dels
}

// ---------- Agent Labels ----------

func agentLabel(a AgentKind) string {
	switch a {
	case AgentClaude:
		return "Claude"
	case AgentCodex:
		return "Codex"
	case AgentAgy:
		return "Antigravity"
	case AgentGemini:
		return "Gemini"
	case AgentOpenCode:
		return "opencode"
	case AgentPi:
		return "pi"
	default:
		return string(a)
	}
}

// ---------- Helpers ----------

type fileStat struct {
	path  string
	mtime time.Time
	size  int64
}

func recentFilesGlob(pattern string, limit int) []fileStat {
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return nil
	}
	list := make([]fileStat, 0, len(matches))
	for _, m := range matches {
		st, serr := os.Stat(m)
		if serr != nil || st.IsDir() || st.Size() == 0 {
			continue
		}
		list = append(list, fileStat{path: m, mtime: st.ModTime(), size: st.Size()})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].mtime.After(list[j].mtime) })
	if limit > 0 && len(list) > limit {
		list = list[:limit]
	}
	return list
}

func agyIDFromPath(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i, p := range parts {
		if p == "brain" && i+1 < len(parts) {
			return parts[i+1]
		}
	}
	return ""
}

func codexIDFromPath(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if len(base) > 36 {
		return base[len(base)-36:]
	}
	return base
}

func inferClaudeProjectDirCWD(dirSlug string, worktrees []Worktree) string {
	for _, wt := range worktrees {
		encoded := strings.ReplaceAll(filepath.Clean(wt.Path), "/", "-")
		if dirSlug == encoded {
			return wt.Path
		}
	}
	return ""
}

func extractAgyUserPrompt(raw string) string {
	if m := userRequestTagRe.FindStringSubmatch(raw); len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return cleanUserPromptText(raw)
}

func extractAgyRawCWD(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Command Working Directory:") {
			if p := strings.TrimSpace(strings.TrimPrefix(line, "Command Working Directory:")); p != "" {
				return p
			}
		}
	}
	return ""
}

func normalizeAgyArgs(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if s, ok := v.(string); ok {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
				var unq string
				if json.Unmarshal([]byte(trimmed), &unq) == nil {
					out[k] = unq
					continue
				}
			} else if len(trimmed) >= 2 && (trimmed[0] == '{' || trimmed[0] == '[') {
				var parsed any
				if json.Unmarshal([]byte(trimmed), &parsed) == nil {
					out[k] = parsed
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}

func inferRawCWDFromArgs(args map[string]any, worktrees []Worktree) string {
	if cmdStr, ok := args["CommandLine"].(string); ok {
		if m := cdPrefixRe.FindStringSubmatch(cmdStr); len(m) >= 2 {
			return strings.Trim(m[1], `"'`)
		}
	}
	for _, k := range []string{"Path", "file_path", "TargetFile", "DirectoryPath"} {
		if p, ok := args[k].(string); ok && p != "" {
			if wt, _ := ResolveWorktreeForPath(p, worktrees); wt != "" {
				return wt
			}
		}
	}
	return ""
}

func cleanAgyGenericOutput(raw string) (string, bool) {
	lines := strings.Split(raw, "\n")
	start := 0
	for start < len(lines) && start < 3 {
		if strings.HasPrefix(lines[start], "Created At: ") || strings.HasPrefix(lines[start], "Completed At: ") {
			start++
		} else {
			break
		}
	}
	body := strings.TrimSpace(strings.Join(lines[start:], "\n"))
	isErr := strings.HasPrefix(body, "Command failed to run:") || strings.HasPrefix(body, "Error:")
	return body, isErr
}

func extractToolResultText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	if raw[0] == '[' {
		var arr []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &arr) == nil {
			var parts []string
			for _, elem := range arr {
				if elem.Text != "" {
					parts = append(parts, elem.Text)
				}
			}
			return strings.Join(parts, "\n")
		}
	}
	return string(raw)
}

func cleanUserPromptText(s string) string {
	cleaned := systemBlockStripRe.ReplaceAllString(s, "")
	cleaned = strings.TrimSpace(cleaned)
	if strings.HasPrefix(cleaned, "# AGENTS.md instructions for ") || strings.HasPrefix(cleaned, "# This machine\n\nThis is a repose machine") {
		return ""
	}
	return cleaned
}

func isInterruptOrInjected(text string) bool {
	for _, p := range []string{
		"[Request interrupted by user",
		"<task-notification>",
		"<bash-stdout>",
		"<bash-stderr>",
		"Caveat: The messages below were generated",
	} {
		if strings.HasPrefix(text, p) {
			return true
		}
	}
	return false
}

func pickTitle(custom, ai, summary, first string) string {
	if custom != "" {
		return cleanThreadTitle(customTitlePrefixRe.ReplaceAllString(custom, ""))
	}
	for _, s := range []string{ai, summary, first} {
		if s != "" {
			return cleanThreadTitle(s)
		}
	}
	return ""
}

func cleanThreadTitle(s string) string {
	joined := strings.Join(strings.Fields(s), " ")
	// Strip inline markdown emphasis/code delimiters and leading heading/list markers.
	joined = strings.ReplaceAll(joined, "**", "")
	joined = strings.ReplaceAll(joined, "__", "")
	joined = strings.ReplaceAll(joined, "`", "")
	for {
		trimmed := strings.TrimLeft(joined, " \t#>*_-")
		if trimmed == joined {
			break
		}
		joined = trimmed
	}
	joined = strings.Join(strings.Fields(joined), " ")
	return truncateUTF8(joined, 80)
}

func isAutomatedSubagentThread(turns []Turn) bool {
	for _, t := range turns {
		p := strings.TrimSpace(t.Prompt)
		if p == "" {
			continue
		}
		return isAutomatedSubagentPrompt(p)
	}
	return false
}

func isAutomatedSubagentPrompt(prompt string) bool {
	cleaned := cleanThreadTitle(prompt)
	lower := strings.ToLower(strings.TrimSpace(cleaned))
	rawLower := strings.ToLower(strings.TrimSpace(prompt))
	rawTrimmed := strings.TrimLeft(rawLower, " \t#>-")

	substrings := []string{
		"<subagent_reminder>",
		"<system_message>",
		"qa_canary",
	}
	for _, sub := range substrings {
		if strings.Contains(rawLower, sub) || strings.Contains(lower, sub) {
			return true
		}
	}

	prefixes := []string{
		"[message] timestamp=",
		"generate a title for this workspace thread",
		"regenerate the title for this workspace thread",
		"review these open workspace threads and identify which ones look finished",
		"you are answering a quick, ephemeral side question (/btw)",
		"you are a ",
		"you are **",
		"you are executing",
		"you are the ",
		"you are an automated ",
		"you are an adversarial ",
		"you are seat ",
		"you are taking over the repose launch",
		"you are auditing ",
		"you are reviewing ",
		"reply with the exact",
		"what exact word did i ask",
		"audit check:",
		"execute a focused",
		"execute the ",
		"create the official",
		"fix every ",
		"do two focused",
		"upgrade **terminal**",
		"pull latest ",
		"record the founder's",
		"record the founder\u2019s",
	}
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) || strings.HasPrefix(rawLower, p) || strings.HasPrefix(rawTrimmed, p) {
			return true
		}
	}
	return false
}

func truncateUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	suffix := "\n... (truncated)"
	trimRight := false
	if maxBytes <= 120 {
		suffix = "..."
		trimRight = true
	}
	if maxBytes <= len(suffix) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	prefix := s[:cut]
	if trimRight {
		prefix = strings.TrimSpace(prefix)
	}
	return prefix + suffix
}

// truncateInlineUTF8 bounds a single-line string (e.g. dropdown description or
// title metadata) to at most maxBytes without ever inserting a newline.
func truncateInlineUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	const suffix = "..."
	if maxBytes <= len(suffix) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + suffix
}

// truncateMiddleUTF8 bounds s to at most maxBytes while preserving both the
// opening context (~35%) and closing context (~65%) so trailing conclusions
// and questions survive condensation. Always returns valid UTF-8 for valid input.
func truncateMiddleUTF8(s string, maxBytes int) string {
	return truncateMiddleUTF8WithMarker(s, maxBytes, "\n[...]\n")
}

func truncateMiddleInlineUTF8(s string, maxBytes int) string {
	return truncateMiddleUTF8WithMarker(s, maxBytes, " ... ")
}

func truncateMiddleUTF8WithMarker(s string, maxBytes int, marker string) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(marker)+16 {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	avail := maxBytes - len(marker)
	headBudget := avail * 35 / 100
	tailBudget := avail - headBudget

	headCut := headBudget
	for headCut > 0 && !utf8.RuneStart(s[headCut]) {
		headCut--
	}
	tailStart := len(s) - tailBudget
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	return s[:headCut] + marker + s[tailStart:]
}

func readJSONLine(br *bufio.Reader) ([]byte, bool, error) {
	var buf []byte
	truncated := false
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(frag) > 0 {
			if len(buf)+len(frag) <= 8<<20 {
				buf = append(buf, frag...)
			} else {
				truncated = true
			}
		}
		if !isPrefix || err != nil {
			return buf, truncated, err
		}
	}
}

func tsDiffMs(a, b string) int64 {
	ta, err1 := time.Parse(time.RFC3339Nano, a)
	tb, err2 := time.Parse(time.RFC3339Nano, b)
	if err1 != nil || err2 != nil || tb.Before(ta) {
		return 0
	}
	return tb.Sub(ta).Milliseconds()
}

func shortenPathForDisplay(p, homeDir string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if homeDir != "" {
		if p == homeDir {
			return "~"
		}
		if strings.HasPrefix(p, homeDir+"/") {
			return "~/" + strings.TrimPrefix(p, homeDir+"/")
		}
	}
	return p
}

func appendUnique(list []string, item string) []string {
	for _, s := range list {
		if s == item {
			return list
		}
	}
	return append(list, item)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func fallbackStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func isSafeThreadID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func hasUserPrompt(turns []Turn) bool {
	for _, t := range turns {
		if strings.TrimSpace(t.Prompt) != "" {
			return true
		}
	}
	return false
}

func isPlaceholderAssistantText(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return true
	}
	for _, r := range trimmed {
		if r != '.' && r != '…' && r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
	}
	return true
}
