package workspace

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	legacyAttachmentDir   = "/tmp/repose-paste"
	maxAttachmentBytes    = 50 << 20  // 50 MiB per file
	maxAttachmentDirBytes = 512 << 20 // 512 MiB total directory cap
	attachmentSweepAge    = 30 * 24 * time.Hour
	attachmentGraceWindow = 1 * time.Hour
	attachmentSniffBytes  = 4096
	maxAttachmentNameLen  = 96
)

// defaultAttachmentDir resolves the persistent directory for Workspace chat
// attachments: $XDG_STATE_HOME/repose/workspace-attachments when
// XDG_STATE_HOME is an absolute path, otherwise
// ~/.local/state/repose/workspace-attachments, falling back to
// /tmp/repose-paste only if os.UserHomeDir() fails.
func defaultAttachmentDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "repose", "workspace-attachments")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".local", "state", "repose", "workspace-attachments")
	}
	return legacyAttachmentDir
}

var (
	// ErrAttachmentTooLarge is returned when an upload exceeds the 50 MB limit.
	ErrAttachmentTooLarge = errors.New("file exceeds 50 MB limit; use repose cp for larger files")
	// ErrAttachmentStorageFull is returned when total stored attachments exceed the directory cap.
	ErrAttachmentStorageFull = errors.New("attachment storage cap exceeded")
	// ErrAttachmentBlocked is returned when an upload violates paste safety rules.
	ErrAttachmentBlocked = errors.New("attachment blocked")
	// ErrAttachmentNotFound is returned when an attachment ID is invalid or missing.
	ErrAttachmentNotFound = errors.New("attachment not found")
)

var (
	attachmentIDRe = regexp.MustCompile(`^att-[0-9a-f]{16}$`)
	pngMagicHeader = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
)

// StoredAttachment describes a file persisted by AttachmentStore.
// JSON tags align with AttachmentRef in apps/web/src/lib/workspace/types.ts.
type StoredAttachment struct {
	ID         string `json:"id"`
	Machine    string `json:"-"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // "image" | "file"
	Path       string `json:"path"`
	MIME       string `json:"mime"`
	Size       int64  `json:"size_bytes"`
	IsImage    bool   `json:"is_image"`
	PreviewURL string `json:"url"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
}

// ToAttachmentRef converts StoredAttachment into the canonical AttachmentRef wire type.
func (a StoredAttachment) ToAttachmentRef() AttachmentRef {
	return AttachmentRef{
		ID:         a.ID,
		Name:       a.Name,
		Kind:       a.Kind,
		Path:       a.Path,
		MIME:       a.MIME,
		Size:       a.Size,
		SizeBytes:  a.Size,
		IsImage:    a.IsImage,
		PreviewURL: a.PreviewURL,
		URL:        a.PreviewURL,
		Width:      a.Width,
		Height:     a.Height,
	}
}

// OpenedAttachment holds validated metadata and disk path for serving an attachment.
type OpenedAttachment struct {
	ID      string
	Name    string
	Path    string
	MIME    string
	Size    int64
	IsImage bool
}

// AttachmentStore stores uploaded files and captured screenshots inside a
// persistent attachment directory (default ~/.local/state/repose/workspace-attachments)
// with strict safety, permission, size, and bounded retention limits.
type AttachmentStore struct {
	baseDir         string
	legacyDir       string // read-only fallback for pre-upgrade uploads (/tmp/repose-paste)
	maxBytes        int64
	maxDir          int64
	graceWindow     time.Duration
	referencedIDsFn func() map[string]struct{}

	mu    sync.RWMutex
	index map[string]StoredAttachment
}

// NewAttachmentStore creates an AttachmentStore rooted at baseDir.
// When baseDir is empty, it uses defaultAttachmentDir() and enables a read-only
// fallback lookup in /tmp/repose-paste for in-flight pre-upgrade uploads.
func NewAttachmentStore(baseDir string) *AttachmentStore {
	baseDir = strings.TrimSpace(baseDir)
	useDefault := baseDir == ""
	if useDefault {
		baseDir = defaultAttachmentDir()
	}
	cleaned := filepath.Clean(baseDir)
	legacyDir := ""
	if useDefault && cleaned != filepath.Clean(legacyAttachmentDir) {
		legacyDir = filepath.Clean(legacyAttachmentDir)
	}
	return &AttachmentStore{
		baseDir:     cleaned,
		legacyDir:   legacyDir,
		maxBytes:    maxAttachmentBytes,
		maxDir:      maxAttachmentDirBytes,
		graceWindow: attachmentGraceWindow,
		index:       make(map[string]StoredAttachment),
	}
}

