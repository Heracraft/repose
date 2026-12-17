//go:build !desktopd

package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Resumable staged uploads and non-bundle compression for sync payloads
// (DECISIONS I-2084). Payloads below uploadResumeThreshold stay inline in
// the apply's single SSH command (I-224). Large non-secret blobs (git
// bundles, shallow packs, history packs, and large untracked tars) stage
// into .git/repose-upload on the guest by content hash so a dropped SSH
// session or a cancelled `repose run` resumes from the bytes already on
// disk instead of re-uploading from zero. Credentials, carry files and
// .env files never enter the upload stage or the laptop cache.

const (
	// guestPackUploadDir holds foreground sync staged git bundles and
	// shallow packs on the guest.
	guestPackUploadDir = ".git/repose-upload/pack"
	// guestUntrackedUploadDir holds foreground sync staged untracked tars,
	// separate from pack so uploading one never evicts the other.
	guestUntrackedUploadDir = ".git/repose-upload/untracked"
	// guestHistoryUploadDir holds background history staged uploads on the
	// guest, separate from foreground syncs so neither evicts the other.
	guestHistoryUploadDir = ".git/repose-upload/history"

	// uploadCacheTTL caps how long an abandoned staged bundle stays on the
	// laptop before a later sync evicts it.
	uploadCacheTTL = 24 * time.Hour

	// uploadMaxDropRetries caps how many mid-transfer drops one upload
	// recovers from while making forward progress.
	uploadMaxDropRetries = 12
	// uploadMaxNoProgress caps consecutive failed attempts that advance
	// zero bytes before giving up.
	uploadMaxNoProgress = 3
)

// Variables so tests can exercise staging, retries and compression with
// small fixtures and fast backoffs.
var (
	uploadResumeThreshold  int64 = 1 << 20 // 1 MiB
	uploadRetryBase              = 500 * time.Millisecond
	uploadStageDirOverride       = ""
	runUploadSSH                 = runSSH
)

// uploadProgressReader wraps r and reports cumulative uploaded bytes
// (starting from baseOffset) to pr.
type uploadProgressReader struct {
	r    io.Reader
	pr   *progress
	sent int64
}

func newUploadProgressReader(r io.Reader, baseOffset, total int64, pr *progress) io.Reader {
	if pr == nil || total <= 0 {
		return r
	}
	pr.StartUpload(total)
	if baseOffset > 0 {
		pr.SetUpload(baseOffset)
	}
	return &uploadProgressReader{r: r, pr: pr, sent: baseOffset}
}

func (u *uploadProgressReader) Read(p []byte) (int, error) {
	n, err := u.r.Read(p)
	if n > 0 {
		u.sent += int64(n)
		u.pr.SetUpload(u.sent)
	}
	return n, err
}

// gzipIfSmaller compresses b with gzip.BestSpeed and returns the result
// when it is strictly smaller than b (for inputs >= 512 B). Already-
// compressed data (archives, images) stays raw.
func gzipIfSmaller(b []byte) ([]byte, bool) {
	if len(b) < 512 {
		return nil, false
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		return nil, false
	}
	if _, err := zw.Write(b); err != nil {
		return nil, false
	}
	if err := zw.Close(); err != nil {
		return nil, false
	}
	if buf.Len() >= len(b) {
		return nil, false
	}
	return buf.Bytes(), true
}

// stageFileInfo describes a non-secret upload file cached on the laptop.
type stageFileInfo struct {
	path   string
	sha256 string
	size   int64
}

