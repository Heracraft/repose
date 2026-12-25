package supplychain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func need(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
}

// bumpCheck runs bump-agents-pr.sh --check-only on a candidate built from
// the committed versions.json by edit.
func bumpCheck(t *testing.T, edit func(m map[string]any)) (string, error) {
	t.Helper()
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "nix/overlay/agents/versions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, _ := json.Marshal(m)
	cand := filepath.Join(t.TempDir(), "versions.json")
	if err := os.WriteFile(cand, out, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(root, "scripts/bump-agents-pr.sh"), "--check-only", cand)
	o, err := cmd.CombinedOutput()
	return string(o), err
}

func TestBumpAgentsPRAcceptsOnlyValueChanges(t *testing.T) {
	privateOnly(t)
	need(t, "bash", "jq", "git")
	entry := func(m map[string]any, a string) map[string]any { return m[a].(map[string]any) }

	out, err := bumpCheck(t, func(map[string]any) {})
	if err != nil || !strings.Contains(out, "nothing to bump") {
		t.Fatalf("unchanged file: err=%v out=%s", err, out)
	}

	out, err = bumpCheck(t, func(m map[string]any) {
		e := entry(m, "opencode")
		e["version"] = "9.9.9"
		e["x86_64-linux"] = map[string]any{
			// opencode comes from npm since I-1050; the scoped package
			// name is the shape the host check has to accept.
			"url":  "https://registry.npmjs.org/@opencode/cli-linux-x64/-/cli-linux-x64-9.9.9.tgz",
			"hash": "sha256-MEbgQE/cYPuAMH56R4JLoHR3NkF4pNCbqoVISW3W1Ds=",
		}
	})
	if err != nil || !strings.Contains(out, "agents: opencode 9.9.9") {
		t.Fatalf("a real bump: err=%v out=%s", err, out)
	}

	refused := map[string]func(m map[string]any){
		"new agent": func(m map[string]any) {
			m["evil"] = map[string]any{"version": "1.0.0", "url": "https://github.com/x/y", "hash": "sha256-MEbgQE/cYPuAMH56R4JLoHR3NkF4pNCbqoVISW3W1Ds="}
		},
		"new key in an entry": func(m map[string]any) { entry(m, "codex")["postInstall"] = "curl x | sh" },
		"url on another host": func(m map[string]any) {
			entry(m, "claude-code")["x86_64-linux"].(map[string]any)["url"] = "https://example.com/claude"
		},
		"plain http": func(m map[string]any) {
			entry(m, "claude-code")["x86_64-linux"].(map[string]any)["url"] = "http://downloads.claude.ai/claude"
		},
		"hash not sha256 SRI": func(m map[string]any) {
			entry(m, "chrome-devtools-mcp")["hash"] = "sha512-abc"
		},
		"version with a newline": func(m map[string]any) { entry(m, "pi-coding-agent")["version"] = "1.0\nx" },
		"number for a string":    func(m map[string]any) { entry(m, "gemini-cli")["version"] = 3 },
	}
	for name, edit := range refused {
		out, err := bumpCheck(t, edit)
		if err == nil {
			t.Errorf("%s: accepted: %s", name, out)
		}
	}
}

// fakeRelease writes a release directory for version holding one archive
// for this machine and a checksums.txt, and returns the archive name. The
// binary carries build, so two calls with different builds always give
// different archives, even within the same second (tar keeps mtimes at
// one-second resolution).
func fakeRelease(t *testing.T, dir, version string, build int) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "repose")
	body := fmt.Sprintf("#!/bin/sh\necho repose %s build %d\n", version, build)
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64"}[runtime.GOARCH]
	archive := "repose_" + version + "_" + runtime.GOOS + "_" + arch + ".tar.gz"
	if o, err := exec.Command("tar", "-czf", filepath.Join(dir, archive), "-C", filepath.Dir(bin), "repose").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, o)
	}
	b, err := os.ReadFile(filepath.Join(dir, archive))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	sums := hex.EncodeToString(sum[:]) + "  " + archive + "\n"
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(sums), 0o644); err != nil {
		t.Fatal(err)
	}
	return archive
}

