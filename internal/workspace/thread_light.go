package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The light view of a thread (docs/interfaces/workspace-thread-open.md). Most of
// a long thread is what its tools printed, which the page shows only when a
// person unfolds a step. The light view leaves that text out, sends the newest
// turns first, and sends nothing a page says it already has.

const (
	// A step field longer than its limit is left out whole. It is never cut: half
	// a field could end inside a secret that no rule then knows.
	lightTextMax  = 512
	lightEditMax  = 1024
	lightCmdMax   = 1024
	lightThinkMax = 8 << 10
	lightShellMax = 64 << 10

	// The first answer for a thread the page does not have: the newest turns up
	// to either limit, and stubs for the rest.
	lightTailTurns = 12
	lightTailBytes = 128 << 10
	lightTailMin   = 2

	// One answer of turns, light or whole, and one of found steps. A turn or a
	// step larger than this goes alone.
	turnsAnswerBytes = 1 << 20
	findAnswerBytes  = 4 << 20
	findAnswerSteps  = 500

	// Views kept in memory. They share their strings with the thread itself, so
	// the cost of one is its light JSON.
	maxThreadViews = 48

	// lineCountCells bounds the table that counts a left-out edit's lines.
	lineCountCells = 4 << 20
)

// OmittedText says what a light view left out of a step, with what a folded row
// still shows of it.
type OmittedText struct {
	Bytes   int      `json:"bytes"`
	Fields  []string `json:"fields"`
	Added   int      `json:"added,omitempty"`
	Removed int      `json:"removed,omitempty"`
	Ports   []int    `json:"ports,omitempty"`
}

// ThreadMark names the first N turns of a thread by their content. A page sends
// it back as "N.H", in If-None-Match or as have=, and gets only what came after.
type ThreadMark struct {
	N int    `json:"n"`
	H string `json:"h"`
}

// ThreadLight is on a thread that was answered as a light view.
type ThreadLight struct {
	From  int        `json:"from"`  // turns[0] is this turn; the page has the ones before
	Total int        `json:"total"` // turns in the thread
	Stubs int        `json:"stubs"` // so many turns from the thread's start came as stubs
	Bytes int64      `json:"bytes"` // about the size of the whole thread
	Mark  ThreadMark `json:"mark"`
}

// turnView is one turn as it goes out, kept until the turn or the secrets change.
type turnView struct {
	src   Turn // shares its strings with the thread, which makes sameTurn cheap
	gen   uint64
	light []byte
	left  int64 // bytes that light left out
	sum   [sha256.Size]byte

	fullOnce sync.Once
	full     Turn
}

type threadViews struct {
	turns map[string]*turnView
	used  uint64
}

type viewCache struct {
	mu      sync.Mutex
	tick    uint64
	threads map[string]*threadViews
	loading map[string]*threadLoad
}

func (c *viewCache) get(k string) map[string]*turnView {
	c.mu.Lock()
	defer c.mu.Unlock()
	tv := c.threads[k]
	if tv == nil {
		return nil
	}
	c.tick++
	tv.used = c.tick
	return tv.turns // replaced whole by put, never written
}

func (c *viewCache) put(k string, turns map[string]*turnView) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.threads == nil {
		c.threads = make(map[string]*threadViews)
	}
	c.tick++
	c.threads[k] = &threadViews{turns: turns, used: c.tick}
	for len(c.threads) > maxThreadViews {
		oldest, at := "", c.tick+1
		for key, tv := range c.threads {
			if tv.used < at {
				oldest, at = key, tv.used
			}
		}
		delete(c.threads, oldest)
	}
}

func (c *viewCache) drop(k string) {
	c.mu.Lock()
	delete(c.threads, k)
	c.mu.Unlock()
}

// threadViewsOf returns the thread without its turns, and a view of each turn.
// Only turns that changed since the last call are copied and scrubbed, and that
// happens outside r.mu.
func (r *ThreadRunner) threadViewsOf(k string) (ThreadDetail, []*turnView, bool) {
	return r.threadViewsAnd(k, func(*ThreadDetail) bool { return true })
}

