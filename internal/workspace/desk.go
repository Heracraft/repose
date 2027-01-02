package workspace

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Attention and the desk (docs/interfaces/workspace-attention.md).
//
// A page says which threads it has open and what stands beside each one. That
// lives in memory, per page, and goes 90 seconds after the page's last beat.
// An agent puts files, ports, commits and threads beside its own thread; those
// are kept with the thread. Nothing here reaches a log but ids, kinds and
// counts: a path, a title and a note are the tenant's.

const (
	attentionExpiry     = 90 * time.Second
	attentionHereWindow = 60 * time.Second
	// A visible page beats every 30 seconds. One silent for longer than this was
	// killed or put to sleep without the chance to say so: it counts as not visible.
	attentionSilence    = 45 * time.Second
	attentionMaxClients = 16
	attentionMaxOpen    = 48
	deskMaxFiles        = 12
	deskMaxItems        = 12
	deskMaxSeenIDs      = 24
	deskUnseenTTL       = 7 * 24 * time.Hour
	deskNoteRunes       = 200
	deskMaxPathBytes    = 4096
	deskMaxURLPathBytes = 512
	deskMaxNameRunes    = 80
	deskMaxOwnerDepth   = 8
	deskMaxWorkers      = 24
)

const (
	PersonHere      = "here"
	PersonElsewhere = "elsewhere"
	PersonAway      = "away"
)

// AttentionRequest is the body of PUT /api/v1/machines/{m}/attention.
type AttentionRequest struct {
	ClientID        string   `json:"client_id"`
	Kind            string   `json:"kind"`
	Visible         bool     `json:"visible"`
	InputAt         string   `json:"input_at,omitempty"`
	FocusedThreadID string   `json:"focused_thread_id,omitempty"`
	BesideThreadID  string   `json:"beside_thread_id,omitempty"`
	OpenThreadIDs   []string `json:"open_thread_ids"`
	// Gone is what a page says as it closes: the daemon forgets it at once.
	Gone bool `json:"gone,omitempty"`
}

type DeskFile struct {
	Path     string `json:"path"`
	Worktree string `json:"worktree,omitempty"`
	Lines    string `json:"lines,omitempty"`
	Shown    bool   `json:"shown,omitempty"`
}

type DeskPreview struct {
	Port int    `json:"port"`
	Path string `json:"path,omitempty"`
}

type DeskTerminal struct {
	Name    string `json:"name"`
	Running bool   `json:"running,omitempty"`
	Open    bool   `json:"open,omitempty"`
}

// DeskViewRequest is the body of PUT .../threads/{id}/desk: what one page has
// beside the thread, and the items the person opened there.
type DeskViewRequest struct {
	ClientID     string        `json:"client_id"`
	Surface      string        `json:"surface"`
	Files        []DeskFile    `json:"files"`
	Preview      *DeskPreview  `json:"preview"`
	Terminal     *DeskTerminal `json:"terminal"`
	SideThreadID string        `json:"side_thread_id,omitempty"`
	SeenItemIDs  []string      `json:"seen_item_ids,omitempty"`
}

type DeskView struct {
	ClientKind   string        `json:"client_kind"`
	UpdatedAt    string        `json:"updated_at"`
	Surface      string        `json:"surface"`
	Files        []DeskFile    `json:"files"`
	Preview      *DeskPreview  `json:"preview"`
	Terminal     *DeskTerminal `json:"terminal"`
	SideThreadID string        `json:"side_thread_id,omitempty"`
	// AgeS is how many seconds ago the page last said what it shows.
	AgeS int `json:"age_s"`
}

// DeskPresence is where the person is, in facts an agent can doubt.
type DeskPresence struct {
	// OnThread is "this" when the page the person used last shows the thread,
	// "other" when it shows another, "none" when no page is visible.
	OnThread string `json:"on_thread"`
	// InputAgeS and BeatAgeS are seconds since that page's last input and
	// since it last spoke. Absent with no visible page.
	InputAgeS    *int `json:"input_age_s,omitempty"`
	BeatAgeS     *int `json:"beat_age_s,omitempty"`
	VisiblePages int  `json:"visible_pages"`
	// OtherWindow is true when another visible page shows this thread with a
	// different surface or shown file than View.
	OtherWindow bool `json:"other_window"`
}

// DeskRequest is a request of this thread that waits for the person.
type DeskRequest struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	ToolName string `json:"tool_name,omitempty"`
	AgeS     int    `json:"age_s"`
}

// DeskWorker is one subagent of the thread, with its line.
type DeskWorker struct {
	ThreadID string   `json:"thread_id"`
	Title    string   `json:"title"`
	Status   string   `json:"status"`
	Outcome  string   `json:"outcome,omitempty"`
	Handoff  *Handoff `json:"handoff,omitempty"`
}

// DeskSourceTurn marks an item the daemon put on a desk when a turn ended.
const DeskSourceTurn = "turn"