// SetReferencedIDsFunc registers a callback returning attachment IDs currently
// referenced by threads so directory-budget enforcement avoids evicting live
// attachments before unreferenced ones.
func (s *AttachmentStore) SetReferencedIDsFunc(fn func() map[string]struct{}) {
	s.mu.Lock()
	s.referencedIDsFn = fn
	s.mu.Unlock()
}

// BaseDir returns the directory where attachments are stored.
func (s *AttachmentStore) BaseDir() string {
	return s.baseDir
}

func attachmentIndexKey(machine, id string) string {
	return machine + "\x00" + id
}

// Save validates and stores an uploaded file stream for machine.
func (s *AttachmentStore) Save(machine, filename string, r io.Reader) (StoredAttachment, error) {
	if r == nil {
		return StoredAttachment{}, fmt.Errorf("%w: empty upload stream", ErrAttachmentBlocked)
	}
	machine = strings.TrimSpace(machine)
	if !isSafeSlug(machine) {
		return StoredAttachment{}, fmt.Errorf("%w: invalid machine", ErrAttachmentBlocked)
	}
	if err := validateRawFilename(filename); err != nil {
		return StoredAttachment{}, err
	}
	cleanName := sanitizeAttachmentFilename(filename)
	if cleanName == "" || strings.HasPrefix(cleanName, ".") || strings.Contains(cleanName, "..") {
		return StoredAttachment{}, fmt.Errorf("%w: invalid filename", ErrAttachmentBlocked)
	}
	if isBlockedSecretFilename(cleanName) {
		return StoredAttachment{}, fmt.Errorf("%w: private keys and secret files cannot be attached", ErrAttachmentBlocked)
	}

	machineDir, err := s.ensureMachineDir(machine)
	if err != nil {
		return StoredAttachment{}, err
	}

	id, err := newAttachmentID()
	if err != nil {
		return StoredAttachment{}, err
	}

	tmpPath := filepath.Join(machineDir, ".tmp-"+id)
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return StoredAttachment{}, fmt.Errorf("create attachment temp file: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if cleanupTmp {
			_ = os.Remove(tmpPath)
			// Remove empty machine subdirectory if nothing was committed yet.
			_ = os.Remove(machineDir)
		}
	}()

	// Stream upload while capturing the leading chunk for MIME + private-key inspection.
	var sniffBuf bytes.Buffer
	var written int64
	buf := make([]byte, 32<<10)
	limit := s.maxBytes
	if limit <= 0 {
		limit = maxAttachmentBytes
	}

	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			written += int64(n)
			if written > limit {
				return StoredAttachment{}, ErrAttachmentTooLarge
			}
			if sniffBuf.Len() < attachmentSniffBytes {
				remain := attachmentSniffBytes - sniffBuf.Len()
				if n < remain {
					remain = n
				}
				_, _ = sniffBuf.Write(buf[:remain])
			}
			if _, werr := f.Write(buf[:n]); werr != nil {
				return StoredAttachment{}, fmt.Errorf("write attachment: %w", werr)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return StoredAttachment{}, fmt.Errorf("read attachment: %w", rerr)
		}
	}

	if written == 0 {
		return StoredAttachment{}, fmt.Errorf("%w: empty file", ErrAttachmentBlocked)
	}
	if containsPrivateKeyHeader(sniffBuf.Bytes()) {
		return StoredAttachment{}, fmt.Errorf("%w: private keys and secret files cannot be attached", ErrAttachmentBlocked)
	}

	if err := f.Close(); err != nil {
		f = nil
		return StoredAttachment{}, fmt.Errorf("close attachment: %w", err)
	}
	f = nil

	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return StoredAttachment{}, fmt.Errorf("chmod attachment: %w", err)
	}

	// Maintain total directory budget before committing.
	if err := s.enforceDirBudget(written); err != nil {
		return StoredAttachment{}, err
	}

	dstPath := filepath.Join(machineDir, id+"-"+cleanName)
	if filepath.Dir(dstPath) != machineDir {
		return StoredAttachment{}, fmt.Errorf("%w: invalid path", ErrAttachmentBlocked)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return StoredAttachment{}, fmt.Errorf("commit attachment: %w", err)
	}
	cleanupTmp = false

	mimeType := detectAttachmentMIME(cleanName, sniffBuf.Bytes())
	isImg := false
	kind := "file"
	var width, height int
	if isSafeRasterImageMIME(mimeType) {
		if w, h, ok := verifyAndDecodeImage(dstPath, mimeType); ok {
			isImg = true
			kind = "image"
			width, height = w, h
		} else {
			mimeType = "application/octet-stream"
		}
	}

	att := StoredAttachment{
		ID:         id,
		Machine:    machine,
		Name:       cleanName,
		Kind:       kind,
		Path:       dstPath,
		MIME:       mimeType,
		Size:       written,
		IsImage:    isImg,
		PreviewURL: attachmentPreviewURL(machine, id),
		Width:      width,
		Height:     height,
	}

	s.mu.Lock()
	s.index[attachmentIndexKey(machine, id)] = att
	s.mu.Unlock()

	return att, nil
}

