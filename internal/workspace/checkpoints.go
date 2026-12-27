package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	checkpointRefPrefix       = "refs/workspace/checkpoints/"
	checkpointIndexDirName    = "workspace-checkpoint-indexes"
	checkpointBaselineTimeout = 5 * time.Second
	checkpointPostTurnTimeout = 8 * time.Second
	checkpointRestoreTimeout  = 15 * time.Second
	checkpointDiffTimeout     = 10 * time.Second
	checkpointIndexStaleAge   = 1 * time.Hour
	maxCheckpointPatchBytes   = 10 << 20 // 10 MiB cap
	maxDiffStatCacheEntries   = 256
)

var (
	errTurnRunningForRewind = errors.New("cannot rewind while a turn is running")
	errRewindInProgress     = errors.New("a rewind is already in progress on this checkout")
	errInvalidRewindTurn    = errors.New("invalid turn_index for rewind")
	errCheckpointMissing    = errors.New("checkpoint missing for turn; rewind without reverting files")
	errRollbackFailed       = errors.New("checkpoint restore and rollback both failed")
	errWorktreeLocked       = errors.New("cannot change worktree after the first turn")
)

var checkpointBinaryExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
	".ico": true, ".bmp": true, ".avif": true, ".tif": true, ".tiff": true,
	".pdf": true, ".zip": true, ".tar": true, ".gz": true, ".tgz": true,
	".xz": true, ".bz2": true, ".7z": true, ".rar": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".eot": true,
	".mp3": true, ".mp4": true, ".mov": true, ".webm": true, ".wav": true,
	".ogg": true, ".flac": true, ".m4a": true, ".avi": true, ".mkv": true,
	".bin": true, ".exe": true, ".dll": true, ".so": true, ".dylib": true,
	".wasm": true, ".pyc": true, ".pyo": true, ".o": true, ".a": true,
	".class": true, ".jar": true, ".sqlite": true, ".sqlite3": true, ".db": true,
}

func isCheckpointRef(ref string) bool {
	return strings.HasPrefix(strings.TrimSpace(ref), checkpointRefPrefix)
}

func isCheckpointBinaryPath(p string) bool {
	return checkpointBinaryExts[strings.ToLower(filepath.Ext(p))]
}

func checkpointScopeHash(machine, threadID string) string {
	sum := sha256.Sum256([]byte(machine + "\x00" + threadID))
	return hex.EncodeToString(sum[:8])
}

func checkpointOrdinalRef(machine, threadID string, ordinal int) string {
	return fmt.Sprintf("%s%s/ordinal/%d", checkpointRefPrefix, checkpointScopeHash(machine, threadID), ordinal)
}

func checkpointPreRewindRef(machine, threadID string) string {
	return fmt.Sprintf("%s%s/pre-rewind", checkpointRefPrefix, checkpointScopeHash(machine, threadID))
}

func checkpointScopePrefix(machine, threadID string) string {
	return fmt.Sprintf("%s%s/", checkpointRefPrefix, checkpointScopeHash(machine, threadID))
}

type cachedDiffStat struct {
	files     []CheckpointFileStat
	additions int
	deletions int
}

type checkpointManager struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex

	statMu    sync.Mutex
	statCache map[string]cachedDiffStat

	// Test-only failure injection hook for atomic pre-rewind rollback tests.
	// Protected by hookMu so concurrent readers/writers never race.
	hookMu              sync.RWMutex
	restoreStepFailHook func(step string) error
}

func newCheckpointManager() *checkpointManager {
	return &checkpointManager{
		locks:     make(map[string]*sync.Mutex),
		statCache: make(map[string]cachedDiffStat),
	}
}

func (m *checkpointManager) setRestoreStepFailHook(fn func(step string) error) {
	m.hookMu.Lock()
	m.restoreStepFailHook = fn
	m.hookMu.Unlock()
}

func (m *checkpointManager) runRestoreFailHook(step string) error {
	m.hookMu.RLock()
	fn := m.restoreStepFailHook
	m.hookMu.RUnlock()
	if fn != nil {
		return fn(step)
	}
	return nil
}