func uploadStageDir() (string, error) {
	if uploadStageDirOverride != "" {
		guardTestPath(uploadStageDirOverride, "uploadStageDir")
		if err := os.MkdirAll(uploadStageDirOverride, 0o700); err != nil {
			return "", err
		}
		return uploadStageDirOverride, nil
	}
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "repose", "upload-stage")
	guardTestPath(dir, "uploadStageDir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func fileSHA256AndSize(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func shortStageKey(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

// sanitizeStageScope keeps cache file names flat and filesystem-safe.
func sanitizeStageScope(scope string) string {
	var b strings.Builder
	for _, r := range scope {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "sync"
	}
	return b.String()
}

// lookupStagedFile returns an existing cached staged file for (scope, key)
// if present and readable.
func lookupStagedFile(scope, key string) (stageFileInfo, bool) {
	dir, err := uploadStageDir()
	if err != nil {
		return stageFileInfo{}, false
	}
	target := filepath.Join(dir, sanitizeStageScope(scope)+"-"+key)
	sum, size, err := fileSHA256AndSize(target)
	if err != nil {
		return stageFileInfo{}, false
	}
	now := time.Now()
	_ = os.Chtimes(target, now, now)
	return stageFileInfo{path: target, sha256: sum, size: size}, true
}

// stageFileFromTemp saves an already-built temp file into the laptop stage
// cache under (scope, key), evicting older entries for the same scope and
// expired entries older than uploadCacheTTL.
func stageFileFromTemp(scope, key, srcPath string) (stageFileInfo, error) {
	dir, err := uploadStageDir()
	if err != nil {
		return stageFileInfo{}, err
	}
	safeScope := sanitizeStageScope(scope)
	name := safeScope + "-" + key
	target := filepath.Join(dir, name)
	evictStagedFiles(dir, safeScope+"-", name)

	tmp, err := os.CreateTemp(dir, safeScope+"-*.tmp")
	if err != nil {
		return stageFileInfo{}, err
	}
	tmpPath := tmp.Name()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	src, err := os.Open(srcPath)
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	h := sha256.New()
	n, cpErr := io.Copy(io.MultiWriter(tmp, h), src)
	_ = src.Close()
	closeErr := tmp.Close()
	if cpErr != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, cpErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, closeErr
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	return stageFileInfo{path: target, sha256: hex.EncodeToString(h.Sum(nil)), size: n}, nil
}

// prepareStagedFile returns a cached staged file for (scope, key) if one
// exists, or builds it into a temp file and moves it into place. Older
// files for the same scope and any file older than uploadCacheTTL are
// evicted so laptop disk does not grow unboundedly.
func prepareStagedFile(scope, key string, build func(tmpPath string) error) (stageFileInfo, error) {
	if info, ok := lookupStagedFile(scope, key); ok {
		return info, nil
	}
	dir, err := uploadStageDir()
	if err != nil {
		return stageFileInfo{}, err
	}
	safeScope := sanitizeStageScope(scope)
	name := safeScope + "-" + key
	target := filepath.Join(dir, name)

	evictStagedFiles(dir, safeScope+"-", name)

	tmp, err := os.CreateTemp(dir, safeScope+"-*.tmp")
	if err != nil {
		return stageFileInfo{}, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	if err := build(tmpPath); err != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	sum, size, err := fileSHA256AndSize(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return stageFileInfo{}, err
	}
	return stageFileInfo{path: target, sha256: sum, size: size}, nil
}

func evictStagedFiles(dir, scopePrefix, keepName string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-uploadCacheTTL)
	for _, e := range entries {
		n := e.Name()
		if n == keepName || strings.HasSuffix(n, ".lock") {
			continue
		}
		if strings.HasPrefix(n, scopePrefix) && !strings.HasSuffix(n, ".tmp") {
			_ = os.Remove(filepath.Join(dir, n))
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, n))
		}
	}
}

func removeStagedFile(info stageFileInfo) {
	if info.path != "" {
		_ = os.Remove(info.path)
	}
}

// knownStagedOffset checks probe.uploads for info's sha256. It returns
// -2 when <sha>.ready already matches info.size, a non-negative byte
// offset when <sha>.part exists with size <= info.size, or 0 otherwise.
func knownStagedOffset(uploads map[string]int64, info stageFileInfo) int64 {
	if len(uploads) == 0 || info.sha256 == "" {
		return 0
	}
	if sz, ok := uploads[info.sha256+".ready"]; ok && sz == info.size {
		return -2
	}
	if sz, ok := uploads[info.sha256+".part"]; ok && sz > 0 && sz <= info.size {
		return sz
	}
	return 0
}

