package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// The prose index holds what people and agents said in each thread: titles,
// prompts and replies, without tool output. On a machine with 206 threads that
// is 5 MB out of 182 MB of thread files, so a search as the person types reads
// memory and never a file (DECISIONS I-2807).

const (
	// maxProsePerThread bounds the text one thread puts in the index. A thread
	// with more is marked truncated, and a search that misses in the part that
	// is kept reads the whole thread.
	maxProsePerThread = 1 << 20
	// maxProseTotalBytes bounds the index's text, lowercase copies included.
	// 206 real threads hold 5.2 MB of prose, so 1000 come to about 52 MB.
	maxProseTotalBytes = 64 << 20
	// proseEntryOverhead stands for an entry's summary, digest and headers.
	proseEntryOverhead = 2 << 10

	// proseColdBudget bounds the time one request spends on threads the index
	// does not hold yet: reading their files, and scrubbing them again after a
	// secret changed. It bounds nothing else. A request that runs out answers
	// with index_ready=false, inside the 2.5 s Desktop waits for a machine.
	// 200 real thread files read in 1.1 s, the largest (18 MB) in 0.1 s, so the
	// last read a request starts still ends about a second before that.
	proseColdBudget = 1200 * time.Millisecond

	maxDigestOpeningRunes = 160
	maxDigestLastRunes    = 120
	maxDigestFiles        = 5
	maxDigestFileRunes    = 200
	maxDigestPromptBytes  = 64 << 10
)

// ThreadDigest is the short description of a thread that the thread finder
// reads: its title, first and last prompt, and the files it edited last.
type ThreadDigest struct {
	Machine       string   `json:"machine"`
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Settled       bool     `json:"settled"`
	UpdatedAt     string   `json:"updated_at"`
	OpeningPrompt string   `json:"opening_prompt"`
	LastPrompt    string   `json:"last_prompt"`
	EditedFiles   []string `json:"edited_files"`
}

// ThreadDigestsResponse answers GET .../threads/digests.
type ThreadDigestsResponse struct {
	Digests []ThreadDigest `json:"digests"`
}

// ProseSegment is one title, prompt or reply.
type ProseSegment struct {
	TurnID  string `json:"turn_id,omitempty"`
	TurnIdx int    `json:"turn_idx"`
	Source  string `json:"source"` // "title" | "prompt" | "reply"
	Text    string `json:"text"`
}

// ThreadProse is a thread without its tool output.
type ThreadProse struct {
	Summary  ThreadSummary  `json:"summary"`
	Digest   ThreadDigest   `json:"digest"`
	Segments []ProseSegment `json:"segments"`
	// Truncated says the thread holds more prose than Segments does.
	Truncated bool `json:"truncated,omitempty"`

	openSeg, lastSeg int // the digest's prompts in Segments, -1 without one
}

func clipDigestText(s string, maxRunes int) string {
	s = collapseSpaces(s)
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:maxRunes-1])) + "…"
}