func (m *checkpointManager) lockPath(dir string) func() {
	key := canonicalRepoPath(dir)
	m.mu.Lock()
	l, ok := m.locks[key]
	if !ok {
		l = &sync.Mutex{}
		m.locks[key] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (m *checkpointManager) getCachedDiffStats(ctx context.Context, top, fromOID, toOID string) ([]CheckpointFileStat, int, int) {
	key := fromOID + ":" + toOID
	m.statMu.Lock()
	if cached, ok := m.statCache[key]; ok {
		m.statMu.Unlock()
		cp := make([]CheckpointFileStat, len(cached.files))
		copy(cp, cached.files)
		return cp, cached.additions, cached.deletions
	}
	m.statMu.Unlock()

	files, adds, dels := computeCheckpointDiffStats(ctx, top, fromOID, toOID)
	stored := make([]CheckpointFileStat, len(files))
	copy(stored, files)

	m.statMu.Lock()
	if len(m.statCache) >= maxDiffStatCacheEntries {
		// Bounded simple reset prevents unbounded memory growth.
		m.statCache = make(map[string]cachedDiffStat)
	}
	m.statCache[key] = cachedDiffStat{files: stored, additions: adds, deletions: dels}
	m.statMu.Unlock()

	return files, adds, dels
}

func canonicalRepoPath(dir string) string {
	cleaned := filepath.Clean(expandHome(strings.TrimSpace(dir)))
	if cleaned == "" || cleaned == "." {
		return cleaned
	}
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}
	return cleaned
}

func canonicalGitTopOrPath(ctx context.Context, dir string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	if top, _, ok := resolveGitDirs(ctx, dir); ok {
		return canonicalRepoPath(top)
	}
	return canonicalRepoPath(dir)
}

func pathWithinRoot(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	if path == root {
		return true
	}
	return strings.HasPrefix(path, root+string(filepath.Separator))
}

func checkpointCommitEnv(extra ...string) []string {
	base := append([]string{}, os.Environ()...)
	base = append(base,
		"GIT_AUTHOR_NAME=Repose Workspace",
		"GIT_AUTHOR_EMAIL=workspace@repose.local",
		"GIT_COMMITTER_NAME=Repose Workspace",
		"GIT_COMMITTER_EMAIL=workspace@repose.local",
	)
	return append(base, extra...)
}

func runGitWithEnv(ctx context.Context, dir string, env []string, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	if len(env) > 0 {
		cmd.Env = env
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		verb := "git"
		if len(args) > 0 {
			verb = args[0]
		}
		return "", fmt.Errorf("git %s: %s", verb, msg)
	}
	return out.String(), nil
}

func trimUTF8Bytes(b []byte) []byte {
	for len(b) > 0 && !utf8.Valid(b) {
		b = b[:len(b)-1]
	}
	return b
}

func resolveGitDirs(ctx context.Context, dir string) (topLevel, commonDir string, ok bool) {
	if strings.TrimSpace(dir) == "" {
		return "", "", false
	}
	inside, err := runGit(ctx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(inside) != "true" {
		return "", "", false
	}
	top, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", false
	}
	top = filepath.Clean(strings.TrimSpace(top))
	common, err := runGit(ctx, top, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", "", false
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) {
		common = filepath.Join(top, common)
	}
	return top, filepath.Clean(common), true
}

func gitHasHead(ctx context.Context, dir string) bool {
	_, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

func sweepStaleCheckpointIndexes(indexDir string) {
	entries, err := os.ReadDir(indexDir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-checkpointIndexStaleAge)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(indexDir, ent.Name()))
		}
	}
}

// captureRefLocked captures the full working tree (tracked + untracked, excluding
// .gitignore'd files) into a hidden ref without ever mutating .git/index or files.
func (m *checkpointManager) captureRefLocked(ctx context.Context, top, commonDir, refName, msg string) (oid string, err error) {
	hasHead := gitHasHead(ctx, top)

	// Clean-HEAD fast path: if working tree is completely clean and HEAD exists,
	// build the checkpoint commit directly from HEAD^{tree} without touching any index.
	if hasHead {
		if st, stErr := runGit(ctx, top, "status", "--porcelain=v2", "--untracked-files=all"); stErr == nil && strings.TrimSpace(st) == "" {
			if treeOut, tErr := runGit(ctx, top, "rev-parse", "HEAD^{tree}"); tErr == nil {
				treeOID := strings.TrimSpace(treeOut)
				commitOut, cErr := runGitWithEnv(ctx, top, checkpointCommitEnv(), "", "commit-tree", treeOID, "-p", "HEAD", "-m", msg)
				if cErr == nil {
					oid = strings.TrimSpace(commitOut)
					if _, uErr := runGit(ctx, top, "update-ref", refName, oid); uErr != nil {
						return "", uErr
					}
					return oid, nil
				}
			}
		}
	}

	indexDir := filepath.Join(commonDir, checkpointIndexDirName)
	if mkErr := os.MkdirAll(indexDir, 0o700); mkErr != nil {
		return "", fmt.Errorf("create checkpoint index dir: %w", mkErr)
	}
	sweepStaleCheckpointIndexes(indexDir)

	tmpIdx := filepath.Join(indexDir, "idx-"+shortRandHex(8))
	defer func() {
		_ = os.Remove(tmpIdx)
		_ = os.Remove(tmpIdx + ".lock")
	}()

	env := checkpointCommitEnv("GIT_INDEX_FILE=" + tmpIdx)
	if hasHead {
		if _, err := runGitWithEnv(ctx, top, env, "", "read-tree", "--reset", "HEAD"); err != nil {
			return "", err
		}
	}
	if _, err := runGitWithEnv(ctx, top, env, "", "-c", "core.safecrlf=false", "add", "-A", "--", "."); err != nil {
		return "", err
	}
	treeOut, err := runGitWithEnv(ctx, top, env, "", "write-tree")
	if err != nil {
		return "", err
	}
	treeOID := strings.TrimSpace(treeOut)

	commitArgs := []string{"commit-tree", treeOID}
	if hasHead {
		commitArgs = append(commitArgs, "-p", "HEAD")
	}
	commitArgs = append(commitArgs, "-m", msg)
	commitOut, err := runGitWithEnv(ctx, top, env, "", commitArgs...)
	if err != nil {
		return "", err
	}
	oid = strings.TrimSpace(commitOut)
	if _, err := runGit(ctx, top, "update-ref", refName, oid); err != nil {
		return "", err
	}
	return oid, nil
}

