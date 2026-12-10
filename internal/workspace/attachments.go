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
	defaultAttachmentDir  = "/tmp/repose-paste"
	maxAttachmentBytes    = 50 << 20  // 50 MiB per file
	maxAttachmentDirBytes = 500 << 20 // 500 MiB total directory cap
	attachmentSweepAge    = 24 * time.Hour
	attachmentSniffBytes  = 4096
	maxAttachmentNameLen  = 96
)

var (
	// ErrAttachmentTooLarge is returned when an upload exceeds the 50 MB limit.
	ErrAttachmentTooLarge = errors.New("file exceeds 50 MB limit; use repose cp for larger files")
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
// dedicated paste directory (default /tmp/repose-paste/) with strict safety,
// permission, size, and retention limits.
type AttachmentStore struct {
	baseDir  string
	maxBytes int64
	maxDir   int64

	mu    sync.RWMutex
	index map[string]StoredAttachment
}

// NewAttachmentStore creates an AttachmentStore rooted at baseDir
// (defaults to /tmp/repose-paste when empty).
func NewAttachmentStore(baseDir string) *AttachmentStore {
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" {
		baseDir = defaultAttachmentDir
	}
	return &AttachmentStore{
		baseDir:  filepath.Clean(baseDir),
		maxBytes: maxAttachmentBytes,
		maxDir:   maxAttachmentDirBytes,
		index:    make(map[string]StoredAttachment),
	}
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
	s.enforceDirBudget(written)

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
	if err := verifyDirNoSymlink(s.baseDir); err != nil {
		return OpenedAttachment{}, ErrAttachmentNotFound
	}
	machineDir := filepath.Join(s.baseDir, machine)
	if filepath.Dir(machineDir) != s.baseDir {
		return OpenedAttachment{}, ErrAttachmentNotFound
	}
	if err := verifyDirNoSymlink(machineDir); err != nil {
		return OpenedAttachment{}, ErrAttachmentNotFound
	}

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
	entries, err := os.ReadDir(machineDir)
	if err != nil {
		return OpenedAttachment{}, ErrAttachmentNotFound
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
		if isSafeRasterImageMIME(mimeType) {
			if _, _, ok := verifyAndDecodeImage(fullPath, mimeType); ok {
				isImg = true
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
		}, nil
	}
	return OpenedAttachment{}, ErrAttachmentNotFound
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
	w.Header().Set("Cache-Control", "private, max-age=3600")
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
	http.ServeContent(w, r, opened.Name, st.ModTime(), f)
	return nil
}

// SweepOlderThan deletes stored files in baseDir (and per-machine subdirs) whose
// modification time is older than maxAge.
func (s *AttachmentStore) SweepOlderThan(maxAge time.Duration) (int, error) {
	if maxAge <= 0 {
		maxAge = attachmentSweepAge
	}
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

	cutoff := time.Now().Add(-maxAge)
	removed := 0
	var removedKeys []string

	sweepDir := func(dir, machine string) {
		items, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range items {
			name := entry.Name()
			if !strings.HasPrefix(name, "att-") && !strings.HasPrefix(name, ".tmp-att-") {
				continue
			}
			fullPath := filepath.Join(dir, name)
			info, err := os.Lstat(fullPath)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			if info.ModTime().Before(cutoff) {
				if os.Remove(fullPath) == nil {
					removed++
					if strings.HasPrefix(name, "att-") && len(name) >= 20 {
						removedKeys = append(removedKeys, attachmentIndexKey(machine, name[:20]))
					}
				}
			}
		}
	}

	for _, entry := range entries {
		fullPath := filepath.Join(s.baseDir, entry.Name())
		info, err := os.Lstat(fullPath)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() && isSafeSlug(entry.Name()) {
			sweepDir(fullPath, entry.Name())
			continue
		}
		if !info.Mode().IsRegular() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "att-") && !strings.HasPrefix(name, ".tmp-att-") {
			continue
		}
		if info.ModTime().Before(cutoff) {
			if os.Remove(fullPath) == nil {
				removed++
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

func (s *AttachmentStore) enforceDirBudget(incoming int64) {
	maxDir := s.maxDir
	if maxDir <= 0 {
		maxDir = maxAttachmentDirBytes
	}
	_, _ = s.SweepOlderThan(attachmentSweepAge)

	if err := verifyDirNoSymlink(s.baseDir); err != nil {
		return
	}
	entries, err := os.ReadDir(s.baseDir)
	if err != nil {
		return
	}
	type fileEntry struct {
		machine string
		name    string
		path    string
		size    int64
		modTime time.Time
	}
	var files []fileEntry
	var total int64

	collectDir := func(dir, machine string) {
		items, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range items {
			if !strings.HasPrefix(e.Name(), "att-") {
				continue
			}
			fullPath := filepath.Join(dir, e.Name())
			info, err := os.Lstat(fullPath)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			total += info.Size()
			files = append(files, fileEntry{
				machine: machine,
				name:    e.Name(),
				path:    fullPath,
				size:    info.Size(),
				modTime: info.ModTime(),
			})
		}
	}

	for _, e := range entries {
		fullPath := filepath.Join(s.baseDir, e.Name())
		info, err := os.Lstat(fullPath)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() && isSafeSlug(e.Name()) {
			collectDir(fullPath, e.Name())
		} else if info.Mode().IsRegular() && strings.HasPrefix(e.Name(), "att-") {
			total += info.Size()
			files = append(files, fileEntry{
				name:    e.Name(),
				path:    fullPath,
				size:    info.Size(),
				modTime: info.ModTime(),
			})
		}
	}
	if total+incoming <= maxDir {
		return
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	for _, f := range files {
		if total+incoming <= maxDir {
			break
		}
		if os.Remove(f.path) == nil {
			total -= f.size
			if len(f.name) >= 20 && strings.HasPrefix(f.name, "att-") {
				s.mu.Lock()
				delete(s.index, attachmentIndexKey(f.machine, f.name[:20]))
				s.mu.Unlock()
			}
		}
	}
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