// uploadStagedFile streams info.path to <checkout>/<subdir>/<sha>.ready
// on the guest, resuming from any partial bytes already present and
// retrying transient SSH drops automatically (DECISIONS I-2084).
// Returns the checkout-relative path to the verified .ready file.
func uploadStagedFile(ctx context.Context, t sshTarget, checkout, subdir string, info stageFileInfo, knownOffset int64, pr *progress) (string, error) {
	readyRel := subdir + "/" + info.sha256 + ".ready"
	if knownOffset == -2 {
		timingf("sync upload %s already ready on guest (%dB)", info.sha256[:12], info.size)
		return readyRel, nil
	}
	offset := knownOffset
	if offset < 0 {
		// Caller does not have a probe reading (for example, background
		// history upload): ask the guest before streaming bytes so a
		// resume never writes into a closing pipe.
		if curReady, curOffset, qerr := queryStagedOffset(ctx, t, checkout, subdir, info.sha256, info.size); qerr == nil {
			if curReady {
				timingf("sync upload %s already ready on guest (%dB)", info.sha256[:12], info.size)
				return readyRel, nil
			}
			offset = curOffset
		} else {
			offset = 0
		}
	}
	if offset < 0 || offset > info.size {
		offset = 0
	}
	if offset > 0 {
		verbosef("sync upload resuming from %s of %s", humanBytes(offset), humanBytes(info.size))
		timingf("sync upload resume offset=%dB total=%dB", offset, info.size)
	}

	noProgress := 0
	offsetSyncs := 0
	var lastErr error
	for attempt := 0; attempt <= uploadMaxDropRetries; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		f, err := os.Open(info.path)
		if err != nil {
			return "", err
		}
		if offset > 0 {
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				_ = f.Close()
				return "", err
			}
		}
		reader := newUploadProgressReader(f, offset, info.size, pr)
		script := stagedUploadScript(checkout, subdir, info.sha256, info.size, offset)
		out, err := runUploadSSH(ctx, t, script, reader)
		_ = f.Close()

		status, guestPos := parseStagedUploadOut(string(out))
		// Check #ready and #offset before err: when the guest exits 0 early
		// (already ready or offset mismatch), os/exec's stdin pipe copy may
		// see EPIPE even though ssh succeeded.
		switch status {
		case "ready":
			if pr != nil {
				pr.SetUpload(info.size)
			}
			return readyRel, nil
		case "offset":
			offsetSyncs++
			if offsetSyncs > 3 {
				return "", errors.New("upload offset did not stabilize on the machine")
			}
			if guestPos >= 0 && guestPos <= info.size {
				offset = guestPos
			} else {
				offset = 0
			}
			timingf("sync upload offset adjusted to %dB", offset)
			continue
		}

		// User cancellation or non-retryable auth refusal stops at once.
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var se *sshError
		if errors.As(err, &se) && se.ExitCode == 255 && strings.Contains(se.Stderr, "Permission denied") {
			return "", err
		}
		lastErr = err

		if status == "corrupt" {
			timingf("sync upload checksum mismatch on guest; restarting from 0")
			noProgress++
			if noProgress >= uploadMaxNoProgress {
				return "", lastErr
			}
			offset = 0
			if sleepOrDone(ctx, uploadRetryBase) != nil {
				return "", ctx.Err()
			}
			continue
		}

		// Only retry transport drops (exit 255) or short writes.
		retryable := status == "short" || (errors.As(err, &se) && se.ExitCode == 255)
		if !retryable {
			return "", err
		}

		// Check how many bytes actually landed on the guest before retrying.
		curReady, curOffset, qerr := queryStagedOffset(ctx, t, checkout, subdir, info.sha256, info.size)
		if qerr == nil && curReady {
			if pr != nil {
				pr.SetUpload(info.size)
			}
			return readyRel, nil
		}
		if qerr == nil && curOffset > offset && curOffset <= info.size {
			timingf("sync upload drop recovered: %dB -> %dB of %dB", offset, curOffset, info.size)
			offset = curOffset
			noProgress = 0
			if sleepOrDone(ctx, uploadRetryBase) != nil {
				return "", ctx.Err()
			}
			continue
		}
		if qerr == nil && curOffset >= 0 && curOffset <= info.size {
			offset = curOffset
		}
		noProgress++
		if noProgress >= uploadMaxNoProgress {
			return "", lastErr
		}
		backoff := uploadRetryBase << (noProgress - 1)
		timingf("sync upload retry %d/%d after %dms (offset=%dB)", noProgress, uploadMaxNoProgress, backoff.Milliseconds(), offset)
		if sleepOrDone(ctx, backoff) != nil {
			return "", ctx.Err()
		}
	}
	if lastErr == nil {
		lastErr = errors.New("the upload did not finish")
	}
	return "", lastErr
}