// CaptureOrdinal snapshots dir into refs/workspace/checkpoints/<scope>/ordinal/<ordinal>.
// In non-Git directories it returns Status="missing" and nil error.
func (m *checkpointManager) CaptureOrdinal(ctx context.Context, dir, machine, threadID string, ordinal int, turnID string) (TurnCheckpoint, error) {
	cp := TurnCheckpoint{
		Ordinal:   ordinal,
		TurnIndex: ordinal - 1,
		TurnID:    turnID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Files:     []CheckpointFileStat{},
	}
	top, commonDir, ok := resolveGitDirs(ctx, dir)
	if !ok {
		cp.Status = "missing"
		return cp, nil
	}

	unlock := m.lockPath(top)
	defer unlock()

	ref := checkpointOrdinalRef(machine, threadID, ordinal)
	msg := fmt.Sprintf("workspace checkpoint ordinal %d", ordinal)
	oid, err := m.captureRefLocked(ctx, top, commonDir, ref, msg)
	if err != nil {
		cp.Status = "error"
		return cp, err
	}
	cp.Ref = ref
	cp.CommitOID = oid
	cp.Status = "ready"
	return cp, nil
}

// EnsureOrdinal captures ordinal only if its hidden ref does not already exist.
func (m *checkpointManager) EnsureOrdinal(ctx context.Context, dir, machine, threadID string, ordinal int) (TurnCheckpoint, error) {
	top, commonDir, ok := resolveGitDirs(ctx, dir)
	if !ok {
		return TurnCheckpoint{
			Ordinal:   ordinal,
			TurnIndex: ordinal - 1,
			Status:    "missing",
			Files:     []CheckpointFileStat{},
		}, nil
	}

	unlock := m.lockPath(top)
	defer unlock()

	ref := checkpointOrdinalRef(machine, threadID, ordinal)
	if existing, err := runGit(ctx, top, "rev-parse", "--verify", "--quiet", ref); err == nil && strings.TrimSpace(existing) != "" {
		return TurnCheckpoint{
			Ordinal:   ordinal,
			TurnIndex: ordinal - 1,
			Ref:       ref,
			CommitOID: strings.TrimSpace(existing),
			Status:    "ready",
			Files:     []CheckpointFileStat{},
		}, nil
	}
	msg := fmt.Sprintf("workspace checkpoint ordinal %d", ordinal)
	oid, err := m.captureRefLocked(ctx, top, commonDir, ref, msg)
	if err != nil {
		return TurnCheckpoint{
			Ordinal:   ordinal,
			TurnIndex: ordinal - 1,
			Status:    "error",
			Files:     []CheckpointFileStat{},
		}, err
	}
	return TurnCheckpoint{
		Ordinal:   ordinal,
		TurnIndex: ordinal - 1,
		Ref:       ref,
		CommitOID: oid,
		Status:    "ready",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Files:     []CheckpointFileStat{},
	}, nil
}

func (m *checkpointManager) restoreOIDLocked(ctx context.Context, top, oid string, allowFailHook bool) error {
	if allowFailHook {
		if err := m.runRestoreFailHook("restore"); err != nil {
			return err
		}
	}
	lsOut, err := runGit(ctx, top, "ls-tree", oid)
	if err != nil {
		return err
	}
	if strings.TrimSpace(lsOut) == "" {
		if _, err := runGit(ctx, top, "rm", "-rf", "--cached", "--quiet", "--ignore-unmatch", "."); err != nil {
			return err
		}
	} else {
		if _, err := runGit(ctx, top, "restore", "--source", oid, "--worktree", "--staged", "--", "."); err != nil {
			return err
		}
	}

	if allowFailHook {
		if err := m.runRestoreFailHook("clean"); err != nil {
			return err
		}
	}
	// Clean untracked files/dirs added after the checkpoint while preserving .gitignore'd files (no -x).
	if _, err := runGit(ctx, top, "clean", "-fd", "--", "."); err != nil {
		return err
	}

	if allowFailHook {
		if err := m.runRestoreFailHook("reset"); err != nil {
			return err
		}
	}
	if gitHasHead(ctx, top) {
		if _, err := runGit(ctx, top, "reset", "--quiet", "--", "."); err != nil {
			return err
		}
	} else {
		if _, err := runGit(ctx, top, "rm", "-rf", "--cached", "--quiet", "--ignore-unmatch", "."); err != nil {
			return err
		}
	}
	return nil
}