// SavePNGBytes validates and stores raw PNG bytes through the same AttachmentStore rules.
func (s *AttachmentStore) SavePNGBytes(machine, name string, png []byte) (StoredAttachment, error) {
	if len(png) == 0 {
		return StoredAttachment{}, fmt.Errorf("%w: empty screenshot", ErrAttachmentBlocked)
	}
	limit := s.maxBytes
	if limit <= 0 {
		limit = maxAttachmentBytes
	}
	if int64(len(png)) > limit {
		return StoredAttachment{}, ErrAttachmentTooLarge
	}
	if !isPNGBytes(png) {
		return StoredAttachment{}, fmt.Errorf("%w: invalid PNG payload", ErrAttachmentBlocked)
	}

	name = strings.TrimSpace(name)
	if name == "" {
		name = fmt.Sprintf("capture-%s.png", time.Now().UTC().Format("20060102-150405"))
	}
	if !strings.HasSuffix(strings.ToLower(name), ".png") {
		name += ".png"
	}
	return s.Save(machine, name, bytes.NewReader(png))
}

// Open validates machine and id strictly and returns the stored file's path and MIME metadata.
func (s *AttachmentStore) Open(machine, id string) (OpenedAttachment, error) {
	machine = strings.TrimSpace(machine)
	if !isSafeSlug(machine) || !attachmentIDRe.MatchString(id) {
		return OpenedAttachment{}, ErrAttachmentNotFound
	}

	if err := verifyDirNoSymlink(s.baseDir); err == nil {
		machineDir := filepath.Join(s.baseDir, machine)
		if filepath.Dir(machineDir) != s.baseDir {
			return OpenedAttachment{}, ErrAttachmentNotFound
		}
		if merr := verifyDirNoSymlink(machineDir); merr == nil {
			idxKey := attachmentIndexKey(machine, id)
			s.mu.RLock()
			cached, ok := s.index[idxKey]
			s.mu.RUnlock()

			if ok && cached.Machine == machine {
				if st, err := os.Lstat(cached.Path); err == nil && st.Mode().IsRegular() && filepath.Dir(cached.Path) == machineDir {
					return OpenedAttachment{
						ID:      cached.ID,
						Name:    cached.Name,
						Path:    cached.Path,
						MIME:    cached.MIME,
						Size:    st.Size(),
						IsImage: cached.IsImage,
					}, nil
				}
				s.mu.Lock()
				delete(s.index, idxKey)
				s.mu.Unlock()
			}

			// Fallback disk lookup within machine's directory so attachments remain readable after restart.
			if opened, width, height, err := openAttachmentInDir(machineDir, id); err == nil {
				kind := "file"
				if opened.IsImage {
					kind = "image"
				}
				s.mu.Lock()
				s.index[idxKey] = StoredAttachment{
					ID:         opened.ID,
					Machine:    machine,
					Name:       opened.Name,
					Kind:       kind,
					Path:       opened.Path,
					MIME:       opened.MIME,
					Size:       opened.Size,
					IsImage:    opened.IsImage,
					PreviewURL: attachmentPreviewURL(machine, opened.ID),
					Width:      width,
					Height:     height,
				}
				s.mu.Unlock()
				return opened, nil
			}
		} else if !os.IsNotExist(merr) {
			return OpenedAttachment{}, ErrAttachmentNotFound
		}
	} else if !os.IsNotExist(err) {
		return OpenedAttachment{}, ErrAttachmentNotFound
	}

	// Read-only legacy fallback for in-flight pre-upgrade uploads in /tmp/repose-paste.
	if s.legacyDir != "" {
		if err := verifyDirNoSymlink(s.legacyDir); err != nil {
			return OpenedAttachment{}, ErrAttachmentNotFound
		}
		legacyMachineDir := filepath.Join(s.legacyDir, machine)
		if filepath.Dir(legacyMachineDir) != s.legacyDir {
			return OpenedAttachment{}, ErrAttachmentNotFound
		}
		if err := verifyDirNoSymlink(legacyMachineDir); err != nil {
			return OpenedAttachment{}, ErrAttachmentNotFound
		}
		opened, _, _, err := openAttachmentInDir(legacyMachineDir, id)
		return opened, err
	}

	return OpenedAttachment{}, ErrAttachmentNotFound
}