// stagedUploadScript receives bytes starting at offset into
// <subdir>/<sha>.part, verifies the full size and sha256, and renames
// it to <subdir>/<sha>.ready. Stale files in <subdir> are evicted first
// so abandoned partial uploads never accumulate on guest disk.
func stagedUploadScript(checkout, subdir, shaHex string, totalSize, offset int64) string {
	part := subdir + "/" + shaHex + ".part"
	ready := subdir + "/" + shaHex + ".ready"
	return fmt.Sprintf(`set -e
cd %[1]s
mkdir -p %[2]s
for repose_f in %[2]s/*.part %[2]s/*.ready; do
  [ -e "$repose_f" ] || continue
  case "$repose_f" in %[3]s|%[4]s) ;; *) rm -f "$repose_f" ;; esac
done
if [ -f %[4]s ] && [ "$(wc -c < %[4]s | tr -d ' ')" -eq %[5]d ]; then
  echo '#ready'
  exit 0
fi
repose_cur=0
if [ -f %[3]s ]; then repose_cur=$(wc -c < %[3]s | tr -d ' '); fi
if [ "$repose_cur" -gt %[5]d ]; then
  rm -f %[3]s
  repose_cur=0
fi
if [ "$repose_cur" -ne %[6]d ]; then
  printf '#offset %%s\n' "$repose_cur"
  exit 0
fi
cat >> %[3]s
repose_got=$(wc -c < %[3]s | tr -d ' ')
if [ "$repose_got" -ne %[5]d ]; then
  printf '#short %%s\n' "$repose_got"
  exit 1
fi
repose_sum=$( (sha256sum %[3]s 2>/dev/null || shasum -a 256 %[3]s) | awk '{print $1}' )
if [ "$repose_sum" != %[7]s ]; then
  rm -f %[3]s
  echo '#corrupt'
  exit 1
fi
mv %[3]s %[4]s
echo '#ready'
`, homeShell(checkout), shQuote(subdir), shQuote(part), shQuote(ready), totalSize, offset, shQuote(shaHex))
}

func queryStagedOffset(ctx context.Context, t sshTarget, checkout, subdir, shaHex string, totalSize int64) (ready bool, offset int64, err error) {
	part := subdir + "/" + shaHex + ".part"
	readyPath := subdir + "/" + shaHex + ".ready"
	script := fmt.Sprintf(`set -e
cd %[1]s
if [ -f %[2]s ] && [ "$(wc -c < %[2]s | tr -d ' ')" -eq %[4]d ]; then
  echo '#ready'
  exit 0
fi
if [ -f %[3]s ]; then
  printf '#offset %%s\n' "$(wc -c < %[3]s | tr -d ' ')"
else
  echo '#offset 0'
fi
`, homeShell(checkout), shQuote(readyPath), shQuote(part), totalSize)
	out, err := runUploadSSH(ctx, t, script, nil)
	if err != nil {
		return false, 0, err
	}
	status, pos := parseStagedUploadOut(string(out))
	if status == "ready" {
		return true, totalSize, nil
	}
	return false, pos, nil
}

func parseStagedUploadOut(out string) (status string, pos int64) {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "#ready":
			return "ready", 0
		case l == "#corrupt":
			return "corrupt", 0
		case strings.HasPrefix(l, "#offset "):
			n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(l, "#offset ")), 10, 64)
			return "offset", n
		case strings.HasPrefix(l, "#short "):
			n, _ := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(l, "#short ")), 10, 64)
			return "short", n
		}
	}
	return "", 0
}

// uploadCleanupScript removes foreground staged uploads once an apply
// finishes, leaving .git/repose-upload/history alone.
const uploadCleanupScript = "rm -f " + guestPackUploadDir + "/*.part " + guestPackUploadDir + "/*.ready " + guestUntrackedUploadDir + "/*.part " + guestUntrackedUploadDir + "/*.ready\n"