// RestoreOrdinal atomically restores dir to ordinal, snapshotting current state
// to pre-rewind first and rolling back from pre-rewind with a fresh context if any step fails.
// On rollback failure, pre-rewind is preserved for manual recovery.
func (m *checkpointManager) RestoreOrdinal(ctx context.Context, dir, machine, threadID string, ordinal int) error {
	top, commonDir, ok := resolveGitDirs(ctx, dir)
	if !ok {
		return errCheckpointMissing
	}

	unlock := m.lockPath(top)
	defer unlock()

	targetRef := checkpointOrdinalRef(machine, threadID, ordinal)
	targetOIDOut, err := runGit(ctx, top, "rev-parse", "--verify", "--quiet", targetRef)
	if err != nil || strings.TrimSpace(targetOIDOut) == "" {
		return errCheckpointMissing
	}
	targetOID := strings.TrimSpace(targetOIDOut)

	preRef := checkpointPreRewindRef(machine, threadID)
	preOID, err := m.captureRefLocked(ctx, top, commonDir, preRef, "workspace pre-rewind safety snapshot")
	if err != nil {
		return fmt.Errorf("snapshot pre-rewind state: %w", err)
	}

	if restoreErr := m.restoreOIDLocked(ctx, top, targetOID, true); restoreErr != nil {
		// Always roll back with a fresh bounded context so an expired caller ctx never aborts rollback.
		rbCtx, rbCancel := context.WithTimeout(context.Background(), checkpointRestoreTimeout)
		rbErr := m.restoreOIDLocked(rbCtx, top, preOID, false)
		rbCancel()
		if rbErr != nil {
			// Preserve preRef on rollback failure so state is recoverable.
			return fmt.Errorf("%w: restore=%v rollback=%v", errRollbackFailed, restoreErr, rbErr)
		}
		// Rollback succeeded; remove transient pre-rewind ref.
		delCtx, delCancel := context.WithTimeout(context.Background(), checkpointBaselineTimeout)
		_, _ = runGit(delCtx, top, "update-ref", "-d", preRef)
		delCancel()
		return fmt.Errorf("restore failed (rolled back cleanly): %w", restoreErr)
	}

	// Restore succeeded; remove transient pre-rewind ref.
	delCtx, delCancel := context.WithTimeout(context.Background(), checkpointBaselineTimeout)
	_, _ = runGit(delCtx, top, "update-ref", "-d", preRef)
	delCancel()
	return nil
}

// PruneOrdinalsAfter deletes all hidden checkpoint refs for a thread with ordinal > keepOrdinal.
func (m *checkpointManager) PruneOrdinalsAfter(ctx context.Context, dir, machine, threadID string, keepOrdinal int) int {
	top, _, ok := resolveGitDirs(ctx, dir)
	if !ok {
		return 0
	}
	unlock := m.lockPath(top)
	defer unlock()

	refs := listThreadCheckpointRefsLocked(ctx, top, machine, threadID)
	var toDelete []string
	for _, r := range refs {
		if r.ordinal > keepOrdinal {
			toDelete = append(toDelete, r.ref)
		}
	}
	return deleteGitRefsBatch(ctx, top, toDelete)
}

// DeleteAllThreadRefs removes every hidden checkpoint ref (ordinals + pre-rewind) for a thread.
func (m *checkpointManager) DeleteAllThreadRefs(ctx context.Context, dir, machine, threadID string) int {
	top, _, ok := resolveGitDirs(ctx, dir)
	if !ok {
		return 0
	}
	unlock := m.lockPath(top)
	defer unlock()

	prefix := checkpointScopePrefix(machine, threadID)
	out, err := runGit(ctx, top, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return 0
	}
	var refs []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && isCheckpointRef(line) {
			refs = append(refs, line)
		}
	}
	return deleteGitRefsBatch(ctx, top, refs)
}

// DeleteAllThreadsRefs prunes checkpoint refs for multiple threads sharing dir
// with a single git for-each-ref + git update-ref --stdin pass (I-2632).
func (m *checkpointManager) DeleteAllThreadsRefs(ctx context.Context, dir, machine string, threadIDs []string) int {
	if len(threadIDs) == 0 {
		return 0
	}
	top, _, ok := resolveGitDirs(ctx, dir)
	if !ok {
		return 0
	}
	unlock := m.lockPath(top)
	defer unlock()

	args := make([]string, 0, 2+len(threadIDs))
	args = append(args, "for-each-ref", "--format=%(refname)")
	for _, tid := range threadIDs {
		if strings.TrimSpace(tid) == "" {
			continue
		}
		args = append(args, checkpointScopePrefix(machine, tid))
	}
	if len(args) == 2 {
		return 0
	}
	out, err := runGit(ctx, top, args...)
	if err != nil {
		return 0
	}
	var refs []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && isCheckpointRef(line) {
			refs = append(refs, line)
		}
	}
	return deleteGitRefsBatch(ctx, top, refs)
}

func deleteGitRefsBatch(ctx context.Context, top string, refs []string) int {
	if len(refs) == 0 {
		return 0
	}
	var stdin strings.Builder
	for _, ref := range refs {
		if !isCheckpointRef(ref) {
			continue
		}
		stdin.WriteString("delete ")
		stdin.WriteString(ref)
		stdin.WriteByte(0)
	}
	if stdin.Len() == 0 {
		return 0
	}
	if _, err := runGitWithEnv(ctx, top, nil, stdin.String(), "update-ref", "--no-deref", "-z", "--stdin"); err == nil {
		return len(refs)
	}
	deleted := 0
	for _, ref := range refs {
		if _, err := runGit(ctx, top, "update-ref", "-d", ref); err == nil {
			deleted++
		}
	}
	return deleted
}