// threadViewsAnd also calls and under r.mu, for what must be of the same moment
// as the turns. False from it means there is nothing to return.
func (r *ThreadRunner) threadViewsAnd(k string, and func(*ThreadDetail) bool) (ThreadDetail, []*turnView, bool) {
	red := r.redactor
	gen := red.generation()
	have := r.views.get(k)

	r.mu.Lock()
	td, ok := r.managed[k]
	if !ok || r.deleted[k] || !and(td) {
		r.mu.Unlock()
		return ThreadDetail{}, nil, false
	}
	views := make([]*turnView, len(td.Turns))
	var fresh []int
	for i := range td.Turns {
		if v := have[td.Turns[i].ID]; v != nil && v.gen == gen && sameTurn(&v.src, &td.Turns[i]) {
			views[i] = v
			continue
		}
		views[i] = &turnView{src: cloneTurn(td.Turns[i]), gen: gen}
		fresh = append(fresh, i)
	}
	head := *td
	head.Turns = nil
	if head.CreatedAt == "" && len(td.Turns) > 0 {
		head.CreatedAt = td.Turns[0].CreatedAt // a thread from before it had a time of its own
	}
	head = cloneThreadDetail(&head)
	r.mu.Unlock()

	inParallel(len(fresh), func(n int) { views[fresh[n]].build(red) })
	if len(fresh) > 0 || len(have) != len(views) {
		byID := make(map[string]*turnView, len(views))
		for _, v := range views {
			byID[v.src.ID] = v
		}
		r.views.put(k, byID)
	}
	return head, views, true
}

func inParallel(n int, do func(int)) {
	workers := min(n, runtime.GOMAXPROCS(0))
	if workers <= 1 {
		for i := range n {
			do(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				do(i)
			}
		})
	}
	wg.Wait()
}

func (v *turnView) build(red *WorkspaceRedactor) {
	h := sha256.New()
	light := lightTurn(v.src, h)
	v.left = leftBytes(light.Steps)
	light = shapeTurn(red.ScrubTurn(light, !light.Streaming))
	v.light, _ = json.Marshal(light)
	_, _ = h.Write(v.light)
	h.Sum(v.sum[:0])
}

func leftBytes(steps []ToolStep) int64 {
	var n int64
	for i := range steps {
		if o := steps[i].Omitted; o != nil {
			n += int64(o.Bytes)
		}
		n += leftBytes(steps[i].Substeps)
	}
	return n
}

// whole is the turn with all of its text, scrubbed. The caller may change it.
func (v *turnView) whole(red *WorkspaceRedactor) Turn {
	v.fullOnce.Do(func() { v.full = shapeTurn(red.ScrubTurn(v.src, !v.src.Streaming)) })
	return cloneTurn(v.full)
}

// shapeTurn is normalizeTurn for a turn that is scrubbed already.
func shapeTurn(t Turn) Turn {
	t.Steps = nonNilSlice(t.Steps)
	if len(t.Blocks) == 0 {
		t.Blocks = nil
	}
	if len(t.Approvals) == 0 {
		t.Approvals = nil
	}
	t.EditedFiles = nonNilSlice(t.EditedFiles)
	t.Attachments = normalizeAttachmentRefs(t.Attachments)
	return t
}

// lightTurn returns t without its long step text, and writes what it left out
// to h, so that a change there changes the turn's sum.
func lightTurn(t Turn, h io.Writer) Turn {
	if len(t.Steps) == 0 {
		return t
	}
	// A legacy approval finds its step by the command.
	keepCmd := t.Approval != nil || len(t.Approvals) > 0
	shell := t.SystemNote == "Shell command"
	steps := make([]ToolStep, len(t.Steps))
	for i, st := range t.Steps {
		steps[i] = lightStep(st, keepCmd, shell, h)
	}
	t.Steps = steps
	return t
}

func lightStep(st ToolStep, keepCmd, shell bool, h io.Writer) ToolStep {
	if len(st.Substeps) > 0 {
		subs := make([]ToolStep, len(st.Substeps))
		for i, sub := range st.Substeps {
			subs[i] = lightStep(sub, keepCmd, shell, h)
		}
		st.Substeps = subs
	}
	if isPeerStep(st) {
		return st // the page draws its card from the whole input and result
	}
	outMax := lightTextMax
	switch {
	case shell || st.ByUser:
		outMax = lightShellMax
	case st.Kind == "think":
		outMax = lightThinkMax
	}
	var left OmittedText
	leave := func(name string, f *string) {
		if *f == "" {
			return
		}
		left.Fields = append(left.Fields, name)
		left.Bytes += len(*f)
		_, _ = io.WriteString(h, *f)
		_, _ = h.Write([]byte{0})
		*f = ""
	}
	if len(st.Output) > outMax {
		if st.Kind == "bash" {
			left.Ports = printedPorts(st.Output)
		}
		leave("output", &st.Output)
	}
	if len(st.Detail) > max(outMax, lightTextMax) {
		leave("detail", &st.Detail)
	}
	if len(st.Command) > lightCmdMax && !keepCmd && !shell && !st.ByUser {
		leave("command", &st.Command)
	}
	if len(st.OldString) > lightEditMax || len(st.NewString) > lightEditMax {
		left.Added, left.Removed = changedLines(st.OldString, st.NewString)
		leave("old_string", &st.OldString)
		leave("new_string", &st.NewString)
	}
	if left.Bytes > 0 {
		st.Omitted = &left
	}
	return st
}