// DeskItem is one thing an agent put beside its thread.
type DeskItem struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"` // file | port | commit | thread
	Path         string `json:"path,omitempty"`
	Worktree     string `json:"worktree,omitempty"`
	Lines        string `json:"lines,omitempty"`
	Port         int    `json:"port,omitempty"`
	URLPath      string `json:"url_path,omitempty"`
	SHA          string `json:"sha,omitempty"`
	ThreadID     string `json:"thread_id,omitempty"`
	Note         string `json:"note,omitempty"`
	FromThreadID string `json:"from_thread_id,omitempty"`
	// Source is "turn" for an item the daemon staged when a turn ended, and
	// absent for one an agent added.
	Source  string `json:"source,omitempty"`
	AddedAt string `json:"added_at"`
	Seen    bool   `json:"seen"`
	SeenAt  string `json:"seen_at,omitempty"`
}

// DeskAddRequest is the body of POST .../threads/{id}/desk/items.
type DeskAddRequest struct {
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	Lines    string `json:"lines,omitempty"`
	Port     int    `json:"port,omitempty"`
	URLPath  string `json:"url_path,omitempty"`
	SHA      string `json:"sha,omitempty"`
	ThreadID string `json:"thread_id,omitempty"`
	Note     string `json:"note,omitempty"`
}

type DeskResponse struct {
	ThreadID string       `json:"thread_id"`
	Person   string       `json:"person"`
	Presence DeskPresence `json:"presence"`
	View     *DeskView    `json:"view"`
	Items    []DeskItem   `json:"items"`
	// Requests, Workers, Outcome and Handoff are for `repose-workspace here`.
	Requests []DeskRequest `json:"requests,omitempty"`
	Workers  []DeskWorker  `json:"workers,omitempty"`
	Outcome  string        `json:"outcome,omitempty"`
	Handoff  *Handoff      `json:"handoff,omitempty"`
}

type DeskAddResponse struct {
	Item  DeskItem   `json:"item"`
	Items []DeskItem `json:"items"`
	// Evicted lists the items this one pushed off a full desk.
	Evicted []DeskItem `json:"evicted"`
}

// ---------- Attention: what each page has on screen, in memory ----------

type attentionClient struct {
	kind    string
	visible bool
	inputAt time.Time
	beatAt  time.Time
	focused string
	beside  string
	open    map[string]bool
	views   map[string]DeskView // by thread id
}

type attentionBook struct {
	mu      sync.Mutex
	nowFn   func() time.Time
	clients map[string]map[string]*attentionClient // machine, then client id
}

func newAttentionBook() *attentionBook {
	return &attentionBook{nowFn: time.Now, clients: map[string]map[string]*attentionClient{}}
}

func (b *attentionBook) now() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

func (b *attentionBook) pruneLocked(machine string, now time.Time) {
	byID := b.clients[machine]
	for id, c := range byID {
		if now.Sub(c.beatAt) > attentionExpiry {
			delete(byID, id)
		}
	}
	if len(byID) == 0 {
		delete(b.clients, machine)
	}
}

// clientLocked finds a page's record or makes one, dropping the page that
// beat longest ago when a machine has too many.
func (b *attentionBook) clientLocked(machine, clientID string, now time.Time) *attentionClient {
	byID := b.clients[machine]
	if byID == nil {
		byID = map[string]*attentionClient{}
		b.clients[machine] = byID
	}
	if c := byID[clientID]; c != nil {
		return c
	}
	for len(byID) >= attentionMaxClients {
		oldest := ""
		for id, c := range byID {
			if oldest == "" || c.beatAt.Before(byID[oldest].beatAt) {
				oldest = id
			}
		}
		delete(byID, oldest)
	}
	c := &attentionClient{beatAt: now, open: map[string]bool{}, views: map[string]DeskView{}}
	byID[clientID] = c
	return c
}

// beat records what a page said. A thread the page no longer lists loses the
// page's view of it.
func (b *attentionBook) beat(machine string, req AttentionRequest, inputAt time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(machine, now)
	if req.Gone {
		// The page closes: nobody is at it, whatever it showed.
		if byID := b.clients[machine]; byID != nil {
			delete(byID, req.ClientID)
			if len(byID) == 0 {
				delete(b.clients, machine)
			}
		}
		return
	}
	c := b.clientLocked(machine, req.ClientID, now)
	if inputAt.After(now) {
		inputAt = now
	}
	// A beat without input_at keeps the input the page last reported.
	if !inputAt.IsZero() {
		c.inputAt = inputAt
	}
	c.kind, c.visible, c.beatAt = req.Kind, req.Visible, now
	c.focused, c.beside = req.FocusedThreadID, req.BesideThreadID
	c.open = make(map[string]bool, len(req.OpenThreadIDs)+2)
	for _, id := range req.OpenThreadIDs {
		c.open[id] = true
	}
	for _, id := range []string{c.focused, c.beside} {
		if id != "" {
			c.open[id] = true
		}
	}
	for id := range c.views {
		if !c.open[id] {
			delete(c.views, id)
		}
	}
}

func (b *attentionBook) setView(machine, clientID, threadID string, view DeskView) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(machine, now)
	c := b.clientLocked(machine, clientID, now)
	view.ClientKind = c.kind
	view.UpdatedAt = now.UTC().Format(time.RFC3339)
	c.views[threadID] = view
}