type storedCheckpointRef struct {
	ordinal   int
	ref       string
	oid       string
	createdAt string
}

func listThreadCheckpointRefsLocked(ctx context.Context, top, machine, threadID string) []storedCheckpointRef {
	prefix := fmt.Sprintf("%s%s/ordinal/", checkpointRefPrefix, checkpointScopeHash(machine, threadID))
	out, err := runGit(ctx, top, "for-each-ref", "--format=%(refname)\t%(objectname)\t%(committerdate:iso-strict)", prefix)
	if err != nil {
		return nil
	}
	var list []storedCheckpointRef
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		ref := parts[0]
		oid := parts[1]
		created := ""
		if len(parts) >= 3 {
			created = parts[2]
		}
		ordStr := strings.TrimPrefix(ref, prefix)
		ord, err := strconv.Atoi(ordStr)
		if err != nil || ord < 0 {
			continue
		}
		list = append(list, storedCheckpointRef{
			ordinal:   ord,
			ref:       ref,
			oid:       oid,
			createdAt: created,
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ordinal < list[j].ordinal })
	return list
}

func computeCheckpointDiffStats(ctx context.Context, top, fromOID, toOID string) ([]CheckpointFileStat, int, int) {
	statusMap := make(map[string]string)
	if nsOut, err := runGit(ctx, top, "-c", "core.quotepath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--name-status", fromOID, toOID); err == nil {
		for _, line := range strings.Split(nsOut, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			fields := strings.Split(line, "\t")
			if len(fields) < 2 {
				continue
			}
			st := normalizeGitStatusByte(fields[0][0])
			p := fields[len(fields)-1]
			statusMap[p] = st
		}
	}

	numOut, err := runGit(ctx, top, "-c", "core.quotepath=false", "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--numstat", fromOID, toOID)
	if err != nil {
		return []CheckpointFileStat{}, 0, 0
	}

	files := make([]CheckpointFileStat, 0)
	totalAdd, totalDel := 0, 0
	for _, line := range strings.Split(numOut, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		p := parts[2]
		if idx := strings.Index(p, " => "); idx >= 0 {
			p = cleanRenamePath(p)
		}
		st := statusMap[p]
		if st == "" {
			st = "M"
		}
		isBin := (parts[0] == "-" && parts[1] == "-") || isCheckpointBinaryPath(p)
		if isBin {
			files = append(files, CheckpointFileStat{
				Path:      p,
				Status:    st,
				Additions: 0,
				Deletions: 0,
				Binary:    true,
			})
			continue
		}
		adds, _ := strconv.Atoi(parts[0])
		dels, _ := strconv.Atoi(parts[1])
		totalAdd += adds
		totalDel += dels
		files = append(files, CheckpointFileStat{
			Path:      p,
			Status:    st,
			Additions: adds,
			Deletions: dels,
		})
	}
	return files, totalAdd, totalDel
}

func cleanRenamePath(raw string) string {
	if lb := strings.Index(raw, "{"); lb >= 0 {
		if rb := strings.Index(raw[lb:], "}"); rb > 0 {
			inner := raw[lb+1 : lb+rb]
			if arrow := strings.Index(inner, " => "); arrow >= 0 {
				replacement := inner[arrow+4:]
				joined := raw[:lb] + replacement + raw[lb+rb+1:]
				return strings.ReplaceAll(joined, "//", "/")
			}
		}
	}
	if arrow := strings.Index(raw, " => "); arrow >= 0 {
		return strings.TrimSpace(raw[arrow+4:])
	}
	return raw
}

// ---------- Server & Runner Integration Methods ----------

func (s *Server) threadWorktreeDir(machine string, td *ThreadDetail) string {
	if td != nil && strings.TrimSpace(td.Worktree) != "" {
		return filepath.Clean(expandHome(td.Worktree))
	}
	if s.fleet.IsLocal(machine) {
		return s.repoRootPath()
	}
	if m, ok := s.fleet.Get(machine); ok && m.DefaultRepo != "" {
		return m.DefaultRepo
	}
	return ""
}

func (s *Server) isIsolatedWorktreePath(ctx context.Context, dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	wts := DiscoverWorktrees(ctx, s.repoRootPath())
	canonDir := canonicalRepoPath(dir)
	for _, wt := range wts {
		if canonicalRepoPath(wt.Path) == canonDir {
			return !wt.IsPrimary
		}
	}
	return false
}

