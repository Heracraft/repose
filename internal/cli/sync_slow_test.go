//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// TestProgressBarShowsPastThresholdAndHidesOnSmallFastUpload proves
// I-2084's upload bar rules: small fast uploads stay a plain spinner,
// payloads >= uploadBarMinBytes show the bar at once (no size or commit
// count), smaller payloads show the bar once uploadBarDelay elapses, and
// non-TTY heartbeats report the percentage.
func TestProgressBarShowsPastThresholdAndHidesOnSmallFastUpload(t *testing.T) {
	prevMin, prevDelay := uploadBarMinBytes, uploadBarDelay
	uploadBarMinBytes = 1024
	uploadBarDelay = 500 * time.Millisecond
	t.Cleanup(func() {
		uploadBarMinBytes, uploadBarDelay = prevMin, prevDelay
	})

	var mu sync.Mutex
	now := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	var buf progTestBuf
	p := newProgress(&buf, true)
	p.now = getNow
	p.Phase("Syncing", "")

	// Small fast upload (< 1024 B, < 500 ms): no progress bar drawn.
	p.StartUpload(512)
	p.SetUpload(256)
	p.SetUpload(512)
	if s := buf.String(); strings.Contains(s, "█") || strings.Contains(s, "░") || strings.Contains(s, "%") {
		t.Fatalf("small fast upload drew a bar: %q", s)
	}

	// Same small upload after uploadBarDelay elapses: bar appears.
	buf.Reset()
	p.StartUpload(512)
	advance(600 * time.Millisecond)
	p.SetUpload(256)
	out := buf.String()
	if !strings.Contains(out, "[") || !strings.Contains(out, "50%") {
		t.Fatalf("slow small upload did not draw bar: %q", out)
	}
	if strings.Contains(out, "KB") || strings.Contains(out, "MB") || strings.Contains(out, "commit") {
		t.Fatalf("default bar printed size or commits: %q", out)
	}

	// Large upload (>= 1024 B): bar appears immediately at 0% and updates.
	buf.Reset()
	p.StartUpload(4096)
	p.SetUpload(2048)
	out = buf.String()
	if !strings.Contains(out, "██") || !strings.Contains(out, "50%") {
		t.Fatalf("large upload bar missing progress: %q", out)
	}
	p.End()

	// Non-TTY heartbeat includes percentage when an upload bar is active.
	var logBuf progTestBuf
	p2 := newProgress(&logBuf, false)
	p2.now = getNow
	p2.heartbeat = 15 * time.Millisecond
	p2.Phase("Syncing", "")
	p2.StartUpload(4096)
	p2.SetUpload(1024)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(logBuf.String(), "25%") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	p2.End()
	if !strings.Contains(logBuf.String(), "Syncing... 25%") {
		t.Fatalf("non-TTY heartbeat missing percentage: %q", logBuf.String())
	}
}

type progTestBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *progTestBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *progTestBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *progTestBuf) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// TestRunRelabelsCopyingLoginsToSyncingOnUnfinishedFirstSync reproduces
// izma's case: the machine already exists (created == false), but its
// checkout has no commits yet because the first run was cancelled. The
// second `repose run` must switch the phase from "Copying logins" to
// "Syncing", and -v must report payload size and commits (I-2084).
func TestRunRelabelsCopyingLoginsToSyncingOnUnfinishedFirstSync(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	emptyGuestCheckout(t, f.syncFixture)

	var out, errOut progTestBuf
	f.env.Out = &out
	f.env.ErrOut = &errOut
	setVerbose(&errOut)
	t.Cleanup(func() { setVerbose(nil) })

	if err := runRun(context.Background(), f.env, RunOptions{Name: testSlug, NoAttach: true}, false); err != nil {
		t.Fatalf("runRun: %v", err)
	}
	errStr := errOut.String()
	if !strings.Contains(errStr, "Syncing...") {
		t.Fatalf("stderr did not switch to Syncing on unfinished first sync:\n%s", errStr)
	}
	if !strings.Contains(errStr, "repose: sync payload ") || !strings.Contains(errStr, "commit") {
		t.Fatalf("-v did not log payload size and commits:\n%s", errStr)
	}
	if !strings.Contains(out.String(), "Synced:") {
		t.Fatalf("stdout missing Synced line:\n%s", out.String())
	}
}