func openAttachmentInDir(machineDir, id string) (OpenedAttachment, int, int, error) {
	entries, err := os.ReadDir(machineDir)
	if err != nil {
		return OpenedAttachment{}, 0, 0, ErrAttachmentNotFound
	}
	prefix := id + "-"
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		fullPath := filepath.Join(machineDir, entry.Name())
		if filepath.Dir(fullPath) != machineDir {
			continue
		}
		st, err := os.Lstat(fullPath)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		origName := strings.TrimPrefix(entry.Name(), prefix)
		sniff, err := readLeadingBytesNoFollow(fullPath, attachmentSniffBytes)
		if err != nil {
			continue
		}
		mimeType := detectAttachmentMIME(origName, sniff)
		isImg := false
		var width, height int
		if isSafeRasterImageMIME(mimeType) {
			if w, h, ok := verifyAndDecodeImage(fullPath, mimeType); ok {
				isImg = true
				width, height = w, h
			} else {
				mimeType = "application/octet-stream"
			}
		}
		return OpenedAttachment{
			ID:      id,
			Name:    origName,
			Path:    fullPath,
			MIME:    mimeType,
			Size:    st.Size(),
			IsImage: isImg,
		}, width, height, nil
	}
	return OpenedAttachment{}, 0, 0, ErrAttachmentNotFound
}

// Resolve looks up id strictly within machine's AttachmentStore directory and returns a
// server-verified AttachmentRef with its canonical paste path and preview URL.
func (s *AttachmentStore) Resolve(machine, id string) (AttachmentRef, error) {
	opened, err := s.Open(machine, id)
	if err != nil {
		return AttachmentRef{}, err
	}

	var width, height int
	s.mu.RLock()
	if cached, ok := s.index[attachmentIndexKey(machine, id)]; ok {
		width = cached.Width
		height = cached.Height
	}
	s.mu.RUnlock()

	if opened.IsImage && (width == 0 || height == 0) {
		width, height, _ = verifyAndDecodeImage(opened.Path, opened.MIME)
	}

	kind := "file"
	if opened.IsImage {
		kind = "image"
	}
	previewURL := attachmentPreviewURL(machine, opened.ID)
	return normalizeAttachmentRef(AttachmentRef{
		ID:         opened.ID,
		Name:       opened.Name,
		Kind:       kind,
		Path:       opened.Path,
		MIME:       opened.MIME,
		Size:       opened.Size,
		SizeBytes:  opened.Size,
		IsImage:    opened.IsImage,
		PreviewURL: previewURL,
		URL:        previewURL,
		Width:      width,
		Height:     height,
	}), nil
}

// WriteHeaders writes hardened response headers for serving an attachment.
func (a OpenedAttachment) WriteHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", a.MIME)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	if a.ID != "" {
		w.Header().Set("ETag", `"`+a.ID+`"`)
	}
	safeName := sanitizeHeaderFilename(a.Name)
	if a.IsImage {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'")
		w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", safeName))
	} else {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", safeName))
	}
}

// ServeAttachment serves the attachment identified by (machine, id) with safe security headers.
func (s *AttachmentStore) ServeAttachment(w http.ResponseWriter, r *http.Request, machine, id string) error {
	opened, err := s.Open(machine, id)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(opened.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return ErrAttachmentNotFound
	}
	defer func() { _ = f.Close() }()

	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return ErrAttachmentNotFound
	}
	opened.WriteHeaders(w)
	if etagMatches(r.Header.Get("If-None-Match"), `"`+opened.ID+`"`) {
		w.WriteHeader(http.StatusNotModified)
		return nil
	}
	http.ServeContent(w, r, opened.Name, st.ModTime(), f)
	return nil
}

// SweepOlderThan deletes unreferenced stored files in baseDir (and per-machine
// subdirs) whose modification time is older than maxAge while respecting the
// in-flight upload grace window.
func (s *AttachmentStore) SweepOlderThan(maxAge time.Duration) (int, error) {
	if maxAge <= 0 {
		maxAge = attachmentSweepAge
	}
	return s.sweep(nil, maxAge, 0, false)
}

// Sweep enforces bounded retention on baseDir in two passes:
//
// Pass 1 deletes unreferenced attachments older than maxAge (default 30 days)
// and abandoned .tmp-att-* files older than the in-flight grace window (1h),
// never deleting any file uploaded within the grace window.
//
// Pass 2 enforces maxTotalBytes (default 512 MiB) by evicting oldest-mtime
// unreferenced attachments first, then oldest-mtime referenced attachments if
// total bytes still exceed maxTotalBytes, while still skipping files within the
// in-flight grace window.
func (s *AttachmentStore) Sweep(referencedIDs map[string]struct{}, maxAge time.Duration, maxTotalBytes int64) (int, error) {
	if maxAge <= 0 {
		maxAge = attachmentSweepAge
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = s.effectiveMaxDir()
	}
	return s.sweep(referencedIDs, maxAge, maxTotalBytes, true)
}