func isPeerStep(st ToolStep) bool {
	l := strings.ToLower(st.Label)
	for _, w := range []string{"agent_send", "agent send", "agent_wait", "agent wait", "delegate", "repose-agents", "send_message", "sendmessage", "send message"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

var printedPortRe = regexp.MustCompile(`(?:localhost|127\.0\.0\.1|0\.0\.0\.0):(\d{4,5})\b`)

func printedPorts(s string) []int {
	var out []int
	for _, m := range printedPortRe.FindAllStringSubmatch(s, 64) {
		if p, err := strconv.Atoi(m[1]); err == nil && p <= 65535 && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// changedLines counts an edit's added and removed lines, as a shortest line
// diff has them.
func changedLines(before, after string) (added, removed int) {
	split := func(s string) []string {
		l := strings.SplitAfter(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
		if l[len(l)-1] == "" {
			l = l[:len(l)-1]
		}
		return l
	}
	a, b := split(before), split(after)
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		a, b = a[1:], b[1:]
	}
	for len(a) > 0 && len(b) > 0 && a[len(a)-1] == b[len(b)-1] {
		a, b = a[:len(a)-1], b[:len(b)-1]
	}
	if len(a) == 0 || len(b) == 0 || len(a)*len(b) > lineCountCells {
		return len(b), len(a)
	}
	row := make([]int32, len(b)+1)
	for _, x := range a {
		var diag int32
		for j, y := range b {
			up := row[j+1]
			if x == y {
				row[j+1] = diag + 1
			} else {
				row[j+1] = max(up, row[j])
			}
			diag = up
		}
	}
	same := int(row[len(b)])
	return len(b) - same, len(a) - same
}

// markOf names the first n turns, given the sum of each.
func markOf(n int, sum func(int) []byte) ThreadMark {
	h := sha256.New()
	for i := range n {
		_, _ = h.Write(sum(i))
	}
	return ThreadMark{N: n, H: hex.EncodeToString(h.Sum(nil)[:12])}
}

func parseThreadMark(s string) ThreadMark {
	n, h, ok := strings.Cut(s, ".")
	c, err := strconv.Atoi(n)
	if !ok || err != nil || c <= 0 {
		return ThreadMark{}
	}
	return ThreadMark{N: c, H: h}
}

// lightSource is a thread's turns as the light view needs them, from memory or
// from the file beside the thread.
type lightSource struct {
	head    ThreadDetail
	total   int
	settled int // turns before the first that still streams
	id      func(int) (id, createdAt string)
	size    func(int) int
	bytes   int64 // about the size of the whole thread
	sum     func(int) []byte
	turn    func(int) ([]byte, error)
}

func viewSource(head ThreadDetail, views []*turnView) lightSource {
	settled := len(views)
	for i, v := range views {
		if v.src.Streaming {
			settled = i
			break
		}
	}
	var whole int64
	for _, v := range views {
		whole += int64(len(v.light)) + v.left
	}
	return lightSource{
		head: head, total: len(views), settled: settled, bytes: whole,
		id:   func(i int) (string, string) { return views[i].src.ID, views[i].src.CreatedAt },
		size: func(i int) int { return len(views[i].light) },
		sum:  func(i int) []byte { return views[i].sum[:] },
		turn: func(i int) ([]byte, error) { return views[i].light, nil },
	}
}

// writeLight writes {"thread": ...} for a page that has the turns of have.
func (src lightSource) writeLight(have ThreadMark) ([]byte, error) {
	light := ThreadLight{Total: src.total, Mark: markOf(src.settled, src.sum), Bytes: src.bytes}
	if have.N > 0 && have.N <= src.settled {
		mine := light.Mark
		if have.N != src.settled {
			mine = markOf(have.N, src.sum)
		}
		if mine == have {
			light.From = have.N
		}
	}
	// Without a base, old turns come as stubs. With one, all that is new comes whole.
	if light.From == 0 {
		start, room := src.total, lightTailBytes
		for start > 0 {
			n := src.total - start
			if n >= lightTailMin && (n >= lightTailTurns || room < src.size(start-1)) {
				break
			}
			start--
			room -= src.size(start)
		}
		light.Stubs = start
	}

	head := src.head
	head.Turns = []Turn{}
	raw, err := json.Marshal(struct {
		ThreadDetail
		Light ThreadLight `json:"light"`
	}{head, light})
	if err != nil {
		return nil, err
	}
	const at = `"turns":[`
	cut := bytes.Index(raw, []byte(at+"]"))
	if cut < 0 {
		return nil, fmt.Errorf("thread has no turns field")
	}
	cut += len(at)
	var b bytes.Buffer
	b.WriteString(`{"thread":`)
	b.Write(raw[:cut])
	for i := light.From; i < src.total; i++ {
		if i > light.From {
			b.WriteByte(',')
		}
		if i < light.Stubs {
			id, created := src.id(i)
			stub, err := json.Marshal(turnStub{ID: id, Index: i, CreatedAt: created, Steps: []ToolStep{}, EditedFiles: []string{}, Stub: true})
			if err != nil {
				return nil, err
			}
			b.Write(stub)
			continue
		}
		turn, err := src.turn(i)
		if err != nil {
			return nil, err
		}
		b.Write(turn)
	}
	b.Write(raw[cut:])
	b.WriteString("}\n")
	return b.Bytes(), nil
}

type turnStub struct {
	ID          string     `json:"id"`
	Index       int        `json:"index"`
	Prompt      string     `json:"prompt"`
	CreatedAt   string     `json:"created_at"`
	Steps       []ToolStep `json:"steps"`
	AssistantMD string     `json:"assistant_md"`
	Streaming   bool       `json:"streaming"`
	EditedFiles []string   `json:"edited_files"`
	Stub        bool       `json:"stub"`
}

// LightThread answers GET thread?view=light. A thread that is only on disk is
// answered from its side file, and read into memory after that.
func (r *ThreadRunner) LightThread(ctx context.Context, machine, id string, have ThreadMark) ([]byte, error) {
	k := threadKey(machine, id)
	r.waitReplayed(ctx, k)
	for range 2 {
		if head, views, ok := r.threadViewsOf(k); ok {
			head.PendingApprovals = r.mergeThreadApprovals(machine, id, head.PendingApprovals)
			return viewSource(head, views).writeLight(have)
		}
		r.mu.Lock()
		gone, store := r.deleted[k], r.store
		r.mu.Unlock()
		if gone || store == nil || !r.fleet.IsLocal(machine) {
			break
		}
		raw, ok := r.lightFromDisk(store, machine, id, have)
		if !ok {
			raw, ok = r.lightFromThreadFile(store, machine, id)
		}
		if ok {
			go r.loadThreadOnce(store, machine, id)
			return raw, nil
		}
		if !r.loadThreadOnce(store, machine, id) {
			break
		}
	}
	return nil, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
}

// loadedViews returns the views of a thread, which it reads from disk if need be.
func (r *ThreadRunner) loadedViews(ctx context.Context, machine, id string) ([]*turnView, error) {
	k := threadKey(machine, id)
	r.waitReplayed(ctx, k)
	_, views, ok := r.threadViewsOf(k)
	if !ok {
		r.mu.Lock()
		gone, store := r.deleted[k], r.store
		r.mu.Unlock()
		if !gone && store != nil && r.fleet.IsLocal(machine) {
			if r.loadThreadOnce(store, machine, id) {
				_, views, ok = r.threadViewsOf(k)
			}
		}
	}
	if !ok {
		return nil, fmt.Errorf("%w: %q on %s", errThreadNotFound, id, machine)
	}
	return views, nil
}

type turnsAnswer struct {
	From  int               `json:"from"`
	Turns []json.RawMessage `json:"turns"`
	Total int               `json:"total"`
}

// ThreadTurns returns the turns [from, to), light or whole: the newest of them
// that fit in one answer, and at least one.
func (r *ThreadRunner) ThreadTurns(ctx context.Context, machine, id string, from, to int, light bool) (turnsAnswer, error) {
	views, err := r.loadedViews(ctx, machine, id)
	if err != nil {
		return turnsAnswer{}, err
	}
	to = min(max(to, 0), len(views))
	from = min(max(from, 0), to)
	size := func(v *turnView) int64 {
		if light {
			return int64(len(v.light))
		}
		return int64(len(v.light)) + v.left
	}
	start := to
	for room := int64(turnsAnswerBytes); start > from; start-- {
		if room -= size(views[start-1]); room < 0 && start < to {
			break
		}
	}
	out := turnsAnswer{From: start, Turns: make([]json.RawMessage, to-start), Total: len(views)}
	for i := range out.Turns {
		v := views[start+i]
		if light {
			out.Turns[i] = v.light
			continue
		}
		if out.Turns[i], err = json.Marshal(v.whole(r.redactor)); err != nil {
			return turnsAnswer{}, err
		}
	}
	return out, nil
}

// ThreadSteps returns steps of one turn with all of their text.
func (r *ThreadRunner) ThreadSteps(ctx context.Context, machine, id, turnID string, ids []string) ([]ToolStep, error) {
	views, err := r.loadedViews(ctx, machine, id)
	if err != nil {
		return nil, err
	}
	out := []ToolStep{}
	for _, v := range views {
		if v.src.ID != turnID {
			continue
		}
		for _, st := range v.src.Steps {
			if slices.Contains(ids, st.ID) {
				out = append(out, r.redactor.ScrubStep(cloneToolStep(st)))
			}
		}
	}
	return out, nil
}

type foundStep struct {
	TurnID string   `json:"turn_id"`
	Step   ToolStep `json:"step"`
}

// FindSteps returns the steps, oldest first, that have a match in the text that
// a light view leaves out. The page finds the rest in what it has.
func (r *ThreadRunner) FindSteps(ctx context.Context, machine, id string, m *SearchMatcher) (found []foundStep, capped bool, err error) {
	views, err := r.loadedViews(ctx, machine, id)
	if err != nil {
		return nil, false, err
	}
	hits := make([][]ToolStep, len(views))
	inParallel(len(views), func(i int) {
		if views[i].left == 0 || ctx.Err() != nil {
			return
		}
		for _, st := range views[i].src.Steps {
			if !leftOutMatches(st, m) {
				continue
			}
			// A word of a secret is a match only in the text that nobody gets.
			if st = r.redactor.ScrubStep(cloneToolStep(st)); leftOutMatches(st, m) {
				if hits[i] = append(hits[i], st); len(hits[i]) > findAnswerSteps {
					return
				}
			}
		}
	})
	found, room := []foundStep{}, findAnswerBytes
	for i, steps := range hits {
		for _, st := range steps {
			if room -= longBytes(st); len(found) > 0 && (room < 0 || len(found) >= findAnswerSteps) {
				return found, true, ctx.Err()
			}
			found = append(found, foundStep{TurnID: views[i].src.ID, Step: st})
		}
	}
	return found, false, ctx.Err()
}

// longText returns the fields of a step that a light view can leave out, when
// they are long enough for it.
func longText(st *ToolStep) []string {
	var out []string
	for _, f := range [...]string{st.Output, st.Detail, st.Command, st.OldString, st.NewString} {
		if len(f) > lightTextMax {
			out = append(out, f)
		}
	}
	return out
}

func leftOutMatches(st ToolStep, m *SearchMatcher) bool {
	return slices.ContainsFunc(longText(&st), func(f string) bool { return len(m.FindAll(f, 1)) > 0 }) ||
		slices.ContainsFunc(st.Substeps, func(s ToolStep) bool { return leftOutMatches(s, m) })
}

func longBytes(st ToolStep) (n int) {
	for _, f := range longText(&st) {
		n += len(f)
	}
	for _, s := range st.Substeps {
		n += longBytes(s)
	}
	return n
}

type threadLoad struct {
	done chan struct{}
	ok   bool
}

// loadThreadOnce reads a thread into memory and makes its views and, if it lacks
// one, its side file. All who ask at the same time wait for the same read.
func (r *ThreadRunner) loadThreadOnce(store *ThreadStore, machine, id string) bool {
	k := threadKey(machine, id)
	r.views.mu.Lock()
	if l := r.views.loading[k]; l != nil {
		r.views.mu.Unlock()
		<-l.done
		return l.ok
	}
	if r.views.loading == nil {
		r.views.loading = make(map[string]*threadLoad)
	}
	l := &threadLoad{done: make(chan struct{})}
	r.views.loading[k] = l
	r.views.mu.Unlock()
	defer func() {
		r.views.mu.Lock()
		delete(r.views.loading, k)
		r.views.mu.Unlock()
		close(l.done)
	}()
	if _, l.ok = r.loadPersistedIntoManaged(store, machine, id); l.ok {
		r.threadViewsOf(k)
		r.saveLightAsync(k, id)
	}
	return l.ok
}

// lightFromThreadFile answers for a big thread that has no side file: after an
// update, or after a daemon died in the middle of a turn. It reads the newest
// turns out of the thread file and no other. The answer has no mark, as that
// takes all of them.
func (r *ThreadRunner) lightFromThreadFile(store *ThreadStore, machine, id string) ([]byte, bool) {
	raw, ok := store.readThread(id)
	if !ok || len(raw) < lightFileMin {
		return nil, false
	}
	rest, turns, ok := splitTurns(raw)
	if !ok {
		return nil, false
	}
	var rec persistedThreadRecord
	if json.Unmarshal(rest, &rec) != nil {
		return nil, false
	}
	k := threadKey(machine, id)
	r.mu.Lock()
	sum, listed := r.persistedIndex[k]
	if !listed || r.deleted[k] || r.managed[k] != nil {
		r.mu.Unlock()
		return nil, false
	}
	td := rec.Detail
	td.ThreadSummary = sum
	r.dressLoadedLocked(k, machine, &td)
	r.mu.Unlock()
	td.PendingApprovals = r.mergeThreadApprovals(machine, id, nil)

	views := make([]*turnView, len(turns))
	view := func(i int) *turnView {
		if views[i] == nil {
			one := ThreadDetail{Turns: make([]Turn, 1)}
			if json.Unmarshal(turns[i], &one.Turns[0]) != nil {
				ok = false
			}
			reconcilePersistedDetail(&one)
			views[i] = &turnView{src: one.Turns[0]}
			views[i].build(r.redactor)
		}
		return views[i]
	}
	out, err := lightSource{
		head: normalizeThreadDetail(td), total: len(turns), bytes: int64(len(raw)),
		id:   func(i int) (string, string) { return turnHead(turns[i]) },
		size: func(i int) int { return len(view(i).light) },
		turn: func(i int) ([]byte, error) { return view(i).light, nil },
	}.writeLight(ThreadMark{})
	return out, ok && err == nil
}

// splitTurns cuts the turns out of a thread file. rest is the file with none.
// The file is one that json.Marshal wrote: inside a string a quote is escaped,
// so the bytes of the key are the key.
func splitTurns(raw []byte) (rest []byte, turns [][]byte, ok bool) {
	key := []byte(`"turns":[`)
	at := bytes.Index(raw, key)
	if at < 0 {
		return nil, nil, false
	}
	at += len(key)
	depth, start := 0, at
	for i := at; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			for i++; ; i++ {
				n := bytes.IndexByte(raw[min(i, len(raw)):], '"')
				if n < 0 {
					return nil, nil, false
				}
				i += n
				slashes := 0
				for raw[i-1-slashes] == '\\' {
					slashes++
				}
				if slashes%2 == 0 {
					break
				}
			}
		case '{', '[':
			if depth == 0 {
				start = i
			}
			depth++
		case '}', ']':
			if depth == 0 {
				rest = make([]byte, 0, at+len(raw)-i)
				return append(append(rest, raw[:at]...), raw[i:]...), turns, true
			}
			if depth--; depth == 0 {
				turns = append(turns, raw[start:i+1])
			}
		}
	}
	return nil, nil, false
}

// turnHead reads a turn's id and time, which stand before its steps.
func turnHead(raw []byte) (id, createdAt string) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if _, err := d.Token(); err != nil {
		return "", ""
	}
	for d.More() {
		key, err := d.Token()
		if err != nil || key == "steps" {
			break
		}
		var to any = new(json.RawMessage)
		switch key {
		case "id":
			to = &id
		case "created_at":
			to = &createdAt
		}
		if d.Decode(to) != nil {
			break
		}
	}
	return id, createdAt
}

func (s *Server) writeLightThread(w http.ResponseWriter, r *http.Request, m, id string) {
	have := r.URL.Query().Get("have")
	if have == "" {
		have = strings.Trim(r.Header.Get("If-None-Match"), `"`)
	}
	raw, err := s.runner.LightThread(r.Context(), m, id, parseThreadMark(have))
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Server) handleGetThreadTurns(w http.ResponseWriter, r *http.Request) {
	m, id := r.PathValue("m"), r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	q := r.URL.Query()
	from, err1 := strconv.Atoi(q.Get("from"))
	to, err2 := strconv.Atoi(q.Get("to"))
	if err1 != nil || err2 != nil || from < 0 || to < from {
		writeJSONError(w, http.StatusBadRequest, "from and to must be turn numbers")
		return
	}
	out, err := s.runner.ThreadTurns(r.Context(), m, id, from, to, q.Get("view") == "light")
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleGetThreadSteps(w http.ResponseWriter, r *http.Request) {
	m, id := r.PathValue("m"), r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	q := r.URL.Query()
	steps, err := s.runner.ThreadSteps(r.Context(), m, id, q.Get("turn"), q["id"])
	if err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"steps": steps})
}