// countSiblingThreadsOnTop counts other non-deleted threads on machine whose
// checkout shares the same canonical git toplevel as top.
func (s *Server) countSiblingThreadsOnTop(ctx context.Context, machine, excludeThreadID, top string) int {
	if s.runner == nil || top == "" {
		return 0
	}
	canonTop := canonicalRepoPath(top)
	seen := make(map[string]string)

	s.runner.mu.Lock()
	for k, td := range s.runner.managed {
		if td == nil || td.Machine != machine || td.ID == excludeThreadID || s.runner.deleted[k] {
			continue
		}
		wt := td.Worktree
		if wt == "" {
			wt = s.repoRootPath()
		}
		seen[td.ID] = wt
	}
	for k, sum := range s.runner.persistedIndex {
		if sum.Machine != machine || sum.ID == excludeThreadID || s.runner.deleted[k] {
			continue
		}
		if _, exists := seen[sum.ID]; exists {
			continue
		}
		wt := sum.Worktree
		if wt == "" {
			wt = s.repoRootPath()
		}
		seen[sum.ID] = wt
	}
	s.runner.mu.Unlock()

	count := 0
	for _, wt := range seen {
		c := canonicalRepoPath(wt)
		if pathWithinRoot(c, canonTop) {
			// Confirm exact toplevel match (avoid false positive on nested submodule/worktree).
			if canonicalGitTopOrPath(ctx, wt) == canonTop {
				count++
			}
		} else if canonicalGitTopOrPath(ctx, wt) == canonTop {
			count++
		}
	}
	return count
}

// ListThreadCheckpoints returns the per-turn checkpoint metadata for a thread.
func (s *Server) ListThreadCheckpoints(ctx context.Context, machine, threadID string) (ThreadCheckpointsResponse, error) {
	td, err := s.runner.GetThread(ctx, machine, threadID)
	if err != nil {
		return ThreadCheckpointsResponse{}, err
	}

	dir := s.threadWorktreeDir(machine, &td)
	resp := ThreadCheckpointsResponse{
		ThreadID:    threadID,
		Worktree:    dir,
		Checkpoints: []TurnCheckpoint{},
	}

	if !s.fleet.IsLocal(machine) {
		resp.IsGitRepo = true
		resp.Checkpoints = make([]TurnCheckpoint, 0, len(td.Turns)+1)
		resp.Checkpoints = append(resp.Checkpoints, TurnCheckpoint{
			Ordinal:   0,
			TurnIndex: -1,
			Status:    "ready",
			Files:     []CheckpointFileStat{},
		})
		for i, t := range td.Turns {
			files := make([]CheckpointFileStat, 0, len(t.EditedFiles))
			for _, f := range t.EditedFiles {
				files = append(files, CheckpointFileStat{Path: f, Status: "M", Additions: 10, Deletions: 2})
			}
			resp.Checkpoints = append(resp.Checkpoints, TurnCheckpoint{
				Ordinal:   i + 1,
				TurnIndex: i,
				TurnID:    t.ID,
				Status:    "ready",
				CreatedAt: t.CreatedAt,
				Files:     files,
				Additions: len(files) * 10,
				Deletions: len(files) * 2,
			})
		}
		return resp, nil
	}

	ctx, cancel := context.WithTimeout(ctx, checkpointDiffTimeout)
	defer cancel()

	top, _, ok := resolveGitDirs(ctx, dir)
	if !ok {
		resp.IsGitRepo = false
		for i, t := range td.Turns {
			resp.Checkpoints = append(resp.Checkpoints, TurnCheckpoint{
				Ordinal:   i + 1,
				TurnIndex: i,
				TurnID:    t.ID,
				Status:    "missing",
				Files:     []CheckpointFileStat{},
			})
		}
		return resp, nil
	}

	resp.IsGitRepo = true
	siblings := s.countSiblingThreadsOnTop(ctx, machine, threadID, top)
	resp.IsIsolatedWorktree = s.isIsolatedWorktreePath(ctx, top) && siblings == 0

	unlock := s.checkpoints.lockPath(top)
	refs := listThreadCheckpointRefsLocked(ctx, top, machine, threadID)
	unlock()

	byOrd := make(map[int]storedCheckpointRef, len(refs))
	for _, r := range refs {
		byOrd[r.ordinal] = r
	}

	if b, hasBase := byOrd[0]; hasBase {
		resp.Checkpoints = append(resp.Checkpoints, TurnCheckpoint{
			Ordinal:   0,
			TurnIndex: -1,
			Ref:       b.ref,
			CommitOID: b.oid,
			Status:    "ready",
			CreatedAt: b.createdAt,
			Files:     []CheckpointFileStat{},
		})
	} else {
		resp.Checkpoints = append(resp.Checkpoints, TurnCheckpoint{
			Ordinal:   0,
			TurnIndex: -1,
			Status:    "missing",
			Files:     []CheckpointFileStat{},
		})
	}

	for i, turn := range td.Turns {
		ord := i + 1
		cp := TurnCheckpoint{
			Ordinal:   ord,
			TurnIndex: i,
			TurnID:    turn.ID,
			Status:    "missing",
			Files:     []CheckpointFileStat{},
		}
		if cur, ok := byOrd[ord]; ok {
			cp.Ref = cur.ref
			cp.CommitOID = cur.oid
			cp.CreatedAt = cur.createdAt
			cp.Status = "ready"
			if prev, hasPrev := byOrd[ord-1]; hasPrev {
				files, adds, dels := s.checkpoints.getCachedDiffStats(ctx, top, prev.oid, cur.oid)
				cp.Files = files
				cp.Additions = adds
				cp.Deletions = dels
			}
		}
		resp.Checkpoints = append(resp.Checkpoints, cp)
	}

	return resp, nil
}

