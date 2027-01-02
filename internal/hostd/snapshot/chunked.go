package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/heracraft/repose/internal/hostd/shell"
)

const (
	// ChunkFormat is the format string reported for chunked incremental snapshots (DECISIONS I-3046).
	ChunkFormat = "chunked-v1"
	// ChunkMagic is the 8-byte uncompressed header preceding the JSON ChunkManifest inside a zstd stream.
	ChunkMagic = "RPSCH001"

	// DefaultChunkSize is the fixed 4 MiB chunk size for content-addressed incremental snapshots.
	DefaultChunkSize uint64 = 4 << 20
	// DefaultTargetPackSize is the ~64 MiB compressed target size for each uploaded pack file.
	DefaultTargetPackSize uint64 = 64 << 20
	// DefaultCompactionMinLiveRatio triggers compaction when a previous pack has <50% live compressed bytes.
	DefaultCompactionMinLiveRatio = 0.50
	// DefaultCompactionMaxAge triggers compaction when a previous pack is older than 30 days.
	DefaultCompactionMaxAge = 30 * 24 * time.Hour
	// DefaultRestorePackConcurrency is the bounded number of packs downloaded concurrently on restore.
	DefaultRestorePackConcurrency = 4

	maxChunkSize               uint64 = 64 << 20
	maxManifestCompressedBytes int64  = 64 << 20
	maxManifestJSONBytes       int64  = 128 << 20
)

// ErrChecksumMismatch is returned when a chunked manifest, pack, or decompressed chunk fails SHA-256 verification.
var ErrChecksumMismatch = errors.New("snapshot checksum mismatch")

// ChunkManifest is the JSON metadata stored after ChunkMagic inside a chunked-v1 snapshot blob.
type ChunkManifest struct {
	Version      int          `json:"v"`
	VolumeBytes  uint64       `json:"volume_bytes"`
	ChunkSize    uint64       `json:"chunk_size"`
	LogicalBytes uint64       `json:"logical_bytes"`
	Packs        []PackRef    `json:"packs"`
	Chunks       []ChunkEntry `json:"chunks"`
}

// PackRef describes a content-addressed pack file referenced by a ChunkManifest.
type PackRef struct {
	Path        string `json:"path"`
	Bytes       uint64 `json:"bytes"`
	Sha256      string `json:"sha256"`
	CreatedUnix int64  `json:"created_unix"`
}

// ChunkEntry locates one uncompressed chunk inside a pack file.
type ChunkEntry struct {
	Index  uint64 `json:"i"`
	Pack   int    `json:"p"`
	Offset uint64 `json:"o"`
	Length uint64 `json:"n"`
	Hash   string `json:"h"`
}

// ChunkedUploadParams configures a single chunked incremental upload.
type ChunkedUploadParams struct {
	Dev          string
	BlobPath     string
	UserID       string
	ProjectID    string
	Reason       string
	PrevBlobPath string
	Meta         map[string]string
}

// ChunkedUploadResult summarizes the outcome of a chunked incremental upload.
type ChunkedUploadResult struct {
	BlobPath        string
	Bytes           uint64 // manifest blob bytes
	UploadedBytes   uint64 // newly uploaded packs + manifest bytes
	LogicalBytes    uint64 // total compressed bytes across all referenced packs + manifest
	Sha256          string // hex SHA-256 of the uploaded manifest blob
	Unchanged       bool
	Format          string
	Packs           []PackRef // all packs referenced by this snapshot (reused + new)
	UsedBytes       uint64
	JournalReplayed bool
	RawReason       string
	VolumeBytes     uint64
	NewChunks       int
	ReusedChunks    int
	CompactedChunks int
	NewPacks        int
	ReusedPacks     int
}

// ChunkedPipeline performs block-level incremental chunked uploads and restores (DECISIONS I-3046).
type ChunkedPipeline struct {
	Pipeline           *Pipeline
	Blob               Blob
	IndexDir           string
	ChunkSize          uint64
	TargetPackSize     uint64
	CompactionMinLive  float64
	CompactionMaxAge   time.Duration
	RestoreConcurrency int
	Now                func() time.Time
}

func (c *ChunkedPipeline) pipeline() *Pipeline {
	if c.Pipeline != nil {
		if c.Pipeline.R != nil {
			return c.Pipeline
		}
		cp := *c.Pipeline
		cp.R = shell.Exec{}
		return &cp
	}
	return &Pipeline{R: shell.Exec{}}
}

func (c *ChunkedPipeline) chunkSize() uint64 {
	if c.ChunkSize > 0 {
		return c.ChunkSize
	}
	return DefaultChunkSize
}

func (c *ChunkedPipeline) targetPackSize() uint64 {
	if c.TargetPackSize > 0 {
		return c.TargetPackSize
	}
	return DefaultTargetPackSize
}

func (c *ChunkedPipeline) compactionMinLive() float64 {
	if c.CompactionMinLive > 0 {
		return c.CompactionMinLive
	}
	return DefaultCompactionMinLiveRatio
}

func (c *ChunkedPipeline) compactionMaxAge() time.Duration {
	if c.CompactionMaxAge > 0 {
		return c.CompactionMaxAge
	}
	return DefaultCompactionMaxAge
}

func (c *ChunkedPipeline) restoreConcurrency() int {
	if c.RestoreConcurrency > 0 {
		return c.RestoreConcurrency
	}
	return DefaultRestorePackConcurrency
}

func (c *ChunkedPipeline) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

type cachedIndex struct {
	BlobPath string         `json:"blob_path,omitempty"`
	Manifest *ChunkManifest `json:"manifest"`
}

func (c *ChunkedPipeline) indexPath(projectID string) (string, error) {
	if c.IndexDir == "" || projectID == "" {
		return "", nil
	}
	if strings.Contains(projectID, "/") || strings.Contains(projectID, "\\") || strings.Contains(projectID, "..") {
		return "", fmt.Errorf("invalid project id %q for snapshot index", projectID)
	}
	return filepath.Join(c.IndexDir, projectID+".json"), nil
}

