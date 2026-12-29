package desktopd

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	bolt "go.etcd.io/bbolt"
	bolterrors "go.etcd.io/bbolt/errors"

	"github.com/heracraft/repose/internal/obs"
	"github.com/heracraft/repose/internal/workspace"
)

const (
	archiveDefaultMaxBytes        = 250 << 20 // 250 MiB soft budget for stored compressed blobs
	archiveDefaultMaxThreads      = 4000
	archiveDefaultSettledTTL      = 90 * 24 * time.Hour
	archiveMaxTurns               = 80
	archiveMaxTextBytes           = 32 << 10
	archiveMaxStepOutputBytes     = 32 << 10
	archiveMaxStepsPerTurn        = 60
	archiveMaxTrigramsPerThread   = 12000
	archiveWriterQueueCap         = 128
	archivePruneEveryWrites       = 32
	archiveMaxPassiveCaptureBytes = 8 << 20 // 8 MiB cap for passive response tee
	archiveBoltOpenTimeout        = 2 * time.Second
)

var (
	bucketArchiveMeta           = []byte("meta")
	bucketArchiveBlobs          = []byte("blobs")
	bucketArchiveTrigrams       = []byte("trigrams")
	bucketArchiveThreadTrigrams = []byte("thread_trigrams")
)

type archiveConfig struct {
	MaxBytes   int64
	MaxThreads int
	SettledTTL time.Duration
}

type archiveMeta struct {
	Machine     string `json:"machine"`
	ThreadID    string `json:"thread_id"`
	UpdatedAt   string `json:"updated_at"`
	UpdatedAtMs int64  `json:"updated_at_ms"`
	IndexedAtMs int64  `json:"indexed_at_ms"`
	Settled     bool   `json:"settled"`
	StoredBytes int    `json:"stored_bytes"`
}

type archiveOpKind int

const (
	archiveOpPut archiveOpKind = iota + 1
	archiveOpDelete
	archiveOpReconcile
	archiveOpPruneMachines
	archiveOpClear
	archiveOpFlush
)

type archiveOp struct {
	kind      archiveOpKind
	machine   string
	threadID  string
	detail    workspace.ThreadDetail
	liveIDs   map[string]struct{}
	validSlug map[string]struct{}
	done      chan error
}

// DefaultArchivePath returns $XDG_STATE_HOME/repose/thread-archive.db when
// XDG_STATE_HOME is absolute, else ~/.local/state/repose/thread-archive.db
// (matching internal/workspace/attachments.go and apps/desktop/src/main/diagLog.ts).
func DefaultArchivePath() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "repose", "thread-archive.db")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".local", "state", "repose", "thread-archive.db")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("repose-thread-archive-%d.db", os.Getuid()))
}

// threadArchive is a pure-Go bbolt + trigram local mirror of workspace threads
// for offline, stopped, and resting full-text search and 0 ms read-only viewing
// (DECISIONS I-2766). All text stays strictly on the user's laptop under 0600
// permissions and is wiped on Logout.
type threadArchive struct {
	path string
	cfg  archiveConfig
	log  *slog.Logger

	mu     sync.RWMutex
	db     *bolt.DB
	closed bool

	ops    chan archiveOp
	wg     sync.WaitGroup
	writes int
}

func openThreadArchive(path string, cfg archiveConfig, log *slog.Logger) (*threadArchive, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultArchivePath()
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = archiveDefaultMaxBytes
	}
	if cfg.MaxThreads <= 0 {
		cfg.MaxThreads = archiveDefaultMaxThreads
	}
	if cfg.SettledTTL <= 0 {
		cfg.SettledTTL = archiveDefaultSettledTTL
	}
	if log == nil {
		log = obs.Nop(obs.ComponentCLI)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create archive dir: %w", err)
	}
	db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: archiveBoltOpenTimeout})
	if err != nil {
		return nil, fmt.Errorf("open thread archive: %w", err)
	}
	if err := ensureArchiveBuckets(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	a := &threadArchive{
		path: path,
		cfg:  cfg,
		log:  log.With("component", "desktopd.archive"),
		db:   db,
		ops:  make(chan archiveOp, archiveWriterQueueCap),
	}
	a.wg.Add(1)
	go a.writerLoop()
	return a, nil
}