// GetCheckpointDiff returns the unified patch and file stats between two ordinals
// (defaulting fromOrdinal to toOrdinal - 1).
func (s *Server) GetCheckpointDiff(ctx context.Context, machine, threadID string, toOrdinal, fromOrdinal int) (CheckpointDiffResponse, error) {
	if toOrdinal < 1 {
		return CheckpointDiffResponse{}, errors.New("ordinal must be >= 1")
	}
	if fromOrdinal < 0 {
		fromOrdinal = toOrdinal - 1
	}
	if fromOrdinal >= toOrdinal {
		return CheckpointDiffResponse{}, errors.New("from ordinal must be less than target ordinal")
	}
	td, err := s.runner.GetThread(ctx, machine, threadID)
	if err != nil {
		return CheckpointDiffResponse{}, err
	}

	resp := CheckpointDiffResponse{
		ThreadID:    threadID,
		FromOrdinal: fromOrdinal,
		ToOrdinal:   toOrdinal,
		Status:      "missing",
		Files:       []CheckpointFileStat{},
	}

	if !s.fleet.IsLocal(machine) {
		resp.Status = "ready"
		return resp, nil
	}

	dir := s.threadWorktreeDir(machine, &td)
	ctx, cancel := context.WithTimeout(ctx, checkpointDiffTimeout)
	defer cancel()

	top, _, ok := resolveGitDirs(ctx, dir)
	if !ok {
		return resp, nil
	}

	fromRef := checkpointOrdinalRef(machine, threadID, fromOrdinal)
	toRef := checkpointOrdinalRef(machine, threadID, toOrdinal)
	fromOID, errFrom := runGit(ctx, top, "rev-parse", "--verify", "--quiet", fromRef)
	toOID, errTo := runGit(ctx, top, "rev-parse", "--verify", "--quiet", toRef)
	if errFrom != nil || errTo != nil || strings.TrimSpace(fromOID) == "" || strings.TrimSpace(toOID) == "" {
		return resp, nil
	}
	fromOID = strings.TrimSpace(fromOID)
	toOID = strings.TrimSpace(toOID)

	files, adds, dels := s.checkpoints.getCachedDiffStats(ctx, top, fromOID, toOID)
	patch, truncated, err := runGitCapped(ctx, top, maxCheckpointPatchBytes,
		"-c", "core.quotepath=false",
		"diff", "--no-ext-diff", "--no-textconv", "--no-color",
		fromOID, toOID,
	)
	if err != nil {
		return CheckpointDiffResponse{}, err
	}
	if truncated {
		patch += "\n... (diff truncated at 10 MB)\n"
	}

	resp.Status = "ready"
	resp.Files = files
	resp.Additions = adds
	resp.Deletions = dels
	resp.Patch = patch
	resp.Truncated = truncated
	return resp, nil
}