// BuildThreadProse extracts a thread's prose and digest. scrub runs on each
// text before anything is cut from it, so no half of a secret survives the cut.
// maxBytes of 0 keeps everything.
func BuildThreadProse(td ThreadDetail, scrub func(string) string, maxBytes int) ThreadProse {
	if scrub == nil {
		scrub = RedactSecrets
	}
	p := ThreadProse{Summary: td.ThreadSummary, openSeg: -1, lastSeg: -1}
	title := scrub(td.Title)
	p.Summary.Title = title
	p.Digest = ThreadDigest{
		Machine:     td.Machine,
		ID:          td.ID,
		Title:       title,
		Settled:     td.Settled,
		UpdatedAt:   td.UpdatedAt,
		EditedFiles: []string{},
	}

	used := 0
	add := func(turnID string, turnIdx int, source, text string) int {
		if p.Truncated || text == "" {
			return -1
		}
		if maxBytes > 0 && used+len(text) > maxBytes {
			p.Truncated = true
			text = sliceUTF8Prefix(text, maxBytes-used)
			if text == "" {
				return -1
			}
		}
		used += len(text)
		p.Segments = append(p.Segments, ProseSegment{TurnID: turnID, TurnIdx: turnIdx, Source: source, Text: text})
		return len(p.Segments) - 1
	}

	add("", -1, "title", title)
	var opening, last string
	lastIsPeer := true
	for i := range td.Turns {
		turn := &td.Turns[i]
		turnIdx := turn.Index
		if turnIdx == 0 && i > 0 {
			turnIdx = i
		}
		// A manual compaction shows as its own row, not as a prompt.
		isRow := isManualCompactionTurn(*turn) && lastCompactionStep(turn) != nil
		if strings.TrimSpace(turn.Prompt) != "" && !isRow {
			text := scrub(turn.Prompt)
			seg := add(turn.ID, turnIdx, "prompt", text)
			if opening == "" {
				opening, p.openSeg = text, seg
			}
			// What the person asked says more than what another agent sent.
			if peer := turn.PeerOrigin != nil; !peer || lastIsPeer {
				last, p.lastSeg, lastIsPeer = text, seg, peer
			}
		}
		hasTextBlock := false
		for _, blk := range turn.Blocks {
			if blk.Kind == "text" && blk.Text != "" {
				hasTextBlock = true
				add(turn.ID, turnIdx, "reply", scrub(blk.Text))
			}
		}
		if !hasTextBlock && turn.AssistantMD != "" {
			add(turn.ID, turnIdx, "reply", scrub(turn.AssistantMD))
		}
	}
	p.Digest.OpeningPrompt = clipDigestText(sliceUTF8Prefix(opening, maxDigestPromptBytes), maxDigestOpeningRunes)
	p.Digest.LastPrompt = clipDigestText(sliceUTF8Prefix(last, maxDigestPromptBytes), maxDigestLastRunes)
	for _, f := range collectUniqueEditedFiles(td.Turns, maxDigestFiles) {
		p.Digest.EditedFiles = append(p.Digest.EditedFiles, clipDigestText(scrub(f), maxDigestFileRunes))
	}
	return p
}

// IsSubagentThread reports whether another thread delegated this one.
func IsSubagentThread(sum ThreadSummary) bool {
	return sum.IsSubagent || sum.ParentThreadID != ""
}

// matches reports whether text holds a match. lower is text in lowercase, or
// "" to have it made here when the query needs it.
func (m *SearchMatcher) matches(text, lower string) bool {
	switch {
	case m == nil || text == "":
		return false
	case m.re != nil:
		loc := m.re.FindStringIndex(text)
		if loc == nil || loc[1] > loc[0] {
			return loc != nil
		}
		// The pattern also matches nothing at all, which is no match here.
		return len(m.FindAll(text, min(len(text)+1, 1<<14))) > 0
	case m.caseSensitive:
		return strings.Contains(text, m.needle)
	default:
		if lower == "" {
			lower = strings.ToLower(text)
		}
		return strings.Contains(lower, m.needle)
	}
}

// SearchThreadProse finds the first prompt or reply that matches, and whether
// the title does. The result carries no snippet. Its first match is the prompt
// or reply when there is one, so opening the result goes to that turn.
func SearchThreadProse(p ThreadProse, matcher *SearchMatcher, scope ThreadSearchScope) (ThreadSearchResult, bool) {
	return searchProseSegments(p.Summary, p.Segments, nil, matcher, scope)
}

func searchProseSegments(sum ThreadSummary, segs []ProseSegment, lower []string, matcher *SearchMatcher, scope ThreadSearchScope) (ThreadSearchResult, bool) {
	if matcher == nil {
		return ThreadSearchResult{}, false
	}
	scope = NormalizeSearchScope(string(scope))
	res := ThreadSearchResult{Thread: sum, Matches: []ThreadSearchMatch{}}
	for i, seg := range segs {
		switch {
		case scope == SearchScopeAll,
			scope == SearchScopePrompts && seg.Source == "prompt",
			scope == SearchScopeReplies && seg.Source == "reply":
		default:
			continue
		}
		low := ""
		if lower != nil {
			low = lower[i]
		}
		if !matcher.matches(seg.Text, low) {
			continue
		}
		res.MatchCount++
		match := ThreadSearchMatch{TurnID: seg.TurnID, TurnIdx: seg.TurnIdx, Source: seg.Source}
		if seg.Source == "title" {
			res.TitleMatch = true
			res.Matches = append(res.Matches, match)
			continue
		}
		res.Matches = []ThreadSearchMatch{match}
		break
	}
	return res, res.MatchCount > 0
}

