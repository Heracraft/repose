package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Outcome and the handoff line (docs/interfaces/workspace-attention.md).
//
// When a turn ends the thread says how it ended, and carries one line about
// where it stands: the agent's own (`repose-workspace handoff`), or the first
// sentence of what it wrote after its last tool call. A tab, a list row and a
// phone row show that line. Both are the tenant's words: nothing here logs
// them. Both are scrubbed of secrets before they are stored or sent: the
// agent's line as it arrives, the reply with its turn (redact.go).

const (
	OutcomeOK     = "ok"
	OutcomeFailed = "failed"

	handoffAgentRunes = 200
	handoffReplyRunes = 160
	turnStageMax      = 6
)

var handoffNeeds = map[string]bool{"": true, "answer": true, "review": true, "nothing": true}

// HandoffRequest is the body of PUT .../threads/{id}/handoff.
type HandoffRequest struct {
	Line  string `json:"line"`
	Needs string `json:"needs,omitempty"`
	Clear bool   `json:"clear,omitempty"`
}

type HandoffResponse struct {
	ThreadID string   `json:"thread_id"`
	Handoff  *Handoff `json:"handoff"`
}

// turnOutcome says how a turn ended. A turn that did not error is "failed"
// when the last command it ran itself ended in an error or with a code other
// than 0: a test run that fails ends a turn that Workspace calls finished.
func turnOutcome(t *Turn, errored bool) string {
	if errored {
		return OutcomeFailed
	}
	for i := len(t.Steps) - 1; i >= 0; i-- {
		st := t.Steps[i]
		if st.Kind != "bash" || st.ByUser {
			continue
		}
		if st.Status == "error" || (st.ExitCode != nil && *st.ExitCode != 0) {
			return OutcomeFailed
		}
		break
	}
	return OutcomeOK
}

// finalReplyText is what the agent wrote after its last tool call. known is
// false for a turn stored without the order of its text and steps: then the
// last paragraph stands for it.
func finalReplyText(t *Turn) (text string, known bool) {
	if len(t.Blocks) == 0 {
		md := strings.TrimSpace(t.AssistantMD)
		if len(t.Steps) == 0 {
			return md, true
		}
		if at := strings.LastIndex(md, "\n\n"); at >= 0 {
			md = strings.TrimSpace(md[at:])
		}
		return md, false
	}
	var parts []string
	for i := len(t.Blocks) - 1; i >= 0; i-- {
		b := t.Blocks[i]
		if b.Kind != "text" {
			break
		}
		parts = append([]string{b.Text}, parts...)
	}
	return strings.TrimSpace(strings.Join(parts, "")), true
}

var (
	mdLinkRe      = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	mdLeadRe      = regexp.MustCompile(`^(?:#{1,6}\s+|[-*+]\s+|>\s*|\d{1,3}[.)]\s+)+`)
	sentenceEndRe = regexp.MustCompile(`[.!?](?:\s|$)`)
)

// handoffSentence makes one plain line of the start of a reply: no markdown
// marks, cut at the first sentence end, and at most max runes.
func handoffSentence(md string, max int) string {
	inFence := false
	for _, raw := range strings.Split(md, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || line == "" || strings.HasPrefix(line, "|") || strings.Trim(line, "-=*_ ") == "" {
			continue
		}
		line = mdLeadRe.ReplaceAllString(line, "")
		line = mdLinkRe.ReplaceAllString(line, "$1")
		line = strings.NewReplacer("**", "", "__", "", "`", "").Replace(line)
		line = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, line)
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		if loc := sentenceEndRe.FindStringIndex(line); loc != nil {
			line = line[:loc[0]+1]
		}
		if utf8.RuneCountInString(line) > max {
			line = strings.TrimSpace(string([]rune(line)[:max-1])) + "…"
		}
		return line
	}
	return ""
}

// settleTurnEndLocked writes the thread's outcome and line when turn idx
// ends. An agent's own line stays when it wrote it during this turn.
func settleTurnEndLocked(td *ThreadDetail, idx int, errored bool, now time.Time) {
	if idx < 0 || idx >= len(td.Turns) {
		return
	}
	t := &td.Turns[idx]
	if t.SystemNote == compactionTurnNote {
		return // a compaction is no work of the thread's: what the last turn left stands
	}
	td.Outcome = turnOutcome(t, errored)
	if h := td.Handoff; h != nil && h.Source == "agent" && h.TurnID == t.ID {
		return
	}
	text, _ := finalReplyText(t)
	if line := handoffSentence(text, handoffReplyRunes); line != "" {
		td.Handoff = &Handoff{Line: line, Source: "reply", At: now.UTC().Format(time.RFC3339), TurnID: t.ID}
	} else {
		td.Handoff = nil
	}
}

// SetHandoff writes or clears the agent's line on a thread.
func (r *ThreadRunner) SetHandoff(ctx context.Context, machine, id string, req HandoffRequest) (*Handoff, error) {
	if _, err := r.ensureManagedThread(ctx, machine, id); err != nil {
		return nil, err
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	td := r.managed[k]
	if td == nil || r.deleted[k] {
		r.mu.Unlock()
		return nil, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
	}
	if req.Clear {
		td.Handoff = nil
	} else {
		turnID := ""
		if act := r.active[k]; act != nil {
			turnID = act.turnID
		} else if n := len(td.Turns); n > 0 {
			turnID = td.Turns[n-1].ID
		}
		td.Handoff = &Handoff{
			Line:   req.Line,
			Needs:  req.Needs,
			Source: "agent",
			At:     time.Now().UTC().Format(time.RFC3339),
			TurnID: turnID,
		}
	}
	out := td.Handoff
	r.markPersistDirtyLocked(machine, id)
	patch := buildCompactMutationLocked(td, -1)
	r.mu.Unlock()
	r.publishThreadPatch(patch)
	return out, nil
}

func cleanHandoffLine(line string) string {
	line = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, line)
	line = strings.Join(strings.Fields(line), " ")
	if utf8.RuneCountInString(line) > handoffAgentRunes {
		line = string([]rune(line)[:handoffAgentRunes])
	}
	return line
}