// shownOf names what a view has on screen: its surface and its shown file.
func shownOf(v DeskView) string {
	for _, f := range v.Files {
		if f.Shown {
			return v.Surface + "\x00" + f.Worktree + "\x00" + f.Path
		}
	}
	return v.Surface + "\x00"
}

func ageSeconds(now, then time.Time) int {
	if then.IsZero() || then.After(now) {
		return 0
	}
	return int(now.Sub(then) / time.Second)
}

// readPresence says where the person is for a thread and what they have beside
// it. Of the pages that are visible, the one with the latest input decides: the
// person is here when that page shows the thread and had input in the last
// 60 seconds, elsewhere otherwise, and away when no page is visible. The facts
// behind the word come with it: which thread that page shows, how old its input
// and its last beat are, how many pages are visible, and whether a second window
// shows the thread otherwise.
func (b *attentionBook) readPresence(machine, threadID string) (string, *DeskView, DeskPresence) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.pruneLocked(machine, now)
	var decider, viewer *attentionClient
	presence := DeskPresence{OnThread: "none"}
	for _, id := range sortedKeys(b.clients[machine]) {
		c := b.clients[machine][id]
		if c.visible && now.Sub(c.beatAt) <= attentionSilence {
			presence.VisiblePages++
			if decider == nil || c.inputAt.After(decider.inputAt) {
				decider = c
			}
		}
		if _, ok := c.views[threadID]; ok && (viewer == nil || c.inputAt.After(viewer.inputAt)) {
			viewer = c
		}
	}
	person := PersonAway
	if decider != nil {
		person = PersonElsewhere
		presence.OnThread = "other"
		onThread := decider.focused == threadID || decider.beside == threadID
		if onThread {
			presence.OnThread = "this"
		}
		if !decider.inputAt.IsZero() {
			age := ageSeconds(now, decider.inputAt)
			presence.InputAgeS = &age
		}
		beat := ageSeconds(now, decider.beatAt)
		presence.BeatAgeS = &beat
		if onThread && !decider.inputAt.IsZero() && now.Sub(decider.inputAt) <= attentionHereWindow {
			person = PersonHere
		}
		if _, ok := decider.views[threadID]; ok {
			viewer = decider
		}
	}
	if viewer == nil {
		return person, nil, presence
	}
	view := viewer.views[threadID]
	view.ClientKind = viewer.kind
	view.Files = slices.Clone(view.Files)
	if view.Files == nil {
		view.Files = []DeskFile{}
	}
	// The view is as fresh as the page's last word: a page that still beats
	// would have sent a change.
	spoke := viewer.beatAt
	if at, err := time.Parse(time.RFC3339, view.UpdatedAt); err == nil && at.After(spoke) {
		spoke = at
	}
	view.AgeS = ageSeconds(now, spoke)
	for _, c := range b.clients[machine] {
		if c == viewer || !c.visible || now.Sub(c.beatAt) > attentionSilence {
			continue
		}
		if other, ok := c.views[threadID]; ok && shownOf(other) != shownOf(view) {
			presence.OtherWindow = true
			break
		}
	}
	return person, &view, presence
}