func (s *Server) handleFindThreadSteps(w http.ResponseWriter, r *http.Request) {
	m, id := r.PathValue("m"), r.PathValue("id")
	if !isSafeSlug(m) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return
	}
	q := r.URL.Query()
	match, err := CompileSearchMatcher(q.Get("q"), parseSearchBool(q.Get("case")), parseSearchBool(q.Get("word")), parseSearchBool(q.Get("regex")))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if match == nil {
		writeJSON(w, http.StatusOK, map[string]any{"steps": []foundStep{}, "capped": false})
		return
	}
	found, capped, err := s.runner.FindSteps(r.Context(), m, id, match)
	switch {
	case errors.Is(err, context.Canceled):
		return
	case err != nil:
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"steps": found, "capped": capped})
}

// sameTurn reports whether a and b say the same. The strings of an unchanged
// turn are the same memory, which Go compares without reading them.
func sameTurn(a, b *Turn) bool {
	return a.ID == b.ID && a.Index == b.Index && a.Prompt == b.Prompt && a.SystemNote == b.SystemNote &&
		samePtr(a.PeerOrigin, b.PeerOrigin, sameJSON[PeerOrigin]) &&
		a.CreatedAt == b.CreatedAt && a.DurationMs == b.DurationMs &&
		slices.EqualFunc(a.Steps, b.Steps, sameStep) &&
		slices.Equal(a.Blocks, b.Blocks) &&
		a.AssistantMD == b.AssistantMD && a.Streaming == b.Streaming &&
		slices.Equal(a.EditedFiles, b.EditedFiles) &&
		len(a.Attachments) == len(b.Attachments) &&
		(len(a.Attachments) == 0 || sameJSON(normalizeAttachmentRefs(a.Attachments), normalizeAttachmentRefs(b.Attachments))) &&
		a.AccessMode == b.AccessMode && a.PlanReady == b.PlanReady && a.PlanApproved == b.PlanApproved &&
		a.ContextTokens == b.ContextTokens && a.OutputTokens == b.OutputTokens &&
		a.ExecutedModel == b.ExecutedModel && a.Agent == b.Agent &&
		samePtr(a.Approval, b.Approval, sameJSON[PendingApproval]) &&
		slices.EqualFunc(a.Approvals, b.Approvals, sameJSON[PendingApproval]) &&
		a.ErrorCode == b.ErrorCode && samePtr(a.Limit, b.Limit, sameJSON[UsageLimit])
}