func ensureArchiveBuckets(db *bolt.DB) error {
	return db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{
			bucketArchiveMeta,
			bucketArchiveBlobs,
			bucketArchiveTrigrams,
			bucketArchiveThreadTrigrams,
		} {
			if _, err := tx.CreateBucketIfNotExists(b); err != nil {
				return fmt.Errorf("init archive bucket %s: %w", string(b), err)
			}
		}
		return nil
	})
}

func archiveKey(machine, threadID string) string {
	return machine + "\x00" + threadID
}

func splitArchiveKey(key string) (machine, threadID string, ok bool) {
	idx := strings.IndexByte(key, 0)
	if idx <= 0 || idx+1 >= len(key) {
		return "", "", false
	}
	return key[:idx], key[idx+1:], true
}

func (a *threadArchive) writerLoop() {
	defer a.wg.Done()
	for op := range a.ops {
		var err error
		switch op.kind {
		case archiveOpPut:
			err = a.putSync(op.machine, op.detail)
		case archiveOpDelete:
			err = a.deleteSync(op.machine, op.threadID)
		case archiveOpReconcile:
			err = a.reconcileSync(op.machine, op.liveIDs)
		case archiveOpPruneMachines:
			err = a.pruneMachinesSync(op.validSlug)
		case archiveOpClear:
			err = a.clearSync()
		case archiveOpFlush:
			err = nil
		}
		if err != nil && op.done == nil {
			a.log.Warn("archive write failed", "event", "archive_write_failed", "op", op.kind, "err", err)
		}
		if op.done != nil {
			op.done <- err
		}
	}
}

func (a *threadArchive) enqueue(op archiveOp) {
	if a == nil {
		return
	}
	a.mu.RLock()
	closed := a.closed
	a.mu.RUnlock()
	if closed {
		if op.done != nil {
			op.done <- errors.New("thread archive closed")
		}
		return
	}
	if op.done != nil {
		a.ops <- op
		return
	}
	select {
	case a.ops <- op:
	default:
		// Drop non-blocking background write if saturated so proxy latency is never blocked.
		a.log.Warn("archive writer queue full", "event", "archive_queue_dropped", "op", op.kind)
	}
}

// EnqueuePut asynchronously indexes a full ThreadDetail without blocking callers.
func (a *threadArchive) EnqueuePut(machine string, detail workspace.ThreadDetail) {
	if a == nil || strings.TrimSpace(machine) == "" || strings.TrimSpace(detail.ID) == "" {
		return
	}
	if strings.HasPrefix(detail.ID, "opt-thr-") {
		return
	}
	detail.Machine = machine
	a.enqueue(archiveOp{kind: archiveOpPut, machine: machine, detail: detail})
}

// Put synchronously writes a ThreadDetail (used by tests and synchronous flushes).
func (a *threadArchive) Put(machine string, detail workspace.ThreadDetail) error {
	if a == nil || strings.TrimSpace(machine) == "" || strings.TrimSpace(detail.ID) == "" {
		return nil
	}
	detail.Machine = machine
	done := make(chan error, 1)
	a.enqueue(archiveOp{kind: archiveOpPut, machine: machine, detail: detail, done: done})
	return <-done
}

func (a *threadArchive) EnqueueDelete(machine, threadID string) {
	if a == nil || machine == "" || threadID == "" {
		return
	}
	a.enqueue(archiveOp{kind: archiveOpDelete, machine: machine, threadID: threadID})
}

func (a *threadArchive) EnqueueReconcile(machine string, liveIDs map[string]struct{}) {
	if a == nil || machine == "" {
		return
	}
	cp := make(map[string]struct{}, len(liveIDs))
	for id := range liveIDs {
		cp[id] = struct{}{}
	}
	a.enqueue(archiveOp{kind: archiveOpReconcile, machine: machine, liveIDs: cp})
}

func (a *threadArchive) EnqueuePruneMachines(validSlugs map[string]struct{}) {
	if a == nil || len(validSlugs) == 0 {
		return
	}
	cp := make(map[string]struct{}, len(validSlugs))
	for slug := range validSlugs {
		cp[slug] = struct{}{}
	}
	a.enqueue(archiveOp{kind: archiveOpPruneMachines, validSlug: cp})
}

// Clear wipes every archived thread and trigram posting synchronously (called on Logout).
func (a *threadArchive) Clear() error {
	if a == nil {
		return nil
	}
	done := make(chan error, 1)
	a.enqueue(archiveOp{kind: archiveOpClear, done: done})
	return <-done
}