// counts is for tests and for a line in a log: how many pages, never which.
func (b *attentionBook) counts(machine string) (clients, views int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(machine, b.now())
	for _, c := range b.clients[machine] {
		clients++
		views += len(c.views)
	}
	return clients, views
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ---------- Desk items: kept with the thread ----------

func pruneDeskItems(items []DeskItem, now time.Time) []DeskItem {
	out := make([]DeskItem, 0, len(items))
	for _, it := range items {
		if !it.Seen {
			if at, err := time.Parse(time.RFC3339, it.AddedAt); err == nil && now.Sub(at) > deskUnseenTTL {
				continue
			}
		}
		out = append(out, it)
	}
	return out
}

func countDeskUnseen(items []DeskItem) int {
	n := 0
	for _, it := range items {
		if !it.Seen {
			n++
		}
	}
	return n
}

func sameDeskTarget(a, b DeskItem) bool {
	return a.Kind == b.Kind && a.Path == b.Path && a.Worktree == b.Worktree && a.Lines == b.Lines &&
		a.Port == b.Port && a.URLPath == b.URLPath && a.SHA == b.SHA && a.ThreadID == b.ThreadID
}

// deskEvictRank orders what leaves a full desk first: what the person has
// seen, then what a finished turn staged, then an agent's item without a
// note, and last an agent's item with one.
func deskEvictRank(it DeskItem) int {
	switch {
	case it.Seen:
		return 0
	case it.Source == DeskSourceTurn:
		return 1
	case it.Note == "":
		return 2
	}
	return 3
}

// placeDeskItem puts item at the end. The same target replaces itself. On a
// full desk the oldest item of the lowest deskEvictRank leaves, and evicted
// names it. An item a turn staged never pushes out an unseen item an agent
// added: it is left off, and evicted names the staged item itself.
func placeDeskItem(items []DeskItem, item DeskItem) (out, evicted []DeskItem) {
	out = make([]DeskItem, 0, len(items)+1)
	for _, it := range items {
		if !sameDeskTarget(it, item) {
			out = append(out, it)
		}
	}
	for len(out) >= deskMaxItems {
		drop, rank := 0, deskEvictRank(out[0])
		for i, it := range out {
			if r := deskEvictRank(it); r < rank {
				drop, rank = i, r
			}
		}
		if item.Source == DeskSourceTurn && rank >= 2 {
			return out, append(evicted, item)
		}
		evicted = append(evicted, out[drop])
		out = slices.Delete(out, drop, drop+1)
	}
	return append(out, item), evicted
}

// deskOwner is the thread whose desk id's items stand on: a subagent's items
// go to the thread at the top of its family, where the person looks.
func (r *ThreadRunner) deskOwner(ctx context.Context, machine, id string) (owner string, err error) {
	if _, err := r.ensureManagedThread(ctx, machine, id); err != nil {
		return "", err
	}
	owner = id
	for depth := 0; depth < deskMaxOwnerDepth; depth++ {
		r.mu.Lock()
		td := r.managed[threadKey(machine, owner)]
		parent := ""
		if td != nil && td.IsSubagent {
			parent = strings.TrimSpace(td.ParentThreadID)
		}
		r.mu.Unlock()
		if parent == "" || parent == owner {
			break
		}
		if _, err := r.ensureManagedThread(ctx, machine, parent); err != nil {
			break // the parent is gone: the child keeps its own desk
		}
		owner = parent
	}
	return owner, nil
}

// deskMutate changes the items on owner's desk under the runner's lock, saves
// the thread and tells the pages when anything changed. fn gets the items
// without those that expired and returns the new list.
func (r *ThreadRunner) deskMutate(ctx context.Context, machine, owner string, now time.Time, fn func([]DeskItem) []DeskItem) ([]DeskItem, error) {
	if _, err := r.ensureManagedThread(ctx, machine, owner); err != nil {
		return nil, err
	}
	k := threadKey(machine, owner)
	r.mu.Lock()
	td := r.managed[k]
	if td == nil || r.deleted[k] {
		r.mu.Unlock()
		return nil, fmt.Errorf("%w: %q on %s", errThreadNotFound, owner, machine)
	}
	next := pruneDeskItems(td.DeskItems, now)
	if fn != nil {
		next = fn(next)
	}
	changed := !slices.Equal(td.DeskItems, next)
	if changed {
		if len(next) == 0 {
			td.DeskItems = nil
		} else {
			td.DeskItems = slices.Clone(next)
		}
		td.DeskUnseen = countDeskUnseen(next)
		r.markPersistDirtyLocked(machine, owner)
	}
	out := slices.Clone(next)
	if out == nil {
		out = []DeskItem{}
	}
	unseen := countDeskUnseen(out)
	r.mu.Unlock()
	if changed && r.broker != nil {
		r.broker.Publish(WorkspaceEvent{
			Type:     "desk.updated",
			Machine:  machine,
			ThreadID: owner,
			Payload:  map[string]int{"unseen": unseen, "total": len(out)},
		})
	}
	return out, nil
}

// deskStageChild puts a new subagent on the desk of the thread at the top of
// its family. It moves nothing on a screen.
func (r *ThreadRunner) deskStageChild(ctx context.Context, machine, childID string) {
	owner, err := r.deskOwner(ctx, machine, childID)
	if err != nil || owner == childID {
		return
	}
	now := time.Now()
	item := DeskItem{ID: "dk-" + shortRandHex(4), Kind: "thread", ThreadID: childID, AddedAt: now.UTC().Format(time.RFC3339)}
	_, _ = r.deskMutate(ctx, machine, owner, now, func(items []DeskItem) []DeskItem {
		items, _ = placeDeskItem(items, item)
		return items
	})
}

// deskForgetThread takes a deleted thread off every desk: the item that named
// it and the items it put there.
func (r *ThreadRunner) deskForgetThread(ctx context.Context, machine, id string) {
	touches := func(items []DeskItem) bool {
		for _, it := range items {
			if it.FromThreadID == id || (it.Kind == "thread" && it.ThreadID == id) {
				return true
			}
		}
		return false
	}
	owners := map[string]bool{}
	r.mu.Lock()
	for k, td := range r.managed {
		if td != nil && !r.deleted[k] && td.Machine == machine && touches(td.DeskItems) {
			owners[td.ID] = true
		}
	}
	for k, sum := range r.persistedIndex {
		if !r.deleted[k] && sum.Machine == machine && touches(sum.DeskItems) {
			owners[sum.ID] = true
		}
	}
	r.mu.Unlock()
	now := time.Now()
	for _, owner := range sortedKeys(owners) {
		_, _ = r.deskMutate(ctx, machine, owner, now, func(items []DeskItem) []DeskItem {
			return slices.DeleteFunc(items, func(it DeskItem) bool {
				return it.FromThreadID == id || (it.Kind == "thread" && it.ThreadID == id)
			})
		})
	}
}

// ---------- Checks on what a page or an agent sent ----------

var (
	deskLinesRe    = regexp.MustCompile(`^[1-9][0-9]{0,8}(-[1-9][0-9]{0,8})?$`)
	deskSHARe      = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)
	deskClientIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	deskItemIDRe   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

var deskSurfaces = map[string]bool{
	"": true, "file": true, "preview": true, "browser": true, "machine": true,
	"diff": true, "thread": true, "commit": true,
}

type deskRefusal struct {
	code string
	msg  string
}

func (e *deskRefusal) Error() string { return e.msg }

func deskRefuse(code, msg string) error { return &deskRefusal{code: code, msg: msg} }

var (
	errDeskOutside = deskRefuse("outside_project", "Put a file of this project on the desk: one in the checkout or in a linked worktree.")
	errDeskNoFile  = deskRefuse("no_file", "No file at that path.")
	errDeskBadPath = deskRefuse("invalid_path", "That path cannot go on the desk.")
)

func validDeskLines(lines string) bool {
	if lines == "" {
		return true
	}
	if !deskLinesRe.MatchString(lines) {
		return false
	}
	from, to, ranged := strings.Cut(lines, "-")
	if !ranged {
		return true
	}
	a, _ := strconv.Atoi(from)
	b, _ := strconv.Atoi(to)
	return b >= a
}

// deskLinesWithin reports whether lines (88 or 88-120) lie inside a file of
// n lines.
func deskLinesWithin(lines string, n int) bool {
	if lines == "" {
		return true
	}
	from, to, ranged := strings.Cut(lines, "-")
	a, _ := strconv.Atoi(from)
	b := a
	if ranged {
		b, _ = strconv.Atoi(to)
	}
	return a >= 1 && a <= n && b <= n
}

const deskLineCountMaxBytes = 16 << 20

// countFileLines counts the lines of a file. ok is false for a folder, a file
// that cannot be read, or one too large to count: then nothing is checked.
func countFileLines(path string) (n int, ok bool) {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() > deskLineCountMaxBytes {
		return 0, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n = strings.Count(string(raw), "\n")
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		n++
	}
	return n, true
}

func joinDeskPath(root, rel string) string {
	return filepath.Join(root, filepath.FromSlash(rel))
}

func cleanDeskNote(note string) string {
	note = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, note)
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > deskNoteRunes {
		note = string([]rune(note)[:deskNoteRunes])
	}
	return note
}