func sameStep(a, b ToolStep) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.Label == b.Label && a.Summary == b.Summary &&
		a.Command == b.Command && a.Detail == b.Detail && a.FilePath == b.FilePath &&
		a.StartLine == b.StartLine && a.EndLine == b.EndLine &&
		a.OldString == b.OldString && a.NewString == b.NewString && a.Output == b.Output &&
		samePtr(a.ExitCode, b.ExitCode, func(x, y int) bool { return x == y }) &&
		a.ErrorMsg == b.ErrorMsg && a.Status == b.Status && a.DurationMs == b.DurationMs &&
		a.SubagentID == b.SubagentID && a.SubagentRole == b.SubagentRole && a.SubagentStatus == b.SubagentStatus &&
		slices.EqualFunc(a.Substeps, b.Substeps, sameStep) && a.ByUser == b.ByUser &&
		samePtr(a.Compaction, b.Compaction, func(x, y Compaction) bool { return x == y }) &&
		samePtr(a.Omitted, b.Omitted, sameJSON[OmittedText])
}

func samePtr[T any](a, b *T, same func(T, T) bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a == b || same(*a, *b)
}

// sameJSON compares small values that hold slices or maps, by what goes out.
func sameJSON[T any](a, b T) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// ---------- The side file ----------

// lightFileVersion changes with what a light turn holds.
const lightFileVersion = 2