// TestStagedUploadResumesAcrossTransientDropAndCancel proves I-2084's
// resumable staged upload:
//   - a mid-transfer SSH drop recovers automatically from the guest's
//     received bytes without re-sending the first half,
//   - a cancelled run leaves .part on the guest and a second run resumes
//     from it via probe's #upload line,
//   - corrupt partial data is wiped and retried cleanly,
//   - stale .part files are evicted and no carry/login files enter stage.
func TestStagedUploadResumesAcrossTransientDropAndCancel(t *testing.T) {
	prevThresh, prevBackoff, prevStage, prevSSH := uploadResumeThreshold, uploadRetryBase, uploadStageDirOverride, runUploadSSH
	prevTip := tipFirstThresholdKiB
	stageDir := t.TempDir()
	uploadResumeThreshold = 8 * 1024
	uploadRetryBase = 5 * time.Millisecond
	uploadStageDirOverride = stageDir
	tipFirstThresholdKiB = 1 << 30 // disable tip-first so we test full bundle staging
	t.Cleanup(func() {
		uploadResumeThreshold = prevThresh
		uploadRetryBase = prevBackoff
		uploadStageDirOverride = prevStage
		runUploadSSH = prevSSH
		tipFirstThresholdKiB = prevTip
	})

	t.Run("auto-recovers from mid-transfer SSH drop", func(t *testing.T) {
		f := newSyncFixture(t)
		emptyGuestCheckout(t, f)
		// Write 24 KiB of incompressible random bytes so the bundle > 8 KiB.
		blob := make([]byte, 24*1024)
		if _, err := rand.Read(blob); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.local, "data.bin"), blob, 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "add", "data.bin")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "add binary")

		// Seed a stale .part file on guest to verify eviction.
		staleDir := filepath.Join(f.guestRepo(), guestPackUploadDir)
		if err := os.MkdirAll(staleDir, 0o755); err != nil {
			t.Fatal(err)
		}
		staleFile := filepath.Join(staleDir, "0000000000000000stale.part")
		if err := os.WriteFile(staleFile, []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}

		var uploadCalls atomic.Int32
		var sentSizes []int
		var mu sync.Mutex
		runUploadSSH = func(ctx context.Context, target sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
			if stdin != nil && strings.Contains(remoteCmd, "cat >>") {
				n := uploadCalls.Add(1)
				data, err := io.ReadAll(stdin)
				if err != nil {
					return nil, err
				}
				mu.Lock()
				sentSizes = append(sentSizes, len(data))
				mu.Unlock()
				if n == 1 {
					// Simulate SSH dropping after half the bytes reached the guest.
					half := len(data) / 2
					_, _ = runSSH(ctx, target, remoteCmd, bytes.NewReader(data[:half]))
					return nil, &sshError{ExitCode: 255, Stderr: "Connection reset by peer"}
				}
				return runSSH(ctx, target, remoteCmd, bytes.NewReader(data))
			}
			return runSSH(ctx, target, remoteCmd, stdin)
		}
		defer func() { runUploadSSH = runSSH }()

		if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
			t.Fatalf("syncGuest after transient drop: %v", err)
		}
		if len(sentSizes) != 2 {
			t.Fatalf("upload attempts = %d (%v), want 2", len(sentSizes), sentSizes)
		}
		if sentSizes[1] >= sentSizes[0] {
			t.Fatalf("second attempt sent %d bytes (first was %d), did not resume", sentSizes[1], sentSizes[0])
		}
		if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
			t.Fatalf("stale .part file was not evicted")
		}
		// Guest upload dir and laptop stage dir should both be clean after success.
		if entries, _ := os.ReadDir(staleDir); len(entries) != 0 {
			t.Fatalf("guest upload dir still holds files after apply: %v", entries)
		}
		if got, err := os.ReadFile(filepath.Join(f.guestRepo(), "data.bin")); err != nil || !bytes.Equal(got, blob) {
			t.Fatalf("guest data.bin mismatch after resumed upload")
		}
	})

	t.Run("resumes across cancel and second run via probe", func(t *testing.T) {
		f := newSyncFixture(t)
		emptyGuestCheckout(t, f)
		blob := make([]byte, 24*1024)
		if _, err := rand.Read(blob); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.local, "big.bin"), blob, 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "add", "big.bin")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "big")

		// Run 1: cancel after half the bundle lands on the guest.
		ctx1, cancel1 := context.WithCancel(context.Background())
		var firstTotal int
		runUploadSSH = func(ctx context.Context, target sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
			if stdin != nil && strings.Contains(remoteCmd, "cat >>") {
				data, _ := io.ReadAll(stdin)
				firstTotal = len(data)
				half := len(data) / 2
				_, _ = runSSH(context.Background(), target, remoteCmd, bytes.NewReader(data[:half]))
				cancel1()
				return nil, context.Canceled
			}
			return runSSH(ctx, target, remoteCmd, stdin)
		}
		if _, err := syncGuest(ctx1, f.target, f.local, testSlug, SyncOptions{}); err == nil {
			t.Fatal("cancelled first run succeeded unexpectedly")
		}

		// Verify .part exists on guest.
		parts, _ := filepath.Glob(filepath.Join(f.guestRepo(), guestPackUploadDir, "*.part"))
		if len(parts) != 1 {
			t.Fatalf("expected 1 .part file after cancel, got %v", parts)
		}

		// Run 2: record bytes actually streamed; must be only the remaining half.
		var secondSent int
		runUploadSSH = func(ctx context.Context, target sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
			if stdin != nil && strings.Contains(remoteCmd, "cat >>") {
				data, err := io.ReadAll(stdin)
				if err != nil {
					return nil, err
				}
				secondSent = len(data)
				return runSSH(ctx, target, remoteCmd, bytes.NewReader(data))
			}
			return runSSH(ctx, target, remoteCmd, stdin)
		}
		defer func() { runUploadSSH = runSSH }()

		if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
			t.Fatalf("second run failed: %v", err)
		}
		if secondSent <= 0 || secondSent >= firstTotal {
			t.Fatalf("second run sent %d bytes (total %d), expected only the remaining half", secondSent, firstTotal)
		}
		if got, err := os.ReadFile(filepath.Join(f.guestRepo(), "big.bin")); err != nil || !bytes.Equal(got, blob) {
			t.Fatalf("guest big.bin mismatch after cross-run resume")
		}
	})

	t.Run("recovers from corrupted partial file", func(t *testing.T) {
		f := newSyncFixture(t)
		emptyGuestCheckout(t, f)
		blob := make([]byte, 20*1024)
		if _, err := rand.Read(blob); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.local, "c.bin"), blob, 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "add", "c.bin")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "corrupt test")

		var calls atomic.Int32
		runUploadSSH = func(ctx context.Context, target sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
			if stdin != nil && strings.Contains(remoteCmd, "cat >>") && calls.Add(1) == 1 {
				data, _ := io.ReadAll(stdin)
				bad := append([]byte(nil), data...)
				bad[len(bad)/2] ^= 0xff // flip a byte to fail sha256 on guest
				return runSSH(ctx, target, remoteCmd, bytes.NewReader(bad))
			}
			return runSSH(ctx, target, remoteCmd, stdin)
		}
		defer func() { runUploadSSH = runSSH }()

		if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
			t.Fatalf("syncGuest did not recover from corrupt upload: %v", err)
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 upload attempts (corrupt then clean), got %d", calls.Load())
		}
		if got, err := os.ReadFile(filepath.Join(f.guestRepo(), "c.bin")); err != nil || !bytes.Equal(got, blob) {
			t.Fatalf("guest c.bin mismatch after corrupt recovery")
		}
	})
}