func validateAttention(req *AttentionRequest) (time.Time, error) {
	req.ClientID = strings.TrimSpace(req.ClientID)
	if !deskClientIDRe.MatchString(req.ClientID) {
		return time.Time{}, errors.New("client_id must be 1 to 64 letters, digits, - or _")
	}
	if req.Kind != "desktop" && req.Kind != "phone" {
		return time.Time{}, errors.New("kind must be desktop or phone")
	}
	if len(req.OpenThreadIDs) > attentionMaxOpen {
		return time.Time{}, fmt.Errorf("open_thread_ids holds at most %d threads", attentionMaxOpen)
	}
	for _, id := range req.OpenThreadIDs {
		if !isSafeThreadID(id) {
			return time.Time{}, errors.New("open_thread_ids holds a thread id that is not one")
		}
	}
	for _, id := range []string{req.FocusedThreadID, req.BesideThreadID} {
		if id != "" && !isSafeThreadID(id) {
			return time.Time{}, errors.New("focused_thread_id and beside_thread_id must be thread ids")
		}
	}
	var inputAt time.Time
	if raw := strings.TrimSpace(req.InputAt); raw != "" {
		if len(raw) > 64 {
			return time.Time{}, errors.New("input_at must be an RFC 3339 time")
		}
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return time.Time{}, errors.New("input_at must be an RFC 3339 time")
		}
		inputAt = t
	}
	return inputAt, nil
}

func validateDeskView(req *DeskViewRequest) (DeskView, error) {
	req.ClientID = strings.TrimSpace(req.ClientID)
	if !deskClientIDRe.MatchString(req.ClientID) {
		return DeskView{}, errors.New("client_id must be 1 to 64 letters, digits, - or _")
	}
	if !deskSurfaces[req.Surface] {
		return DeskView{}, errors.New("surface is not one this daemon knows")
	}
	files := make([]DeskFile, 0, min(len(req.Files), deskMaxFiles))
	for _, f := range req.Files {
		f.Path, f.Worktree, f.Lines = strings.TrimSpace(f.Path), strings.TrimSpace(f.Worktree), strings.TrimSpace(f.Lines)
		if f.Path == "" || len(f.Path) > deskMaxPathBytes || hasControlChars(f.Path) ||
			len(f.Worktree) > deskMaxPathBytes || hasControlChars(f.Worktree) || !validDeskLines(f.Lines) {
			return DeskView{}, errors.New("files holds an entry that is no file")
		}
		switch {
		case len(files) < deskMaxFiles:
			files = append(files, f)
		case f.Shown:
			files[deskMaxFiles-1] = f // the shown file is never the one cut
		}
	}
	view := DeskView{Surface: req.Surface, Files: files}
	if p := req.Preview; p != nil {
		if p.Port < 1 || p.Port > 65535 || len(p.Path) > deskMaxURLPathBytes || hasControlChars(p.Path) {
			return DeskView{}, errors.New("preview needs a port from 1 to 65535 and a short path")
		}
		view.Preview = &DeskPreview{Port: p.Port, Path: p.Path}
	}
	if t := req.Terminal; t != nil {
		name := strings.TrimSpace(t.Name)
		if hasControlChars(name) || utf8.RuneCountInString(name) > deskMaxNameRunes {
			return DeskView{}, errors.New("terminal needs a short name")
		}
		view.Terminal = &DeskTerminal{Name: name, Running: t.Running, Open: t.Open}
	}
	if req.SideThreadID != "" {
		if !isSafeThreadID(req.SideThreadID) {
			return DeskView{}, errors.New("side_thread_id must be a thread id")
		}
		view.SideThreadID = req.SideThreadID
	}
	if len(req.SeenItemIDs) > deskMaxSeenIDs {
		return DeskView{}, fmt.Errorf("seen_item_ids holds at most %d items", deskMaxSeenIDs)
	}
	for _, id := range req.SeenItemIDs {
		if !deskItemIDRe.MatchString(id) {
			return DeskView{}, errors.New("seen_item_ids holds an id that is not one")
		}
	}
	return view, nil
}

