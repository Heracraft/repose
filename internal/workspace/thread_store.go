package workspace

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/heracraft/repose/internal/keepjson"
)

const (
	threadStoreVersion = 1
	// Delegated subagents outnumber the threads a person starts, so each kind
	// has its own cap and neither pushes the other out (DECISIONS I-2807). A
	// thread file averages 0.9 MB, so a full store takes about 1.1 GB.
	maxPersistedUserThreads     = 1000
	maxPersistedSubagentThreads = 200
	maxPersistedThreads         = maxPersistedUserThreads
	threadIndexFilename         = "index.json"
)

// providerSession binds a Workspace thread to a provider CLI's native session
// identifier along with the completed turn count at which that session was last
// synchronized. If another provider runs turns in between, TurnCount no longer
// matches and Workspace starts a fresh session with prior-turn context instead
// of resuming stale provider state.
type providerSession struct {
	SessionID       string `json:"session_id"`
	TurnCount       int    `json:"turn_count"`
	SurfaceHintSent bool   `json:"surface_hint_sent,omitempty"`
}

type persistedThreadRecord struct {
	Version             int                           `json:"version"`
	Detail              ThreadDetail                  `json:"detail"`
	ProviderSessions    map[AgentKind]providerSession `json:"provider_sessions,omitempty"`
	ForkNext            bool                          `json:"fork_next,omitempty"`
	PendingPriorContext string                        `json:"pending_prior_context,omitempty"`
	SkipPriorContext    bool                          `json:"skip_prior_context,omitempty"`
	WithdrawnMessage    AgentKind                     `json:"withdrawn_message,omitempty"`
	TitleManual         bool                          `json:"title_manual,omitempty"`
}

type persistedThreadIndex struct {
	Version int             `json:"version"`
	Threads []ThreadSummary `json:"threads"`
}

// DefaultWorkspaceThreadsDir returns ~/.repose/workspace-threads when a home
// directory is available, or empty string otherwise.
func DefaultWorkspaceThreadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".repose", "workspace-threads")
}

// ThreadStore persists Workspace-owned threads inside the guest using a small
// summary index (index.json) plus one atomic 0600 JSON file per thread
// (<thread-id>.json). This keeps sidebar loads O(1) without rewriting large
// thread bodies on unrelated mutations or growing an unbounded event log.
//
// Each file keeps the fields of a newer daemon that this one does not know, so
// going back a version loses nothing (DECISIONS I-2705).
type ThreadStore struct {
	dir string

	mu    sync.Mutex
	extra map[string]*keepjson.Extra // by file name, only where there is any
}