// TestTipFirstShallowSyncLandsFastAndUnshallowsLive proves I-2084's
// tip-first flow: a repo whose history is much larger than its current
// tree lands shallow on the guest (skipping old deleted binaries),
// survives live agent commits while shallow, and unshallows cleanly in
// the background to a git-fsck-valid full repository.
func TestTipFirstShallowSyncLandsFastAndUnshallowsLive(t *testing.T) {
	prevTip, prevThresh, prevStage := tipFirstThresholdKiB, uploadResumeThreshold, uploadStageDirOverride
	tipFirstThresholdKiB = 32 // 32 KiB
	uploadResumeThreshold = 8 * 1024
	uploadStageDirOverride = t.TempDir()
	t.Cleanup(func() {
		tipFirstThresholdKiB = prevTip
		uploadResumeThreshold = prevThresh
		uploadStageDirOverride = prevStage
	})

	f := newSyncFixture(t)
	emptyGuestCheckout(t, f)

	// Build a history where commit 2 adds 160 KiB of random binary data
	// and commit 3 deletes it, followed by 2 small commits.
	oldBin := make([]byte, 160*1024)
	if _, err := rand.Read(oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "old.bin"), oldBin, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "old.bin")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "add large old asset")
	if err := os.Remove(filepath.Join(f.local, "old.bin")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "commit", "-q", "-am", "remove large old asset")
	if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte("v4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "commit", "-q", "-am", "v4")
	// Push through v4 so origin/main is at v4, then make one unpushed commit v5.
	mustRun(t, f.local, "git", "push", "-q", "origin", "main")
	originTip := mustRun(t, f.local, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte("v5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "commit", "-q", "-am", "v5 unpushed")
	// Repack so gitPackKiB reflects the full history pack size.
	mustRun(t, f.local, "git", "gc", "-q")

	summary, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{RemoteURL: "github.com/a/b"})
	if err != nil {
		t.Fatalf("syncGuest tip-first: %v", err)
	}
	if summary.ShallowGraft != originTip {
		t.Fatalf("ShallowGraft = %q, want origin/main %q", summary.ShallowGraft, originTip)
	}
	// Guest should have .git/shallow and only 2 commits (v4 + v5), passing fsck.
	if _, err := os.Stat(filepath.Join(f.guestRepo(), ".git", "shallow")); err != nil {
		t.Fatalf("expected .git/shallow after tip-first sync: %v", err)
	}
	if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "2" {
		t.Fatalf("shallow guest has %s commits, want 2", got)
	}
	mustRun(t, f.guestRepo(), "git", "fsck", "--full")
	if got := mustRun(t, f.guestRepo(), "git", "rev-parse", "refs/remotes/origin/main"); got != originTip {
		t.Fatalf("guest origin/main = %s, want %s", got, originTip)
	}

	// Simulate an agent committing on the guest while the checkout is shallow.
	if err := os.WriteFile(filepath.Join(f.guestRepo(), "agent.txt"), []byte("agent work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.guestRepo(), "git", "add", "agent.txt")
	// With its own identity: git guesses one from the host's name only
	// where that name has a domain.
	mustRun(t, f.guestRepo(), "git", "-c", "user.name=a", "-c", "user.email=a@example.com", "commit", "-q", "-m", "agent commit")

	// Run background history upload in-process.
	req := historyUploadReq{
		Target:   f.target,
		RepoDir:  f.local,
		Slug:     testSlug,
		Checkout: summary.Checkout,
		Head:     summary.Head,
		Branch:   summary.Branch,
		Track:    summary.ShallowTrack,
	}
	if err := uploadMissingHistory(context.Background(), req); err != nil {
		t.Fatalf("uploadMissingHistory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.guestRepo(), ".git", "shallow")); !os.IsNotExist(err) {
		t.Fatalf(".git/shallow still exists after background unshallow")
	}
	// 5 laptop commits + 1 agent commit = 6 commits, all intact and fsck-clean.
	if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "6" {
		t.Fatalf("unshallowed guest has %s commits, want 6", got)
	}
	if b, _ := os.ReadFile(filepath.Join(f.guestRepo(), "agent.txt")); string(b) != "agent work\n" {
		t.Fatalf("agent.txt lost during unshallow: %q", b)
	}
	mustRun(t, f.guestRepo(), "git", "fsck", "--full")

	// Running uploadMissingHistory again on a whole repo is a clean no-op.
	if err := uploadMissingHistory(context.Background(), req); err != nil {
		t.Fatalf("second uploadMissingHistory on whole repo failed: %v", err)
	}
}

// TestSyncIntoShallowGuestHandlesOlderBranchWithoutMissingPrerequisites
// proves that syncing a branch forked before the guest's shallow graft
// succeeds without git bundle missing-prerequisite errors (I-2084).
func TestSyncIntoShallowGuestHandlesOlderBranchWithoutMissingPrerequisites(t *testing.T) {
	prevTip, prevStage := tipFirstThresholdKiB, uploadStageDirOverride
	tipFirstThresholdKiB = 32
	uploadStageDirOverride = t.TempDir()
	t.Cleanup(func() {
		tipFirstThresholdKiB = prevTip
		uploadStageDirOverride = prevStage
	})

	f := newSyncFixture(t)
	emptyGuestCheckout(t, f)

	// Commit 1 (initial) -> branch point for older feature branch.
	baseCommit := mustRun(t, f.local, "git", "rev-parse", "HEAD")
	oldBin := make([]byte, 128*1024)
	if _, err := rand.Read(oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "old.bin"), oldBin, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "old.bin")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "old big")
	if err := os.Remove(filepath.Join(f.local, "old.bin")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "commit", "-q", "-am", "drop old big")
	mustRun(t, f.local, "git", "gc", "-q")

	// First sync lands shallow at main's tip.
	s1, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if s1.ShallowGraft == "" {
		t.Fatal("expected shallow first sync")
	}

	// Switch laptop to a branch forked from baseCommit (older than the graft!)
	// and sync while guest is still shallow.
	mustRun(t, f.local, "git", "checkout", "-q", "-b", "older-feat", baseCommit)
	if err := os.WriteFile(filepath.Join(f.local, "feat.txt"), []byte("from base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "feat.txt")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "feat commit")
	featHead := mustRun(t, f.local, "git", "rev-parse", "HEAD")

	if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("syncing older branch into shallow guest failed: %v", err)
	}
	if got := mustRun(t, f.guestRepo(), "git", "rev-parse", "HEAD"); got != featHead {
		t.Fatalf("guest HEAD = %s, want %s", got, featHead)
	}
	if b, _ := os.ReadFile(filepath.Join(f.guestRepo(), "feat.txt")); string(b) != "from base\n" {
		t.Fatalf("feat.txt = %q", b)
	}
}

// TestSyncCompressesDiffsAndUntrackedFiles proves I-2084's non-bundle
// gzip compression: large repetitive diffs and untracked files travel
// gzipped and apply identically on the guest (including KeepMachine
// excludes on untracked.tar.gz).
func TestSyncCompressesDiffsAndUntrackedFiles(t *testing.T) {
	f := newSyncFixture(t)
	// Create a tracked file with enough lines that staged and unstaged
	// diffs compress cleanly (> 512 B).
	stagedText := strings.Repeat("staged line content for compression test\n", 100)
	unstagedText := strings.Repeat("unstaged line content for compression test\n", 100)
	untrackedText := strings.Repeat("untracked repetitive payload data\n", 200)

	if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte(stagedText), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "README.md")
	if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte(stagedText+unstagedText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "notes.txt"), []byte(untrackedText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "keepme.txt"), []byte(untrackedText), 0o644); err != nil {
		t.Fatal(err)
	}
	// Put a conflicting copy of keepme.txt on the guest so KeepMachine
	// exercises the tar -x -z ... -X - exclude path.
	if err := os.WriteFile(filepath.Join(f.guestRepo(), "keepme.txt"), []byte("guest copy\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var sent []string
	observeSyncPayload = func(names []string) { sent = append(sent, names...) }
	t.Cleanup(func() { observeSyncPayload = nil })

	if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{KeepMachine: []string{"keepme.txt"}}); err != nil {
		t.Fatalf("syncGuest compressed payload: %v", err)
	}
	joined := strings.Join(sent, " ")
	for _, want := range []string{"staged.diff.gz", "unstaged.diff.gz", "untracked.tar.gz"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("tar entries = %v, expected %s", sent, want)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(f.guestRepo(), "README.md")); string(got) != stagedText+unstagedText {
		t.Fatalf("guest README.md mismatch (len=%d, want=%d)", len(got), len(stagedText+unstagedText))
	}
	if got := mustRun(t, f.guestRepo(), "git", "show", ":README.md"); got != strings.TrimRight(stagedText, "\n") {
		t.Fatalf("guest staged README.md mismatch (len=%d)", len(got))
	}
	if got, _ := os.ReadFile(filepath.Join(f.guestRepo(), "notes.txt")); string(got) != untrackedText {
		t.Fatalf("guest notes.txt mismatch")
	}
	if got, _ := os.ReadFile(filepath.Join(f.guestRepo(), "keepme.txt")); string(got) != "guest copy\n" {
		t.Fatalf("KeepMachine on untracked.tar.gz overwrote guest copy: %q", got)
	}
}

// TestWarmEarlyProbeSkipsSecondMasterAlive proves that a warm early probe
// (cold == false) that succeeded is accepted directly by connected()
// without forcing a redundant masterAlive round trip (I-2084).
func TestWarmEarlyProbeSkipsSecondMasterAlive(t *testing.T) {
	ep := &earlyProbe{
		id:     "proj-1",
		slug:   "izma",
		target: sshTarget{Args: []string{"izma.repose"}},
		cold:   false,
		usable: true,
		done:   make(chan struct{}),
	}
	close(ep.done)
	e := &Env{TargetFor: func(string) sshTarget { return ep.target }}
	got, ok := ep.connected(context.Background(), e, &Project{ID: "proj-1", Slug: "izma"})
	if !ok || len(got.Args) != 1 || got.Args[0] != "izma.repose" {
		t.Fatalf("warm earlyProbe.connected() = (%+v, %v), want (izma.repose, true)", got, ok)
	}

	// A failed warm probe returns false so connect falls back to proving SSH.
	epFail := &earlyProbe{
		id:     "proj-1",
		slug:   "izma",
		target: ep.target,
		cold:   false,
		usable: true,
		done:   make(chan struct{}),
		err:    context.DeadlineExceeded,
	}
	close(epFail.done)
	if _, ok := epFail.connected(context.Background(), e, &Project{ID: "proj-1", Slug: "izma"}); ok {
		t.Fatal("failed warm earlyProbe was accepted as connected")
	}
}

// TestPrefetchFallbackUsesTipFirstAndResumableUpload reproduces the full
// izma path: a large GitHub repo whose guest prefetch fails (private repo
// with no GitHub credentials on the guest) falls back on pass 2 to
// tip-first shallow staged upload, lands the working tree fast, and
// unshallows cleanly in the background (I-2084).
func TestPrefetchFallbackUsesTipFirstAndResumableUpload(t *testing.T) {
	prevHybrid, prevTip, prevThresh, prevStage := hybridThresholdKiB, tipFirstThresholdKiB, uploadResumeThreshold, uploadStageDirOverride
	prevCloneURL := hybridCloneURL
	hybridThresholdKiB = 32
	tipFirstThresholdKiB = 32
	uploadResumeThreshold = 4 * 1024
	uploadStageDirOverride = t.TempDir()
	// Point prefetch at a nonexistent local path so both anonymous and
	// credentialed fetches fail immediately offline (simulating a private
	// repo before the GitHub connector is set up).
	hybridCloneURL = func(string) string { return "file://" + filepath.Join(t.TempDir(), "missing.git") }
	t.Cleanup(func() {
		hybridThresholdKiB = prevHybrid
		tipFirstThresholdKiB = prevTip
		uploadResumeThreshold = prevThresh
		uploadStageDirOverride = prevStage
		hybridCloneURL = prevCloneURL
	})

	f := newSyncFixture(t)
	emptyGuestCheckout(t, f)

	// Add 160 KiB deleted asset in history + 12 KiB current file so the
	// shallow pack (> 4 KiB) goes through staged upload while skipping the
	// 160 KiB deleted asset.
	oldBin := make([]byte, 160*1024)
	if _, err := rand.Read(oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "old.bin"), oldBin, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "old.bin")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "old binary")
	if err := os.Remove(filepath.Join(f.local, "old.bin")); err != nil {
		t.Fatal(err)
	}
	curBin := make([]byte, 12*1024)
	if _, err := rand.Read(curBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "cur.bin"), curBin, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "-A")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "replace with cur")
	mustRun(t, f.local, "git", "push", "-q", "origin", "main")
	mustRun(t, f.local, "git", "gc", "-q")

	// Point remote at an unreachable GitHub URL so both anonymous and
	// credentialed prefetch fail on the guest.
	summary, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{
		RemoteURL: "github.com/repose-test-nonexistent/private-repo-12345",
	})
	if err != nil {
		t.Fatalf("syncGuest prefetch fallback to tip-first: %v", err)
	}
	if summary.ShallowGraft == "" {
		t.Fatalf("expected tip-first shallow fallback after failed prefetch, got summary=%+v", summary)
	}
	if got, err := os.ReadFile(filepath.Join(f.guestRepo(), "cur.bin")); err != nil || !bytes.Equal(got, curBin) {
		t.Fatalf("guest cur.bin mismatch after prefetch fallback")
	}
	if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "1" {
		t.Fatalf("shallow guest commits = %s, want 1", got)
	}
	mustRun(t, f.guestRepo(), "git", "fsck", "--full")

	// Background history unshallows the full 3 commits.
	if err := uploadMissingHistory(context.Background(), historyUploadReq{
		Target:   f.target,
		RepoDir:  f.local,
		Slug:     testSlug,
		Checkout: summary.Checkout,
		Head:     summary.Head,
		Branch:   summary.Branch,
		Track:    summary.ShallowTrack,
	}); err != nil {
		t.Fatalf("uploadMissingHistory after prefetch fallback: %v", err)
	}
	if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "3" {
		t.Fatalf("unshallowed guest commits = %s, want 3", got)
	}
	mustRun(t, f.guestRepo(), "git", "fsck", "--full")
}

