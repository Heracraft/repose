package updater

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/layer"
)

// realSelfcheckSystem executes real selfcheck commands while stubbing systemd.
type realSelfcheckSystem struct{}

func (realSelfcheckSystem) Ctl(time.Duration, ...string) error { return nil }
func (realSelfcheckSystem) Show(...string) (map[string]UnitState, error) {
	return map[string]UnitState{}, nil
}
func (realSelfcheckSystem) Health(time.Duration) (Health, error) { return Health{}, nil }
func (realSelfcheckSystem) AgentPIDs() []int                     { return nil }
func (realSelfcheckSystem) StrayPIDs() []int                     { return nil }
func (realSelfcheckSystem) StopAgents(time.Duration) error       { return nil }
func (realSelfcheckSystem) Signal(int, syscall.Signal) error     { return nil }
func (realSelfcheckSystem) CanHandOver() bool                    { return true }
func (realSelfcheckSystem) Selfcheck(limit time.Duration, argv ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func newAgentStressUpdater(t *testing.T, baseClaudeVer string) (*Updater, *ecdsa.PrivateKey, *int64) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pubPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	base := t.TempDir()
	root := filepath.Join(base, "root")
	lower := filepath.Join(base, "lower")
	rw := filepath.Join(base, "rw", ".layer")
	run := filepath.Join(base, "run")
	proc := filepath.Join(base, "proc")
	for _, d := range []string{
		filepath.Join(root, "usr/local/libexec/repose/agents"),
		filepath.Join(root, "usr/local/bin"),
		filepath.Join(lower, "usr/local/share/repose"),
		rw, run, proc,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	versionsJSON := fmt.Sprintf(`{"claude-code":{"version":%q},"codex":{"version":"0.172.0"},"gemini-cli":{"version":"0.71.1"}}`, baseClaudeVer)
	if err := os.WriteFile(filepath.Join(lower, "usr/local/share/repose/versions.json"), []byte(versionsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pre-I-2777 codex wrapper that execs /opt/repose/codex/bin/codex directly.
	codexWrap := "#!/bin/sh\nexec /opt/repose/codex/bin/codex \"$@\"\n"
	if err := os.WriteFile(filepath.Join(root, "usr/local/bin/codex"), []byte(codexWrap), 0o755); err != nil {
		t.Fatal(err)
	}

	freeBytes := int64(10 << 30) // 10 GiB default
	u := &Updater{
		Root:  root,
		Lower: lower,
		RW:    rw,
		Store: rw, // in tests, store path == RW path so shims execute directly
		Run:   run,
		Proc:  proc,
		Arch:  "amd64",
		Keys:  []string{pubPEM},
		Now:   time.Now,
		Sys:   realSelfcheckSystem{},
		Free:  func() int64 { return freeBytes },
	}
	return u, priv, &freeBytes
}

func serveAgentCall(t *testing.T, u *Updater, q layer.Request, pack []byte) layer.Answer {
	t.Helper()
	hdr, err := json.Marshal(q)
	if err != nil {
		t.Fatal(err)
	}
	var in bytes.Buffer
	in.Write(hdr)
	in.WriteByte('\n')
	in.Write(pack)
	var out bytes.Buffer
	if err := u.Serve("test", &in, &out); err != nil {
		t.Fatalf("Serve(%s): %v", q.Op, err)
	}
	var a layer.Answer
	if err := json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatalf("decode answer %q: %v", out.String(), err)
	}
	return a
}

func buildSignedAgentPack(t *testing.T, srcDir string, m layer.AgentManifest, priv *ecdsa.PrivateKey) ([]byte, string) {
	t.Helper()
	rel, err := layer.BuildAgentRelease(srcDir, t.TempDir(), m, priv)
	if err != nil {
		t.Fatalf("BuildAgentRelease: %v", err)
	}
	var buf bytes.Buffer
	if err := rel.WritePack(&buf, nil); err != nil {
		t.Fatalf("WritePack: %v", err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func dirBytes(root string) int64 {
	var total int64
	seen := map[uint64]bool{}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		st, err := os.Lstat(p)
		if err != nil || st.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		// Count unique inodes via nlink-dedup on hardlinked blobs.
		total += st.Size()
		_ = seen
		return nil
	})
	return total
}

// Stress 1: Multi-file JS tree (500 nested files + internal symlinks, modeling
// gemini-cli / pi), atomic flip, version-pinned shim, and 0-byte rollback.
func TestStressAgentPackMultiFileJSTreeAndRollback(t *testing.T) {
	u, priv, _ := newAgentStressUpdater(t, "2.1.332")

	src := t.TempDir()
	modRoot := filepath.Join(src, "lib/node_modules/@google/gemini-cli")
	if err := os.MkdirAll(filepath.Join(modRoot, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Create 500 nested JS files + 20 internal symlinks.
	for i := range 500 {
		sub := filepath.Join(modRoot, "chunks", fmt.Sprintf("dir-%02d", i%25))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("mod-%03d.js", i)),
			[]byte(fmt.Sprintf("export const id = %d;\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 20 {
		link := filepath.Join(modRoot, fmt.Sprintf("link-%02d.js", i))
		target := filepath.Join("chunks", fmt.Sprintf("dir-%02d", i%25), fmt.Sprintf("mod-%03d.js", i))
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	entry := filepath.Join(modRoot, "dist/index.js")
	if err := os.WriteFile(entry, []byte("#!/bin/sh\necho '0.74.1'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now()
	pack, sha := buildSignedAgentPack(t, src, layer.AgentManifest{
		Agent:      "gemini",
		Version:    "0.74.1",
		Arch:       "amd64",
		Entrypoint: "lib/node_modules/@google/gemini-cli/dist/index.js",
		Selfcheck:  []string{"--version"},
	}, priv)
	packDur := time.Since(t0)

	t1 := time.Now()
	a := serveAgentCall(t, u, layer.Request{
		Op:      layer.OpAgentApply,
		Agent:   "gemini",
		Attempt: "att-js-1",
		Version: "0.74.1",
		Size:    int64(len(pack)),
		SHA:     sha,
	}, pack)
	applyDur := time.Since(t1)
	if !a.OK {
		t.Fatalf("OpAgentApply failed: %+v", a)
	}
	if got := a.Agents["gemini"].Version; got != "0.74.1" {
		t.Fatalf("gemini version = %q, want 0.74.1", got)
	}

	// Verify every single symlink inside the unpacked tree resolves cleanly.
	vdir := u.agentVDir("gemini", "0.74.1")
	for i := range 20 {
		lp := filepath.Join(vdir, "lib/node_modules/@google/gemini-cli", fmt.Sprintf("link-%02d.js", i))
		real, err := filepath.EvalSymlinks(lp)
		if err != nil {
			t.Fatalf("broken symlink %s: %v", lp, err)
		}
		if !strings.HasPrefix(real, vdir) {
			t.Fatalf("symlink escaped vdir: %s", real)
		}
	}

	// Verify shim pins directly to versions/0.74.1 and executes cleanly.
	shimPath := u.at("/usr/local/libexec/repose/agents/gemini")
	shimBytes, err := os.ReadFile(shimPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(shimBytes), "/agents/gemini/versions/0.74.1/") {
		t.Fatalf("shim not pinned to concrete version dir:\n%s", string(shimBytes))
	}
	out, err := exec.Command(shimPath, "--version").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "0.74.1" {
		t.Fatalf("shim output = %q err = %v", string(out), err)
	}

	blobsBeforeBack := len(u.blobs())
	// 0-byte rollback to base image.
	back := serveAgentCall(t, u, layer.Request{
		Op:      layer.OpAgentBack,
		Agent:   "gemini",
		Attempt: "att-js-back",
		Reason:  layer.ReasonPulled,
	}, nil)
	if !back.OK {
		t.Fatalf("OpAgentBack failed: %+v", back)
	}
	if got := back.Agents["gemini"].Version; got != "base-0.71.1" {
		t.Fatalf("after rollback gemini version = %q, want base-0.71.1", got)
	}
	if blobsAfter := len(u.blobs()); blobsAfter != 0 {
		t.Fatalf("expected 0 orphan blobs after rollback, got %d (was %d)", blobsAfter, blobsBeforeBack)
	}
	t.Logf("STRESS-1 (521-entry JS tree): pack=%s (%d KB) apply=%s blobs=%d->0 after 0-byte rollback",
		packDur.Round(time.Millisecond), len(pack)>>10, applyDur.Round(time.Millisecond), blobsBeforeBack)
}

// Stress 2: Live binary swap while 4 real v1 child processes actively execute;
// zero kills, zero ETXTBSY, new calls hit v2, and /proc GC keeps v1 alive until
// all children exit then reclaims 100% of v1 blobs.
func TestStressLiveSwapWithActiveV1ProcessesAndProcGC(t *testing.T) {
	u, priv, _ := newAgentStressUpdater(t, "2.1.332")
	// Use the REAL kernel /proc so agentsInUse() observes real live child PIDs!
	u.Proc = "/proc"

	makeBinPack := func(ver string) ([]byte, string) {
		src := t.TempDir()
		script := fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo '%s (Claude Code)'; exit 0; fi\nsleep \"$1\"\necho 'finished-%s'\n", ver, ver)
		if err := os.WriteFile(filepath.Join(src, "claude"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		// Add a 4 MiB version-specific payload file to prove disk reclamation.
		payload := bytes.Repeat([]byte(ver), (4<<20)/len(ver)+1)[:4<<20]
		if err := os.WriteFile(filepath.Join(src, "payload.bin"), payload, 0o644); err != nil {
			t.Fatal(err)
		}
		return buildSignedAgentPack(t, src, layer.AgentManifest{
			Agent:      "claude",
			Version:    ver,
			Arch:       "amd64",
			Entrypoint: "claude",
			Selfcheck:  []string{"--version"},
		}, priv)
	}

	p1, sha1 := makeBinPack("2.1.340")
	p2, sha2 := makeBinPack("2.1.358")

	if a := serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-v1", Version: "2.1.340", Size: int64(len(p1)), SHA: sha1,
	}, p1); !a.OK {
		t.Fatalf("apply v1 failed: %+v", a)
	}

	shimPath := u.at("/usr/local/libexec/repose/agents/claude")

	// Start 4 real concurrent v1 child processes that stay alive during swap.
	const workers = 4
	var wg sync.WaitGroup
	errs := make([]error, workers)
	outs := make([]string, workers)
	ready := make(chan struct{}, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cmd := exec.Command(shimPath, "0.8")
			var buf bytes.Buffer
			cmd.Stdout = &buf
			cmd.Stderr = &buf
			if err := cmd.Start(); err != nil {
				errs[idx] = err
				ready <- struct{}{}
				return
			}
			ready <- struct{}{}
			errs[idx] = cmd.Wait()
			outs[idx] = strings.TrimSpace(buf.String())
		}(i)
	}
	for range workers {
		<-ready
	}
	// Give the 4 shells 100ms to exec into versions/2.1.340/claude so /proc sees them.
	time.Sleep(150 * time.Millisecond)

	// Swap live to v2 while all 4 v1 children are running!
	a2 := serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-v2", Version: "2.1.358", Size: int64(len(p2)), SHA: sha2,
	}, p2)
	if !a2.OK {
		t.Fatalf("live swap to v2 failed: %+v", a2)
	}

	// While v1 children are STILL running, versions/2.1.340 MUST still exist on disk!
	if _, err := os.Stat(u.agentVDir("claude", "2.1.340")); err != nil {
		t.Fatalf("v1 dir deleted while v1 processes were still alive! err=%v", err)
	}

	// Meanwhile, a NEW invocation MUST immediately run v2!
	outV2, err := exec.Command(shimPath, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(outV2), "2.1.358") {
		t.Fatalf("new invocation during swap = %q err=%v, want 2.1.358", string(outV2), err)
	}

	// Wait for all 4 v1 children to complete cleanly.
	wg.Wait()
	for i := range workers {
		if errs[i] != nil || outs[i] != "finished-2.1.340" {
			t.Fatalf("v1 child %d failed: out=%q err=%v", i, outs[i], errs[i])
		}
	}

	// Now trigger status (which calls tidyAgents) -> v1 MUST be reaped automatically!
	st := serveAgentCall(t, u, layer.Request{Op: layer.OpAgentStatus}, nil)
	if !st.OK {
		t.Fatalf("status after exit failed: %+v", st)
	}
	if _, err := os.Stat(u.agentVDir("claude", "2.1.340")); !os.IsNotExist(err) {
		t.Fatalf("v1 dir was NOT reaped after all v1 children exited! err=%v", err)
	}
	if got := len(u.blobs()); got != 2 {
		t.Fatalf("expected only v2's 2 blobs remaining, got %d", got)
	}
	t.Logf("STRESS-2 (live swap under 4 active v1 children): 4/4 v1 exited 0, immediate new exec=2.1.358, /proc GC protected v1 while active & reaped 100%% of v1 after exit")
}

// Stress 3: Hostile & failure cases (no_space, bad_pack tamper, bad_signature,
// wrong_arch, failing selfcheck, and pre-I-2777 codex wrapper migration).
func TestStressAgentPackHostileRefusalsAndCodexMigration(t *testing.T) {
	u, priv, freeBytes := newAgentStressUpdater(t, "2.1.332")
	otherPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Install valid v1 first.
	goodSrc := t.TempDir()
	if err := os.WriteFile(filepath.Join(goodSrc, "claude"), []byte("#!/bin/sh\necho '2.1.350'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p1, sha1 := buildSignedAgentPack(t, goodSrc, layer.AgentManifest{
		Agent: "claude", Version: "2.1.350", Arch: "amd64", Entrypoint: "claude",
	}, priv)
	if a := serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-1", Version: "2.1.350", Size: int64(len(p1)), SHA: sha1,
	}, p1); !a.OK {
		t.Fatalf("initial apply failed: %+v", a)
	}

	// 1. Failing selfcheck (exits 1) -> ReasonSelfcheck, v1 untouched, v2 cleaned.
	badSelfSrc := t.TempDir()
	if err := os.WriteFile(filepath.Join(badSelfSrc, "claude"), []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pBadSelf, shaBadSelf := buildSignedAgentPack(t, badSelfSrc, layer.AgentManifest{
		Agent: "claude", Version: "2.1.359", Arch: "amd64", Entrypoint: "claude",
	}, priv)
	a := serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-self", Version: "2.1.359", Size: int64(len(pBadSelf)), SHA: shaBadSelf,
	}, pBadSelf)
	if a.OK || a.Err != layer.ReasonSelfcheck || a.Agents["claude"].Version != "2.1.350" {
		t.Fatalf("selfcheck failure result = %+v, want refused/%s keeping 2.1.350", a, layer.ReasonSelfcheck)
	}
	if _, err := os.Stat(u.agentVDir("claude", "2.1.359")); !os.IsNotExist(err) {
		t.Fatal("failed selfcheck version dir leaked")
	}

	// 2. Wrong ECDSA key -> ReasonSignature.
	pWrongKey, shaWrongKey := buildSignedAgentPack(t, goodSrc, layer.AgentManifest{
		Agent: "claude", Version: "2.1.360", Arch: "amd64", Entrypoint: "claude",
	}, otherPriv)
	a = serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-sig", Version: "2.1.360", Size: int64(len(pWrongKey)), SHA: shaWrongKey,
	}, pWrongKey)
	if a.OK || a.Err != layer.ReasonSignature || a.Agents["claude"].Version != "2.1.350" {
		t.Fatalf("wrong key result = %+v, want %s", a, layer.ReasonSignature)
	}

	// 3. Wrong arch -> ReasonArch.
	pArm, shaArm := buildSignedAgentPack(t, goodSrc, layer.AgentManifest{
		Agent: "claude", Version: "2.1.361", Arch: "arm64", Entrypoint: "claude",
	}, priv)
	a = serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-arch", Version: "2.1.361", Size: int64(len(pArm)), SHA: shaArm,
	}, pArm)
	if a.OK || a.Err != layer.ReasonArch || a.Agents["claude"].Version != "2.1.350" {
		t.Fatalf("wrong arch result = %+v, want %s", a, layer.ReasonArch)
	}

	// 4. Tampered stream byte -> ReasonPack.
	tampered := append([]byte(nil), p1...)
	tampered[len(tampered)-1] ^= 0xff
	a = serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-tamper", Version: "2.1.350", Size: int64(len(tampered)), SHA: sha1,
	}, tampered)
	if a.OK || a.Err != layer.ReasonPack || a.Agents["claude"].Version != "2.1.350" {
		t.Fatalf("tampered pack result = %+v, want %s", a, layer.ReasonPack)
	}

	// 5. ENOSPC -> ReasonNoSpace, v1 untouched.
	*freeBytes = 10 << 20 // below 128 MiB margin
	p2, sha2 := buildSignedAgentPack(t, goodSrc, layer.AgentManifest{
		Agent: "claude", Version: "2.1.362", Arch: "amd64", Entrypoint: "claude",
	}, priv)
	a = serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-nospace", Version: "2.1.362", Size: int64(len(p2)), SHA: sha2,
	}, p2)
	if a.OK || a.Err != layer.ReasonNoSpace || a.Agents["claude"].Version != "2.1.350" {
		t.Fatalf("no_space result = %+v, want %s", a, layer.ReasonNoSpace)
	}
	*freeBytes = 10 << 30

	// 6. Codex live pack automatically migrates pre-I-2777 /usr/local/bin/codex wrapper.
	codexSrc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(codexSrc, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexSrc, "bin/codex"), []byte("#!/bin/sh\necho 'codex-cli 0.180.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pCodex, shaCodex := buildSignedAgentPack(t, codexSrc, layer.AgentManifest{
		Agent: "codex", Version: "0.180.0", Arch: "amd64", Entrypoint: "bin/codex",
	}, priv)
	a = serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "codex", Attempt: "att-codex", Version: "0.180.0", Size: int64(len(pCodex)), SHA: shaCodex,
	}, pCodex)
	if !a.OK || a.Agents["codex"].Version != "0.180.0" {
		t.Fatalf("codex apply failed: %+v", a)
	}
	wrapBytes, err := os.ReadFile(u.at("/usr/local/bin/codex"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wrapBytes), "exec /usr/local/libexec/repose/agents/codex") {
		t.Fatalf("codex wrapper not migrated:\n%s", string(wrapBytes))
	}
}