func (s *AttachmentStore) effectiveMaxDir() int64 {
	if s.maxDir > 0 {
		return s.maxDir
	}
	return maxAttachmentDirBytes
}

func (s *AttachmentStore) effectiveGrace() time.Duration {
	if s.graceWindow > 0 {
		return s.graceWindow
	}
	return attachmentGraceWindow
}

func extractAttachmentID(name string) string {
	if len(name) < 20 || !strings.HasPrefix(name, "att-") {
		return ""
	}
	if len(name) > 20 && name[20] != '-' {
		return ""
	}
	candidate := name[:20]
	if !attachmentIDRe.MatchString(candidate) {
		return ""
	}
	return candidate
}

type sweptAttachmentFile struct {
	machine    string
	id         string
	path       string
	size       int64
	modTime    time.Time
	isTemp     bool
	referenced bool
	inGrace    bool
	removed    bool
}

func (s *AttachmentStore) sweep(referencedIDs map[string]struct{}, maxAge time.Duration, maxTotalBytes int64, enforceCap bool) (int, error) {
	if err := verifyDirNoSymlink(s.baseDir); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	entries, err := os.ReadDir(s.baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	now := time.Now()
	ageCutoff := now.Add(-maxAge)
	graceCutoff := now.Add(-s.effectiveGrace())

	var files []sweptAttachmentFile
	addFile := func(machine, name, fullPath string, info os.FileInfo) {
		isTemp := strings.HasPrefix(name, ".tmp-att-")
		isAtt := strings.HasPrefix(name, "att-")
		if !isTemp && !isAtt {
			return
		}
		id := ""
		if isAtt {
			id = extractAttachmentID(name)
		}
		referenced := false
		if !isTemp && id != "" && referencedIDs != nil {
			_, referenced = referencedIDs[id]
		}
		files = append(files, sweptAttachmentFile{
			machine:    machine,
			id:         id,
			path:       fullPath,
			size:       info.Size(),
			modTime:    info.ModTime(),
			isTemp:     isTemp,
			referenced: referenced,
			inGrace:    !info.ModTime().Before(graceCutoff),
		})
	}

	scanDir := func(dir, machine string) {
		items, rerr := os.ReadDir(dir)
		if rerr != nil {
			return
		}
		for _, entry := range items {
			name := entry.Name()
			if !strings.HasPrefix(name, "att-") && !strings.HasPrefix(name, ".tmp-att-") {
				continue
			}
			fullPath := filepath.Join(dir, name)
			info, serr := os.Lstat(fullPath)
			if serr != nil || !info.Mode().IsRegular() {
				continue
			}
			addFile(machine, name, fullPath, info)
		}
	}

	for _, entry := range entries {
		fullPath := filepath.Join(s.baseDir, entry.Name())
		info, serr := os.Lstat(fullPath)
		if serr != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() && isSafeSlug(entry.Name()) {
			scanDir(fullPath, entry.Name())
			continue
		}
		if info.Mode().IsRegular() {
			addFile("", entry.Name(), fullPath, info)
		}
	}

	removed := 0
	var removedKeys []string
	removeFile := func(f *sweptAttachmentFile) bool {
		if f.removed {
			return false
		}
		if os.Remove(f.path) == nil {
			f.removed = true
			removed++
			if f.id != "" {
				removedKeys = append(removedKeys, attachmentIndexKey(f.machine, f.id))
			}
			return true
		}
		return false
	}

	// Pass 1: Delete abandoned temp files past the grace window and unreferenced
	// attachments older than maxAge (never touching files inside the grace window).
	for i := range files {
		f := &files[i]
		if f.inGrace {
			continue
		}
		if f.isTemp || (!f.referenced && f.modTime.Before(ageCutoff)) {
			removeFile(f)
		}
	}

	// Pass 2: Enforce maxTotalBytes cap on remaining committed attachments,
	// evicting oldest-mtime unreferenced first, then oldest-mtime referenced,
	// while always skipping files inside the in-flight grace window.
	if enforceCap {
		var totalBytes int64
		var unrefIdx []int
		var refIdx []int
		for i := range files {
			f := &files[i]
			if f.removed || f.isTemp {
				continue
			}
			totalBytes += f.size
			if f.inGrace {
				continue
			}
			if f.referenced {
				refIdx = append(refIdx, i)
			} else {
				unrefIdx = append(unrefIdx, i)
			}
		}

		if totalBytes > maxTotalBytes {
			sortOldest := func(idxs []int) {
				sort.Slice(idxs, func(a, b int) bool {
					fa, fb := files[idxs[a]], files[idxs[b]]
					if !fa.modTime.Equal(fb.modTime) {
						return fa.modTime.Before(fb.modTime)
					}
					return fa.path < fb.path
				})
			}
			sortOldest(unrefIdx)
			sortOldest(refIdx)

			for _, idx := range unrefIdx {
				if totalBytes <= maxTotalBytes {
					break
				}
				if removeFile(&files[idx]) {
					totalBytes -= files[idx].size
				}
			}
			for _, idx := range refIdx {
				if totalBytes <= maxTotalBytes {
					break
				}
				if removeFile(&files[idx]) {
					totalBytes -= files[idx].size
				}
			}
		}
	}

	if len(removedKeys) > 0 {
		s.mu.Lock()
		for _, k := range removedKeys {
			delete(s.index, k)
		}
		s.mu.Unlock()
	}
	return removed, nil
}

func verifyDirNoSymlink(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("%w: invalid attachment directory", ErrAttachmentBlocked)
	}
	return nil
}