// Flush waits until all previously queued archive operations complete.
func (a *threadArchive) Flush(ctx context.Context) error {
	if a == nil {
		return nil
	}
	done := make(chan error, 1)
	a.enqueue(archiveOp{kind: archiveOpFlush, done: done})
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (a *threadArchive) Close() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.closed = true
	close(a.ops)
	a.mu.Unlock()

	a.wg.Wait()

	a.mu.Lock()
	if a.db != nil {
		_ = a.db.Close()
		a.db = nil
	}
	a.mu.Unlock()
}

// ---------- Compaction & Trigram Indexing ----------

func clipUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func compactStepForArchive(st workspace.ToolStep) workspace.ToolStep {
	out := st
	out.Detail = clipUTF8(st.Detail, archiveMaxStepOutputBytes)
	out.Output = clipUTF8(st.Output, archiveMaxStepOutputBytes)
	out.OldString = clipUTF8(st.OldString, 8<<10)
	out.NewString = clipUTF8(st.NewString, 8<<10)
	if len(st.Substeps) > 0 {
		limit := min(len(st.Substeps), 20)
		out.Substeps = make([]workspace.ToolStep, limit)
		for i := 0; i < limit; i++ {
			out.Substeps[i] = compactStepForArchive(st.Substeps[i])
		}
	}
	return out
}

func compactAttachmentForArchive(att workspace.AttachmentRef) workspace.AttachmentRef {
	out := att
	if strings.HasPrefix(out.PreviewURL, "data:") || strings.HasPrefix(out.PreviewURL, "blob:") {
		out.PreviewURL = ""
	}
	if strings.HasPrefix(out.URL, "data:") || strings.HasPrefix(out.URL, "blob:") {
		out.URL = ""
	}
	return out
}

func compactDetailForArchive(detail workspace.ThreadDetail) workspace.ThreadDetail {
	out := detail
	if out.Status == "working" {
		out.Status = "idle"
	}
	if out.Bucket == workspace.BucketActive {
		if out.Settled {
			out.Bucket = workspace.BucketSettled
		} else {
			out.Bucket = workspace.BucketReady
		}
	}
	out.StatusLine = ""
	out.WaitingBackground = false
	out.Queue = nil
	out.PendingApprovals = nil

	turns := detail.Turns
	if len(turns) > archiveMaxTurns {
		turns = turns[len(turns)-archiveMaxTurns:]
	}
	out.Turns = make([]workspace.Turn, len(turns))
	for i, t := range turns {
		ct := t
		ct.Streaming = false
		ct.Prompt = clipUTF8(t.Prompt, archiveMaxTextBytes)
		ct.AssistantMD = clipUTF8(t.AssistantMD, archiveMaxTextBytes)
		if len(t.Steps) > 0 {
			stepLimit := min(len(t.Steps), archiveMaxStepsPerTurn)
			ct.Steps = make([]workspace.ToolStep, stepLimit)
			for j := 0; j < stepLimit; j++ {
				ct.Steps[j] = compactStepForArchive(t.Steps[j])
			}
		}
		if len(t.Blocks) > 0 {
			blockLimit := min(len(t.Blocks), 80)
			ct.Blocks = make([]workspace.TurnBlock, blockLimit)
			for j := 0; j < blockLimit; j++ {
				b := t.Blocks[j]
				if b.Kind == "text" && b.Text != "" {
					b.Text = clipUTF8(b.Text, archiveMaxTextBytes)
				}
				ct.Blocks[j] = b
			}
		}
		if len(t.Attachments) > 0 {
			ct.Attachments = make([]workspace.AttachmentRef, len(t.Attachments))
			for j, att := range t.Attachments {
				ct.Attachments[j] = compactAttachmentForArchive(att)
			}
		}
		out.Turns[i] = ct
	}
	return out
}

func addTextTrigrams(text string, set map[string]struct{}) {
	if len(text) < 3 || len(set) >= archiveMaxTrigramsPerThread {
		return
	}
	lower := strings.ToLower(text)
	if len(lower) < 3 {
		return
	}
	for i := 0; i <= len(lower)-3; i++ {
		if len(set) >= archiveMaxTrigramsPerThread {
			return
		}
		set[lower[i:i+3]] = struct{}{}
	}
}