func (s *Server) handlePutHandoff(w http.ResponseWriter, r *http.Request) {
	machine, id := r.PathValue("m"), r.PathValue("id")
	if !isSafeSlug(machine) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	if !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req HandoffRequest
	if err := decodeJSON(w, r, &req, 16<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	req.Needs = strings.TrimSpace(req.Needs)
	if !handoffNeeds[req.Needs] {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_needs", "needs is answer, review or nothing.")
		return
	}
	// Scrubbed before it is cut: half a secret is one that no rule knows.
	req.Line = cleanHandoffLine(s.runner.redactor.Redact(req.Line))
	if !req.Clear && req.Line == "" {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "no_line", "Write one line, or clear it.")
		return
	}
	h, err := s.runner.SetHandoff(r.Context(), machine, id, req)
	if err != nil {
		if errors.Is(err, errThreadNotFound) {
			writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
			return
		}
		writeJSONError(w, http.StatusBadRequest, "That line cannot be written.")
		return
	}
	writeJSON(w, http.StatusOK, HandoffResponse{ThreadID: id, Handoff: h})
}

// ---------- The review bench a finished turn leaves ----------

var fileLinkRe = regexp.MustCompile(`file://(/[^\s)\]>"'#]+)(?:#L(\d{1,9})(?:-L?(\d{1,9}))?)?`)

type turnFile struct {
	path  string
	lines string
	// why says how the turn came to point at the file, in the words the bench shows.
	why string
}

// The two reasons a finished turn leaves a file on the desk.
const (
	turnWhyLinked = "Linked in the reply"
	turnWhyEdited = "Edited in the turn"
)

// turnReviewFiles lists what a finished turn points the person at: the
// file:// links of its final reply first, then the files it edited or wrote.
func turnReviewFiles(t *Turn) []turnFile {
	var out []turnFile
	seen := map[string]bool{}
	add := func(path, lines, why string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, turnFile{path: path, lines: lines, why: why})
	}
	text, known := finalReplyText(t)
	if !known || text == "" {
		text = t.AssistantMD
	}
	for _, m := range fileLinkRe.FindAllStringSubmatch(text, -1) {
		path := strings.TrimRight(m[1], ".,;:")
		if dec, err := url.PathUnescape(path); err == nil {
			path = dec
		}
		lines := ""
		if m[2] != "" {
			from, _ := strconv.Atoi(m[2])
			to, _ := strconv.Atoi(m[3])
			switch {
			case from < 1:
			case to > from:
				lines = fmt.Sprintf("%d-%d", from, to)
			default:
				lines = strconv.Itoa(from)
			}
		}
		add(path, lines, turnWhyLinked)
	}
	for _, st := range t.Steps {
		if (st.Kind == "edit" || st.Kind == "write") && st.Status != "error" {
			add(strings.TrimSpace(st.FilePath), "", turnWhyEdited)
		}
	}
	for _, p := range t.EditedFiles {
		add(strings.TrimSpace(p), "", turnWhyEdited)
	}
	return out
}

// stageTurnFiles puts a finished turn's review files on its thread's desk (a
// subagent's on the desk at the top of its family) as items of source "turn".
// It moves nothing on a screen and sends one desk.updated.
func (s *Server) stageTurnFiles(machine, threadID string, turn Turn) {
	if !s.fleet.IsLocal(machine) {
		return
	}
	files := turnReviewFiles(&turn)
	if len(files) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	owner, err := s.runner.deskOwner(ctx, machine, threadID)
	if err != nil {
		return
	}
	base := ""
	if td, err := s.runner.ensureManagedThread(ctx, machine, threadID); err == nil {
		s.runner.mu.Lock()
		base = td.Worktree
		s.runner.mu.Unlock()
	}
	now := s.attention.now()
	var items []DeskItem
	placed := map[string]bool{}
	for _, f := range files {
		if len(items) >= turnStageMax {
			break
		}
		rel, root, err := s.resolveDeskFile(ctx, base, f.path)
		if err != nil || placed[root+"\x00"+rel] {
			continue
		}
		lines := f.lines
		if lines != "" {
			if n, ok := countFileLines(joinDeskPath(root, rel)); !ok || !deskLinesWithin(lines, n) {
				lines = "" // the file, without a place the file does not have
			}
		}
		placed[root+"\x00"+rel] = true
		item := DeskItem{
			ID: "dk-" + shortRandHex(4), Kind: "file", Path: rel, Worktree: root, Lines: lines,
			Note: f.why, Source: DeskSourceTurn, AddedAt: now.UTC().Format(time.RFC3339),
		}
		if owner != threadID {
			item.FromThreadID = threadID
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return
	}
	_, _ = s.runner.deskMutate(ctx, machine, owner, now, func(list []DeskItem) []DeskItem {
		for _, item := range items {
			list, _ = placeDeskItem(list, item)
		}
		return list
	})
}