func ensureDirNoSymlink(dir string) error {
	if st, err := os.Lstat(dir); err == nil {
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return fmt.Errorf("%w: invalid attachment directory", ErrAttachmentBlocked)
		}
		return os.Chmod(dir, 0o700)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat attachment dir: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create attachment dir: %w", err)
	}
	if err := verifyDirNoSymlink(dir); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func (s *AttachmentStore) ensureBaseDir() error {
	return ensureDirNoSymlink(s.baseDir)
}

func (s *AttachmentStore) ensureMachineDir(machine string) (string, error) {
	if err := s.ensureBaseDir(); err != nil {
		return "", err
	}
	machineDir := filepath.Join(s.baseDir, machine)
	if filepath.Dir(machineDir) != s.baseDir {
		return "", fmt.Errorf("%w: invalid machine directory", ErrAttachmentBlocked)
	}
	if err := ensureDirNoSymlink(machineDir); err != nil {
		return "", err
	}
	return machineDir, nil
}

func (s *AttachmentStore) listCommittedAttachments(refs map[string]struct{}) ([]sweptAttachmentFile, int64, error) {
	if err := verifyDirNoSymlink(s.baseDir); err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	entries, err := os.ReadDir(s.baseDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}

	var files []sweptAttachmentFile
	var total int64
	addCommitted := func(machine, name, fullPath string, info os.FileInfo) {
		if !strings.HasPrefix(name, "att-") {
			return
		}
		id := extractAttachmentID(name)
		referenced := false
		if id != "" && refs != nil {
			_, referenced = refs[id]
		}
		total += info.Size()
		files = append(files, sweptAttachmentFile{
			machine:    machine,
			id:         id,
			path:       fullPath,
			size:       info.Size(),
			modTime:    info.ModTime(),
			referenced: referenced,
		})
	}
	scanDir := func(dir, machine string) {
		items, rerr := os.ReadDir(dir)
		if rerr != nil {
			return
		}
		for _, e := range items {
			if !strings.HasPrefix(e.Name(), "att-") {
				continue
			}
			fullPath := filepath.Join(dir, e.Name())
			info, serr := os.Lstat(fullPath)
			if serr == nil && info.Mode().IsRegular() {
				addCommitted(machine, e.Name(), fullPath, info)
			}
		}
	}
	for _, e := range entries {
		fullPath := filepath.Join(s.baseDir, e.Name())
		info, serr := os.Lstat(fullPath)
		if serr != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() && isSafeSlug(e.Name()) {
			scanDir(fullPath, e.Name())
		} else if info.Mode().IsRegular() && strings.HasPrefix(e.Name(), "att-") {
			addCommitted("", e.Name(), fullPath, info)
		}
	}
	return files, total, nil
}