// lightFileMin is the smallest thread file that gets a side file. Below it a
// read of the thread itself takes a few milliseconds.
const lightFileMin = 192 << 10

// lightFilesDelay is how long after its start a daemon makes missing side files.
const lightFilesDelay = 10 * time.Second

// lightFileHead is the first part of a side file; the light turns follow it.
// The file is good only for the thread file it names by size and time, so one
// left by a crash or by an older daemon is not read.
type lightFileHead struct {
	Version int             `json:"v"`
	Size    int64           `json:"size"`
	ModTime int64           `json:"mtime"`
	Thread  ThreadDetail    `json:"thread"` // no turns
	Turns   []lightFileTurn `json:"turns"`
}

type lightFileTurn struct {
	ID        string `json:"id"`
	CreatedAt string `json:"at"`
	Len       int    `json:"len"`
	Left      int64  `json:"left"`
	Sum       []byte `json:"sum"`
}

// lightFromDisk answers from the side file. It reads and scrubs only the turns
// that go out: a secret may be newer than the file.
func (r *ThreadRunner) lightFromDisk(store *ThreadStore, machine, id string, have ThreadMark) ([]byte, bool) {
	f, head, base, ok := store.openLight(id)
	if !ok {
		return nil, false
	}
	defer func() { _ = f.Close() }()

	k := threadKey(machine, id)
	r.mu.Lock()
	sum, listed := r.persistedIndex[k]
	if !listed || r.deleted[k] {
		r.mu.Unlock()
		return nil, false
	}
	td := head.Thread
	td.ThreadSummary = sum
	r.dressLoadedLocked(k, machine, &td)
	r.mu.Unlock()
	td.PendingApprovals = r.mergeThreadApprovals(machine, id, nil)

	starts := make([]int64, len(head.Turns))
	var whole int64
	for i, t := range head.Turns {
		starts[i] = base
		base += int64(t.Len)
		whole += int64(t.Len) + t.Left
	}
	raw, err := lightSource{
		head: normalizeThreadDetail(td), total: len(head.Turns), settled: len(head.Turns), bytes: whole,
		id:   func(i int) (string, string) { return head.Turns[i].ID, head.Turns[i].CreatedAt },
		size: func(i int) int { return head.Turns[i].Len },
		sum:  func(i int) []byte { return head.Turns[i].Sum },
		turn: func(i int) ([]byte, error) {
			buf := make([]byte, head.Turns[i].Len)
			if _, err := f.ReadAt(buf, starts[i]); err != nil {
				return nil, err
			}
			var t Turn
			if err := json.Unmarshal(buf, &t); err != nil {
				return nil, err
			}
			return json.Marshal(shapeTurn(r.redactor.ScrubTurn(t, true)))
		},
	}.writeLight(have)
	return raw, err == nil
}