func extractThreadTrigrams(detail workspace.ThreadDetail) []string {
	set := make(map[string]struct{}, 256)
	addTextTrigrams(detail.Title, set)
	var walkStep func(st workspace.ToolStep)
	walkStep = func(st workspace.ToolStep) {
		addTextTrigrams(st.Label, set)
		addTextTrigrams(st.FilePath, set)
		addTextTrigrams(st.Command, set)
		addTextTrigrams(st.Summary, set)
		addTextTrigrams(st.Detail, set)
		addTextTrigrams(st.Output, set)
		addTextTrigrams(st.ErrorMsg, set)
		addTextTrigrams(st.OldString, set)
		addTextTrigrams(st.NewString, set)
		if st.Compaction != nil {
			addTextTrigrams(st.Compaction.Error, set)
			addTextTrigrams(st.Compaction.Focus, set)
			addTextTrigrams(st.Compaction.Summary, set)
		}
		for _, sub := range st.Substeps {
			walkStep(sub)
		}
	}
	for _, t := range detail.Turns {
		addTextTrigrams(t.Prompt, set)
		addTextTrigrams(t.AssistantMD, set)
		addTextTrigrams(t.SystemNote, set)
		for _, b := range t.Blocks {
			if b.Kind == "text" {
				addTextTrigrams(b.Text, set)
			}
		}
		for _, st := range t.Steps {
			walkStep(st)
		}
	}
	out := make([]string, 0, len(set))
	for tri := range set {
		out = append(out, tri)
	}
	sort.Strings(out)
	return out
}

func queryTrigrams(q string) []string {
	lower := strings.ToLower(strings.TrimSpace(q))
	if len(lower) < 3 {
		return nil
	}
	set := make(map[string]struct{}, len(lower)-2)
	for i := 0; i <= len(lower)-3; i++ {
		set[lower[i:i+3]] = struct{}{}
	}
	out := make([]string, 0, len(set))
	for tri := range set {
		out = append(out, tri)
	}
	sort.Strings(out)
	return out
}

func encodePostingList(keys []string) []byte {
	if len(keys) == 0 {
		return nil
	}
	return []byte(strings.Join(keys, "\x01"))
}

func decodePostingList(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(string(raw), "\x01")
}

func addPosting(raw []byte, key string) []byte {
	keys := decodePostingList(raw)
	idx := sort.SearchStrings(keys, key)
	if idx < len(keys) && keys[idx] == key {
		return raw
	}
	keys = append(keys, "")
	copy(keys[idx+1:], keys[idx:])
	keys[idx] = key
	return encodePostingList(keys)
}

func removePosting(raw []byte, key string) []byte {
	keys := decodePostingList(raw)
	idx := sort.SearchStrings(keys, key)
	if idx >= len(keys) || keys[idx] != key {
		return raw
	}
	keys = append(keys[:idx], keys[idx+1:]...)
	return encodePostingList(keys)
}

func encodeThreadTrigrams(tris []string) []byte {
	if len(tris) == 0 {
		return nil
	}
	buf := make([]byte, len(tris)*3)
	for i, tri := range tris {
		copy(buf[i*3:i*3+3], tri)
	}
	return buf
}

func decodeThreadTrigrams(raw []byte) []string {
	n := len(raw) / 3
	if n == 0 {
		return nil
	}
	out := make([]string, n)
	for i := 0; i < n; i++ {
		out[i] = string(raw[i*3 : i*3+3])
	}
	return out
}

func gzipJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if err := json.NewEncoder(gz).Encode(v); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func gunzipThreadDetail(raw []byte) (workspace.ThreadDetail, error) {
	var td workspace.ThreadDetail
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return td, err
	}
	defer func() { _ = gz.Close() }()
	if err := json.NewDecoder(gz).Decode(&td); err != nil {
		return td, err
	}
	return td, nil
}

func parseUpdatedAtMs(raw string, fallback int64) int64 {
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw)); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
		return t.UnixMilli()
	}
	return fallback
}

// ---------- Synchronous Writer Operations ----------