// resolveDeskFile checks that raw names a file of the project, by the rule a
// terminal's folder passes (projectDir): inside the checkout or a linked
// worktree, after symbolic links. It returns the path under its worktree.
func (s *Server) resolveDeskFile(ctx context.Context, base, raw string) (rel, root string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > deskMaxPathBytes || hasControlChars(raw) {
		return "", "", errDeskBadPath
	}
	p := expandHome(raw)
	if !filepath.IsAbs(p) {
		if base = strings.TrimSpace(expandHome(base)); base == "" || !filepath.IsAbs(base) {
			base = s.repoRootPath()
		}
		if base == "" {
			return "", "", errDeskOutside
		}
		p = filepath.Join(base, p)
	}
	p = filepath.Clean(p)
	real, evalErr := filepath.EvalSymlinks(p)
	if evalErr != nil {
		// Say "no file" only inside the project: outside it, nobody learns what exists.
		if _, err := s.projectDir(ctx, filepath.Dir(p)); err != nil {
			return "", "", errDeskOutside
		}
		return "", "", errDeskNoFile
	}
	st, statErr := os.Stat(real)
	if statErr != nil {
		return "", "", errDeskNoFile
	}
	dir := real
	if !st.IsDir() {
		dir = filepath.Dir(real)
	}
	if _, err := s.projectDir(ctx, dir); err != nil {
		return "", "", errDeskOutside
	}
	find := func() (string, string) {
		bestCanon, bestPath := "", ""
		for _, wt := range s.discoverFSWorktrees(ctx) {
			canon := canonicalRepoPath(wt.Path)
			if canon != "" && isWithinDir(real, canon) && len(canon) > len(bestCanon) {
				bestCanon, bestPath = canon, wt.Path
			}
		}
		return bestCanon, bestPath
	}
	canon, path := find()
	if canon == "" && s.runner != nil && s.runner.worktreesCache != nil {
		s.runner.worktreesCache.Forget(s.repoRootPath()) // git can have made the worktree since
		canon, path = find()
	}
	if canon == "" {
		if rootCanon := canonicalRepoPath(s.repoRootPath()); rootCanon != "" && isWithinDir(real, rootCanon) {
			canon, path = rootCanon, s.repoRootPath()
		}
	}
	if canon == "" {
		return "", "", errDeskOutside
	}
	rel, relErr := filepath.Rel(canon, real)
	if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", errDeskOutside
	}
	return filepath.ToSlash(rel), path, nil
}

// buildDeskItem checks one request of an agent and makes the item of it.
func (s *Server) buildDeskItem(ctx context.Context, machine, threadID string, req DeskAddRequest, now time.Time) (DeskItem, error) {
	item := DeskItem{
		ID:      "dk-" + shortRandHex(4),
		Kind:    strings.TrimSpace(req.Kind),
		Note:    cleanDeskNote(s.runner.redactor.Redact(req.Note)),
		AddedAt: now.UTC().Format(time.RFC3339),
	}
	switch item.Kind {
	case "file":
		lines := strings.TrimSpace(req.Lines)
		if !validDeskLines(lines) {
			return DeskItem{}, deskRefuse("invalid_lines", "Name lines as 88 or 88-120.")
		}
		if !s.fleet.IsLocal(machine) {
			return DeskItem{}, errDeskOutside
		}
		base := ""
		if td, err := s.runner.ensureManagedThread(ctx, machine, threadID); err == nil {
			s.runner.mu.Lock()
			base = td.Worktree
			s.runner.mu.Unlock()
		}
		rel, root, err := s.resolveDeskFile(ctx, base, req.Path)
		if err != nil {
			return DeskItem{}, err
		}
		if lines != "" {
			full := joinDeskPath(root, rel)
			if st, err := os.Stat(full); err == nil && st.IsDir() {
				return DeskItem{}, deskRefuse("invalid_lines", "A folder has no lines. Name a file.")
			}
			if n, ok := countFileLines(full); ok && !deskLinesWithin(lines, n) {
				unit := "lines"
				if n == 1 {
					unit = "line"
				}
				return DeskItem{}, deskRefuse("invalid_lines", fmt.Sprintf("That file has %d %s.", n, unit))
			}
		}
		item.Path, item.Worktree, item.Lines = rel, root, lines
	case "port":
		if req.Port < 1 || req.Port > 65535 {
			return DeskItem{}, deskRefuse("invalid_port", "Name a port from 1 to 65535.")
		}
		urlPath := strings.TrimSpace(req.URLPath)
		if urlPath != "" && (!strings.HasPrefix(urlPath, "/") || len(urlPath) > deskMaxURLPathBytes || hasControlChars(urlPath)) {
			return DeskItem{}, deskRefuse("invalid_url_path", "Start the path after the port with /.")
		}
		for _, seg := range strings.Split(strings.SplitN(urlPath, "?", 2)[0], "/") {
			if seg == ".." {
				return DeskItem{}, deskRefuse("invalid_url_path", "Name the path without \"..\".")
			}
		}
		item.Port, item.URLPath = req.Port, urlPath
	case "commit":
		sha := strings.ToLower(strings.TrimSpace(req.SHA))
		if !deskSHARe.MatchString(sha) {
			return DeskItem{}, deskRefuse("invalid_sha", "Name a commit by 7 to 40 characters of its id.")
		}
		if s.fleet.IsLocal(machine) && !s.deskCommitExists(ctx, machine, threadID, sha) {
			return DeskItem{}, deskRefuse("no_commit", "This repository has no commit with that id.")
		}
		item.SHA = sha
	case "thread":
		tid := strings.TrimSpace(req.ThreadID)
		if !isSafeThreadID(tid) || tid == threadID {
			return DeskItem{}, deskRefuse("invalid_thread", "Name another thread of this machine.")
		}
		if _, err := s.runner.ensureManagedThread(ctx, machine, tid); err != nil {
			return DeskItem{}, deskRefuse("invalid_thread", "Name another thread of this machine.")
		}
		item.ThreadID = tid
	default:
		return DeskItem{}, deskRefuse("invalid_kind", "kind must be file, port, commit or thread.")
	}
	return item, nil
}