// ---------- The runner's index ----------

// proseEntry is one thread in the index. It never changes once stored: a new
// one takes its place.
type proseEntry struct {
	prose ThreadProse
	lower []string // Segments in lowercase, sharing the text where it is the same
	seq   uint64   // proseSeq of the thread when its text was read
	tail  int      // proseTail of the thread then
	rev   uint64   // the redactor's secrets when the text was scrubbed
	bytes int64
	// digestOnly marks a thread whose text did not fit in the index.
	digestOnly bool
}

// proseItem is one thread a request looks at, as the runner has it now.
type proseItem struct {
	key     string
	sum     ThreadSummary
	seq     uint64
	tail    int
	managed bool
}

// proseTail changes when an answer streams in, which does not pass
// markPersistDirtyLocked.
func proseTail(td *ThreadDetail) int {
	if n := len(td.Turns); n > 0 {
		return n + len(td.Turns[n-1].AssistantMD)
	}
	return 0
}

func (it *proseItem) fresh(e *proseEntry) bool {
	return e != nil && e.seq == it.seq && (!it.managed || e.tail == it.tail)
}

func newProseEntry(p ThreadProse, seq uint64, tail int, rev uint64) *proseEntry {
	e := &proseEntry{prose: p, lower: make([]string, len(p.Segments)), seq: seq, tail: tail, rev: rev, bytes: proseEntryOverhead}
	for i, seg := range p.Segments {
		e.lower[i] = strings.ToLower(seg.Text)
		e.bytes += int64(len(seg.Text))
		if e.lower[i] != seg.Text {
			e.bytes += int64(len(e.lower[i]))
		}
	}
	return e
}

func (e *proseEntry) withoutText() *proseEntry {
	cp := *e
	cp.prose.Segments, cp.lower = nil, nil
	cp.bytes, cp.digestOnly = proseEntryOverhead, true
	return &cp
}

// proseSourceLocked copies what BuildThreadProse reads. Strings do not change,
// so the copy is small however long the thread is. Caller must hold r.mu.
func proseSourceLocked(td *ThreadDetail) ThreadDetail {
	src := ThreadDetail{ThreadSummary: td.ThreadSummary, Turns: make([]Turn, len(td.Turns))}
	for i := range td.Turns {
		t := &td.Turns[i]
		cp := Turn{
			ID: t.ID, Index: t.Index, Prompt: t.Prompt, SystemNote: t.SystemNote, PeerOrigin: t.PeerOrigin,
			AssistantMD: t.AssistantMD, Blocks: slices.Clone(t.Blocks), EditedFiles: slices.Clone(t.EditedFiles),
		}
		if st := lastCompactionStep(t); st != nil {
			cp.Steps = []ToolStep{{Compaction: st.Compaction}}
		}
		src.Turns[i] = cp
	}
	return src
}

// proseChangedLocked marks a thread's entry old. Caller must hold r.mu.
func (r *ThreadRunner) proseChangedLocked(k string) {
	r.proseSeq[k]++
}

// dropProseLocked forgets a thread that is gone. Caller must hold r.mu.
func (r *ThreadRunner) dropProseLocked(k string) {
	delete(r.proseSeq, k)
	r.proseMu.Lock()
	if e := r.prose[k]; e != nil {
		r.proseBytes -= e.bytes
		delete(r.prose, k)
	}
	r.proseMu.Unlock()
}

func (r *ThreadRunner) proseGet(k string) *proseEntry {
	r.proseMu.RLock()
	defer r.proseMu.RUnlock()
	return r.prose[k]
}