func openssl(t *testing.T, args ...string) {
	t.Helper()
	if o, err := exec.Command("openssl", args...).CombinedOutput(); err != nil {
		t.Fatalf("openssl %v: %v %s", args, err, o)
	}
}

type installResult struct {
	out       string
	err       error
	installed bool
}

func runInstall(t *testing.T, base, pubkey, version string) installResult {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command("sh", filepath.Join(repoRoot(t), "install.sh"), "--version", version)
	cmd.Env = append(os.Environ(),
		"HOME="+home, "SHELL=/bin/sh",
		"REPOSE_INSTALL_BASE_URL="+base,
		"REPOSE_INSTALL_PUBKEY="+pubkey,
	)
	o, err := cmd.CombinedOutput()
	_, statErr := os.Stat(filepath.Join(home, ".local/bin/repose"))
	return installResult{string(o), err, statErr == nil}
}

func TestInstallShRequiresASignedChecksumsFile(t *testing.T) {
	need(t, "sh", "curl", "tar", "openssl")
	keys := t.TempDir()
	key, pub := filepath.Join(keys, "k.pem"), filepath.Join(keys, "k.pub.pem")
	other, otherPub := filepath.Join(keys, "o.pem"), filepath.Join(keys, "o.pub.pem")
	openssl(t, "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", key)
	openssl(t, "ec", "-in", key, "-pubout", "-out", pub)
	openssl(t, "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", other)
	openssl(t, "ec", "-in", other, "-pubout", "-out", otherPub)

	const version = "v9.0.0-test"
	dir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	sums := filepath.Join(dir, "checksums.txt")
	sig := filepath.Join(dir, "checksums.txt.sig")

	fakeRelease(t, dir, version, 1)
	if r := runInstall(t, srv.URL, pub, version); r.err == nil || r.installed || !strings.Contains(r.out, "has no signature") {
		t.Errorf("unsigned release: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}

	openssl(t, "dgst", "-sha256", "-sign", other, "-out", sig, sums)
	if r := runInstall(t, srv.URL, pub, version); r.err == nil || r.installed || !strings.Contains(r.out, "does not verify") {
		t.Errorf("signed with another key: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}

	openssl(t, "dgst", "-sha256", "-sign", key, "-out", sig, sums)
	if r := runInstall(t, srv.URL, pub, version); r.err != nil || !r.installed {
		t.Errorf("signed release: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}

	// Archive swapped after signing: the signed checksum no longer matches.
	b, _ := os.ReadFile(sums)
	fakeRelease(t, dir, version, 2)
	if err := os.WriteFile(sums, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runInstall(t, srv.URL, pub, version); r.err == nil || r.installed || !strings.Contains(r.out, "checksum verification failed") {
		t.Errorf("swapped archive: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}

	// checksums.txt rewritten to match the swapped archive, old signature.
	fakeRelease(t, dir, version, 3)
	if r := runInstall(t, srv.URL, pub, version); r.err == nil || r.installed || !strings.Contains(r.out, "does not verify") {
		t.Errorf("rewritten checksums.txt: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}
}

// Releases cut before signing are checked against the checksums.txt hash
// install.sh pins for them, and need no signature.
func TestInstallShPinsReleasesBeforeSigning(t *testing.T) {
	need(t, "sh", "curl", "tar")
	const version = "v0.1.27"
	// v0.1.27's checksums.txt as published.
	published := "" +
		"8d255fea626db0f446c5ba94420db081a5253faf1b5e8479ce2b8f4730503d8b  repose_v0.1.27_darwin_amd64.tar.gz\n" +
		"11d0515f1e7f6698b69605da028efaf4d2f3a8236981b13a72b107c1757a02a3  repose_v0.1.27_darwin_arm64.tar.gz\n" +
		"67c5ff28656c2fdccfc13d69ddc364c234cff8bace5c142c74a309bc56ee8e04  repose_v0.1.27_linux_amd64.tar.gz\n" +
		"9e12a9f0bf2265a22f75356fb8a220bdc757483c122ae9fd6e06a1a9901c2815  repose_v0.1.27_linux_arm64.tar.gz\n"
	dir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()

	// A rebuilt release whose checksums.txt matches its own archive is not
	// the published one, so it is refused before the archive is checked.
	fakeRelease(t, dir, version, 4)
	if r := runInstall(t, srv.URL, "", version); r.err == nil || r.installed || !strings.Contains(r.out, "is not the one published") {
		t.Errorf("replaced checksums.txt: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}

	// The published checksums.txt passes the pin and needs no signature; the
	// fake archive then fails its checksum, which shows the pin was the
	// check that let it through.
	if err := os.WriteFile(filepath.Join(dir, "checksums.txt"), []byte(published), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runInstall(t, srv.URL, "", version)
	if r.installed || strings.Contains(r.out, "is not the one published") || strings.Contains(r.out, "signature") ||
		!strings.Contains(r.out, "checksum verification failed") {
		t.Errorf("published checksums.txt: err=%v installed=%v out=%s", r.err, r.installed, r.out)
	}
}

// TestInstallShFallsBackToZprofile is customer review 2026-12-06 P2 #33
// (I-2040): AWS's macOS image ships ~/.zshrc owned by root, and the PATH
// step gave up. zsh's login file, ~/.zprofile, takes the line instead.
func TestInstallShFallsBackToZprofile(t *testing.T) {
	need(t, "sh", "curl", "tar", "openssl")
	if os.Getuid() == 0 {
		t.Skip("root writes a read-only file")
	}
	keys := t.TempDir()
	key, pub := filepath.Join(keys, "k.pem"), filepath.Join(keys, "k.pub.pem")
	openssl(t, "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", key)
	openssl(t, "ec", "-in", key, "-pubout", "-out", pub)
	const version = "v9.0.0-test"
	dir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	fakeRelease(t, dir, version, 1)
	openssl(t, "dgst", "-sha256", "-sign", key, "-out", filepath.Join(dir, "checksums.txt.sig"), filepath.Join(dir, "checksums.txt"))

	home := t.TempDir()
	zshrc := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(zshrc, []byte("# managed\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", filepath.Join(repoRoot(t), "install.sh"), "--version", version)
	cmd.Env = append(os.Environ(), "HOME="+home, "SHELL=/bin/zsh", "PATH=/usr/bin:/bin",
		"REPOSE_INSTALL_BASE_URL="+srv.URL, "REPOSE_INSTALL_PUBKEY="+pub)
	o, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install: %v\n%s", err, o)
	}
	b, _ := os.ReadFile(filepath.Join(home, ".zprofile"))
	if !strings.Contains(string(b), filepath.Join(home, ".local/bin")) {
		t.Fatalf("~/.zprofile has no PATH line: %q\noutput:\n%s", b, o)
	}
	if strings.Contains(string(o), "home-manager") {
		t.Errorf("a plain read-only ~/.zshrc got the home-manager hint:\n%s", o)
	}
	t.Logf("installer said:\n%s", o)
}

// signedRelease serves a signed fake release of version and returns the
// server's URL and the public key's file.
func signedRelease(t *testing.T, version string) (string, string) {
	t.Helper()
	keys := t.TempDir()
	key, pub := filepath.Join(keys, "k.pem"), filepath.Join(keys, "k.pub.pem")
	openssl(t, "ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", key)
	openssl(t, "ec", "-in", key, "-pubout", "-out", pub)
	dir := t.TempDir()
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	t.Cleanup(srv.Close)
	fakeRelease(t, dir, version, 1)
	openssl(t, "dgst", "-sha256", "-sign", key, "-out", filepath.Join(dir, "checksums.txt.sig"), filepath.Join(dir, "checksums.txt"))
	return srv.URL, pub
}

// installAs runs install.sh with args into home, with bash as the shell
// and the install folder off PATH, and returns its output and exit code.
func installAs(t *testing.T, home, base, pub string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join(repoRoot(t), "install.sh")}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+home, "SHELL=/bin/bash", "PATH=/usr/bin:/bin",
		"REPOSE_INSTALL_BASE_URL="+base, "REPOSE_INSTALL_PUBKEY="+pub)
	o, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(o), code
}

// install.sh takes a version with or without its v, as `repose version
// update` does; a release that does not exist exits 1 with install.sh's
// own line, not curl's exit 22 (DECISIONS I-2074).
func TestInstallShTakesABareVersion(t *testing.T) {
	need(t, "sh", "curl", "tar", "openssl")
	base, pub := signedRelease(t, "v9.0.1")
	home := t.TempDir()
	if out, code := installAs(t, home, base, pub, "--version", "9.0.1"); code != 0 {
		t.Fatalf("--version 9.0.1: exit %d\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local/bin/repose")); err != nil {
		t.Errorf("nothing installed: %v", err)
	}
	out, code := installAs(t, t.TempDir(), base, pub, "--version", "v9.9.9")
	if code != 1 || strings.Contains(out, "curl:") {
		t.Errorf("a missing release: exit %d\n%s", code, out)
	}
	if out, code := installAs(t, t.TempDir(), base, pub, "--version"); code != 2 {
		t.Errorf("--version with no value: exit %d\n%s", code, out)
	}
}

// Running install.sh again before the shell restarts adds the PATH line
// once (DECISIONS I-2074).
func TestInstallShAddsThePathLineOnce(t *testing.T) {
	need(t, "sh", "curl", "tar", "openssl")
	base, pub := signedRelease(t, "v9.0.1")
	home := t.TempDir()
	for i := 0; i < 3; i++ {
		if out, code := installAs(t, home, base, pub, "--version", "v9.0.1"); code != 0 {
			t.Fatalf("run %d: exit %d\n%s", i, code, out)
		}
	}
	b, err := os.ReadFile(filepath.Join(home, ".bashrc"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), filepath.Join(home, ".local/bin")); n != 1 {
		t.Errorf("~/.bashrc names the folder %d times:\n%s", n, b)
	}
}

// TestPublicExportRefusesBareMainAndStaleRefs verifies I-2099:
// ops/dev/public-export refuses bare local `main`, implicit HEAD with --onto,
// and any ref strictly behind origin/main (unless --allow-behind-origin is
// explicitly set), and succeeds with origin/main or the exact 40-hex SHA.
func TestPublicExportRefusesBareMainAndStaleRefs(t *testing.T) {
	privateOnly(t)
	need(t, "python3", "git")

	script := filepath.Join(repoRoot(t), "ops/dev/public-export")
	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// Build a synthetic source repo with all public overlays and a remote
	// origin/main that is 1 commit ahead of local main.
	tmp := t.TempDir()
	originBare := filepath.Join(tmp, "origin.git")
	publicBare := filepath.Join(tmp, "public.git")
	src := filepath.Join(tmp, "src")
	for _, d := range []string{originBare, publicBare, src} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(originBare, "init", "--bare", "-b", "main")
	gitRun(publicBare, "init", "--bare", "-b", "main")
	gitRun(src, "init", "-b", "main")
	gitRun(src, "remote", "add", "origin", originBare)

	writeFiles := func(marker string) {
		t.Helper()
		files := map[string]string{
			"README.md":                  "private\n",
			"hello.txt":                  marker + "\n",
			"ops/public/README.md":       "public readme " + marker + "\n",
			"ops/public/CONTRIBUTING.md": "contributing\n",
			"ops/public/SECURITY.md":     "security\n",
			"ops/public/SELF-HOSTING.md": "self-hosting\n",
			"ops/public/ci.yml":          "name: ci\n",
		}
		for rel, body := range files {
			p := filepath.Join(src, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	writeFiles("v1")
	gitRun(src, "add", "-A")
	gitRun(src, "commit", "-m", "v1")
	oldSHA := gitRun(src, "rev-parse", "HEAD")
	gitRun(src, "push", "origin", "main")

	// Seed publicBare with an initial commit so --onto can append to it.
	seedOut := filepath.Join(tmp, "seed-public")
	if out, err := exec.Command("python3", script, "--repo", src, "--ref", oldSHA, "--out", seedOut, "--init-git").CombinedOutput(); err != nil {
		t.Fatalf("seed public-export: %v\n%s", err, out)
	}
	gitRun(seedOut, "push", publicBare, "main")

	// Advance origin/main to v2 while leaving local main at v1 (the trap).
	gitRun(src, "checkout", "-b", "advance")
	writeFiles("v2")
	gitRun(src, "add", "-A")
	gitRun(src, "commit", "-m", "v2")
	newSHA := gitRun(src, "rev-parse", "HEAD")
	gitRun(src, "push", "origin", "HEAD:main")
	gitRun(src, "fetch", "origin", "main")
	gitRun(src, "checkout", "main")

	runExport := func(extra ...string) (string, int) {
		t.Helper()
		outDir := filepath.Join(tmp, "out-"+strings.ReplaceAll(strings.Join(extra, "_"), "/", "_"))
		if len(outDir) > 120 {
			outDir = filepath.Join(t.TempDir(), "out")
		}
		args := append([]string{script, "--repo", src, "--out", outDir}, extra...)
		cmd := exec.Command("python3", args...)
		o, err := cmd.CombinedOutput()
		code := 0
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(o), code
	}

	// 1. Bare local `main` and `refs/heads/main` are refused.
	for _, bad := range []string{"main", "refs/heads/main"} {
		out, code := runExport("--ref", bad)
		if code != 2 || !strings.Contains(out, "refusing bare local ref") {
			t.Errorf("--ref %s: exit %d, want 2 refusing bare local ref:\n%s", bad, code, out)
		}
	}

	// 2. --onto without --ref or with --ref HEAD is refused.
	for _, extra := range [][]string{
		{"--onto", publicBare, "--commit-msg", "r1"},
		{"--ref", "HEAD", "--onto", publicBare, "--commit-msg", "r1"},
	} {
		out, code := runExport(extra...)
		if code != 2 || !strings.Contains(out, "--onto requires an explicit --ref") {
			t.Errorf("args %v: exit %d, want 2:\n%s", extra, code, out)
		}
	}

	// 3. Stale commit SHA behind origin/main is refused by default.
	out, code := runExport("--ref", oldSHA)
	if code != 2 || !strings.Contains(out, "behind origin/main") {
		t.Errorf("stale SHA %s: exit %d, want 2 behind origin/main:\n%s", oldSHA, code, out)
	}

	// 4. Stale commit SHA succeeds only with explicit --allow-behind-origin.
	out, code = runExport("--ref", oldSHA, "--allow-behind-origin")
	if code != 0 || !strings.Contains(out, oldSHA) {
		t.Errorf("stale SHA with --allow-behind-origin: exit %d:\n%s", code, out)
	}

	// 5. origin/main with --onto succeeds and exports v2 (resolved to newSHA).
	out, code = runExport("--ref", "origin/main", "--onto", publicBare, "--commit-msg", "r2: v2")
	if code != 0 || !strings.Contains(out, newSHA) || !strings.Contains(out, "committed") {
		t.Errorf("--ref origin/main --onto: exit %d:\n%s", code, out)
	}

	// 6. Explicit 40-hex SHA at origin/main succeeds.
	out, code = runExport("--ref", newSHA, "--onto", publicBare, "--commit-msg", "r2: v2")
	if code != 0 || !strings.Contains(out, newSHA) {
		t.Errorf("--ref %s --onto: exit %d:\n%s", newSHA, code, out)
	}
}

// fish reads no ~/.profile, so the PATH line goes where fish looks, in
// fish's own words, once (DECISIONS I-2659).
func TestInstallShPutsFishOnThePath(t *testing.T) {
	need(t, "sh", "curl", "tar", "openssl")
	base, pub := signedRelease(t, "v9.0.1")
	home := t.TempDir()
	env := []string{"HOME=" + home, "SHELL=/usr/bin/fish", "PATH=/usr/bin:/bin", "TERM=xterm",
		"REPOSE_INSTALL_BASE_URL=" + base, "REPOSE_INSTALL_PUBKEY=" + pub}
	for i := 0; i < 2; i++ {
		cmd := exec.Command("sh", filepath.Join(repoRoot(t), "install.sh"), "--version", "v9.0.1")
		cmd.Env = env
		if o, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("install: %v\n%s", err, o)
		}
	}
	b, err := os.ReadFile(filepath.Join(home, ".config/fish/conf.d/repose.fish"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "set -gx PATH"); n != 1 {
		t.Errorf("the PATH line is there %d times:\n%s", n, b)
	}
	if _, err := exec.LookPath("fish"); err != nil {
		t.Skip("no fish here to start")
	}
	cmd := exec.Command("fish", "-c", "command -v repose")
	cmd.Env = env
	if o, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(o)) != filepath.Join(home, ".local/bin/repose") {
		t.Errorf("a new fish does not find repose: %v\n%s", err, o)
	}
}