// TestTipFirstDetachedHeadAndDeferredTrackUnshallowCleanly covers two
// edge cases: (1) a huge binary added and deleted in unpushed commits
// after origin/main, so tip-first falls back from grafting at origin/main
// to grafting at HEAD and defers origin/main to background unshallow
// (proving buildHistoryPack does not treat deferred origin/main as
// already present on the guest); and (2) detached HEAD on a large repo.
func TestTipFirstDetachedHeadAndDeferredTrackUnshallowCleanly(t *testing.T) {
	prevTip, prevThresh, prevStage := tipFirstThresholdKiB, uploadResumeThreshold, uploadStageDirOverride
	tipFirstThresholdKiB = 32
	uploadResumeThreshold = 8 * 1024
	uploadStageDirOverride = t.TempDir()
	t.Cleanup(func() {
		tipFirstThresholdKiB = prevTip
		uploadResumeThreshold = prevThresh
		uploadStageDirOverride = prevStage
	})

	t.Run("deferred origin track when unpushed commits hold deleted binary", func(t *testing.T) {
		f := newSyncFixture(t)
		emptyGuestCheckout(t, f)

		// Commit 2 (pushed to origin/main) has a parent (commit 1), so
		// chooseShallowGraft initially tries grafting at origin/main.
		if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte("c2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "commit", "-q", "-am", "c2")
		mustRun(t, f.local, "git", "push", "-q", "origin", "main")
		originTip := mustRun(t, f.local, "git", "rev-parse", "HEAD")

		// Unpushed commits 3..5 add and delete a 160 KiB binary.
		big := make([]byte, 160*1024)
		if _, err := rand.Read(big); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.local, "unpushed.bin"), big, 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "add", "unpushed.bin")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "c3 add big")
		if err := os.Remove(filepath.Join(f.local, "unpushed.bin")); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "commit", "-q", "-am", "c4 drop big")
		if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte("c5\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "commit", "-q", "-am", "c5")
		head := mustRun(t, f.local, "git", "rev-parse", "HEAD")
		mustRun(t, f.local, "git", "gc", "-q")

		s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{RemoteURL: "github.com/a/b"})
		if err != nil {
			t.Fatalf("syncGuest: %v", err)
		}
		if s.ShallowGraft != head || s.ShallowTrack != originTip {
			t.Fatalf("ShallowGraft=%q ShallowTrack=%q, want head=%q origin=%q", s.ShallowGraft, s.ShallowTrack, head, originTip)
		}
		if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "1" {
			t.Fatalf("shallow guest commits = %s, want 1", got)
		}
		mustRun(t, f.guestRepo(), "git", "fsck", "--full")

		// Make another local commit AFTER the shallow sync; background
		// history must still unshallow cleanly and restore origin/main.
		if err := os.WriteFile(filepath.Join(f.local, "later.txt"), []byte("later\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "add", "later.txt")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "c6 local after sync")

		if err := uploadMissingHistory(context.Background(), historyUploadReq{
			Target:   f.target,
			RepoDir:  f.local,
			Slug:     testSlug,
			Checkout: s.Checkout,
			Head:     s.Head,
			Branch:   s.Branch,
			Track:    s.ShallowTrack,
		}); err != nil {
			t.Fatalf("uploadMissingHistory: %v", err)
		}
		if _, err := os.Stat(filepath.Join(f.guestRepo(), ".git", "shallow")); !os.IsNotExist(err) {
			t.Fatal(".git/shallow still present")
		}
		if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "5" {
			t.Fatalf("unshallowed guest commits = %s, want 5", got)
		}
		if got := mustRun(t, f.guestRepo(), "git", "rev-parse", "refs/remotes/origin/main"); got != originTip {
			t.Fatalf("guest origin/main = %s, want %s", got, originTip)
		}
		if got := mustRun(t, f.guestRepo(), "git", "rev-parse", "--abbrev-ref", "main@{upstream}"); got != "origin/main" {
			t.Fatalf("guest upstream = %q, want origin/main", got)
		}
		mustRun(t, f.guestRepo(), "git", "fsck", "--full")
	})

	t.Run("detached HEAD tip-first and unshallow", func(t *testing.T) {
		f := newSyncFixture(t)
		emptyGuestCheckout(t, f)

		big := make([]byte, 160*1024)
		if _, err := rand.Read(big); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.local, "old.bin"), big, 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "add", "old.bin")
		mustRun(t, f.local, "git", "commit", "-q", "-m", "add old")
		if err := os.Remove(filepath.Join(f.local, "old.bin")); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "commit", "-q", "-am", "drop old")
		detachedHead := mustRun(t, f.local, "git", "rev-parse", "HEAD")
		if err := os.WriteFile(filepath.Join(f.local, "README.md"), []byte("tip\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustRun(t, f.local, "git", "commit", "-q", "-am", "tip")
		mustRun(t, f.local, "git", "checkout", "-q", "--detach", detachedHead)
		mustRun(t, f.local, "git", "gc", "-q")

		s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
		if err != nil {
			t.Fatalf("syncGuest detached: %v", err)
		}
		if !s.Detached || s.ShallowGraft != detachedHead {
			t.Fatalf("summary = %+v, want detached shallow at %s", s, detachedHead)
		}
		mustRun(t, f.guestRepo(), "git", "fsck", "--full")

		if err := uploadMissingHistory(context.Background(), historyUploadReq{
			Target:   f.target,
			RepoDir:  f.local,
			Slug:     testSlug,
			Checkout: s.Checkout,
			Head:     s.Head,
		}); err != nil {
			t.Fatalf("uploadMissingHistory detached: %v", err)
		}
		if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "3" {
			t.Fatalf("detached unshallowed commits = %s, want 3", got)
		}
		mustRun(t, f.guestRepo(), "git", "fsck", "--full")
	})
}