// storeProse puts an entry in the index, unless the thread is gone or a newer
// entry is there. With makeRoom it takes the place of older threads when the
// index is full; without, it is the one that goes in without its text.
func (r *ThreadRunner) storeProse(k string, e *proseEntry, makeRoom bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, saved := r.persistedIndex[k]
	if r.deleted[k] || (!saved && r.managed[k] == nil) {
		return
	}
	limit := r.maxProseBytes
	if limit <= 0 {
		limit = maxProseTotalBytes
	}
	r.proseMu.Lock()
	defer r.proseMu.Unlock()
	old := r.prose[k]
	if old != nil {
		if old.seq > e.seq {
			return
		}
		r.proseBytes -= old.bytes
	}
	if !makeRoom && r.proseBytes+e.bytes > limit {
		e = e.withoutText()
	}
	r.prose[k] = e
	r.proseBytes += e.bytes
	if r.proseBytes <= limit {
		return
	}
	others := make([]string, 0, len(r.prose))
	for ok, oe := range r.prose {
		if ok != k && !oe.digestOnly {
			others = append(others, ok)
		}
	}
	sort.Slice(others, func(i, j int) bool {
		a, b := &r.prose[others[i]].prose.Summary, &r.prose[others[j]].prose.Summary
		if a.Settled != b.Settled {
			return a.Settled
		}
		return a.UpdatedAt < b.UpdatedAt
	})
	for _, ok := range others {
		if r.proseBytes <= limit {
			return
		}
		small := r.prose[ok].withoutText()
		r.proseBytes -= r.prose[ok].bytes - small.bytes
		r.prose[ok] = small
	}
}

// proseItems lists a machine's threads, open ones first, newest first.
func (r *ThreadRunner) proseItems(machine string) ([]proseItem, *WorkspaceRedactor) {
	r.mu.Lock()
	items := make([]proseItem, 0, len(r.persistedIndex)+len(r.managed))
	for k, td := range r.managed {
		if td == nil || r.deleted[k] || (machine != "" && td.Machine != machine) {
			continue
		}
		items = append(items, proseItem{key: k, sum: td.ThreadSummary, seq: r.proseSeq[k], tail: proseTail(td), managed: true})
	}
	if r.store != nil {
		for k, sum := range r.persistedIndex {
			if r.managed[k] != nil || r.deleted[k] || (machine != "" && sum.Machine != machine) {
				continue
			}
			items = append(items, proseItem{key: k, sum: sum, seq: r.proseSeq[k]})
		}
	}
	red := r.redactor
	r.mu.Unlock()
	sort.Slice(items, func(i, j int) bool {
		a, b := &items[i].sum, &items[j].sum
		if a.Settled != b.Settled {
			return !a.Settled
		}
		if a.UpdatedAt != b.UpdatedAt {
			return a.UpdatedAt > b.UpdatedAt
		}
		return a.ID < b.ID
	})
	return items, red
}

// proseSource reads a thread for the index, from memory or from its file.
func (r *ThreadRunner) proseSource(it *proseItem) (src ThreadDetail, seq uint64, tail int, ok bool) {
	r.mu.Lock()
	seq = r.proseSeq[it.key]
	if td := r.managed[it.key]; td != nil {
		src, tail = proseSourceLocked(td), proseTail(td)
		r.mu.Unlock()
		return src, seq, tail, true
	}
	store := r.store
	r.mu.Unlock()
	if store == nil || !r.fleet.IsLocal(it.sum.Machine) {
		return ThreadDetail{}, 0, 0, false
	}
	src, ok = store.loadThreadProse(it.sum.ID)
	src.ThreadSummary = it.sum
	return src, seq, 0, ok
}

// proseCached returns the thread's entry when it is as new as the thread and
// scrubbed of the secrets the machine has now.
func (r *ThreadRunner) proseCached(it *proseItem, rev uint64, needText bool) *proseEntry {
	e := r.proseGet(it.key)
	if !it.fresh(e) || e.rev != rev || (needText && e.digestOnly) {
		return nil
	}
	return e
}

