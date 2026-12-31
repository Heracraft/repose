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
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	archiveMaxProseBytes          = 1 << 20
	archiveProseBackfillBatch     = 8
	archiveSearchWorkers          = 4
)

var (
	bucketArchiveMeta           = []byte("meta")
	bucketArchiveBlobs          = []byte("blobs")
	bucketArchiveTrigrams       = []byte("trigrams")
	bucketArchiveThreadTrigrams = []byte("thread_trigrams")
	// prose holds each thread without its tool output, uncompressed, for the
	// search as the person types (DECISIONS I-2807).
	bucketArchiveProse = []byte("prose")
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
	Parent      string `json:"parent,omitempty"` // the thread that delegated this one
	// TrigramsCapped says the thread has text its trigrams do not cover, and
	// ProseTrigramsCapped that some of it is a title, prompt or reply.
	TrigramsCapped      bool `json:"trigrams_capped,omitempty"`
	ProseTrigramsCapped bool `json:"prose_trigrams_capped,omitempty"`
	// Pruned says the running machine no longer keeps this Done thread.
	Pruned bool `json:"pruned,omitempty"`
}

// apply puts what the meta knows better on an archived summary: the thread can
// have been marked Done since its text was saved.
func (m archiveMeta) apply(sum *workspace.ThreadSummary) {
	sum.Machine, sum.Settled = m.Machine, m.Settled
	if m.Settled {
		sum.Bucket = workspace.BucketSettled
	} else if sum.Bucket == workspace.BucketSettled {
		sum.Bucket = workspace.BucketReady
	}
}

// archiveProseHead is the first line of a prose record. The segments are the
// second, so a list of digests does not decode them.
type archiveProseHead struct {
	Summary   workspace.ThreadSummary `json:"summary"`
	Digest    workspace.ThreadDigest  `json:"digest"`
	Truncated bool                    `json:"truncated,omitempty"`
}

func encodeArchiveProse(p workspace.ThreadProse) ([]byte, error) {
	head, err := json.Marshal(archiveProseHead{Summary: p.Summary, Digest: p.Digest, Truncated: p.Truncated})
	if err != nil {
		return nil, err
	}
	segs, err := json.Marshal(p.Segments)
	if err != nil {
		return nil, err
	}
	return append(append(head, '\n'), segs...), nil
}

func decodeArchiveProseHead(raw []byte) (head archiveProseHead, ok bool) {
	line, _, ok := bytes.Cut(raw, []byte{'\n'})
	return head, ok && json.Unmarshal(line, &head) == nil
}