func (s *AttachmentStore) enforceDirBudget(incoming int64) error {
	maxDir := s.effectiveMaxDir()
	if incoming > maxDir {
		return ErrAttachmentStorageFull
	}
	_, total, err := s.listCommittedAttachments(nil)
	if err != nil {
		return err
	}
	if total+incoming <= maxDir {
		return nil
	}

	targetMax := maxDir - incoming
	if targetMax < 0 {
		targetMax = 0
	}
	s.mu.RLock()
	refFn := s.referencedIDsFn
	s.mu.RUnlock()
	var refs map[string]struct{}
	if refFn != nil {
		refs = refFn()
	}
	_, _ = s.sweep(refs, attachmentSweepAge, targetMax, true)

	// Re-check after normal grace-respecting sweep. If still over cap (for example,
	// >512 MiB uploaded inside the 1-hour grace window), evict oldest unreferenced
	// in-grace committed files before rejecting with ErrAttachmentStorageFull.
	files, remaining, err := s.listCommittedAttachments(refs)
	if err != nil {
		return err
	}
	if remaining+incoming <= maxDir {
		return nil
	}

	var unrefIdx []int
	for i := range files {
		if !files[i].referenced {
			unrefIdx = append(unrefIdx, i)
		}
	}
	sort.Slice(unrefIdx, func(a, b int) bool {
		fa, fb := files[unrefIdx[a]], files[unrefIdx[b]]
		if !fa.modTime.Equal(fb.modTime) {
			return fa.modTime.Before(fb.modTime)
		}
		return fa.path < fb.path
	})

	var removedKeys []string
	for _, idx := range unrefIdx {
		if remaining+incoming <= maxDir {
			break
		}
		f := &files[idx]
		if os.Remove(f.path) == nil {
			remaining -= f.size
			if f.id != "" {
				removedKeys = append(removedKeys, attachmentIndexKey(f.machine, f.id))
			}
		}
	}
	if len(removedKeys) > 0 {
		s.mu.Lock()
		for _, k := range removedKeys {
			delete(s.index, k)
		}
		s.mu.Unlock()
	}

	if remaining+incoming > maxDir {
		return ErrAttachmentStorageFull
	}
	return nil
}

func validateRawFilename(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return fmt.Errorf("%w: filename is required", ErrAttachmentBlocked)
	}
	if strings.Contains(trimmed, "..") || strings.ContainsAny(trimmed, "/\\\x00") {
		return fmt.Errorf("%w: invalid filename path", ErrAttachmentBlocked)
	}
	if strings.HasPrefix(trimmed, ".") {
		return fmt.Errorf("%w: hidden files cannot be attached", ErrAttachmentBlocked)
	}
	if isBlockedSecretFilename(trimmed) {
		return fmt.Errorf("%w: private keys and secret files cannot be attached", ErrAttachmentBlocked)
	}
	return nil
}

func isBlockedSecretFilename(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return true
	}
	if strings.HasPrefix(lower, ".") {
		return true
	}

	ext := filepath.Ext(lower)
	switch ext {
	case ".pem", ".key", ".p12", ".pfx", ".ppk", ".jks", ".kdbx", ".env":
		return true
	}
	if strings.HasSuffix(lower, ".env") || strings.Contains(lower, ".env.") {
		return true
	}

	// SSH private key basenames (allow .pub public keys).
	if ext != ".pub" {
		for _, prefix := range []string{"id_rsa", "id_ed25519", "id_ecdsa", "id_dsa"} {
			if lower == prefix || strings.HasPrefix(lower, prefix+".") || strings.HasPrefix(lower, prefix+"_") || strings.HasPrefix(lower, prefix+"-") {
				return true
			}
		}
	}

	if lower == "credentials.json" ||
		(strings.HasPrefix(lower, "service-account") && strings.HasSuffix(lower, ".json")) ||
		(strings.Contains(lower, "secret") && strings.Contains(lower, "key")) {
		return true
	}
	return false
}

func containsPrivateKeyHeader(head []byte) bool {
	if len(head) == 0 {
		return false
	}
	// Strip UTF-8 BOM and inspect the full 4096-byte sniff window.
	sample := bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF})
	if len(sample) > attachmentSniffBytes {
		sample = sample[:attachmentSniffBytes]
	}
	upper := bytes.ToUpper(sample)

	if bytes.Contains(upper, []byte("PUTTY-USER-KEY-FILE-")) ||
		bytes.Contains(upper, []byte("AGE-SECRET-KEY-1")) {
		return true
	}

	// Scan every -----BEGIN ... header line in the sniff window (handles combined cert+key PEM files).
	search := upper
	for {
		beginIdx := bytes.Index(search, []byte("-----BEGIN "))
		if beginIdx < 0 {
			return false
		}
		rest := search[beginIdx:]
		line := rest
		if nl := bytes.IndexAny(rest, "\r\n"); nl >= 0 {
			line = rest[:nl]
			search = rest[nl+1:]
		} else {
			search = nil
		}
		if bytes.Contains(line, []byte("PRIVATE KEY")) {
			return true
		}
		if len(search) == 0 {
			return false
		}
	}
}