// proseBuild makes the thread's entry and stores it. It returns nil when the
// thread cannot be read.
func (r *ThreadRunner) proseBuild(it *proseItem, red *WorkspaceRedactor, rev uint64, needText bool) *proseEntry {
	if !it.managed {
		// One file at a time: the warm-up and a search read the same ones.
		r.proseLoadMu.Lock()
		defer r.proseLoadMu.Unlock()
	}
	if e := r.proseCached(it, rev, needText); e != nil {
		return e
	}
	if e := r.proseGet(it.key); it.fresh(e) && !e.digestOnly && !e.prose.Truncated {
		next := newProseEntry(rescrubProse(e.prose, red), e.seq, e.tail, rev)
		r.storeProse(it.key, next, false)
		return next
	}
	src, seq, tail, ok := r.proseSource(it)
	if !ok {
		return nil
	}
	e := newProseEntry(BuildThreadProse(src, red.Redact, maxProsePerThread), seq, tail, rev)
	r.storeProse(it.key, e, false)
	return e
}

// rescrubProse takes newly added secrets out of text that is already in memory.
// The digest is cut again from the whole prompts, so that no half of a secret
// stays at the cut.
func rescrubProse(p ThreadProse, red *WorkspaceRedactor) ThreadProse {
	segs := make([]ProseSegment, len(p.Segments))
	for i, seg := range p.Segments {
		seg.Text = red.Redact(seg.Text)
		segs[i] = seg
	}
	p.Segments = segs
	p.Summary.Title = red.Redact(p.Summary.Title)
	p.Digest.Title = p.Summary.Title
	p.Digest.OpeningPrompt, p.Digest.LastPrompt = "", ""
	if p.openSeg >= 0 {
		p.Digest.OpeningPrompt = clipDigestText(sliceUTF8Prefix(segs[p.openSeg].Text, maxDigestPromptBytes), maxDigestOpeningRunes)
	}
	if p.lastSeg >= 0 {
		p.Digest.LastPrompt = clipDigestText(sliceUTF8Prefix(segs[p.lastSeg].Text, maxDigestPromptBytes), maxDigestLastRunes)
	}
	files := make([]string, len(p.Digest.EditedFiles))
	for i, f := range p.Digest.EditedFiles {
		files[i] = red.Redact(f)
	}
	p.Digest.EditedFiles = files
	return p
}

// eachProse calls fn with the entry of every thread on the machine. complete
// is false when proseColdBudget ran out: fn then got a nil entry for the
// threads that are not in the index yet.
func (r *ThreadRunner) eachProse(ctx context.Context, machine string, needText bool, fn func(it *proseItem, e *proseEntry, red *WorkspaceRedactor, mayRead func() bool)) (complete bool, err error) {
	items, red := r.proseItems(machine)
	rev := red.SecretRevision()
	complete = true
	var deadline time.Time
	mayRead := func() bool {
		if deadline.IsZero() {
			deadline = time.Now().Add(proseColdBudget)
		}
		if time.Now().Before(deadline) {
			return true
		}
		complete = false
		return false
	}
	// Threads in the index first, so a machine that still reads its files
	// answers with everything it has.
	var cold []int
	for i := range items {
		if e := r.proseCached(&items[i], rev, needText); e != nil {
			fn(&items[i], e, red, mayRead)
		} else {
			cold = append(cold, i)
		}
	}
	for _, i := range cold {
		if ctx != nil && ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !mayRead() {
			fn(&items[i], nil, red, mayRead)
			continue
		}
		if e := r.proseBuild(&items[i], red, rev, needText); e != nil {
			fn(&items[i], e, red, mayRead)
		}
	}
	if !complete {
		r.startProseWarm()
	}
	return complete, nil
}