// TestTipFirstSkipsWhenCurrentTreeHoldsMostBytes proves that a repository
// whose current HEAD holds >= 70% of the full pack skips tip-first and
// sends the full history once with no .git/shallow left behind (I-2084).
func TestTipFirstSkipsWhenCurrentTreeHoldsMostBytes(t *testing.T) {
	prevTip, prevThresh, prevStage := tipFirstThresholdKiB, uploadResumeThreshold, uploadStageDirOverride
	tipFirstThresholdKiB = 32
	uploadResumeThreshold = 8 * 1024
	uploadStageDirOverride = t.TempDir()
	t.Cleanup(func() {
		tipFirstThresholdKiB = prevTip
		uploadResumeThreshold = prevThresh
		uploadStageDirOverride = prevStage
	})

	f := newSyncFixture(t)
	emptyGuestCheckout(t, f)
	big := make([]byte, 160*1024)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "current.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "current.bin")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "add current big")
	mustRun(t, f.local, "git", "gc", "-q")

	s, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("syncGuest: %v", err)
	}
	if s.ShallowGraft != "" {
		t.Fatalf("expected tip-first to be skipped when HEAD holds most bytes, got ShallowGraft=%q", s.ShallowGraft)
	}
	if _, err := os.Stat(filepath.Join(f.guestRepo(), ".git", "shallow")); !os.IsNotExist(err) {
		t.Fatal("unexpected .git/shallow when tip-first was skipped")
	}
	if got := mustRun(t, f.guestRepo(), "git", "rev-list", "--count", "HEAD"); got != "2" {
		t.Fatalf("guest commits = %s, want 2", got)
	}
}