func sanitizeAttachmentFilename(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	b.Grow(len(name))
	lastUnderscore := false
	for _, r := range name {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_':
			b.WriteRune(r)
			lastUnderscore = (r == '_')
		default:
			if !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	cleaned := strings.Trim(b.String(), "_ ")
	for strings.Contains(cleaned, "..") {
		cleaned = strings.ReplaceAll(cleaned, "..", ".")
	}
	cleaned = strings.TrimLeft(cleaned, ".")
	if len(cleaned) > maxAttachmentNameLen {
		ext := filepath.Ext(cleaned)
		if len(ext) > 12 {
			ext = ""
		}
		stemLen := maxAttachmentNameLen - len(ext)
		if stemLen < 1 {
			stemLen = maxAttachmentNameLen
			ext = ""
		}
		cleaned = cleaned[:stemLen] + ext
	}
	return cleaned
}

func sanitizeHeaderFilename(name string) string {
	name = sanitizeAttachmentFilename(name)
	if name == "" {
		return "attachment"
	}
	return name
}

func detectAttachmentMIME(filename string, sniff []byte) string {
	detected := ""
	if len(sniff) > 0 {
		detected = normalizeMIMEType(http.DetectContentType(sniff))
	}
	ext := strings.ToLower(filepath.Ext(filename))
	byExt := ""
	if ext != "" {
		byExt = normalizeMIMEType(mime.TypeByExtension(ext))
	}
	// Trust explicit raster magic bytes first so renamed images still resolve cleanly.
	if isSafeRasterImageMIME(detected) {
		return detected
	}
	// WebP magic check in case sniff buffer didn't trigger http.DetectContentType.
	if len(sniff) >= 12 && string(sniff[:4]) == "RIFF" && string(sniff[8:12]) == "WEBP" {
		return "image/webp"
	}
	// If extension says SVG, preserve image/svg+xml (never classified as safe raster).
	if ext == ".svg" {
		return "image/svg+xml"
	}
	// Never fall back to extension-based raster image MIME (prevents fake .png/.jpg spoofing).
	if byExt != "" && !isSafeRasterImageMIME(byExt) && (detected == "" || detected == "application/octet-stream" || detected == "text/plain") {
		return byExt
	}
	if detected != "" {
		return detected
	}
	if byExt != "" && !isSafeRasterImageMIME(byExt) {
		return byExt
	}
	return "application/octet-stream"
}

func normalizeMIMEType(ct string) string {
	ct = strings.TrimSpace(ct)
	if ct == "" {
		return ""
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		base, _, _ := strings.Cut(ct, ";")
		return strings.ToLower(strings.TrimSpace(base))
	}
	return strings.ToLower(mediaType)
}

func isSafeRasterImageMIME(m string) bool {
	switch m {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

func isPNGBytes(b []byte) bool {
	return len(b) >= len(pngMagicHeader) && bytes.Equal(b[:len(pngMagicHeader)], pngMagicHeader)
}

func verifyAndDecodeImage(path, mimeType string) (int, int, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()

	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return 0, 0, false
	}

	if mimeType == "image/webp" {
		head := make([]byte, 32)
		n, _ := io.ReadFull(f, head)
		w, h := parseWebPDimensions(head[:n])
		return w, h, w > 0 && h > 0
	}
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, false
	}
	switch mimeType {
	case "image/png":
		if format != "png" {
			return 0, 0, false
		}
	case "image/jpeg":
		if format != "jpeg" {
			return 0, 0, false
		}
	case "image/gif":
		if format != "gif" {
			return 0, 0, false
		}
	}
	return cfg.Width, cfg.Height, true
}

func parseWebPDimensions(b []byte) (int, int) {
	if len(b) < 30 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0
	}
	chunk := string(b[12:16])
	switch chunk {
	case "VP8X":
		w := 1 + (int(b[24]) | (int(b[25]) << 8) | (int(b[26]) << 16))
		h := 1 + (int(b[27]) | (int(b[28]) << 8) | (int(b[29]) << 16))
		return w, h
	case "VP8 ":
		if b[23] == 0x9d && b[24] == 0x01 && b[25] == 0x2a {
			w := int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff)
			h := int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff)
			return w, h
		}
	case "VP8L":
		if b[20] == 0x2f {
			bits := binary.LittleEndian.Uint32(b[21:25])
			w := int(bits&0x3fff) + 1
			h := int((bits>>14)&0x3fff) + 1
			return w, h
		}
	}
	return 0, 0
}

func readLeadingBytesNoFollow(path string, n int) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, ErrAttachmentNotFound
	}
	buf := make([]byte, n)
	readN, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:readN], nil
}

func newAttachmentID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate attachment id: %w", err)
	}
	return "att-" + hex.EncodeToString(raw[:]), nil
}

func attachmentPreviewURL(machine, id string) string {
	machine = strings.TrimSpace(machine)
	if machine != "" && isSafeSlug(machine) {
		return fmt.Sprintf("/api/v1/machines/%s/attachments/%s", url.PathEscape(machine), url.PathEscape(id))
	}
	return fmt.Sprintf("/api/v1/attachments/%s", url.PathEscape(id))
}