// searchProse is SearchThreads without snippets: titles, prompts and replies
// from memory.
func (r *ThreadRunner) searchProse(ctx context.Context, machine string, matcher *SearchMatcher, scope ThreadSearchScope) (matches []ThreadSearchResult, total int, complete bool, err error) {
	complete, err = r.eachProse(ctx, machine, true, func(it *proseItem, e *proseEntry, red *WorkspaceRedactor, mayRead func() bool) {
		if e == nil {
			return
		}
		sum := it.sum
		sum.Title = e.prose.Summary.Title
		res, ok := searchProseSegments(sum, e.prose.Segments, e.lower, matcher, scope)
		if !ok && e.prose.Truncated && mayRead() {
			// The match can be in the part the index left out.
			if src, _, _, found := r.proseSource(it); found {
				res, ok = searchProseSegments(sum, BuildThreadProse(src, red.Redact, 0).Segments, nil, matcher, scope)
			}
		}
		if ok {
			matches = append(matches, res)
			total += res.MatchCount
		}
	})
	return matches, total, complete, err
}

// ListThreadDigests describes every thread a person started on the machine,
// newest first. Delegated subagents are left out.
func (r *ThreadRunner) ListThreadDigests(ctx context.Context, machine string) ([]ThreadDigest, error) {
	out := []ThreadDigest{}
	_, err := r.eachProse(ctx, machine, false, func(it *proseItem, e *proseEntry, red *WorkspaceRedactor, _ func() bool) {
		if IsSubagentThread(it.sum) {
			return
		}
		d := ThreadDigest{Machine: it.sum.Machine, ID: it.sum.ID, EditedFiles: []string{}}
		if e != nil {
			d = e.prose.Digest
			d.EditedFiles = slices.Clone(d.EditedFiles)
		} else {
			d.Title = red.Redact(it.sum.Title)
		}
		d.Settled, d.UpdatedAt = it.sum.Settled, it.sum.UpdatedAt
		out = append(out, d)
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out, nil
}

// startProseWarm reads every thread into the index in the background. One runs
// at a time, and Close waits for it.
func (r *ThreadRunner) startProseWarm() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.proseWarming {
		return
	}
	r.proseWarming = true
	r.proseWG.Add(1)
	go func() {
		defer r.proseWG.Done()
		r.warmProse()
		r.mu.Lock()
		r.proseWarming = false
		r.mu.Unlock()
	}()
}

func (r *ThreadRunner) warmProse() {
	items, red := r.proseItems("")
	rev := red.SecretRevision()
	for i := range items {
		if r.bgCtx.Err() != nil {
			return
		}
		if r.proseCached(&items[i], rev, false) == nil {
			r.proseBuild(&items[i], red, rev, false)
		}
	}
}

// loadThreadProse reads a thread's file without building its tool steps, which
// are most of it. The caller has the summary.
func (s *ThreadStore) loadThreadProse(id string) (ThreadDetail, bool) {
	p, err := s.threadPath(id)
	if err != nil {
		return ThreadDetail{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return ThreadDetail{}, false
	}
	type present struct{}
	var rec struct {
		Detail struct {
			Turns []struct {
				ID          string      `json:"id"`
				Index       int         `json:"index"`
				Prompt      string      `json:"prompt"`
				SystemNote  string      `json:"system_note"`
				PeerOrigin  *present    `json:"peer_origin"`
				AssistantMD string      `json:"assistant_md"`
				Blocks      []TurnBlock `json:"blocks"`
				EditedFiles []string    `json:"edited_files"`
				Steps       []struct {
					Compaction *present `json:"compaction"`
				} `json:"steps"`
			} `json:"turns"`
		} `json:"detail"`
	}
	if json.Unmarshal(raw, &rec) != nil {
		return ThreadDetail{}, false
	}
	td := ThreadDetail{Turns: make([]Turn, len(rec.Detail.Turns))}
	for i, t := range rec.Detail.Turns {
		turn := Turn{
			ID: t.ID, Index: t.Index, Prompt: t.Prompt, SystemNote: t.SystemNote,
			AssistantMD: t.AssistantMD, Blocks: t.Blocks, EditedFiles: t.EditedFiles,
		}
		if t.PeerOrigin != nil {
			turn.PeerOrigin = &PeerOrigin{}
		}
		for _, st := range t.Steps {
			if st.Compaction != nil {
				turn.Steps = []ToolStep{{Compaction: &Compaction{}}}
				break
			}
		}
		td.Turns[i] = turn
	}
	return td, true
}
