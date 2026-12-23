package workspace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	threadStoreVersion  = 1
	maxPersistedThreads = 200
	threadIndexFilename = "index.json"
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
type ThreadStore struct {
	dir string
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
		if json.Unmarshal(raw, &idx) == nil {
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
	if err := json.Unmarshal(raw, &rec); err != nil {
		return persistedThreadRecord{}, false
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

// SaveThread atomically writes one thread file with mode 0600.
func (s *ThreadStore) SaveThread(rec persistedThreadRecord) error {
	p, err := s.threadPath(rec.Detail.ID)
	if err != nil {
		return err
	}
	rec.Version = threadStoreVersion
	rec.Detail = normalizeThreadDetail(rec.Detail)
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return writeAtomicFile0600(s.dir, p, data)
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
	data, err := json.Marshal(idx)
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

func writeAtomicFile0600(dir, dst string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".tmp-%s-%s", filepath.Base(dst), shortRandHex(6)))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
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
		if turn.Approval != nil && turn.Approval.Status == "pending" {
			turn.Approval = nil
		}
		endCompactionStep(runningCompactionStep(turn), CompactionStopped, -1, "")
		if turn.Streaming {
			turn.Streaming = false
			if strings.TrimSpace(turn.AssistantMD) == "" && strings.TrimSpace(turn.SystemNote) == "" {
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