// RewindThread rewinds a thread to right before turn_index, optionally restoring
// the workspace files atomically from the pre-turn checkpoint, pruning stale
// checkpoints, and returning the rewound prompt + attachments for composer re-hydration.
func (s *Server) RewindThread(ctx context.Context, machine, threadID string, req RewindThreadRequest) (RewindThreadResponse, error) {
	td, err := s.runner.ensureManagedThread(ctx, machine, threadID)
	if err != nil {
		return RewindThreadResponse{}, err
	}

	k := threadKey(machine, threadID)
	s.runner.mu.Lock()
	worktreeDir := td.Worktree
	s.runner.mu.Unlock()
	if worktreeDir == "" {
		worktreeDir = s.repoRootPath()
	}

	// Resolve canonical git toplevel before taking runner.mu so we can atomically
	// guard against sibling active turns and concurrent SendMessage starts.
	var guardTop string
	if req.RevertFiles && s.fleet.IsLocal(machine) {
		guardTop = canonicalGitTopOrPath(ctx, worktreeDir)
	}

	s.runner.mu.Lock()
	if _, running := s.runner.active[k]; running {
		s.runner.mu.Unlock()
		return RewindThreadResponse{}, errTurnRunningForRewind
	}
	if req.TurnIndex < 0 || req.TurnIndex >= len(td.Turns) {
		s.runner.mu.Unlock()
		return RewindThreadResponse{}, errInvalidRewindTurn
	}
	if guardTop != "" {
		if s.runner.rewindingWorktrees[guardTop] {
			s.runner.mu.Unlock()
			return RewindThreadResponse{}, errRewindInProgress
		}
		if s.runner.hasActiveTurnSharingTopLocked(machine, guardTop) {
			s.runner.mu.Unlock()
			return RewindThreadResponse{}, errTurnRunningForRewind
		}
		s.runner.rewindingWorktrees[guardTop] = true
	}
	targetPrompt := td.Turns[req.TurnIndex].Prompt
	targetAtts := cloneAttachmentRefs(td.Turns[req.TurnIndex].Attachments)
	s.runner.mu.Unlock()

	if guardTop != "" {
		defer func() {
			s.runner.mu.Lock()
			delete(s.runner.rewindingWorktrees, guardTop)
			s.runner.mu.Unlock()
		}()
	}

	revertedFiles := false
	if req.RevertFiles && s.fleet.IsLocal(machine) {
		restoreCtx, cancel := context.WithTimeout(ctx, checkpointRestoreTimeout)
		defer cancel()
		if err := s.checkpoints.RestoreOrdinal(restoreCtx, worktreeDir, machine, threadID, req.TurnIndex); err != nil {
			if errors.Is(err, errRollbackFailed) {
				s.log.Error("checkpoint rollback failed; pre-rewind ref preserved",
					"event", "checkpoint_rollback_failed",
					"machine", machine,
					"thread_id", threadID,
					"ordinal", req.TurnIndex,
				)
			} else {
				s.log.Warn("checkpoint restore failed",
					"event", "checkpoint_restore_failed",
					"machine", machine,
					"thread_id", threadID,
					"ordinal", req.TurnIndex,
				)
			}
			return RewindThreadResponse{}, err
		}
		revertedFiles = true
	}

	// Atomically truncate conversation turns and clear stale provider sessions.
	s.runner.mu.Lock()
	if _, running := s.runner.active[k]; running {
		s.runner.mu.Unlock()
		return RewindThreadResponse{}, errTurnRunningForRewind
	}
	if req.TurnIndex < 0 || req.TurnIndex >= len(td.Turns) {
		s.runner.mu.Unlock()
		return RewindThreadResponse{}, errInvalidRewindTurn
	}

	cancelledApprovals := s.runner.cancelThreadToolApprovalsLocked(machine, threadID, true)
	droppedApprovalIDs := make(map[string]bool)
	for i := req.TurnIndex; i < len(td.Turns); i++ {
		for _, ap := range turnApprovalList(td.Turns[i]) {
			if isMidTurnApprovalKind(ap.Kind) {
				droppedApprovalIDs[ap.ID] = true
			}
		}
	}
	if len(droppedApprovalIDs) > 0 {
		kept := td.PendingApprovals[:0]
		for _, a := range td.PendingApprovals {
			if !droppedApprovalIDs[a.ID] {
				kept = append(kept, a)
			}
		}
		td.PendingApprovals = kept
	}

	td.Turns = append([]Turn{}, td.Turns[:req.TurnIndex]...)
	td.Queue = []QueuedMessage{}
	td.Hold = nil

	var totalOut int64
	var diffAdd, diffDel int
	for i := range td.Turns {
		td.Turns[i].Index = i
		td.Turns[i].Streaming = false
		td.Turns[i].PlanReady = false
		totalOut += td.Turns[i].OutputTokens
		for _, st := range td.Turns[i].Steps {
			if st.Kind == "edit" || st.Kind == "write" {
				a, d := estimateEditLines(st.OldString, st.NewString)
				diffAdd += a
				diffDel += d
			}
		}
	}
	td.TurnCount = len(td.Turns)
	td.ContextTokens = 0 // the next turn opens a new session
	td.OutputTokens = totalOut
	td.DiffAdditions = diffAdd
	td.DiffDeletions = diffDel
	td.Status = "idle"
	td.StatusLine = ""
	if td.Settled {
		td.Bucket = BucketSettled
	} else {
		td.Bucket = BucketReady
	}
	td.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	psMap := s.runner.providerSessions[k]
	delete(s.runner.providerSessions, k)
	s.runner.sessionEpochs[k]++
	delete(s.runner.forkNext, k)
	delete(s.runner.pendingPriorContext, k)
	delete(s.runner.skipPriorContext, k)
	delete(s.runner.withdrawnMessage, k)
	delete(s.runner.holdTries, k)
	s.runner.threadGen[k]++
	s.runner.markPersistDirtyLocked(machine, threadID)
	detailCopy := cloneThreadDetail(td)
	s.runner.mu.Unlock()

	s.runner.forgetHarnessThreadAsync(k, psMap)

	pruned := 0
	if s.fleet.IsLocal(machine) {
		pruneCtx, cancel := context.WithTimeout(context.Background(), checkpointBaselineTimeout)
		pruned = s.checkpoints.PruneOrdinalsAfter(pruneCtx, worktreeDir, machine, threadID, req.TurnIndex)
		cancel()
	}

	s.runner.publishCancelledToolApprovals(machine, threadID, cancelledApprovals)
	s.runner.publishThread(detailCopy)
	s.runner.publishUsage(machine)
	if revertedFiles {
		s.gitCache.Forget(machine)
		s.broker.Publish(WorkspaceEvent{Type: "git.updated", Machine: machine})
	}

	s.log.Info("thread rewound",
		"event", "thread_rewound",
		"machine", machine,
		"thread_id", threadID,
		"turn_index", req.TurnIndex,
		"reverted_files", revertedFiles,
		"pruned_checkpoints", pruned,
	)

	return RewindThreadResponse{
		Thread:            normalizeThreadDetail(detailCopy),
		Prompt:            targetPrompt,
		Attachments:       targetAtts,
		RevertedFiles:     revertedFiles,
		PrunedCheckpoints: pruned,
	}, nil
}

func cloneAttachmentRefs(src []AttachmentRef) []AttachmentRef {
	if len(src) == 0 {
		return nil
	}
	out := make([]AttachmentRef, len(src))
	copy(out, src)
	return out
}