// DeleteIndex removes the cached local chunk manifest for projectID.
func (c *ChunkedPipeline) DeleteIndex(projectID string) error {
	p, err := c.indexPath(projectID)
	if err != nil || p == "" {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (c *ChunkedPipeline) loadLocalIndex(projectID string) (string, *ChunkManifest) {
	p, err := c.indexPath(projectID)
	if err != nil || p == "" {
		return "", nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", nil
	}
	var ci cachedIndex
	if err := json.Unmarshal(b, &ci); err == nil && ci.Manifest != nil {
		return ci.BlobPath, ci.Manifest
	}
	var raw ChunkManifest
	if err := json.Unmarshal(b, &raw); err == nil && raw.Version == 1 {
		return "", &raw
	}
	return "", nil
}

func (c *ChunkedPipeline) saveLocalIndex(projectID, blobPath string, m *ChunkManifest) error {
	p, err := c.indexPath(projectID)
	if err != nil || p == "" {
		return err
	}
	if err := os.MkdirAll(c.IndexDir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(&cachedIndex{BlobPath: blobPath, Manifest: m})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(c.IndexDir, projectID+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (c *ChunkedPipeline) loadPrevManifest(ctx context.Context, params ChunkedUploadParams, chunkSize uint64) *ChunkManifest {
	cachedBlob, cachedManifest := c.loadLocalIndex(params.ProjectID)
	if cachedManifest != nil && (params.PrevBlobPath == "" || cachedBlob == "" || cachedBlob == params.PrevBlobPath) {
		if cachedManifest.ChunkSize == chunkSize && validateManifest(cachedManifest, params.BlobPath, params.UserID) == nil {
			return cachedManifest
		}
	}
	if params.PrevBlobPath == "" {
		return nil
	}
	m := c.downloadPrevManifest(ctx, params.PrevBlobPath, params.BlobPath, params.UserID, chunkSize)
	return m
}

func (c *ChunkedPipeline) downloadPrevManifest(ctx context.Context, prevBlobPath, curBlobPath, userID string, chunkSize uint64) *ChunkManifest {
	if strings.Contains(prevBlobPath, "..") || strings.HasPrefix(prevBlobPath, "/") || strings.Contains(prevBlobPath, "\\") {
		return nil
	}
	info, ok, err := c.Blob.Stat(ctx, prevBlobPath)
	if err != nil || !ok || info.Size <= 0 || info.Size > maxManifestCompressedBytes {
		return nil
	}
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()

	pr, pw := io.Pipe()
	dlErr := make(chan error, 1)
	go func() {
		err := c.Blob.Download(dctx, prevBlobPath, info.Version, pw)
		_ = pw.CloseWithError(err)
		dlErr <- err
	}()

	p := c.pipeline()
	argv := []string{"zstd", "-d", "-q", "-c"}
	if p.Sandbox {
		argv = shell.SandboxedFilter(argv...)
	}
	zs, err := p.R.Start(dctx, pr, argv...)
	if err != nil {
		cancel()
		_ = pr.Close()
		<-dlErr
		return nil
	}
	go func() { _, _ = io.Copy(io.Discard, zs.Stderr()) }()

	br := bufio.NewReaderSize(zs.Stdout(), 64<<10)
	head, err := br.Peek(len(ChunkMagic))
	if err != nil || string(head) != ChunkMagic {
		cancel()
		_ = zs.Kill()
		_ = pr.Close()
		_, _ = io.Copy(io.Discard, br)
		_ = zs.Wait()
		<-dlErr
		return nil
	}
	_, _ = br.Discard(len(ChunkMagic))
	raw, rerr := io.ReadAll(io.LimitReader(br, maxManifestJSONBytes+1))
	if rerr != nil {
		cancel()
		_ = zs.Kill()
	}
	_, _ = io.Copy(io.Discard, br)
	zsErr := zs.Wait()
	_ = pr.Close()
	derr := <-dlErr
	if derr != nil || rerr != nil || zsErr != nil || int64(len(raw)) > maxManifestJSONBytes {
		return nil
	}
	var m ChunkManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	if m.ChunkSize != chunkSize {
		return nil
	}
	// Previous manifest must be valid both under its own path and under the
	// current snapshot's prefix so reused packs stay within the project's packs/.
	if err := validateManifest(&m, prevBlobPath, userID); err != nil {
		return nil
	}
	if err := validateManifest(&m, curBlobPath, userID); err != nil {
		return nil
	}
	return &m
}

type candidateChunk struct {
	index uint64
	off   uint64
	len   uint64
	used  [][2]uint64 // relative [lo, hi) within [0, len); nil means whole chunk is used
}

type scannedChunk struct {
	cand    candidateChunk
	hash    [sha256.Size]byte
	hashHex string
}

func buildCandidates(used [][2]uint64, volumeBytes, chunkSize uint64) []candidateChunk {
	if volumeBytes == 0 {
		return nil
	}
	var cands []candidateChunk
	for _, r := range used {
		start := r[0]
		end := min(r[1], volumeBytes)
		if start >= end {
			continue
		}
		for start < end {
			ci := start / chunkSize
			cStart := ci * chunkSize
			cEnd := min(cStart+chunkSize, volumeBytes)
			segEnd := min(end, cEnd)
			rel := [2]uint64{start - cStart, segEnd - cStart}
			if len(cands) > 0 && cands[len(cands)-1].index == ci {
				cands[len(cands)-1].used = append(cands[len(cands)-1].used, rel)
			} else {
				cands = append(cands, candidateChunk{
					index: ci,
					off:   cStart,
					len:   cEnd - cStart,
					used:  [][2]uint64{rel},
				})
			}
			start = segEnd
		}
	}
	for i := range cands {
		if len(cands[i].used) == 1 && cands[i].used[0][0] == 0 && cands[i].used[0][1] == cands[i].len {
			cands[i].used = nil
		}
	}
	return cands
}

func readCandidateChunk(dev, direct *os.File, cand candidateChunk, buf []byte) error {
	dst := buf[:cand.len]
	var (
		got int
		err error
	)
	if direct != nil && cand.off%directAlign == 0 && cand.len%directAlign == 0 {
		got, err = direct.ReadAt(dst, int64(cand.off))
		if err != nil && (!errors.Is(err, io.EOF) || got < int(cand.len)) {
			got, err = 0, nil
			direct = nil
		}
	} else {
		direct = nil
	}
	if direct == nil {
		got, err = dev.ReadAt(dst, int64(cand.off))
	}
	if err != nil && (!errors.Is(err, io.EOF) || got < int(cand.len)) {
		return fmt.Errorf("read chunk %d at %d: %w", cand.index, cand.off, err)
	}
	if got < int(cand.len) {
		return fmt.Errorf("short read chunk %d at %d: got %d of %d", cand.index, cand.off, got, cand.len)
	}
	if cand.used != nil {
		pos := uint64(0)
		for _, u := range cand.used {
			if u[0] > pos {
				clear(dst[pos:u[0]])
			}
			pos = u[1]
		}
		if pos < cand.len {
			clear(dst[pos:cand.len])
		}
	}
	return nil
}

func isAllZero(b []byte) bool {
	for p := 0; p < len(b); p += len(zeroPiece) {
		q := min(p+len(zeroPiece), len(b))
		if !bytes.Equal(b[p:q], zeroPiece[:q-p]) {
			return false
		}
	}
	return true
}

// Upload reads used chunks from params.Dev, deduplicates against the previous
// manifest (local cache or params.PrevBlobPath), compacts fragmented or aged
// packs, uploads only new/compacted packs and the chunked-v1 manifest, and
// updates the local index cache.
func (c *ChunkedPipeline) Upload(ctx context.Context, params ChunkedUploadParams) (*ChunkedUploadResult, error) {
	if c.Blob == nil {
		return nil, errors.New("chunked snapshot: blob store is nil")
	}
	chunkSize := c.chunkSize()
	if chunkSize == 0 || chunkSize > maxChunkSize {
		return nil, fmt.Errorf("chunked snapshot: invalid chunk size %d", chunkSize)
	}
	p := c.pipeline()

	l, lerr := p.layout(ctx, params.Dev)
	replayed := false
	var ne *errNotExtentable
	if p.ReplayJournal && errors.As(lerr, &ne) && ne.reason == reasonNeedsRecovery {
		if err := p.replayJournal(ctx, params.Dev); err != nil {
			lerr = &errNotExtentable{"journal replay failed"}
		} else {
			replayed = true
			l, lerr = p.layout(ctx, params.Dev)
		}
	}
	var (
		rawReason string
		usedBytes uint64
	)
	if lerr != nil {
		if errors.As(lerr, &ne) {
			rawReason = ne.reason
		} else {
			rawReason = lerr.Error()
		}
		l = nil
	} else {
		usedBytes = l.usedBytes()
	}

	f, err := os.Open(params.Dev)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", params.Dev, err)
	}
	defer func() { _ = f.Close() }()

	volumeBytes, err := deviceSize(f)
	if err != nil {
		return nil, fmt.Errorf("device size: %w", err)
	}

	var direct *os.File
	if chunkSize%directAlign == 0 {
		direct = openDirectRead(params.Dev)
	}
	if direct != nil {
		defer func() { _ = direct.Close() }()
	}

	var usedRanges [][2]uint64
	if l != nil {
		usedRanges = l.used
	} else if volumeBytes > 0 {
		usedRanges = [][2]uint64{{0, volumeBytes}}
	}
	candidates := buildCandidates(usedRanges, volumeBytes, chunkSize)

	// Pass 1: parallel O_DIRECT scan & SHA-256 hash of candidate chunks.
	// Memory bounded strictly to snapshotReaders * chunkSize (<= 32 MiB).
	scanned, err := scanChunks(ctx, f, direct, candidates, int(chunkSize))
	if err != nil {
		return nil, err
	}

	prev := c.loadPrevManifest(ctx, params, chunkSize)
	now := c.now()
	minLive := c.compactionMinLive()
	maxAge := c.compactionMaxAge()

	// Build previous chunk lookups for exact index matches and content-addressed matches.
	prevByIndex := map[uint64]ChunkEntry{}
	prevByHash := map[string][]ChunkEntry{}
	if prev != nil {
		for _, ch := range prev.Chunks {
			prevByIndex[ch.Index] = ch
			prevByHash[ch.Hash] = append(prevByHash[ch.Hash], ch)
		}
	}

	// Assign each scanned chunk to a tentative previous chunk entry (if present)
	// and accumulate unique live compressed bytes per previous pack.
	type matchChoice struct {
		matched bool
		prev    ChunkEntry
	}
	matches := make([]matchChoice, len(scanned))
	packLiveBytes := make([]uint64, 0)
	if prev != nil {
		packLiveBytes = make([]uint64, len(prev.Packs))
		seenInPack := make([]map[uint64]bool, len(prev.Packs))
		for i, sc := range scanned {
			var chosen ChunkEntry
			var ok bool
			if pe, exists := prevByIndex[sc.cand.index]; exists && pe.Hash == sc.hashHex {
				chosen, ok = pe, true
			} else if entries := prevByHash[sc.hashHex]; len(entries) > 0 {
				chosen, ok = entries[0], true
			}
			if ok {
				matches[i] = matchChoice{matched: true, prev: chosen}
				if seenInPack[chosen.Pack] == nil {
					seenInPack[chosen.Pack] = map[uint64]bool{}
				}
				if !seenInPack[chosen.Pack][chosen.Offset] {
					seenInPack[chosen.Pack][chosen.Offset] = true
					packLiveBytes[chosen.Pack] += chosen.Length
				}
			}
		}
	}

	// Decide which previous packs require compaction (<50% live ratio OR age >30 days).
	compactPack := map[int]bool{}
	if prev != nil {
		for pIdx, pack := range prev.Packs {
			live := packLiveBytes[pIdx]
			if live == 0 {
				continue
			}
			tooOld := pack.CreatedUnix > 0 && now.Sub(time.Unix(pack.CreatedUnix, 0)) > maxAge
			lowRatio := pack.Bytes == 0 || float64(live)/float64(pack.Bytes) < minLive
			if tooOld || lowRatio {
				compactPack[pIdx] = true
			}
		}
	}

	// No-op detection for scheduled snapshots: identical volume_bytes and every
	// (chunkIndex, rawSHA256) matches, with 0 packs needing compaction.
	if params.Reason == "scheduled" && prev != nil && prev.VolumeBytes == volumeBytes &&
		len(scanned) == len(prev.Chunks) && len(compactPack) == 0 {
		identical := true
		for i, sc := range scanned {
			if prev.Chunks[i].Index != sc.cand.index || prev.Chunks[i].Hash != sc.hashHex {
				identical = false
				break
			}
		}
		if identical {
			return &ChunkedUploadResult{
				Unchanged:       true,
				Format:          ChunkFormat,
				UsedBytes:       usedBytes,
				JournalReplayed: replayed,
				RawReason:       rawReason,
				VolumeBytes:     volumeBytes,
			}, nil
		}
	}

	// Partition chunks into reused vs emit (new or compacted).
	var (
		newPacks        []PackRef
		oldToNewPack    = map[int]int{}
		newChunks       []ChunkEntry
		reusedChunks    int
		compactedChunks int
		freshChunks     int
	)
	type emitTask struct {
		cand    candidateChunk
		hash    [sha256.Size]byte
		hashHex string
		indices []uint64
	}
	var emitTasks []emitTask
	emitByHash := map[string]int{} // hashHex -> index into emitTasks

	for i, sc := range scanned {
		m := matches[i]
		// If matched pack is compacted, check whether another healthy pack holds this exact hash.
		if m.matched && compactPack[m.prev.Pack] {
			for _, alt := range prevByHash[sc.hashHex] {
				if !compactPack[alt.Pack] && packLiveBytes[alt.Pack] > 0 {
					m.prev = alt
					break
				}
			}
		}
		if m.matched && !compactPack[m.prev.Pack] {
			newPIdx, ok := oldToNewPack[m.prev.Pack]
			if !ok {
				newPIdx = len(newPacks)
				oldToNewPack[m.prev.Pack] = newPIdx
				newPacks = append(newPacks, prev.Packs[m.prev.Pack])
			}
			newChunks = append(newChunks, ChunkEntry{
				Index:  sc.cand.index,
				Pack:   newPIdx,
				Offset: m.prev.Offset,
				Length: m.prev.Length,
				Hash:   sc.hashHex,
			})
			reusedChunks++
			continue
		}
		if m.matched {
			compactedChunks++
		} else {
			freshChunks++
		}
		if idx, exists := emitByHash[sc.hashHex]; exists {
			emitTasks[idx].indices = append(emitTasks[idx].indices, sc.cand.index)
		} else {
			emitByHash[sc.hashHex] = len(emitTasks)
			emitTasks = append(emitTasks, emitTask{
				cand:    sc.cand,
				hash:    sc.hash,
				hashHex: sc.hashHex,
				indices: []uint64{sc.cand.index},
			})
		}
	}
	reusedPackCount := len(newPacks)

	// Pass 2: read, compress, and pack only new/compacted chunks into ~64 MiB packs.
	var (
		packBuf          bytes.Buffer
		uploadedPackSize uint64
		newPackCount     int
	)
	targetPack := c.targetPackSize()

	flushPack := func() error {
		if packBuf.Len() == 0 {
			return nil
		}
		packPath, err := makePackPath(params.UserID, params.ProjectID)
		if err != nil {
			return err
		}
		packMeta := map[string]string{"project_id": params.ProjectID, "kind": "pack"}
		if gid := params.Meta["guest_id"]; gid != "" {
			packMeta["guest_id"] = gid
		}
		h := sha256.New()
		rawPack := packBuf.Bytes()
		n, err := c.Blob.Upload(ctx, packPath, io.TeeReader(bytes.NewReader(rawPack), h), packMeta)
		if err != nil {
			return fmt.Errorf("upload pack %s: %w", packPath, err)
		}
		info, ok, err := c.Blob.Stat(ctx, packPath)
		if err != nil {
			return fmt.Errorf("stat pack %s: %w", packPath, err)
		}
		if !ok || info.Size != int64(n) {
			return fmt.Errorf("stat pack %s: store holds %d bytes of %d", packPath, info.Size, n)
		}
		newPacks = append(newPacks, PackRef{
			Path:        packPath,
			Bytes:       n,
			Sha256:      hex.EncodeToString(h.Sum(nil)),
			CreatedUnix: now.Unix(),
		})
		uploadedPackSize += n
		newPackCount++
		packBuf.Reset()
		return nil
	}

	if len(emitTasks) > 0 {
		type compressJob struct {
			task       emitTask
			compressed []byte
			err        error
			done       chan struct{}
		}
		pctx, pcancel := context.WithCancel(ctx)
		defer pcancel()

		own := make(chan struct{}, snapshotReaders)
		queue := make(chan *compressJob, snapshotReaders)
		bufPool := make(chan []byte, snapshotReaders)
		encPool := make(chan *zstd.Encoder, snapshotReaders)
		var encs []*zstd.Encoder
		for range snapshotReaders {
			bufPool <- alignedBuffer(int(chunkSize))
			enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
			if err != nil {
				for _, e := range encs {
					_ = e.Close()
				}
				return nil, fmt.Errorf("zstd encoder: %w", err)
			}
			encs = append(encs, enc)
			encPool <- enc
		}
		defer func() {
			for _, e := range encs {
				_ = e.Close()
			}
		}()

		go func() {
			defer close(queue)
			for _, task := range emitTasks {
				select {
				case own <- struct{}{}:
				case <-pctx.Done():
					return
				}
				var buf []byte
				select {
				case buf = <-bufPool:
				case <-pctx.Done():
					<-own
					return
				}
				var enc *zstd.Encoder
				select {
				case enc = <-encPool:
				case <-pctx.Done():
					bufPool <- buf
					<-own
					return
				}
				job := &compressJob{task: task, done: make(chan struct{})}
				go func(j *compressJob, b []byte, e *zstd.Encoder) {
					defer func() {
						encPool <- e
						bufPool <- b
						close(j.done)
					}()
					if err := readCandidateChunk(f, direct, j.task.cand, b); err != nil {
						j.err = err
						return
					}
					raw := b[:j.task.cand.len]
					if sha256.Sum256(raw) != j.task.hash {
						j.err = fmt.Errorf("chunk %d changed during snapshot upload", j.task.cand.index)
						return
					}
					j.compressed = e.EncodeAll(raw, nil)
				}(job, buf, enc)
				queue <- job
			}
		}()

		var firstErr error
		for job := range queue {
			<-job.done
			<-own
			if firstErr != nil {
				continue
			}
			if job.err != nil {
				firstErr = job.err
				pcancel()
				continue
			}
			if packBuf.Len() > 0 && uint64(packBuf.Len())+uint64(len(job.compressed)) > targetPack {
				if err := flushPack(); err != nil {
					firstErr = err
					pcancel()
					continue
				}
			}
			curPackIdx := len(newPacks)
			off := uint64(packBuf.Len())
			packBuf.Write(job.compressed)
			for _, idx := range job.task.indices {
				newChunks = append(newChunks, ChunkEntry{
					Index:  idx,
					Pack:   curPackIdx,
					Offset: off,
					Length: uint64(len(job.compressed)),
					Hash:   job.task.hashHex,
				})
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
		if err := flushPack(); err != nil {
			return nil, err
		}
	}

	slices.SortFunc(newChunks, func(a, b ChunkEntry) int {
		if a.Index < b.Index {
			return -1
		}
		if a.Index > b.Index {
			return 1
		}
		return 0
	})

	var totalPackBytes uint64
	for _, pk := range newPacks {
		totalPackBytes += pk.Bytes
	}

	manifest := &ChunkManifest{
		Version:      1,
		VolumeBytes:  volumeBytes,
		ChunkSize:    chunkSize,
		LogicalBytes: totalPackBytes,
		Packs:        newPacks,
		Chunks:       newChunks,
	}
	if manifest.Packs == nil {
		manifest.Packs = []PackRef{}
	}
	if manifest.Chunks == nil {
		manifest.Chunks = []ChunkEntry{}
	}

	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("marshal chunk manifest: %w", err)
	}
	payload := make([]byte, len(ChunkMagic)+len(manifestJSON))
	copy(payload[:len(ChunkMagic)], ChunkMagic)
	copy(payload[len(ChunkMagic):], manifestJSON)

	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, fmt.Errorf("zstd manifest encoder: %w", err)
	}
	compressedManifest := enc.EncodeAll(payload, nil)
	_ = enc.Close()

	manifestMeta := make(map[string]string, len(params.Meta)+1)
	for k, v := range params.Meta {
		manifestMeta[k] = v
	}
	manifestMeta["format"] = ChunkFormat

	mh := sha256.New()
	manifestBytes, err := c.Blob.Upload(ctx, params.BlobPath, io.TeeReader(bytes.NewReader(compressedManifest), mh), manifestMeta)
	if err != nil {
		return nil, fmt.Errorf("upload manifest: %w", err)
	}
	minfo, ok, err := c.Blob.Stat(ctx, params.BlobPath)
	if err != nil {
		return nil, fmt.Errorf("stat manifest: %w", err)
	}
	if !ok || minfo.Size != int64(manifestBytes) {
		return nil, fmt.Errorf("stat manifest: store holds %d bytes of %d", minfo.Size, manifestBytes)
	}
	manifestSha := hex.EncodeToString(mh.Sum(nil))

	// Best-effort atomic local index update; a cache write failure does not invalidate the uploaded snapshot.
	_ = c.saveLocalIndex(params.ProjectID, params.BlobPath, manifest)

	return &ChunkedUploadResult{
		BlobPath:        params.BlobPath,
		Bytes:           manifestBytes,
		UploadedBytes:   uploadedPackSize + manifestBytes,
		LogicalBytes:    totalPackBytes + manifestBytes,
		Sha256:          manifestSha,
		Unchanged:       false,
		Format:          ChunkFormat,
		Packs:           newPacks,
		UsedBytes:       usedBytes,
		JournalReplayed: replayed,
		RawReason:       rawReason,
		VolumeBytes:     volumeBytes,
		NewChunks:       freshChunks,
		ReusedChunks:    reusedChunks,
		CompactedChunks: compactedChunks,
		NewPacks:        newPackCount,
		ReusedPacks:     reusedPackCount,
	}, nil
}

func scanChunks(ctx context.Context, dev, direct *os.File, cands []candidateChunk, chunkSize int) ([]scannedChunk, error) {
	if len(cands) == 0 {
		return nil, nil
	}
	type scanResult struct {
		cand    candidateChunk
		nonZero bool
		hash    [sha256.Size]byte
		err     error
		done    chan struct{}
	}
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()

	own := make(chan struct{}, snapshotReaders)
	queue := make(chan *scanResult, snapshotReaders)
	bufPool := make(chan []byte, snapshotReaders)
	for range snapshotReaders {
		bufPool <- alignedBuffer(chunkSize)
	}

	go func() {
		defer close(queue)
		for _, cand := range cands {
			select {
			case own <- struct{}{}:
			case <-sctx.Done():
				return
			}
			var buf []byte
			select {
			case buf = <-bufPool:
			case <-sctx.Done():
				<-own
				return
			}
			r := &scanResult{cand: cand, done: make(chan struct{})}
			go func(res *scanResult, b []byte) {
				defer func() {
					bufPool <- b
					close(res.done)
				}()
				if err := readCandidateChunk(dev, direct, res.cand, b); err != nil {
					res.err = err
					return
				}
				raw := b[:res.cand.len]
				if isAllZero(raw) {
					return
				}
				res.nonZero = true
				res.hash = sha256.Sum256(raw)
			}(r, buf)
			queue <- r
		}
	}()

	var (
		out      []scannedChunk
		firstErr error
	)
	for res := range queue {
		<-res.done
		<-own
		if firstErr != nil {
			continue
		}
		if res.err != nil {
			firstErr = res.err
			scancel()
			continue
		}
		if res.nonZero {
			out = append(out, scannedChunk{
				cand:    res.cand,
				hash:    res.hash,
				hashHex: hex.EncodeToString(res.hash[:]),
			})
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func makePackPath(userID, projectID string) (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("pack id: %w", err)
	}
	name := hex.EncodeToString(raw[:]) + ".pack"
	if userID == "" {
		return path.Join(projectID, "packs", name), nil
	}
	return path.Join(userID, projectID, "packs", name), nil
}

// Restore downloads blobPath from c.Blob, verifies wantSha256 if non-empty,
// and restores either a chunked-v1 manifest or a legacy RPSXT001/raw stream onto dev.
func (c *ChunkedPipeline) Restore(ctx context.Context, dev, blobPath, userID, wantSha256 string) error {
	if c.Blob == nil {
		return errors.New("chunked restore: blob store is nil")
	}
	info, ok, err := c.Blob.Stat(ctx, blobPath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", blobPath, err)
	}
	if !ok {
		return fmt.Errorf("snapshot %s not found", blobPath)
	}
	want := strings.ToLower(wantSha256)
	pr, pw := io.Pipe()
	dlErr := make(chan error, 1)
	wh := sha256.New()
	keepOn := want != ""
	var feedClosed bool
	feed := writerFunc(func(p []byte) (int, error) {
		if feedClosed {
			return len(p), nil
		}
		if _, err := pw.Write(p); err != nil {
			if !keepOn {
				return 0, err
			}
			feedClosed = true
		}
		return len(p), nil
	})
	go func() {
		err := c.Blob.Download(ctx, blobPath, info.Version, io.MultiWriter(wh, feed))
		_ = pw.CloseWithError(err)
		dlErr <- err
	}()
	var (
		once   sync.Once
		dlRes  error
	)
	finish := func() error {
		once.Do(func() {
			_ = pr.Close()
			dlRes = <-dlErr
		})
		if dlRes != nil {
			return fmt.Errorf("download %s: %w", blobPath, dlRes)
		}
		if want != "" && hex.EncodeToString(wh.Sum(nil)) != want {
			return ErrChecksumMismatch
		}
		return nil
	}
	werr := c.RestoreStream(ctx, dev, blobPath, userID, pr, finish)
	if ferr := finish(); ferr != nil {
		return ferr
	}
	return werr
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// RestoreStream reads a compressed snapshot stream from r. If the decompressed
// bytes begin with RPSCH001, it calls verifyDownload (so the manifest blob's
// SHA-256 is verified before any pack is downloaded) and runs chunked restore.
// Otherwise it delegates to the existing RPSXT001 extent or raw restore path.
func (c *ChunkedPipeline) RestoreStream(ctx context.Context, dev, blobPath, userID string, r io.Reader, verifyDownload func() error) error {
	p := c.pipeline()
	argv := []string{"zstd", "-d", "-q", "-c"}
	if p.Sandbox {
		argv = shell.SandboxedFilter(argv...)
	}
	zs, err := p.R.Start(ctx, r, argv...)
	if err != nil {
		return fmt.Errorf("zstd -d: %w", err)
	}
	go func() { _, _ = io.Copy(io.Discard, zs.Stderr()) }()
	br := bufio.NewReaderSize(zs.Stdout(), 1<<20)
	head, _ := br.Peek(len(ChunkMagic))
	if string(head) == ChunkMagic {
		_, _ = br.Discard(len(ChunkMagic))
		raw, rerr := io.ReadAll(io.LimitReader(br, maxManifestJSONBytes+1))
		if rerr != nil {
			_ = zs.Kill()
		}
		_, _ = io.Copy(io.Discard, br)
		zsErr := zs.Wait()
		if verifyDownload != nil {
			if verr := verifyDownload(); verr != nil {
				return verr
			}
		}
		if rerr != nil {
			return fmt.Errorf("reading chunk manifest: %w", rerr)
		}
		if zsErr != nil {
			return fmt.Errorf("zstd -d: %w", zsErr)
		}
		if int64(len(raw)) > maxManifestJSONBytes {
			return fmt.Errorf("chunk manifest exceeds %d bytes", maxManifestJSONBytes)
		}
		var m ChunkManifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("parse chunk manifest: %w", err)
		}
		return c.RestoreManifest(ctx, dev, blobPath, userID, &m)
	}
	if string(head) == extentMagic {
		werr := p.writeExtentStream(dev, br)
		if werr != nil {
			_ = zs.Kill()
		}
		_, _ = io.Copy(io.Discard, br)
		zsErr := zs.Wait()
		if werr != nil {
			return werr
		}
		if zsErr != nil {
			return fmt.Errorf("zstd -d: %w", zsErr)
		}
		return nil
	}
	werr := writeRawStream(dev, br)
	if werr != nil {
		_ = zs.Kill()
	}
	_, _ = io.Copy(io.Discard, br)
	zsErr := zs.Wait()
	if werr != nil {
		return werr
	}
	if zsErr != nil {
		return fmt.Errorf("zstd -d: %w", zsErr)
	}
	return nil
}

// RestoreManifest validates m, downloads all referenced packs concurrently,
// verifies every pack's SHA-256, decompresses each pack's referenced frames
// through a single zstd -d -q -c (sandboxed when Pipeline.Sandbox is set),
// verifies every chunk's uncompressed SHA-256, and writes via extentWriter.
func (c *ChunkedPipeline) RestoreManifest(ctx context.Context, dev, blobPath, userID string, m *ChunkManifest) error {
	if c.Blob == nil {
		return errors.New("chunked restore: blob store is nil")
	}
	if err := validateManifest(m, blobPath, userID); err != nil {
		return fmt.Errorf("invalid chunk manifest: %w", err)
	}
	p := c.pipeline()
	if p.GrowToSnapshot {
		fi, err := os.Stat(dev)
		if err == nil && fi.Mode().IsRegular() && uint64(fi.Size()) < m.VolumeBytes {
			if err := os.Truncate(dev, int64(m.VolumeBytes)); err != nil {
				return fmt.Errorf("grow device to %d: %w", m.VolumeBytes, err)
			}
		}
	}

	return withDevice(dev, func(f, d *os.File) error {
		devSize, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return fmt.Errorf("device size: %w", err)
		}
		if uint64(devSize) < m.VolumeBytes {
			return fmt.Errorf("snapshot volume_bytes %d exceeds device size %d", m.VolumeBytes, devSize)
		}
		if len(m.Chunks) == 0 {
			return f.Sync()
		}

		// Group chunks by pack index and deduplicate frames sharing (Offset, Length).
		type frameJob struct {
			offset  uint64
			length  uint64
			rawLen  uint64
			hash    string
			indices []uint64
		}
		packFrames := make([][]frameJob, len(m.Packs))
		packFrameIdx := make([]map[uint64]int, len(m.Packs))
		for _, ch := range m.Chunks {
			off := ch.Index * m.ChunkSize
			rawLen := min(m.ChunkSize, m.VolumeBytes-off)
			if packFrameIdx[ch.Pack] == nil {
				packFrameIdx[ch.Pack] = map[uint64]int{}
			}
			if fi, exists := packFrameIdx[ch.Pack][ch.Offset]; exists {
				packFrames[ch.Pack][fi].indices = append(packFrames[ch.Pack][fi].indices, ch.Index)
			} else {
				packFrameIdx[ch.Pack][ch.Offset] = len(packFrames[ch.Pack])
				packFrames[ch.Pack] = append(packFrames[ch.Pack], frameJob{
					offset:  ch.Offset,
					length:  ch.Length,
					rawLen:  rawLen,
					hash:    ch.Hash,
					indices: []uint64{ch.Index},
				})
			}
		}
		for pIdx := range packFrames {
			slices.SortFunc(packFrames[pIdx], func(a, b frameJob) int {
				if a.offset < b.offset {
					return -1
				}
				if a.offset > b.offset {
					return 1
				}
				return 0
			})
		}

		ew := newExtentWriterSize(f, d, int(m.ChunkSize))
		defer func() { _ = ew.close() }()

		var (
			writeMu  sync.Mutex
			errMu    sync.Mutex
			firstErr error
			wg       sync.WaitGroup
		)
		rctx, rcancel := context.WithCancel(ctx)
		defer rcancel()

		recordErr := func(err error) {
			if err == nil {
				return
			}
			errMu.Lock()
			if firstErr == nil || (errors.Is(err, ErrChecksumMismatch) && !errors.Is(firstErr, ErrChecksumMismatch)) {
				firstErr = err
			}
			errMu.Unlock()
			rcancel()
		}

		sem := make(chan struct{}, c.restoreConcurrency())
		for pIdx, frames := range packFrames {
			if len(frames) == 0 {
				continue
			}
			pack := m.Packs[pIdx]
			acquired := false
			select {
			case sem <- struct{}{}:
				acquired = true
			case <-rctx.Done():
			}
			if !acquired {
				break
			}
			if rctx.Err() != nil {
				<-sem
				break
			}
			wg.Add(1)
			go func(pack PackRef, frames []frameJob) {
				defer func() {
					<-sem
					wg.Done()
				}()
				// Download entire pack and verify its SHA-256 and byte length before decompressing.
				var buf bytes.Buffer
				buf.Grow(int(pack.Bytes))
				ph := sha256.New()
				if err := c.Blob.Download(rctx, pack.Path, "", io.MultiWriter(&buf, ph)); err != nil {
					recordErr(fmt.Errorf("download pack %s: %w", pack.Path, err))
					return
				}
				packData := buf.Bytes()
				if uint64(len(packData)) != pack.Bytes || hex.EncodeToString(ph.Sum(nil)) != pack.Sha256 {
					recordErr(fmt.Errorf("pack %s: %w", pack.Path, ErrChecksumMismatch))
					return
				}

				// Concatenate referenced compressed frames and stream through one zstd -d -q -c.
				readers := make([]io.Reader, len(frames))
				for i, fr := range frames {
					readers[i] = bytes.NewReader(packData[fr.offset : fr.offset+fr.length])
				}
				argv := []string{"zstd", "-d", "-q", "-c"}
				if p.Sandbox {
					argv = shell.SandboxedFilter(argv...)
				}
				zs, err := p.R.Start(rctx, io.MultiReader(readers...), argv...)
				if err != nil {
					recordErr(fmt.Errorf("zstd -d pack %s: %w", pack.Path, err))
					return
				}
				go func() { _, _ = io.Copy(io.Discard, zs.Stderr()) }()

				var streamErr error
				for _, fr := range frames {
					if rctx.Err() != nil {
						streamErr = rctx.Err()
						break
					}
					wbuf, err := ew.buffer()
					if err != nil {
						streamErr = err
						break
					}
					if _, err := io.ReadFull(zs.Stdout(), wbuf[:fr.rawLen]); err != nil {
						ew.release(wbuf)
						streamErr = fmt.Errorf("decompress pack %s chunk %d: %w", pack.Path, fr.indices[0], err)
						break
					}
					sum := sha256.Sum256(wbuf[:fr.rawLen])
					if hex.EncodeToString(sum[:]) != fr.hash {
						ew.release(wbuf)
						streamErr = fmt.Errorf("chunk %d: %w", fr.indices[0], ErrChecksumMismatch)
						break
					}
					// If multiple chunk indices deduplicated to this frame, copy before releasing wbuf
					// so we never hold two extentWriter buffers simultaneously (safe in buffered mode).
					var dup []byte
					if len(fr.indices) > 1 {
						dup = make([]byte, fr.rawLen)
						copy(dup, wbuf[:fr.rawLen])
					}
					writeMu.Lock()
					werr := ew.write(fr.indices[0]*m.ChunkSize, wbuf, 0, int(fr.rawLen))
					writeMu.Unlock()
					if werr != nil {
						streamErr = werr
						break
					}
					for _, idx := range fr.indices[1:] {
						dbuf, err := ew.buffer()
						if err != nil {
							streamErr = err
							break
						}
						copy(dbuf[:fr.rawLen], dup)
						writeMu.Lock()
						werr := ew.write(idx*m.ChunkSize, dbuf, 0, int(fr.rawLen))
						writeMu.Unlock()
						if werr != nil {
							streamErr = werr
							break
						}
					}
					if streamErr != nil {
						break
					}
				}
				if streamErr != nil {
					_ = zs.Kill()
					_, _ = io.Copy(io.Discard, zs.Stdout())
					_ = zs.Wait()
					recordErr(streamErr)
					return
				}
				// Ensure no trailing uncompressed bytes remain after the expected chunks.
				var extra [1]byte
				n, _ := zs.Stdout().Read(extra[:])
				if n > 0 {
					_ = zs.Kill()
					_, _ = io.Copy(io.Discard, zs.Stdout())
					_ = zs.Wait()
					recordErr(fmt.Errorf("pack %s: unexpected trailing decompressed bytes", pack.Path))
					return
				}
				if err := zs.Wait(); err != nil {
					recordErr(fmt.Errorf("zstd -d pack %s: %w", pack.Path, err))
					return
				}
			}(pack, frames)
		}

		wg.Wait()
		werr := ew.close()
		if firstErr != nil {
			return firstErr
		}
		if werr != nil {
			return werr
		}
		return f.Sync()
	})
}

func validateManifest(m *ChunkManifest, blobPath, userID string) error {
	if m == nil {
		return errors.New("nil manifest")
	}
	if m.Version != 1 {
		return fmt.Errorf("unsupported manifest version %d", m.Version)
	}
	if m.ChunkSize == 0 || m.ChunkSize > maxChunkSize {
		return fmt.Errorf("invalid chunk_size %d", m.ChunkSize)
	}
	for i, pk := range m.Packs {
		if err := validatePackPath(blobPath, pk.Path, userID); err != nil {
			return fmt.Errorf("pack %d: %w", i, err)
		}
		if pk.Bytes == 0 {
			return fmt.Errorf("pack %d: zero bytes", i)
		}
		if !isValidHexSHA256(pk.Sha256) {
			return fmt.Errorf("pack %d: invalid sha256", i)
		}
	}
	type frameKey struct {
		pack   int
		offset uint64
	}
	type frameExpect struct {
		length uint64
		rawLen uint64
		hash   string
	}
	seenIdx := make(map[uint64]bool, len(m.Chunks))
	seenFrame := make(map[frameKey]frameExpect, len(m.Chunks))
	for i, ch := range m.Chunks {
		if ch.Pack < 0 || ch.Pack >= len(m.Packs) {
			return fmt.Errorf("chunk %d: pack index %d out of range", i, ch.Pack)
		}
		pk := m.Packs[ch.Pack]
		if ch.Length == 0 || ch.Offset > pk.Bytes || ch.Length > pk.Bytes-ch.Offset {
			return fmt.Errorf("chunk %d: range %d+%d out of pack bounds %d", i, ch.Offset, ch.Length, pk.Bytes)
		}
		if !isValidHexSHA256(ch.Hash) {
			return fmt.Errorf("chunk %d: invalid sha256", i)
		}
		if m.VolumeBytes == 0 || ch.Index > (m.VolumeBytes-1)/m.ChunkSize {
			return fmt.Errorf("chunk %d: index %d out of volume bounds (%d bytes)", i, ch.Index, m.VolumeBytes)
		}
		if seenIdx[ch.Index] {
			return fmt.Errorf("chunk %d: duplicate chunk index %d", i, ch.Index)
		}
		seenIdx[ch.Index] = true

		off := ch.Index * m.ChunkSize
		rawLen := min(m.ChunkSize, m.VolumeBytes-off)
		fk := frameKey{pack: ch.Pack, offset: ch.Offset}
		if prev, ok := seenFrame[fk]; ok {
			if prev.length != ch.Length || prev.rawLen != rawLen || prev.hash != ch.Hash {
				return fmt.Errorf("chunk %d: conflicting frame reuse at pack %d offset %d", i, ch.Pack, ch.Offset)
			}
		} else {
			seenFrame[fk] = frameExpect{length: ch.Length, rawLen: rawLen, hash: ch.Hash}
		}
	}
	return nil
}

func validatePackPath(blobPath, packPath, userID string) error {
	if packPath == "" || strings.HasPrefix(packPath, "/") || strings.Contains(packPath, "\\") || strings.Contains(packPath, "..") {
		return fmt.Errorf("invalid pack path %q", packPath)
	}
	if path.Clean(packPath) != packPath {
		return fmt.Errorf("non-canonical pack path %q", packPath)
	}
	if blobPath == "" || strings.HasPrefix(blobPath, "/") || strings.Contains(blobPath, "\\") || strings.Contains(blobPath, "..") {
		return fmt.Errorf("invalid blob path %q", blobPath)
	}
	dir := path.Dir(blobPath)
	if dir == "." || dir == "/" || dir == "" {
		return fmt.Errorf("blob path %q has no project directory", blobPath)
	}
	dirParts := strings.Split(dir, "/")
	if len(dirParts) != 1 && len(dirParts) != 2 {
		return fmt.Errorf("blob path %q has unexpected directory depth", blobPath)
	}
	for _, seg := range dirParts {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("blob path %q has invalid segment", blobPath)
		}
	}
	if userID != "" && len(dirParts) == 2 && dirParts[0] != userID {
		return fmt.Errorf("pack path %q does not match user", packPath)
	}
	prefix := dir + "/packs/"
	if !strings.HasPrefix(packPath, prefix) {
		return fmt.Errorf("pack path %q outside %q", packPath, prefix)
	}
	base := strings.TrimPrefix(packPath, prefix)
	if strings.Contains(base, "/") || !strings.HasSuffix(base, ".pack") {
		return fmt.Errorf("invalid pack filename %q", base)
	}
	id := strings.TrimSuffix(base, ".pack")
	if id == "" {
		return fmt.Errorf("empty pack id in %q", packPath)
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') && ch != '-' {
			return fmt.Errorf("invalid pack id %q", id)
		}
	}
	return nil
}

func isValidHexSHA256(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f') {
			return false
		}
	}
	return true
}