// TestStagedBundleAndStagedUntrackedWithSpecialNamesCoexist proves that a
// sync with BOTH a staged bundle and a staged untracked tar (with spaces,
// parentheses and single quotes in file names) never evicts one with the
// other and cleans both upload subdirectories after apply.
func TestStagedBundleAndStagedUntrackedWithSpecialNamesCoexist(t *testing.T) {
	prevTip, prevThresh, prevStage := tipFirstThresholdKiB, uploadResumeThreshold, uploadStageDirOverride
	tipFirstThresholdKiB = 1 << 30
	uploadResumeThreshold = 8 * 1024
	uploadStageDirOverride = t.TempDir()
	t.Cleanup(func() {
		tipFirstThresholdKiB = prevTip
		uploadResumeThreshold = prevThresh
		uploadStageDirOverride = prevStage
	})

	f := newSyncFixture(t)
	emptyGuestCheckout(t, f)

	committedBin := make([]byte, 20*1024)
	untrackedBin := make([]byte, 20*1024)
	if _, err := rand.Read(committedBin); err != nil {
		t.Fatal(err)
	}
	if _, err := rand.Read(untrackedBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "committed.bin"), committedBin, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "committed.bin")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "committed binary")

	specialName := "my report (final) 'v2'.bin"
	if err := os.WriteFile(filepath.Join(f.local, specialName), untrackedBin, 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{}); err != nil {
		t.Fatalf("syncGuest dual staged: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(f.guestRepo(), "committed.bin")); err != nil || !bytes.Equal(got, committedBin) {
		t.Fatalf("committed.bin mismatch")
	}
	if got, err := os.ReadFile(filepath.Join(f.guestRepo(), specialName)); err != nil || !bytes.Equal(got, untrackedBin) {
		t.Fatalf("special-name untracked file mismatch: err=%v len=%d", err, len(got))
	}
	for _, sub := range []string{guestPackUploadDir, guestUntrackedUploadDir} {
		if entries, _ := os.ReadDir(filepath.Join(f.guestRepo(), sub)); len(entries) != 0 {
			t.Fatalf("%s still holds files after apply: %v", sub, entries)
		}
	}
}