func (s *ThreadStore) decode(path string, raw []byte, v any) error {
	extra, err := keepjson.Decode(raw, v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if extra == nil {
		delete(s.extra, filepath.Base(path))
		return nil
	}
	if s.extra == nil {
		s.extra = map[string]*keepjson.Extra{}
	}
	s.extra[filepath.Base(path)] = extra
	return nil
}

func (s *ThreadStore) encode(path string, v any) ([]byte, error) {
	s.mu.Lock()
	extra := s.extra[filepath.Base(path)]
	s.mu.Unlock()
	return keepjson.Encode(v, extra)
}

func NewThreadStore(dir string) *ThreadStore {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	return &ThreadStore{dir: dir}
}

func (s *ThreadStore) threadPath(id string) (string, error) {
	if s == nil || s.dir == "" {
		return "", fmt.Errorf("thread store disabled")
	}
	if !isSafeThreadID(id) || id == "index" {
		return "", fmt.Errorf("invalid thread id %q", id)
	}
	return filepath.Join(s.dir, id+".json"), nil
}

func (s *ThreadStore) indexPath() string {
	return filepath.Join(s.dir, threadIndexFilename)
}

// LoadIndex reads index.json and reconciles any crashed active statuses back to
// idle. If index.json is missing or corrupt while per-thread files exist, it
// rebuilds the index from disk.
func (s *ThreadStore) LoadIndex(localMachine string) []ThreadSummary {
	if s == nil || s.dir == "" {
		return nil
	}
	raw, err := os.ReadFile(s.indexPath())
	if err == nil && len(bytes.TrimSpace(raw)) > 0 {
		var idx persistedThreadIndex
		if s.decode(s.indexPath(), raw, &idx) == nil {
			out := make([]ThreadSummary, 0, len(idx.Threads))
			seen := make(map[string]bool, len(idx.Threads))
			dirty := false
			for _, sum := range idx.Threads {
				if !isSafeThreadID(sum.ID) || seen[sum.ID] {
					dirty = true
					continue
				}
				seen[sum.ID] = true
				if localMachine != "" && sum.Machine != localMachine {
					sum.Machine = localMachine
					dirty = true
				}
				if reconcilePersistedSummary(&sum) {
					dirty = true
				}
				if sum.CreatedAt == "" {
					// Index entries from before created_at keep the place they had.
					sum.CreatedAt = sum.UpdatedAt
					dirty = true
				}
				out = append(out, sum)
			}
			// Reconcile any per-thread files created after the last index write
			// (e.g. crash between SaveThread and SaveIndex) so threads never vanish.
			if entries, rerr := os.ReadDir(s.dir); rerr == nil {
				for _, ent := range entries {
					if ent.IsDir() {
						continue
					}
					name := ent.Name()
					if !strings.HasSuffix(name, ".json") || name == threadIndexFilename || strings.HasPrefix(name, ".") {
						continue
					}
					id := strings.TrimSuffix(name, ".json")
					if !isSafeThreadID(id) || seen[id] {
						continue
					}
					rec, ok := s.LoadThread(id, localMachine)
					if !ok {
						continue
					}
					seen[id] = true
					out = append(out, rec.Detail.ThreadSummary)
					dirty = true
				}
			}
			if dirty {
				_ = s.SaveIndex(out)
			}
			return out
		}
	}

	// Missing or unreadable index: rebuild from per-thread files if any exist.
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	out := make([]ThreadSummary, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !strings.HasSuffix(name, ".json") || name == threadIndexFilename || strings.HasPrefix(name, ".") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		rec, ok := s.LoadThread(id, localMachine)
		if !ok {
			continue
		}
		out = append(out, rec.Detail.ThreadSummary)
	}
	if len(out) > 0 {
		_ = s.SaveIndex(out)
	}
	return out
}

// compactingThreadIDs lists the threads the index holds as compacting. Read it
// before LoadIndex, which sets them back to idle.
func (s *ThreadStore) compactingThreadIDs() []string {
	raw, err := os.ReadFile(s.indexPath())
	if err != nil {
		return nil
	}
	var idx persistedThreadIndex
	if json.Unmarshal(raw, &idx) != nil {
		return nil
	}
	var ids []string
	for _, sum := range idx.Threads {
		if sum.Status == "working" && sum.StatusLine == compactionStatusLine && isSafeThreadID(sum.ID) {
			ids = append(ids, sum.ID)
		}
	}
	return ids
}

// runningThreadIDs lists the threads whose turn the last exit cut. It reads
// the index as that exit left it, so it runs before LoadIndex settles them.
func (s *ThreadStore) runningThreadIDs() []string {
	raw, err := os.ReadFile(s.indexPath())
	if err != nil {
		return nil
	}
	var idx persistedThreadIndex
	if json.Unmarshal(raw, &idx) != nil {
		return nil
	}
	var ids []string
	for _, sum := range idx.Threads {
		if (sum.Status == "working" || sum.Status == "needs_you") && isSafeThreadID(sum.ID) {
			ids = append(ids, sum.ID)
		}
	}
	return ids
}

// streamingTurns says of each turn on disk whether it was running, as the file
// has it. ok is false when there is no such thread.
func (s *ThreadStore) streamingTurns(id string) (streaming map[string]bool, ok bool) {
	p, err := s.threadPath(id)
	if err != nil {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	var rec struct {
		Detail struct {
			Turns []struct {
				ID        string `json:"id"`
				Streaming bool   `json:"streaming"`
			} `json:"turns"`
		} `json:"detail"`
	}
	if err != nil || json.Unmarshal(raw, &rec) != nil {
		return nil, false
	}
	streaming = make(map[string]bool, len(rec.Detail.Turns))
	for _, t := range rec.Detail.Turns {
		streaming[t.ID] = t.Streaming
	}
	return streaming, true
}

// LoadThread loads and crash-reconciles one persisted thread file.
func (s *ThreadStore) LoadThread(id, localMachine string) (persistedThreadRecord, bool) {
	p, err := s.threadPath(id)
	if err != nil {
		return persistedThreadRecord{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return persistedThreadRecord{}, false
	}
	var rec persistedThreadRecord
	if !s.decodeBig(p, raw, &rec) {
		rec = persistedThreadRecord{}
		if err := s.decode(p, raw, &rec); err != nil {
			return persistedThreadRecord{}, false
		}
	}
	if rec.Detail.ID == "" {
		rec.Detail.ID = id
	}
	if localMachine != "" {
		rec.Detail.Machine = localMachine
	}
	reconcilePersistedDetail(&rec.Detail)
	rec.Detail = normalizeThreadDetail(rec.Detail)
	return rec, true
}

// readThread returns a thread's file as it is.
func (s *ThreadStore) readThread(id string) ([]byte, bool) {
	p, err := s.threadPath(id)
	if err != nil {
		return nil, false
	}
	raw, err := os.ReadFile(p)
	return raw, err == nil
}

// bigThread is the file size from which a thread's turns are read side by side.
const bigThread = 4 << 20

// decodeBig reads the turns of a big file on all processors. It leaves a file
// with a field that this daemon does not know to decode, which keeps the field.
func (s *ThreadStore) decodeBig(path string, raw []byte, rec *persistedThreadRecord) bool {
	if len(raw) < bigThread {
		return false
	}
	rest, turns, ok := splitTurns(raw)
	if !ok {
		return false
	}
	strict := func(raw []byte, v any) bool {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		return d.Decode(v) == nil
	}
	if !strict(rest, rec) {
		return false
	}
	rec.Detail.Turns = make([]Turn, len(turns))
	var bad atomic.Bool
	inParallel(len(turns), func(i int) {
		if !strict(turns[i], &rec.Detail.Turns[i]) {
			bad.Store(true)
		}
	})
	if bad.Load() {
		return false
	}
	s.mu.Lock()
	delete(s.extra, filepath.Base(path))
	s.mu.Unlock()
	return true
}

// mayHold reports whether the thread's file has needle in it, in any case.
// Most threads do not match a search, and this is 8 times faster than
// decoding and scrubbing them. An unreadable file counts as a yes.
func (s *ThreadStore) mayHold(id, needle string) bool {
	p, err := s.threadPath(id)
	if err != nil {
		return true
	}
	raw, err := os.ReadFile(p)
	return err != nil || bytes.Contains(bytes.ToLower(raw), []byte(needle))
}

// SaveThread atomically writes one thread file with mode 0600.
func (s *ThreadStore) SaveThread(rec persistedThreadRecord) error {
	p, err := s.threadPath(rec.Detail.ID)
	if err != nil {
		return err
	}
	rec.Version = threadStoreVersion
	rec.Detail = normalizeThreadDetail(rec.Detail)
	data, err := s.encode(p, rec)
	if err != nil {
		return err
	}
	return writeAtomicFile0600(s.dir, p, data)
}

// saveScrubbed is SaveThread for a thread whose turns are scrubbed and shaped. It
// encodes the turns side by side and writes the same bytes.
func (s *ThreadStore) saveScrubbed(rec persistedThreadRecord) error {
	p, err := s.threadPath(rec.Detail.ID)
	if err != nil {
		return err
	}
	rec.Version = threadStoreVersion
	s.mu.Lock()
	extra := s.extra[filepath.Base(p)]
	s.mu.Unlock()
	if extra != nil {
		data, err := keepjson.Encode(rec, extra)
		if err != nil {
			return err
		}
		return writeAtomicFile0600(s.dir, p, data)
	}
	turns := rec.Detail.Turns
	rec.Detail.Turns = []Turn{}
	rest, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	at := bytes.Index(rest, []byte(`"turns":[]`))
	if at < 0 {
		return fmt.Errorf("thread %s has no turns field", rec.Detail.ID)
	}
	if len(turns) == 0 {
		return writeAtomicFile0600(s.dir, p, rest)
	}
	at += len(`"turns":[`)
	parts := make([][]byte, len(turns)*2+1)
	parts[0], parts[len(parts)-1] = rest[:at], rest[at:]
	errs := make([]error, len(turns))
	inParallel(len(turns), func(i int) {
		parts[2*i+1], errs[i] = json.Marshal(turns[i])
		if i > 0 {
			parts[2*i] = []byte{','}
		}
	})
	if err := errors.Join(errs...); err != nil {
		return err
	}
	return writeAtomicFile0600(s.dir, p, parts...)
}

// SaveIndex atomically writes index.json with mode 0600.
func (s *ThreadStore) SaveIndex(summaries []ThreadSummary) error {
	if s == nil || s.dir == "" {
		return nil
	}
	sorted := make([]ThreadSummary, len(summaries))
	copy(sorted, summaries)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].UpdatedAt != sorted[j].UpdatedAt {
			return sorted[i].UpdatedAt > sorted[j].UpdatedAt
		}
		return sorted[i].ID < sorted[j].ID
	})
	idx := persistedThreadIndex{
		Version: threadStoreVersion,
		Threads: sorted,
	}
	data, err := s.encode(s.indexPath(), idx)
	if err != nil {
		return err
	}
	return writeAtomicFile0600(s.dir, s.indexPath(), data)
}