// deskCommitExists asks git whether the thread's repository has the commit.
func (s *Server) deskCommitExists(ctx context.Context, machine, threadID, sha string) bool {
	dir := ""
	if td, err := s.runner.ensureManagedThread(ctx, machine, threadID); err == nil {
		s.runner.mu.Lock()
		dir = strings.TrimSpace(expandHome(td.Worktree))
		s.runner.mu.Unlock()
	}
	if dir != "" {
		if _, err := s.projectDir(ctx, dir); err != nil {
			dir = ""
		}
	}
	if dir == "" {
		dir = s.repoRootPath()
	}
	if dir == "" {
		return false
	}
	gitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := runGit(gitCtx, dir, "cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// ---------- Routes ----------

// deskTarget reads the machine and the thread of a desk route and finds the
// thread whose desk it is. It has answered when ok is false.
func (s *Server) deskTarget(w http.ResponseWriter, r *http.Request) (machine, id, owner string, ok bool) {
	machine, id = r.PathValue("m"), r.PathValue("id")
	if !isSafeSlug(machine) || !isSafeThreadID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid thread target")
		return "", "", "", false
	}
	if !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return "", "", "", false
	}
	owner, err := s.runner.deskOwner(r.Context(), machine, id)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
		return "", "", "", false
	}
	return machine, id, owner, true
}

// deskItemsFor is what a thread sees of the desk: the owner all of it, a
// subagent what it put there.
func deskItemsFor(items []DeskItem, id, owner string) []DeskItem {
	if id == owner {
		return items
	}
	out := make([]DeskItem, 0, len(items))
	for _, it := range items {
		if it.FromThreadID == id {
			out = append(out, it)
		}
	}
	return out
}

func (s *Server) deskResponse(ctx context.Context, machine, id, owner string) (DeskResponse, error) {
	now := s.attention.now()
	items, err := s.runner.deskMutate(ctx, machine, owner, now, nil)
	if err != nil {
		return DeskResponse{}, err
	}
	person, view, presence := s.attention.readPresence(machine, id)
	res := DeskResponse{ThreadID: id, Person: person, Presence: presence, View: view, Items: deskItemsFor(items, id, owner)}
	for _, ap := range s.runner.approvalsForThread(machine, id) {
		if ap.Status != "pending" || ap.ThreadID != id || (ap.SubagentThreadID != "" && ap.SubagentThreadID != id) {
			continue // a worker's request is the worker's
		}
		req := DeskRequest{ID: ap.ID, Kind: ap.Kind, ToolName: ap.ToolName}
		if at, err := time.Parse(time.RFC3339, ap.CreatedAt); err == nil {
			req.AgeS = ageSeconds(now, at)
		}
		res.Requests = append(res.Requests, req)
	}
	res.Outcome, res.Handoff, res.Workers = s.runner.deskFamily(machine, id)
	for i, w := range res.Workers {
		// A worker with a request the person has not answered waits, whatever
		// its stored status says.
		for _, ap := range s.runner.approvalsForThread(machine, w.ThreadID) {
			if ap.Status == "pending" {
				res.Workers[i].Status = "needs_you"
				break
			}
		}
	}
	return res, nil
}