func (a *threadArchive) deleteKeyInTx(tx *bolt.Tx, key string) error {
	kb := []byte(key)
	bMeta := tx.Bucket(bucketArchiveMeta)
	bBlobs := tx.Bucket(bucketArchiveBlobs)
	bTris := tx.Bucket(bucketArchiveTrigrams)
	bThreadTris := tx.Bucket(bucketArchiveThreadTrigrams)

	if prev := bThreadTris.Get(kb); len(prev) > 0 {
		for _, tri := range decodeThreadTrigrams(prev) {
			tk := []byte(tri)
			next := removePosting(bTris.Get(tk), key)
			if len(next) == 0 {
				if err := bTris.Delete(tk); err != nil {
					return err
				}
			} else {
				if err := bTris.Put(tk, next); err != nil {
					return err
				}
			}
		}
		if err := bThreadTris.Delete(kb); err != nil {
			return err
		}
	}
	if err := bBlobs.Delete(kb); err != nil {
		return err
	}
	return bMeta.Delete(kb)
}

func (a *threadArchive) putSync(machine string, rawDetail workspace.ThreadDetail) error {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return nil
	}

	compact := compactDetailForArchive(rawDetail)
	compact.Machine = machine
	blob, err := gzipJSON(compact)
	if err != nil {
		return fmt.Errorf("compress archived thread: %w", err)
	}
	newTris := extractThreadTrigrams(compact)
	nowMs := time.Now().UnixMilli()
	meta := archiveMeta{
		Machine:     machine,
		ThreadID:    compact.ID,
		UpdatedAt:   compact.UpdatedAt,
		UpdatedAtMs: parseUpdatedAtMs(compact.UpdatedAt, nowMs),
		IndexedAtMs: nowMs,
		Settled:     compact.Settled || compact.Bucket == workspace.BucketSettled,
		StoredBytes: len(blob),
	}
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		return err
	}

	key := archiveKey(machine, compact.ID)
	kb := []byte(key)

	err = db.Update(func(tx *bolt.Tx) error {
		bMeta := tx.Bucket(bucketArchiveMeta)
		bBlobs := tx.Bucket(bucketArchiveBlobs)
		bTris := tx.Bucket(bucketArchiveTrigrams)
		bThreadTris := tx.Bucket(bucketArchiveThreadTrigrams)

		oldTris := decodeThreadTrigrams(bThreadTris.Get(kb))
		// Diff sorted oldTris vs newTris to update only changed posting lists.
		oi, ni := 0, 0
		for oi < len(oldTris) || ni < len(newTris) {
			switch {
			case ni >= len(newTris) || (oi < len(oldTris) && oldTris[oi] < newTris[ni]):
				tk := []byte(oldTris[oi])
				next := removePosting(bTris.Get(tk), key)
				if len(next) == 0 {
					if err := bTris.Delete(tk); err != nil {
						return err
					}
				} else if err := bTris.Put(tk, next); err != nil {
					return err
				}
				oi++
			case oi >= len(oldTris) || newTris[ni] < oldTris[oi]:
				tk := []byte(newTris[ni])
				next := addPosting(bTris.Get(tk), key)
				if err := bTris.Put(tk, next); err != nil {
					return err
				}
				ni++
			default:
				oi++
				ni++
			}
		}

		if err := bThreadTris.Put(kb, encodeThreadTrigrams(newTris)); err != nil {
			return err
		}
		if err := bBlobs.Put(kb, blob); err != nil {
			return err
		}
		if err := bMeta.Put(kb, metaRaw); err != nil {
			return err
		}

		a.writes++
		if a.writes >= archivePruneEveryWrites {
			a.writes = 0
			return a.enforceBudgetInTx(tx, nowMs)
		}
		return nil
	})
	return err
}