// saveLight writes the side file of a thread whose file is on disk and whose
// agent rests. The caller holds storeMu, so the thread file does not change
// between the look at it and the write.
func (r *ThreadRunner) saveLight(store *ThreadStore, k, id string) {
	size, mtime, ok := store.threadStamp(id)
	if !ok || size < lightFileMin {
		return
	}
	r.mu.Lock()
	_, running := r.active[k]
	_, dirty := r.dirtyPersist[k]
	r.mu.Unlock()
	if running || dirty {
		return
	}
	head, views, ok := r.threadViewsOf(k)
	if !ok || head.Status == "working" || head.Status == "needs_you" {
		return
	}
	store.saveLight(id, size, mtime, head, views)
}

// makeLightFiles writes the side files that big threads lack: after an update
// from a daemon that made none, or from one whose light turns differ. It keeps no
// thread in memory, and rests as long as it works.
func (r *ThreadRunner) makeLightFiles(ctx context.Context, store *ThreadStore) {
	r.mu.Lock()
	ids := make([]string, 0, len(r.persistedIndex))
	for _, sum := range r.persistedIndex {
		ids = append(ids, sum.ID)
	}
	red := r.redactor
	r.mu.Unlock()
	machine := r.fleet.LocalSlug()
	for _, id := range ids {
		size, _, ok := store.threadStamp(id)
		if !ok || size < lightFileMin || store.lightIsGood(id) {
			continue
		}
		began := time.Now()
		r.makeLightFile(store, red, machine, id)
		if !sleepCtx(ctx, max(time.Since(began), 20*time.Millisecond)) {
			return
		}
	}
}