func decodeArchiveProse(raw []byte) (p workspace.ThreadProse, ok bool) {
	head, ok := decodeArchiveProseHead(raw)
	if !ok {
		return p, false
	}
	_, segs, _ := bytes.Cut(raw, []byte{'\n'})
	p = workspace.ThreadProse{Summary: head.Summary, Digest: head.Digest, Truncated: head.Truncated}
	return p, json.Unmarshal(segs, &p.Segments) == nil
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
	live      map[string]bool // thread id -> Done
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
	fetching sync.Map   // threads whose whole copy is on its way, by archiveKey
	fetchOne sync.Mutex // one such fetch at a time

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
			bucketArchiveProse,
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
	backfilling, after := true, ""
	for {
		var op archiveOp
		var ok bool
		if backfilling {
			select {
			case op, ok = <-a.ops:
			default:
				var err error
				if after, err = a.backfillProseSync(after); err != nil {
					a.log.Warn("archive prose backfill stopped", "event", "archive_backfill_failed", "err", err)
				}
				backfilling = err == nil && after != ""
				continue
			}
		} else {
			op, ok = <-a.ops
		}
		if !ok {
			return
		}
		var err error
		switch op.kind {
		case archiveOpPut:
			err = a.putSync(op.machine, op.detail)
		case archiveOpDelete:
			err = a.deleteSync(op.machine, op.threadID)
		case archiveOpReconcile:
			err = a.reconcileSync(op.machine, op.live)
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
	// done makes enqueue wait for room instead of dropping the op: a Done thread
	// the person deleted has no later reconcile that removes it.
	a.enqueue(archiveOp{kind: archiveOpDelete, machine: machine, threadID: threadID, done: make(chan error, 1)})
}

// EnqueueReconcile follows a machine's thread list: every thread it has, by id,
// and whether each is Done.
func (a *threadArchive) EnqueueReconcile(machine string, settled map[string]bool) {
	if a == nil || machine == "" {
		return
	}
	a.enqueue(archiveOp{kind: archiveOpReconcile, machine: machine, live: maps.Clone(settled)})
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

// extractThreadTrigrams lists a thread's trigrams, what people and agents wrote
// before tool output. capped says archiveMaxTrigramsPerThread cut the list, and
// proseCapped that it cut the written part: a thread the trigrams do not cover
// has to be read to know it does not match.
func extractThreadTrigrams(detail workspace.ThreadDetail) (tris []string, proseCapped, capped bool) {
	set := make(map[string]struct{}, 256)
	addTextTrigrams(detail.Title, set)
	for _, t := range detail.Turns {
		addTextTrigrams(t.Prompt, set)
		addTextTrigrams(t.AssistantMD, set)
		addTextTrigrams(t.SystemNote, set)
		for _, b := range t.Blocks {
			if b.Kind == "text" {
				addTextTrigrams(b.Text, set)
			}
		}
	}
	proseCapped = len(set) >= archiveMaxTrigramsPerThread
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
		for _, st := range t.Steps {
			walkStep(st)
		}
	}
	out := make([]string, 0, len(set))
	for tri := range set {
		out = append(out, tri)
	}
	sort.Strings(out)
	return out, proseCapped, len(set) >= archiveMaxTrigramsPerThread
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
	if err := tx.Bucket(bucketArchiveProse).Delete(kb); err != nil {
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
	prose := workspace.BuildThreadProse(compact, nil, archiveMaxProseBytes)
	if len(rawDetail.Turns) > len(compact.Turns) {
		// The digest's opening prompt is in a turn the archive drops.
		rawDetail.Machine = machine
		prose.Digest = workspace.BuildThreadProse(rawDetail, nil, archiveMaxProseBytes).Digest
	}
	proseRaw, err := encodeArchiveProse(prose)
	if err != nil {
		return err
	}
	newTris, proseCapped, capped := extractThreadTrigrams(compact)
	nowMs := time.Now().UnixMilli()
	meta := archiveMeta{
		Machine:             machine,
		ThreadID:            compact.ID,
		UpdatedAt:           compact.UpdatedAt,
		UpdatedAtMs:         parseUpdatedAtMs(compact.UpdatedAt, nowMs),
		IndexedAtMs:         nowMs,
		Settled:             compact.Settled || compact.Bucket == workspace.BucketSettled,
		StoredBytes:         len(blob) + len(proseRaw),
		Parent:              compact.ParentThreadID,
		TrigramsCapped:      capped,
		ProseTrigramsCapped: proseCapped,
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
		if err := tx.Bucket(bucketArchiveProse).Put(kb, proseRaw); err != nil {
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
		// The guest deletes a thread's subagents with it.
		children := make(map[string][]string)
		prefix := []byte(machine + "\x00")
		c := tx.Bucket(bucketArchiveMeta).Cursor()
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			var m archiveMeta
			if json.Unmarshal(v, &m) == nil && m.Parent != "" {
				children[m.Parent] = append(children[m.Parent], m.ThreadID)
			}
		}
		for queue := []string{threadID}; len(queue) > 0; queue = queue[1:] {
			if err := a.deleteKeyInTx(tx, archiveKey(machine, queue[0])); err != nil {
				return err
			}
			queue = append(queue, children[queue[0]]...)
			delete(children, queue[0])
		}
		return nil
	})
}

// backfillProseSync writes the prose record of threads archived before there
// was one, a few at a time so that queued writes go between. It returns the
// key to go on from, "" at the end.
func (a *threadArchive) backfillProseSync(after string) (next string, err error) {
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return "", nil
	}
	var keys []string
	err = db.View(func(tx *bolt.Tx) error {
		c := tx.Bucket(bucketArchiveMeta).Cursor()
		for k, _ := c.Seek([]byte(after)); k != nil; k, _ = c.Next() {
			if string(k) == after || tx.Bucket(bucketArchiveProse).Get(k) != nil {
				continue
			}
			if keys = append(keys, string(k)); len(keys) == archiveProseBackfillBatch {
				return nil
			}
		}
		return nil
	})
	if err != nil || len(keys) == 0 {
		return "", err
	}
	return keys[len(keys)-1], db.Update(func(tx *bolt.Tx) error {
		bMeta := tx.Bucket(bucketArchiveMeta)
		for _, key := range keys {
			kb := []byte(key)
			var m archiveMeta
			td, err := gunzipThreadDetail(tx.Bucket(bucketArchiveBlobs).Get(kb))
			if err != nil || json.Unmarshal(bMeta.Get(kb), &m) != nil {
				continue // search and digests skip it too
			}
			raw, err := encodeArchiveProse(workspace.BuildThreadProse(td, nil, archiveMaxProseBytes))
			if err != nil {
				return err
			}
			m.Parent = td.ParentThreadID
			m.StoredBytes += len(raw)
			m.TrigramsCapped = len(tx.Bucket(bucketArchiveThreadTrigrams).Get(kb)) >= 3*archiveMaxTrigramsPerThread
			m.ProseTrigramsCapped = m.TrigramsCapped
			metaRaw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			if err := tx.Bucket(bucketArchiveProse).Put(kb, raw); err != nil {
				return err
			}
			if err := bMeta.Put(kb, metaRaw); err != nil {
				return err
			}
		}
		return nil
	})
}

// reconcileSync follows a machine's thread list. An open thread that is gone
// was deleted. A Done one stays: the machine drops its oldest Done threads at
// its cap, and this archive is then the only copy (DECISIONS I-2807). It goes
// with an explicit delete, or by enforceBudgetInTx.
func (a *threadArchive) reconcileSync(machine string, live map[string]bool) error {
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
		changed := make(map[string]archiveMeta)
		for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
			_, tid, ok := splitArchiveKey(string(k))
			if !ok {
				continue
			}
			settled, alive := live[tid]
			var m archiveMeta
			if json.Unmarshal(v, &m) != nil || (!alive && !m.Settled) {
				if !alive {
					gone = append(gone, string(k))
				}
				continue
			}
			next := m
			next.Pruned = !alive
			if alive {
				next.Settled = settled
			}
			if next != m {
				changed[string(k)] = next
			}
		}
		for k, m := range changed {
			raw, err := json.Marshal(m)
			if err != nil {
				return err
			}
			if err := tx.Bucket(bucketArchiveMeta).Put([]byte(k), raw); err != nil {
				return err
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
			bucketArchiveProse,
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
	var meta archiveMeta
	hasMeta := false
	err := db.View(func(tx *bolt.Tx) error {
		hasMeta = json.Unmarshal(tx.Bucket(bucketArchiveMeta).Get([]byte(archiveKey(machine, threadID))), &meta) == nil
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
	if hasMeta {
		meta.apply(&td.ThreadSummary)
	}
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
// narrowing for literal queries >= 3 bytes. With opts.NoSnippets it reads the
// prose bucket and leaves the compressed threads alone.
func (a *threadArchive) Search(
	ctx context.Context,
	query string,
	opts workspace.ThreadSearchOptions,
	machineStates map[string]string,
) (archiveSearchOutcome, error) {
	return a.search(ctx, query, opts, machineStates, false)
}

// SearchPruned searches the threads that running machines no longer keep.
func (a *threadArchive) SearchPruned(ctx context.Context, query string, opts workspace.ThreadSearchOptions, slugs []string) (archiveSearchOutcome, error) {
	states := make(map[string]string, len(slugs))
	for _, slug := range slugs {
		states[slug] = "running"
	}
	return a.search(ctx, query, opts, states, true)
}

func (a *threadArchive) search(ctx context.Context, query string, opts workspace.ThreadSearchOptions, machineStates map[string]string, prunedOnly bool) (archiveSearchOutcome, error) {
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
	proseOnly := opts.NoSnippets && workspace.NormalizeSearchScope(string(opts.Scope)) != workspace.SearchScopeTools

	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return out, nil
	}

	type candidate struct {
		key  string
		meta archiveMeta
	}
	var cands []candidate
	err = db.View(func(tx *bolt.Tx) error {
		narrowed, narrow := map[string]struct{}(nil), false
		if tris := queryTrigrams(query); !opts.Regex && len(tris) > 0 {
			narrowed, narrow = keysWithTrigrams(tx.Bucket(bucketArchiveTrigrams), tris), true
		}
		for slug := range machineStates {
			prefix := []byte(slug + "\x00")
			c := tx.Bucket(bucketArchiveMeta).Cursor()
			for k, v := c.Seek(prefix); k != nil && bytes.HasPrefix(k, prefix); k, v = c.Next() {
				// Track which requested machines have an archived thread so
				// resting_searched / resting_uncached counts are exact.
				out.CoveredMachines[slug] = struct{}{}
				var m archiveMeta
				if json.Unmarshal(v, &m) != nil || (prunedOnly && !m.Pruned) {
					continue
				}
				if _, ok := narrowed[string(k)]; narrow && !ok {
					// The trigrams rule a thread out only when they cover it.
					if covered := !m.TrigramsCapped || (proseOnly && !m.ProseTrigramsCapped); covered {
						continue
					}
				}
				cands = append(cands, candidate{string(k), m})
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}

	// One thread is in memory per worker, not every candidate at once.
	var mu sync.Mutex
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(archiveSearchWorkers, len(cands)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(cands) {
					return
				}
				c := cands[i]
				res, matched := a.searchOne(db, c.key, matcher, opts, proseOnly)
				if !matched {
					continue
				}
				c.meta.apply(&res.Thread)
				res.Cached = true
				res.MachineState = machineStates[c.meta.Machine]
				mu.Lock()
				out.Results = append(out.Results, res)
				out.TotalMatches += res.MatchCount
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return out, ctx.Err()
}

func (a *threadArchive) searchOne(db *bolt.DB, key string, matcher *workspace.SearchMatcher, opts workspace.ThreadSearchOptions, proseOnly bool) (res workspace.ThreadSearchResult, matched bool) {
	_ = db.View(func(tx *bolt.Tx) error {
		if proseOnly {
			if p, ok := decodeArchiveProse(tx.Bucket(bucketArchiveProse).Get([]byte(key))); ok {
				res, matched = workspace.SearchThreadProse(p, matcher, opts.Scope)
				if matched || !p.Truncated {
					return nil
				}
			}
		}
		if td, err := gunzipThreadDetail(tx.Bucket(bucketArchiveBlobs).Get([]byte(key))); err == nil {
			res, matched = workspace.SearchThreadDetailWith(td, matcher, opts)
		}
		return nil
	})
	return res, matched
}

// keysWithTrigrams returns the threads that have every trigram.
func keysWithTrigrams(bTris *bolt.Bucket, tris []string) map[string]struct{} {
	lists := make([][]string, 0, len(tris))
	for _, tri := range tris {
		postings := decodePostingList(bTris.Get([]byte(tri)))
		if len(postings) == 0 {
			return nil
		}
		lists = append(lists, postings)
	}
	sort.Slice(lists, func(i, j int) bool { return len(lists[i]) < len(lists[j]) })
	cur := lists[0]
	for _, next := range lists[1:] {
		cur = intersectSortedStrings(cur, next)
	}
	out := make(map[string]struct{}, len(cur))
	for _, k := range cur {
		out[k] = struct{}{}
	}
	return out
}

// ListDigests describes the archived threads of one machine, or of all with an
// empty machineFilter. Delegated subagents are left out.
func (a *threadArchive) ListDigests(machineFilter string) ([]workspace.ThreadDigest, error) {
	return a.listDigests(func(m archiveMeta) bool { return machineFilter == "" || m.Machine == machineFilter })
}

func (a *threadArchive) listDigests(want func(archiveMeta) bool) ([]workspace.ThreadDigest, error) {
	out := []workspace.ThreadDigest{}
	if a == nil {
		return out, nil
	}
	a.mu.RLock()
	db := a.db
	a.mu.RUnlock()
	if db == nil {
		return out, nil
	}
	err := db.View(func(tx *bolt.Tx) error {
		return tx.Bucket(bucketArchiveMeta).ForEach(func(k, v []byte) error {
			var m archiveMeta
			if json.Unmarshal(v, &m) != nil || !want(m) {
				return nil
			}
			head, ok := decodeArchiveProseHead(tx.Bucket(bucketArchiveProse).Get(k))
			if !ok {
				// Archived before the prose bucket; the writer has not reached it.
				td, err := gunzipThreadDetail(tx.Bucket(bucketArchiveBlobs).Get(k))
				if err != nil {
					return nil
				}
				p := workspace.BuildThreadProse(td, nil, 0)
				head = archiveProseHead{Summary: p.Summary, Digest: p.Digest}
			}
			if workspace.IsSubagentThread(head.Summary) {
				return nil
			}
			d := head.Digest
			d.Machine, d.Settled = m.Machine, m.Settled
			out = append(out, d)
			return nil
		})
	})
	if err != nil {
		a.log.Warn("archive digests failed", "event", "archive_digests_failed", "err", err)
	}
	return out, err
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

const archiveFetchTimeout = time.Minute

const (
	passiveCaptureNone passiveCaptureKind = iota
	passiveCaptureGetThread
	passiveCaptureLightThread
	passiveCaptureListThreads
	passiveCaptureDeleteThread
	passiveCaptureBatchDelete
)

func classifyWorkspaceArchiveRoute(method, targetPath, targetQuery string) (passiveCaptureKind, string) {
	clean := strings.TrimPrefix(targetPath, "/api/v1/")
	switch method {
	case http.MethodGet:
		q, err := url.ParseQuery(targetQuery)
		if err != nil || q.Get("ahead") != "" {
			return passiveCaptureNone, "" // fetched ahead of a person who may never open it
		}
		if clean == "threads" {
			return passiveCaptureListThreads, ""
		}
		if strings.HasPrefix(clean, "machines/") {
			rest := strings.TrimPrefix(clean, "machines/")
			if slash := strings.IndexByte(rest, '/'); slash > 0 {
				sub := rest[slash+1:]
				if strings.HasPrefix(sub, "threads/") {
					tid := strings.TrimPrefix(sub, "threads/")
					if tid != "" && tid != "search" && tid != "digests" && !strings.Contains(tid, "/") {
						if decoded, err := url.PathUnescape(tid); err == nil {
							tid = decoded
						}
						if q.Get("view") == "light" {
							return passiveCaptureLightThread, tid
						}
						return passiveCaptureGetThread, tid
					}
				}
			}
		}
	case http.MethodPost:
		if rest, ok := strings.CutPrefix(clean, "machines/"); ok {
			if _, sub, _ := strings.Cut(rest, "/"); sub == "threads/batch" {
				return passiveCaptureBatchDelete, ""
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
	return passiveCaptureNone, ""
}

// classifyArchiveRequest is classifyWorkspaceArchiveRoute for a request: a
// batch counts only when it deletes, which its body says.
func classifyArchiveRequest(r *http.Request, targetPath, targetQuery string) (passiveCaptureKind, string) {
	kind, tid := classifyWorkspaceArchiveRoute(r.Method, targetPath, targetQuery)
	if kind != passiveCaptureBatchDelete {
		return kind, tid
	}
	if r.Body == nil {
		return passiveCaptureNone, ""
	}
	// The guest refuses a batch body over 32 KiB.
	head, err := io.ReadAll(io.LimitReader(r.Body, 32<<10))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	var req workspace.BatchThreadsRequest
	if err != nil || json.Unmarshal(head, &req) != nil || req.Action != "delete" {
		return passiveCaptureNone, ""
	}
	return kind, tid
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

// json is the captured body, unpacked.
func (w *archiveTapResponseWriter) json() ([]byte, bool) {
	raw := w.buf.Bytes()
	if w.overflow || w.status < 200 || w.status >= 300 || len(raw) == 0 {
		return nil, false
	}
	if !strings.EqualFold(strings.TrimSpace(w.Header().Get("Content-Encoding")), "gzip") {
		return raw, true
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	defer func() { _ = gz.Close() }()
	decoded, err := io.ReadAll(io.LimitReader(gz, archiveMaxPassiveCaptureBytes+1))
	return decoded, err == nil && len(decoded) <= archiveMaxPassiveCaptureBytes
}

// ingestLight archives the thread behind a light answer. A light view leaves long
// text out and may leave turns out, and search would lose the words that it had.
// So the answer is archived only when it lacks nothing; else fetch asks the
// machine for the whole thread, one thread at a time, once the person has theirs.
func (a *threadArchive) ingestLight(slug, tid string, tap *archiveTapResponseWriter, fetch func(http.ResponseWriter, *http.Request)) {
	if a == nil || tap == nil {
		return
	}
	raw, ok := tap.json()
	var env struct {
		Thread struct {
			workspace.ThreadDetail
			Light *workspace.ThreadLight `json:"light"`
		} `json:"thread"`
	}
	if !ok || json.Unmarshal(raw, &env) != nil || env.Thread.ID == "" {
		return
	}
	td, light := env.Thread.ThreadDetail, env.Thread.Light
	if light == nil || (light.From == 0 && light.Stubs == 0 && !slices.ContainsFunc(td.Turns, func(t workspace.Turn) bool {
		return slices.ContainsFunc(t.Steps, leftText)
	})) {
		a.EnqueuePut(slug, td)
		return
	}
	if at, err := a.MachineUpdatedAtMap(slug); err != nil || at[tid] >= parseUpdatedAtMs(td.UpdatedAt, 1) {
		return
	}
	if light.Bytes > archiveMaxPassiveCaptureBytes {
		return // the tap would drop it, after the machine had sent all of it
	}
	key := archiveKey(slug, tid)
	if _, busy := a.fetching.LoadOrStore(key, true); busy {
		return
	}
	go func() {
		defer a.fetching.Delete(key)
		a.fetchOne.Lock()
		defer a.fetchOne.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), archiveFetchTimeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
		if err != nil {
			return
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Accept-Encoding", "gzip")
		fetch(discardResponse{http.Header{}}, req) // its own tap archives it
	}()
}

func leftText(s workspace.ToolStep) bool {
	return s.Omitted != nil || slices.ContainsFunc(s.Substeps, leftText)
}

type discardResponse struct{ h http.Header }

func (d discardResponse) Header() http.Header         { return d.h }
func (d discardResponse) Write(p []byte) (int, error) { return len(p), nil }
func (d discardResponse) WriteHeader(int)             {}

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
	raw, ok := tap.json()
	if !ok {
		return
	}

	switch kind {
	case passiveCaptureBatchDelete:
		var res workspace.BatchThreadsResponse
		if err := json.Unmarshal(raw, &res); err == nil {
			for _, tid := range res.Succeeded {
				a.EnqueueDelete(slug, tid)
			}
		}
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
		live := make(map[string]bool, len(env.Threads))
		for _, t := range env.Threads {
			if t.ID != "" && (t.Machine == "" || t.Machine == slug) {
				live[t.ID] = t.Settled
			}
		}
		a.EnqueueReconcile(slug, live)
	}
}