func (a *threadArchive) enforceBudgetInTx(tx *bolt.Tx, nowMs int64) error {
	bMeta := tx.Bucket(bucketArchiveMeta)
	type rec struct {
		key  string
		meta archiveMeta
	}
	var all []rec
	var totalBytes int64
	cutoffMs := nowMs - a.cfg.SettledTTL.Milliseconds()
	var expired []string

	err := bMeta.ForEach(func(k, v []byte) error {
		var m archiveMeta
		if err := json.Unmarshal(v, &m); err != nil {
			expired = append(expired, string(k))
			return nil
		}
		if m.Settled && m.IndexedAtMs < cutoffMs {
			expired = append(expired, string(k))
			return nil
		}
		all = append(all, rec{key: string(k), meta: m})
		totalBytes += int64(m.StoredBytes)
		return nil
	})
	if err != nil {
		return err
	}
	for _, k := range expired {
		if err := a.deleteKeyInTx(tx, k); err != nil {
			return err
		}
	}
	if len(all) <= a.cfg.MaxThreads && totalBytes <= a.cfg.MaxBytes {
		return nil
	}
	// Evict settled threads before open threads, oldest indexed first.
	sort.Slice(all, func(i, j int) bool {
		if all[i].meta.Settled != all[j].meta.Settled {
			return all[i].meta.Settled
		}
		return all[i].meta.IndexedAtMs < all[j].meta.IndexedAtMs
	})
	remaining := len(all)
	for _, r := range all {
		if remaining <= a.cfg.MaxThreads && totalBytes <= a.cfg.MaxBytes {
			break
		}
		if err := a.deleteKeyInTx(tx, r.key); err != nil {
			return err
		}
		remaining--
		totalBytes -= int64(r.meta.StoredBytes)
	}
	return nil
}

func (a *threadArchive) deleteSync(machine, threadID string) error {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return nil
	}
	return db.Update(func(tx *bolt.Tx) error {
		return a.deleteKeyInTx(tx, archiveKey(machine, threadID))
	})
}