// deskFamily reads a thread's own outcome and line, and those of the
// subagents it started that are not marked done.
func (r *ThreadRunner) deskFamily(machine, id string) (outcome string, handoff *Handoff, workers []DeskWorker) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if sum, ok := r.summaryLocked(threadKey(machine, id)); ok {
		outcome, handoff = sum.Outcome, sum.Handoff
	}
	seen := map[string]bool{}
	add := func(k string, sum ThreadSummary) {
		if seen[k] || r.deleted[k] || sum.Machine != machine || sum.ParentThreadID != id || sum.ID == id || sum.Settled {
			return
		}
		seen[k] = true
		workers = append(workers, DeskWorker{ThreadID: sum.ID, Title: sum.Title, Status: sum.Status, Outcome: sum.Outcome, Handoff: sum.Handoff})
	}
	for k, td := range r.managed {
		if td != nil {
			add(k, td.ThreadSummary)
		}
	}
	for k, sum := range r.persistedIndex {
		add(k, sum)
	}
	slices.SortFunc(workers, func(a, b DeskWorker) int { return strings.Compare(a.ThreadID, b.ThreadID) })
	if len(workers) > deskMaxWorkers {
		workers = workers[:deskMaxWorkers]
	}
	return outcome, handoff, workers
}

func (s *Server) handleAttention(w http.ResponseWriter, r *http.Request) {
	machine := r.PathValue("m")
	if !isSafeSlug(machine) || !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req AttentionRequest
	if err := decodeJSON(w, r, &req, 16<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	inputAt, err := validateAttention(&req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.attention.beat(machine, req, inputAt)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleGetDesk(w http.ResponseWriter, r *http.Request) {
	machine, id, owner, ok := s.deskTarget(w, r)
	if !ok {
		return
	}
	res, err := s.deskResponse(r.Context(), machine, id, owner)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePutDesk(w http.ResponseWriter, r *http.Request) {
	machine, id, owner, ok := s.deskTarget(w, r)
	if !ok {
		return
	}
	var req DeskViewRequest
	if err := decodeJSON(w, r, &req, 128<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	view, err := validateDeskView(&req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.attention.setView(machine, req.ClientID, id, view)
	if len(req.SeenItemIDs) > 0 {
		now := s.attention.now()
		seenAt := now.UTC().Format(time.RFC3339)
		_, err := s.runner.deskMutate(r.Context(), machine, owner, now, func(items []DeskItem) []DeskItem {
			for i := range items {
				if !items[i].Seen && slices.Contains(req.SeenItemIDs, items[i].ID) {
					items[i].Seen, items[i].SeenAt = true, seenAt
				}
			}
			return items
		})
		if err != nil {
			writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
			return
		}
	}
	res, err := s.deskResponse(r.Context(), machine, id, owner)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleAddDeskItem(w http.ResponseWriter, r *http.Request) {
	machine, id, owner, ok := s.deskTarget(w, r)
	if !ok {
		return
	}
	var req DeskAddRequest
	if err := decodeJSON(w, r, &req, 16<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	now := s.attention.now()
	item, err := s.buildDeskItem(r.Context(), machine, id, req, now)
	if err != nil {
		var refusal *deskRefusal
		if errors.As(err, &refusal) {
			writeJSONErrorWithCode(w, http.StatusBadRequest, refusal.code, refusal.msg)
			return
		}
		writeJSONError(w, http.StatusBadRequest, "That cannot go on the desk.")
		return
	}
	if item.Kind == "thread" && item.ThreadID == owner {
		writeJSONErrorWithCode(w, http.StatusBadRequest, "invalid_thread", "Name another thread of this machine.")
		return
	}
	if id != owner {
		item.FromThreadID = id
	}
	evicted := []DeskItem{}
	items, err := s.runner.deskMutate(r.Context(), machine, owner, now, func(items []DeskItem) []DeskItem {
		var pushed []DeskItem
		items, pushed = placeDeskItem(items, item)
		evicted = append(evicted[:0], pushed...)
		return items
	})
	if err != nil {
		writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
		return
	}
	writeJSON(w, http.StatusCreated, DeskAddResponse{Item: item, Items: deskItemsFor(items, id, owner), Evicted: evicted})
}

func (s *Server) handleRemoveDeskItems(w http.ResponseWriter, r *http.Request) {
	machine, id, owner, ok := s.deskTarget(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	itemID, all := q.Get("id"), parseBoolParam(q.Get("all"))
	if !all && !deskItemIDRe.MatchString(itemID) {
		writeJSONError(w, http.StatusBadRequest, "Name the item with ?id=, or all of them with ?all=1.")
		return
	}
	// A subagent takes off only what it put there.
	mine := func(it DeskItem) bool { return id == owner || it.FromThreadID == id }
	found := all
	items, err := s.runner.deskMutate(r.Context(), machine, owner, s.attention.now(), func(items []DeskItem) []DeskItem {
		return slices.DeleteFunc(items, func(it DeskItem) bool {
			if !mine(it) || (!all && it.ID != itemID) {
				return false
			}
			found = true
			return true
		})
	})
	if err != nil {
		writeJSONError(w, http.StatusNotFound, errThreadNotFound.Error())
		return
	}
	if !found {
		writeJSONErrorWithCode(w, http.StatusNotFound, "no_item", "No such item on this thread's desk.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": deskItemsFor(items, id, owner)})
}