// DeleteThread removes the per-thread JSON file if present.
func (s *ThreadStore) DeleteThread(id string) {
	p, err := s.threadPath(id)
	if err != nil {
		return
	}
	_ = os.Remove(p)
	_ = os.Remove(s.lightPath(id))
	s.mu.Lock()
	delete(s.extra, filepath.Base(p))
	s.mu.Unlock()
}

// lightPath is where a big thread's light view is kept. It is a folder of its
// own, which no reader of the thread files looks into.
func (s *ThreadStore) lightPath(id string) string {
	return filepath.Join(s.dir, "light", id+".bin")
}

// threadStamp says which version of a thread's file is on disk.
func (s *ThreadStore) threadStamp(id string) (size, mtime int64, ok bool) {
	p, err := s.threadPath(id)
	if err != nil {
		return 0, 0, false
	}
	st, err := os.Stat(p)
	if err != nil {
		return 0, 0, false
	}
	return st.Size(), st.ModTime().UnixNano(), true
}

func (s *ThreadStore) lightIsGood(id string) bool {
	f, _, _, ok := s.openLight(id)
	if ok {
		_ = f.Close()
	}
	return ok
}

// openLight opens a thread's side file if it was made from the thread file that
// is on disk now. base is where its first turn starts.
func (s *ThreadStore) openLight(id string) (f *os.File, head lightFileHead, base int64, ok bool) {
	size, mtime, found := s.threadStamp(id)
	if !found {
		return nil, head, 0, false
	}
	f, err := os.Open(s.lightPath(id))
	if err != nil {
		return nil, head, 0, false
	}
	var n [4]byte
	if _, err = io.ReadFull(f, n[:]); err == nil {
		st, serr := f.Stat()
		l := int64(binary.BigEndian.Uint32(n[:]))
		if serr == nil && l <= st.Size() {
			raw := make([]byte, l)
			if _, err = io.ReadFull(f, raw); err == nil && json.Unmarshal(raw, &head) == nil &&
				head.Version == lightFileVersion && head.Size == size && head.ModTime == mtime {
				return f, head, 4 + l, true
			}
		}
	}
	_ = f.Close()
	return nil, head, 0, false
}