func (a *threadArchive) reconcileSync(machine string, liveIDs map[string]struct{}) error {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return nil
	}
	prefix := []byte(machine + "\x00")
	return db.Update(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketArchiveMeta).Cursor()
		var gone []string
		for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
			_, tid, ok := splitArchiveKey(string(k))
			if !ok {
				continue
			}
			if _, alive := liveIDs[tid]; !alive {
				gone = append(gone, string(k))
			}
		}
		for _, k := range gone {
			if err := a.deleteKeyInTx(tx, k); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *threadArchive) pruneMachinesSync(validSlugs map[string]struct{}) error {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return nil
	}
	return db.Update(func(tx *bolt.Tx) error {
		var gone []string
		err := tx.Bucket(bucketArchiveMeta).ForEach(func(k, _ []byte) error {
			machine, _, ok := splitArchiveKey(string(k))
			if !ok {
				gone = append(gone, string(k))
				return nil
			}
			if _, valid := validSlugs[machine]; !valid {
				gone = append(gone, string(k))
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, k := range gone {
			if err := a.deleteKeyInTx(tx, k); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *threadArchive) clearSync() error {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return nil
	}
	return db.Update(func(tx *bolt.Tx) error {
		for _, b := range [][]byte{
			bucketArchiveMeta,
			bucketArchiveBlobs,
			bucketArchiveTrigrams,
			bucketArchiveThreadTrigrams,
		} {
			if err := tx.DeleteBucket(b); err != nil && !errors.Is(err, bolterrors.ErrBucketNotFound) {
				return err
			}
			if _, err := tx.CreateBucket(b); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---------- Read & Search Operations ----------

func (a *threadArchive) GetThread(machine, threadID string) (workspace.ThreadDetail, bool, error) {
	if a == nil || machine == "" || threadID == "" {
		return workspace.ThreadDetail{}, false, nil
	}
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return workspace.ThreadDetail{}, false, nil
	}
	var raw []byte
	err := db.View(func(tx *bolt.Tx) error {
		val := tx.Bucket(bucketArchiveBlobs).Get([]byte(archiveKey(machine, threadID)))
		if val != nil {
			raw = append([]byte(nil), val...)
		}
		return nil
	})
	if err != nil {
		return workspace.ThreadDetail{}, false, err
	}
	if len(raw) == 0 {
		return workspace.ThreadDetail{}, false, nil
	}
	td, err := gunzipThreadDetail(raw)
	if err != nil {
		return workspace.ThreadDetail{}, false, err
	}
	td.Machine = machine
	return td, true, nil
}

// MachineUpdatedAtMap returns thread_id -> updated_at_ms for every archived
// thread belonging to machine so active-session backfill skips up-to-date threads.
func (a *threadArchive) MachineUpdatedAtMap(machine string) (map[string]int64, error) {
	out := make(map[string]int64)
	if a == nil || machine == "" {
		return out, nil
	}
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return out, nil
	}
	prefix := []byte(machine + "\x00")
	err := db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketArchiveMeta).Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			var m archiveMeta
			if err := json.Unmarshal(v, &m); err != nil {
				continue
			}
			out[m.ThreadID] = m.UpdatedAtMs
		}
		return nil
	})
	return out, err
}

type archiveSearchOutcome struct {
	Results         []workspace.ThreadSearchResult
	TotalMatches    int
	CoveredMachines map[string]struct{}
}

// Search queries archived threads for the requested machineStates map
// (machine slug -> "stopped" | "frozen" | "paused" | "running") using trigram
// narrowing for literal queries >= 3 bytes and exact workspace.SearchThreadDetail
// (RE2 + UTF-16 snippet offsets) on candidates.
func (a *threadArchive) Search(
	ctx context.Context,
	query string,
	opts workspace.ThreadSearchOptions,
	machineStates map[string]string,
) (archiveSearchOutcome, error) {
	out := archiveSearchOutcome{
		CoveredMachines: make(map[string]struct{}),
	}
	if a == nil || len(machineStates) == 0 {
		return out, nil
	}
	matcher, err := workspace.CompileSearchMatcher(query, opts.CaseSensitive, opts.WholeWord, opts.Regex)
	if err != nil {
		return out, err
	}
	if matcher == nil {
		return out, nil
	}
	scope := workspace.NormalizeSearchScope(string(opts.Scope))

	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return out, nil
	}

	var candidateBlobs [][]byte
	var candidateMachines []string

	err = db.View(func(tx *bolt.Tx) error {
		bMeta := tx.Bucket(bucketArchiveMeta)
		bBlobs := tx.Bucket(bucketArchiveBlobs)
		bTris := tx.Bucket(bucketArchiveTrigrams)

		// Track which requested machines actually have >= 1 archived thread so
		// resting_searched / resting_uncached counts are exact.
		for slug := range machineStates {
			prefix := []byte(slug + "\x00")
			k, _ := bMeta.Cursor().Seek(prefix)
			if k != nil && bytes.HasPrefix(k, prefix) {
				out.CoveredMachines[slug] = struct{}{}
			}
		}
		if len(out.CoveredMachines) == 0 {
			return nil
		}

		var candidateKeys []string
		if !opts.Regex {
			tris := queryTrigrams(query)
			if len(tris) > 0 {
				// Load posting lists and intersect starting from shortest list.
				lists := make([][]string, 0, len(tris))
				for _, tri := range tris {
					postings := decodePostingList(bTris.Get([]byte(tri)))
					if len(postings) == 0 {
						// Any missing trigram guarantees zero literal matches.
						return nil
					}
					lists = append(lists, postings)
				}
				sort.Slice(lists, func(i, j int) bool { return len(lists[i]) < len(lists[j]) })
				cur := make([]string, 0, len(lists[0]))
				for _, k := range lists[0] {
					machine, _, ok := splitArchiveKey(k)
					if ok && machineStates[machine] != "" {
						cur = append(cur, k)
					}
				}
				for _, next := range lists[1:] {
					if len(cur) == 0 {
						return nil
					}
					cur = intersectSortedStrings(cur, next)
				}
				candidateKeys = cur
			}
		}

		if candidateKeys == nil {
			// Regex or <3 byte query: scan requested machines from meta bucket.
			for slug := range out.CoveredMachines {
				prefix := []byte(slug + "\x00")
				c := bMeta.Cursor()
				for k, _ := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, _ = c.Next() {
					candidateKeys = append(candidateKeys, string(k))
				}
			}
		}

		for _, key := range candidateKeys {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			machine, _, ok := splitArchiveKey(key)
			if !ok || machineStates[machine] == "" {
				continue
			}
			val := bBlobs.Get([]byte(key))
			if len(val) == 0 {
				continue
			}
			candidateBlobs = append(candidateBlobs, append([]byte(nil), val...))
			candidateMachines = append(candidateMachines, machine)
		}
		return nil
	})
	if err != nil {
		return out, err
	}

	for i, blob := range candidateBlobs {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		td, err := gunzipThreadDetail(blob)
		if err != nil {
			continue
		}
		machine := candidateMachines[i]
		td.Machine = machine
		res, matched := workspace.SearchThreadDetail(td, matcher, scope)
		if !matched {
			continue
		}
		res.Cached = true
		res.MachineState = machineStates[machine]
		out.Results = append(out.Results, res)
		out.TotalMatches += res.MatchCount
	}
	return out, nil
}

func intersectSortedStrings(a, b []string) []string {
	out := make([]string, 0, min(len(a), len(b)))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] < b[j]:
			i++
		case a[i] > b[j]:
			j++
		default:
			out = append(out, a[i])
			i++
			j++
		}
	}
	return out
}