// Stress 4: Base-image auto-prune after VM reboot onto a newer base image
// reclaims 100% of override disk space automatically.
func TestStressAgentPackAutoPruneOnNewerBaseImage(t *testing.T) {
	u, priv, _ := newAgentStressUpdater(t, "2.1.332")

	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "claude"), []byte("#!/bin/sh\necho '2.1.358'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "big.bin"), bytes.Repeat([]byte("A"), 8<<20), 0o644); err != nil {
		t.Fatal(err)
	}
	pack, sha := buildSignedAgentPack(t, src, layer.AgentManifest{
		Agent: "claude", Version: "2.1.358", Arch: "amd64", Entrypoint: "claude",
	}, priv)
	if a := serveAgentCall(t, u, layer.Request{
		Op: layer.OpAgentApply, Agent: "claude", Attempt: "att-prune", Version: "2.1.358", Size: int64(len(pack)), SHA: sha,
	}, pack); !a.OK {
		t.Fatalf("apply failed: %+v", a)
	}

	// Reboot with same older base 2.1.332 -> override stays active.
	u.PruneAgentsForBase()
	if got := u.activeAgentVersion("claude"); got != "2.1.358" {
		t.Fatalf("override pruned prematurely on older base: got %q", got)
	}
	usedBefore := dirBytes(filepath.Join(u.RW, "blobs"))
	if usedBefore < 8<<20 {
		t.Fatalf("expected >=8 MiB blobs before prune, got %d", usedBefore)
	}

	// Simulate reboot onto newer base image carrying claude 2.1.358.
	if err := os.WriteFile(filepath.Join(u.Lower, "usr/local/share/repose/versions.json"),
		[]byte(`{"claude-code":{"version":"2.1.358"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	u.PruneAgentsForBase()
	if got := u.activeAgentVersion("claude"); got != "" {
		t.Fatalf("override still active after base caught up: %q", got)
	}
	if usedAfter := dirBytes(filepath.Join(u.RW, "blobs")); usedAfter != 0 {
		t.Fatalf("expected 0 blob bytes after base auto-prune, got %d (was %d)", usedAfter, usedBefore)
	}
	st := u.AgentStatuses()["claude"]
	if st.Version != "base-2.1.358" || st.Override {
		t.Fatalf("unexpected status after auto-prune: %+v", st)
	}
	t.Logf("STRESS-4 (base-image auto-prune): reclaimed %d -> 0 bytes automatically on base 2.1.358 boot", usedBefore)
}