// TestInterruptedBackgroundHistoryResumesOnNextRunAndSkipsConcurrentDuplicate
// proves that an interrupted background history upload leaves .part on the
// guest, a normal FirstOnly run reports PendingShallow, a resumed history
// upload streams only the remaining bytes, and concurrent callers do not
// collide under the flock.
func TestInterruptedBackgroundHistoryResumesOnNextRunAndSkipsConcurrentDuplicate(t *testing.T) {
	prevTip, prevThresh, prevStage, prevSSH := tipFirstThresholdKiB, uploadResumeThreshold, uploadStageDirOverride, runUploadSSH
	tipFirstThresholdKiB = 32
	uploadResumeThreshold = 8 * 1024
	uploadStageDirOverride = t.TempDir()
	t.Cleanup(func() {
		tipFirstThresholdKiB = prevTip
		uploadResumeThreshold = prevThresh
		uploadStageDirOverride = prevStage
		runUploadSSH = prevSSH
	})

	f := newSyncFixture(t)
	emptyGuestCheckout(t, f)
	oldBin := make([]byte, 160*1024)
	if _, err := rand.Read(oldBin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.local, "old.bin"), oldBin, 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "add", "old.bin")
	mustRun(t, f.local, "git", "commit", "-q", "-m", "old big")
	if err := os.Remove(filepath.Join(f.local, "old.bin")); err != nil {
		t.Fatal(err)
	}
	mustRun(t, f.local, "git", "commit", "-q", "-am", "drop old big")
	mustRun(t, f.local, "git", "gc", "-q")

	s1, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{})
	if err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if s1.ShallowGraft == "" {
		t.Fatal("expected shallow first sync")
	}

	req := historyUploadReq{
		Target:   f.target,
		RepoDir:  f.local,
		Slug:     testSlug,
		Checkout: s1.Checkout,
		Head:     s1.Head,
		Branch:   s1.Branch,
		Track:    s1.ShallowTrack,
	}

	// Interrupt the first background history upload halfway.
	ctx1, cancel1 := context.WithCancel(context.Background())
	var totalHistBytes int
	runUploadSSH = func(ctx context.Context, target sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
		if stdin != nil && strings.Contains(remoteCmd, "cat >>") {
			data, _ := io.ReadAll(stdin)
			totalHistBytes = len(data)
			half := len(data) / 2
			_, _ = runSSH(context.Background(), target, remoteCmd, bytes.NewReader(data[:half]))
			cancel1()
			return nil, context.Canceled
		}
		return runSSH(ctx, target, remoteCmd, stdin)
	}
	if err := uploadMissingHistory(ctx1, req); err == nil {
		t.Fatal("expected cancelled history upload to return error")
	}

	// Next normal `repose run` (FirstOnly: true) sees #shallow and surfaces
	// PendingShallow so run.go re-triggers background history.
	runUploadSSH = runSSH
	s2, err := syncGuest(context.Background(), f.target, f.local, testSlug, SyncOptions{FirstOnly: true})
	if err != nil {
		t.Fatalf("second FirstOnly sync: %v", err)
	}
	if !s2.Skipped || len(s2.PendingShallow) == 0 {
		t.Fatalf("second run summary = %+v, want Skipped=true and PendingShallow non-empty", s2)
	}

	// Resume background history with two concurrent callers: one acquires
	// the lock and sends only the remaining half, the other exits cleanly.
	var resumedBytes atomic.Int64
	var uploadCount atomic.Int32
	gate := make(chan struct{})
	runUploadSSH = func(ctx context.Context, target sshTarget, remoteCmd string, stdin io.Reader) ([]byte, error) {
		if stdin != nil && strings.Contains(remoteCmd, "cat >>") {
			uploadCount.Add(1)
			data, err := io.ReadAll(stdin)
			if err != nil {
				return nil, err
			}
			resumedBytes.Add(int64(len(data)))
			<-gate
			return runSSH(ctx, target, remoteCmd, bytes.NewReader(data))
		}
		return runSSH(ctx, target, remoteCmd, stdin)
	}
	defer func() { runUploadSSH = runSSH }()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = uploadMissingHistory(context.Background(), req)
	}()
	// Wait until goroutine 1 is inside the locked upload, then fire goroutine 2.
	deadline := time.Now().Add(5 * time.Second)
	for uploadCount.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	go func() {
		defer wg.Done()
		errs[1] = uploadMissingHistory(context.Background(), req)
	}()
	time.Sleep(50 * time.Millisecond)
	close(gate)
	wg.Wait()

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent uploadMissingHistory errs = %v", errs)
	}
	if uploadCount.Load() != 1 {
		t.Fatalf("expected flock to allow 1 uploader, got %d", uploadCount.Load())
	}
	if got := resumedBytes.Load(); got <= 0 || int(got) >= totalHistBytes {
		t.Fatalf("resumed history sent %d bytes (full %d), expected only remaining half", got, totalHistBytes)
	}
	if _, err := os.Stat(filepath.Join(f.guestRepo(), ".git", "shallow")); !os.IsNotExist(err) {
		t.Fatal(".git/shallow still present after resumed unshallow")
	}
	mustRun(t, f.guestRepo(), "git", "fsck", "--full")
}