func (s *ThreadStore) saveLight(id string, size, mtime int64, thread ThreadDetail, views []*turnView) {
	thread.PendingApprovals = nil
	head := lightFileHead{Version: lightFileVersion, Size: size, ModTime: mtime, Thread: thread, Turns: make([]lightFileTurn, len(views))}
	for i, v := range views {
		if v.src.Streaming || slices.ContainsFunc(v.src.Steps, stepRuns) || slices.ContainsFunc(turnApprovalList(v.src), approvalPends) {
			return // the thread file is mended when it is read; this copy would not be
		}
		head.Turns[i] = lightFileTurn{ID: v.src.ID, CreatedAt: v.src.CreatedAt, Len: len(v.light), Left: v.left, Sum: v.sum[:]}
	}
	if raw, err := encodeLightFile(head, views); err == nil {
		_ = writeAtomicFile0600(filepath.Dir(s.lightPath(id)), s.lightPath(id), raw)
	}
}

// sweepLight removes side files whose thread is gone: a daemon from before them
// deletes only the thread.
func (s *ThreadStore) sweepLight() {
	dir := filepath.Join(s.dir, "light")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		id := strings.TrimSuffix(e.Name(), ".bin")
		if _, _, ok := s.threadStamp(id); !ok {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

type threadAttachmentScan struct {
	Detail struct {
		Turns []struct {
			Attachments []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		} `json:"turns"`
		Queue []struct {
			Attachments []struct {
				ID string `json:"id"`
			} `json:"attachments"`
		} `json:"queue"`
	} `json:"detail"`
}

// openCodeSessionIDs lists the OpenCode session of each saved thread.
func (s *ThreadStore) openCodeSessionIDs() []string {
	if s == nil || s.dir == "" {
		return nil
	}
	files, _ := filepath.Glob(filepath.Join(s.dir, "*.json"))
	var ids []string
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil || !bytes.Contains(raw, []byte(`"ses_`)) {
			continue
		}
		var rec struct {
			ProviderSessions map[AgentKind]providerSession `json:"provider_sessions"`
		}
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		if id := rec.ProviderSessions[AgentOpenCode].SessionID; isSafeSessionID(id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// CollectReferencedAttachmentIDs scans persisted per-thread JSON files on disk
// and returns all attachment IDs referenced in turns or queued messages,
// skipping any thread IDs listed in skipIDs.
func (s *ThreadStore) CollectReferencedAttachmentIDs(skipIDs map[string]bool) map[string]struct{} {
	out := make(map[string]struct{})
	if s == nil || s.dir == "" {
		return out
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return out
	}
	for _, ent := range entries {
		if !ent.Type().IsRegular() {
			continue
		}
		name := ent.Name()
		if !strings.HasSuffix(name, ".json") || name == threadIndexFilename || strings.HasPrefix(name, ".") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !isSafeThreadID(id) || skipIDs[id] {
			continue
		}
		f, oerr := os.OpenFile(filepath.Join(s.dir, name), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if oerr != nil {
			continue
		}
		st, serr := f.Stat()
		if serr != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			_ = f.Close()
			continue
		}
		var scan threadAttachmentScan
		derr := json.NewDecoder(f).Decode(&scan)
		_ = f.Close()
		if derr != nil {
			continue
		}
		for _, turn := range scan.Detail.Turns {
			for _, att := range turn.Attachments {
				if aid := strings.TrimSpace(att.ID); aid != "" {
					out[aid] = struct{}{}
				}
			}
		}
		for _, qm := range scan.Detail.Queue {
			for _, att := range qm.Attachments {
				if aid := strings.TrimSpace(att.ID); aid != "" {
					out[aid] = struct{}{}
				}
			}
		}
	}
	return out
}

func writeAtomicFile0600(dir, dst string, data ...[]byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".tmp-%s-%s", filepath.Base(dst), shortRandHex(6)))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	for _, part := range data {
		if _, err := f.Write(part); err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func reconcilePersistedSummary(sum *ThreadSummary) bool {
	changed := false
	if sum.Status == "working" || sum.Status == "needs_you" {
		sum.Status = "idle"
		sum.StatusLine = ""
		changed = true
	}
	if sum.WaitingBackground {
		sum.WaitingBackground = false
		changed = true
	}
	wantBucket := BucketReady
	if sum.Settled {
		wantBucket = BucketSettled
	}
	if sum.Bucket != wantBucket {
		sum.Bucket = wantBucket
		changed = true
	}
	return changed
}

func reconcilePersistedDetail(td *ThreadDetail) {
	reconcilePersistedSummary(&td.ThreadSummary)
	td.PendingApprovals = []PendingApproval{}
	for i := range td.Turns {
		turn := &td.Turns[i]
		reconcilePendingTurnApprovals(turn)
		endCompactionStep(runningCompactionStep(turn), CompactionStopped, -1, "")
		if turn.Streaming {
			turn.Streaming = false
			if strings.TrimSpace(turn.SystemNote) == "" { // with text in it too: a cut answer looks like a whole one
				turn.SystemNote = "Interrupted when workspace restarted."
			}
		}
		reconcilePersistedSteps(turn.Steps)
	}
}

func reconcilePersistedSteps(steps []ToolStep) {
	for i := range steps {
		if steps[i].Status == "running" {
			steps[i].Status = "error"
		}
		if len(steps[i].Substeps) > 0 {
			reconcilePersistedSteps(steps[i].Substeps)
		}
	}
}

func cloneProviderSessions(src map[AgentKind]providerSession) map[AgentKind]providerSession {
	if len(src) == 0 {
		return nil
	}
	out := make(map[AgentKind]providerSession, len(src))
	for k, v := range src {
		if v.SessionID != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func agentSupportsNativeFork(agent AgentKind) bool {
	switch agent {
	case AgentClaude, AgentCodex, AgentOpenCode, AgentPi:
		return true
	default:
		return false
	}
}

// accountsFilename starts with a dot, which keeps it out of the thread files.
const accountsFilename = ".accounts.json"

type persistedAccount struct {
	Windows []UsageWindow `json:"windows"`
	SaidAt  time.Time     `json:"said_at"`
	Extra   bool          `json:"extra,omitempty"`
}

// SaveAccounts keeps what each account last said about its usage.
func (s *ThreadStore) SaveAccounts(accounts map[string]accountReport) error {
	doc := make(map[string]persistedAccount, len(accounts))
	for name, a := range accounts {
		doc[name] = persistedAccount{Windows: a.windows, SaidAt: a.at, Extra: a.extra}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	path := filepath.Join(s.dir, accountsFilename)
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (s *ThreadStore) LoadAccounts() map[string]accountReport {
	out := make(map[string]accountReport)
	raw, err := os.ReadFile(filepath.Join(s.dir, accountsFilename))
	if err != nil {
		return out
	}
	var doc map[string]persistedAccount
	if json.Unmarshal(raw, &doc) != nil {
		return out
	}
	for name, a := range doc {
		out[name] = accountReport{windows: a.Windows, at: a.SaidAt, extra: a.Extra}
	}
	return out
}