func (r *ThreadRunner) makeLightFile(store *ThreadStore, red *WorkspaceRedactor, machine, id string) {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	r.mu.Lock()
	_, managed := r.managed[threadKey(machine, id)]
	r.mu.Unlock()
	if managed {
		r.saveLight(store, threadKey(machine, id), id)
		return
	}
	size, mtime, ok := store.threadStamp(id)
	if !ok {
		return
	}
	rec, ok := store.LoadThread(id, machine)
	if !ok {
		return
	}
	views := make([]*turnView, len(rec.Detail.Turns))
	for i, t := range rec.Detail.Turns {
		views[i] = &turnView{src: t}
		views[i].build(red)
	}
	rec.Detail.Turns = nil
	store.saveLight(id, size, mtime, rec.Detail, views)
}

func (r *ThreadRunner) saveLightAsync(k, id string) {
	go func() {
		r.storeMu.Lock()
		defer r.storeMu.Unlock()
		r.mu.Lock()
		store := r.store
		r.mu.Unlock()
		if store != nil && !store.lightIsGood(id) {
			r.saveLight(store, k, id)
		}
	}()
}

func stepRuns(s ToolStep) bool {
	return s.Status == "running" || slices.ContainsFunc(s.Substeps, stepRuns)
}

func approvalPends(a PendingApproval) bool { return a.Status == "pending" }

func encodeLightFile(head lightFileHead, views []*turnView) ([]byte, error) {
	raw, err := json.Marshal(head)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(len(raw))) //nolint:gosec // a head is far below 4 GiB
	b.Write(raw)
	for _, v := range views {
		b.Write(v.light)
	}
	return b.Bytes(), nil
}