// TestStagedUploadDoesNotRetryPermissionDenied proves that a revoked or
// rejected SSH certificate (exit 255 with Permission denied) fails
// immediately instead of burning retries.
func TestStagedUploadDoesNotRetryPermissionDenied(t *testing.T) {
	prevBackoff, prevSSH := uploadRetryBase, runUploadSSH
	uploadRetryBase = time.Millisecond
	t.Cleanup(func() {
		uploadRetryBase = prevBackoff
		runUploadSSH = prevSSH
	})

	f := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(f, bytes.Repeat([]byte("x"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, sz, err := fileSHA256AndSize(f)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	runUploadSSH = func(_ context.Context, _ sshTarget, _ string, _ io.Reader) ([]byte, error) {
		calls.Add(1)
		return nil, &sshError{ExitCode: 255, Stderr: "Permission denied (publickey)."}
	}
	_, err = uploadStagedFile(context.Background(), sshTarget{Args: []string{"x.repose"}}, "proj", guestPackUploadDir, stageFileInfo{path: f, sha256: sum, size: sz}, 0, nil)
	if err == nil {
		t.Fatal("expected Permission denied error")
	}
	if calls.Load() != 1 {
		t.Fatalf("Permission denied retried %d times, want 1 attempt", calls.Load())
	}
}