// ---------- Passive Proxy Capture ----------

type passiveCaptureKind int

const (
	passiveCaptureNone passiveCaptureKind = iota
	passiveCaptureGetThread
	passiveCaptureListThreads
	passiveCaptureDeleteThread
)

func classifyWorkspaceArchiveRoute(method, targetPath, targetQuery string) (passiveCaptureKind, string) {
	clean := strings.TrimPrefix(targetPath, "/api/v1/")
	switch method {
	case http.MethodGet:
		if clean == "threads" {
			return passiveCaptureListThreads, ""
		}
		if strings.HasPrefix(clean, "machines/") {
			rest := strings.TrimPrefix(clean, "machines/")
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				sub := rest[slash+1:]
				if strings.HasPrefix(sub, "threads/") {
					tid := strings.TrimPrefix(sub, "threads/")
					if tid != "" && tid != "search" && !strings.Contains(tid, "/") {
						if decoded, err := url.PathUnescape(tid); err == nil {
							tid = decoded
						}
						return passiveCaptureGetThread, tid
					}
				}
			}
		}
	case http.MethodDelete:
		if strings.HasPrefix(clean, "machines/") {
			rest := strings.TrimPrefix(clean, "machines/")
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				sub := rest[slash+1:]
				if strings.HasPrefix(sub, "threads/") {
					tid := strings.TrimPrefix(sub, "threads/")
					if tid != "" && !strings.Contains(tid, "/") {
						if decoded, err := url.PathUnescape(tid); err == nil {
							tid = decoded
						}
						return passiveCaptureDeleteThread, tid
					}
				}
			}
		}
	}
	_ = targetQuery
	return passiveCaptureNone, ""
}

// archiveTapResponseWriter tees up to archiveMaxPassiveCaptureBytes of a
// 200 OK JSON workspace response while streaming unchanged bytes to the client.
type archiveTapResponseWriter struct {
	http.ResponseWriter
	status   int
	buf      bytes.Buffer
	overflow bool
}

func (w *archiveTapResponseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *archiveTapResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.status >= 200 && w.status < 300 && !w.overflow {
		if w.buf.Len()+len(p) <= archiveMaxPassiveCaptureBytes {
			_, _ = w.buf.Write(p)
		} else {
			w.overflow = true
			w.buf.Reset()
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *archiveTapResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (a *threadArchive) ingestCapturedResponse(slug string, kind passiveCaptureKind, threadID string, tap *archiveTapResponseWriter) {
	if a == nil || tap == nil || tap.overflow {
		return
	}
	if tap.status < 200 || tap.status >= 300 {
		return
	}
	if kind == passiveCaptureDeleteThread {
		a.EnqueueDelete(slug, threadID)
		return
	}
	raw := tap.buf.Bytes()
	if len(raw) == 0 {
		return
	}
	if strings.EqualFold(strings.TrimSpace(tap.Header().Get("Content-Encoding")), "gzip") {
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return
		}
		decoded, err := io.ReadAll(io.LimitReader(gz, archiveMaxPassiveCaptureBytes+1))
		_ = gz.Close()
		if err != nil || len(decoded) > archiveMaxPassiveCaptureBytes {
			return
		}
		raw = decoded
	}

	switch kind {
	case passiveCaptureGetThread:
		var env struct {
			Thread *workspace.ThreadDetail `json:"thread"`
		}
		if err := json.Unmarshal(raw, &env); err == nil && env.Thread != nil && env.Thread.ID != "" {
			a.EnqueuePut(slug, *env.Thread)
			return
		}
		var direct workspace.ThreadDetail
		if err := json.Unmarshal(raw, &direct); err == nil && direct.ID != "" {
			a.EnqueuePut(slug, direct)
		}
	case passiveCaptureListThreads:
		var env struct {
			Threads []workspace.ThreadSummary `json:"threads"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return
		}
		liveIDs := make(map[string]struct{}, len(env.Threads))
		for _, t := range env.Threads {
			if t.ID != "" && (t.Machine == "" || t.Machine == slug) {
				liveIDs[t.ID] = struct{}{}
			}
		}
		a.EnqueueReconcile(slug, liveIDs)
	}
}
