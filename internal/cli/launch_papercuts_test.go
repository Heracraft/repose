//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// runMain runs the CLI's entry point in this process with args, as
// cmd/repose does, and returns what it wrote and its exit code.
func runMain(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	oldArgs, oldOut, oldErr := os.Args, os.Stdout, os.Stderr
	defer func() { os.Args, os.Stdout, os.Stderr = oldArgs, oldOut, oldErr }()
	dir := t.TempDir()
	outF, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	errF, err := os.Create(filepath.Join(dir, "err"))
	if err != nil {
		t.Fatal(err)
	}
	os.Args = append([]string{"repose"}, args...)
	os.Stdout, os.Stderr = outF, errF
	code = execute()
	_ = outF.Close()
	_ = errF.Close()
	o, _ := os.ReadFile(outF.Name())
	e, _ := os.ReadFile(errF.Name())
	return string(o), string(e), code
}

// Tests that use it leave `repose ls` out: its billing read runs on after
// the command returns, and races the next test's globals.

// loggedOutHome is a home with no login, no token and no config, and
// the working directory in it.
func loggedOutHome(t *testing.T) string {
	t.Helper()
	home := withHome(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv(envToken, "")
	t.Setenv(envProject, "")
	t.Setenv(envAPIURL, "")
	t.Chdir(home)
	return home
}

type jsonFailure struct {
	Error struct {
		Code    *string `json:"code"`
		Message *string `json:"message"`
		Exit    *int    `json:"exit"`
	} `json:"error"`
}

// parseJSONFailure reads stderr as exactly one JSON error object.
func parseJSONFailure(t *testing.T, stderr string) jsonFailure {
	t.Helper()
	var f jsonFailure
	dec := json.NewDecoder(strings.NewReader(stderr))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		t.Fatalf("stderr is not one JSON error object: %v\n%s", err, stderr)
	}
	if dec.More() {
		t.Fatalf("stderr holds more than one JSON value:\n%s", stderr)
	}
	if f.Error.Code == nil || f.Error.Message == nil || f.Error.Exit == nil || *f.Error.Code == "" || *f.Error.Message == "" {
		t.Fatalf("error object lacks code, message or exit:\n%s", stderr)
	}
	return f
}

// A failure under --json is one JSON object on stderr whose exit is the
// process's exit code, the same code as without --json (I-2074; customer
// review 2026-12-08, item 2).
func TestJSONFailuresAreOneJSONObject(t *testing.T) {
	loggedOutHome(t)
	for _, c := range []struct {
		args []string
		code string
	}{
		{[]string{"tokens", "list"}, "unauthenticated"},
		{[]string{"events"}, "unauthenticated"},
		{[]string{"status"}, "not_found"}, // the home folder is no project
		{[]string{"connectors", "list"}, "unauthenticated"},
	} {
		name := strings.Join(c.args, " ")
		_, _, plain := runMain(t, c.args...)
		stdout, stderr, code := runMain(t, append(c.args, "--json")...)
		if code == 0 || code != plain {
			t.Errorf("%s --json: exit %d, without --json %d", name, code, plain)
		}
		if stdout != "" {
			t.Errorf("%s --json: stdout %q, want nothing", name, stdout)
		}
		f := parseJSONFailure(t, stderr)
		if *f.Error.Exit != code || *f.Error.Code != c.code {
			t.Errorf("%s --json: error %+v, want code %s and exit %d", name, stderr, c.code, code)
		}
	}
}

// A flag mistake beside --json is a usage failure in the same shape.
func TestJSONUsageFailureIsJSON(t *testing.T) {
	loggedOutHome(t)
	_, stderr, code := runMain(t, "ls", "--json", "--no-such-flag")
	if code != ExitUsage {
		t.Fatalf("exit %d, want %d", code, ExitUsage)
	}
	if f := parseJSONFailure(t, stderr); *f.Error.Code != "usage" || *f.Error.Exit != ExitUsage {
		t.Errorf("error %s", stderr)
	}
	// Without --json the failure stays a sentence.
	_, stderr, _ = runMain(t, "ls", "--no-such-flag")
	if json.Valid([]byte(strings.TrimSpace(stderr))) {
		t.Errorf("a failure without --json printed JSON: %s", stderr)
	}
}

// The api's own error code is the one --json carries.
func TestJSONFailureCarriesTheAPIsCode(t *testing.T) {
	err := &exitError{code: ExitGeneric, msg: "x", cause: &APIError{Code: "conflict", Status: 409}}
	if got := errorCodeName(err, ExitGeneric); got != "conflict" {
		t.Errorf("code %q, want conflict", got)
	}
	if got := errorCodeName(&unreachableError{cause: io.EOF}, ExitGeneric); got != "unreachable" {
		t.Errorf("unreachable: code %q", got)
	}
}

// A credentials file that is not JSON, or names no login server, is no
// login: exit 3, and logout --purge removes it (review item 6).
func TestUnreadableCredentialsAreNoLogin(t *testing.T) {
	for _, body := range []string{"not json at all", "", `{"refresh_token":"x"}`} {
		home := loggedOutHome(t)
		dir := filepath.Join(home, ".config", "repose")
		creds := filepath.Join(dir, "credentials.json")
		write := func() {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(creds, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write()
		for _, args := range [][]string{{"tokens", "list"}, {"login", "--status"}} {
			if _, _, code := runMain(t, args...); code != ExitNotLoggedIn {
				t.Errorf("%q: %v exit %d, want %d", body, args, code, ExitNotLoggedIn)
			}
		}
		if _, stderr, code := runMain(t, "logout", "--purge"); code != ExitOK {
			t.Errorf("%q: logout --purge exit %d: %s", body, code, stderr)
		}
		if _, err := os.Stat(creds); !os.IsNotExist(err) {
			t.Errorf("%q: logout --purge left credentials.json (%v)", body, err)
		}
		write()
		if _, stderr, code := runMain(t, "logout"); code != ExitOK {
			t.Errorf("%q: logout exit %d: %s", body, code, stderr)
		}
		if _, err := os.Stat(creds); !os.IsNotExist(err) {
			t.Errorf("%q: logout left credentials.json", body)
		}
	}
}

// A connector name that can't exist is still refused as not logged in
// first: the CLI has not asked the api what the account holds (review
// item 9).
func TestConnectorNameRefusalWaitsForLogin(t *testing.T) {
	loggedOutHome(t)
	for _, args := range [][]string{{"connectors", "grant", "x"}, {"connectors", "rm", "x", "-y"}} {
		if _, _, code := runMain(t, args...); code != ExitNotLoggedIn {
			t.Errorf("%v: exit %d, want %d", args, code, ExitNotLoggedIn)
		}
	}
}

// Without git on PATH, a command in a checkout says git is missing and
// exits 1, rather than calling the checkout no repository (2) or no
// project (4) (review item 4).
func TestNoGitInACheckoutSaysSo(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git to make the checkout")
	}
	home := loggedOutHome(t)
	repo := filepath.Join(home, "todo-app")
	if out, err := exec.Command(git, "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	sub := filepath.Join(repo, "src")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(sub)
	t.Setenv("PATH", t.TempDir())
	for _, args := range [][]string{{"run"}, {"exec", "ls"}, {"status"}, {"sync"}} {
		_, stderr, code := runMain(t, args...)
		if code != ExitGeneric || !strings.Contains(strings.ToLower(stderr), "git") {
			t.Errorf("%v: exit %d, %q", args, code, stderr)
		}
	}
	// Outside a checkout nothing changes: no git needed to say so.
	t.Chdir(home)
	if _, stderr, code := runMain(t, "status"); code != ExitProjectNotFound {
		t.Errorf("status in the home folder: exit %d %q", code, stderr)
	}
	// A command that needs no checkout is not stopped.
	t.Chdir(sub)
	if _, _, code := runMain(t, "tokens", "list"); code != ExitNotLoggedIn {
		t.Errorf("tokens list: exit %d, want %d", code, ExitNotLoggedIn)
	}
}

// Every message naming the sizes lists each class (review item 8).
func TestConfigSizeErrorListsEverySize(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(configPath(dir), []byte("default_size = \"Large\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadConfig(dir)
	ee, ok := err.(*exitError)
	if !ok || ee.code != ExitUsage {
		t.Fatalf("err %v, want a usage exit", err)
	}
	for _, c := range classOrder {
		if !strings.Contains(ee.msg, c) {
			t.Errorf("%q does not name %s", ee.msg, c)
		}
	}
	if err := checkSizeFlag("huge"); err == nil {
		t.Fatal("--size huge passed")
	} else {
		for _, c := range classOrder {
			if !strings.Contains(err.Error(), c) {
				t.Errorf("%q does not name %s", err, c)
			}
		}
	}
}

// A key config.toml has that repose does not read, and a default_agent
// it does not know, are each named once on stderr; the file still loads
// (review item 10).
func TestConfigUnknownKeysWarnOnce(t *testing.T) {
	dir := t.TempDir()
	// gateway and remote_control are retired keys (I-242, I-2614): no word,
	// at the top level or under a project.
	body := "defualt_size = \"small\"\ndefault_agent = \"cursor\"\ndefault_size = \"tiny\"\ngateway = \"old\"\nremote_control = true\n" +
		"[sync]\nexclude = [\"dist\"]\nexcludes = [\"x\"]\n[bogus]\na = 1\nb = 2\n[projects.app]\nremote_control = false\n[projects.app.logins]\nskip = [\"gh\"]\n"
	if err := os.WriteFile(configPath(dir), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		t.Fatalf("the file did not load: %v", err)
	}
	if cfg.DefaultClass != "tiny" || len(cfg.SyncExclude) != 1 {
		t.Errorf("the keys it knows were not read: %+v", cfg)
	}
	want := []string{"defualt_size", "sync.excludes", "bogus", "cursor"}
	if len(cfg.warnings) != len(want) {
		t.Fatalf("warnings %q, want one each for %q", cfg.warnings, want)
	}
	for i, w := range want {
		if !strings.Contains(cfg.warnings[i], w) {
			t.Errorf("warning %d %q does not name %s", i, cfg.warnings[i], w)
		}
	}
	configWarned = sync.Once{}
	t.Cleanup(func() { configWarned = sync.Once{} })
	var buf bytes.Buffer
	warnConfig(&buf, cfg)
	warnConfig(&buf, cfg)
	if n := strings.Count(buf.String(), "\n"); n != len(want) {
		t.Errorf("%d lines, want %d:\n%s", n, len(want), buf.String())
	}

	// A file with only keys repose reads warns about nothing.
	if err := os.WriteFile(configPath(dir), []byte("default_size = \"small\"\ndefault_agent = \"codex\"\neditor = \"zed\"\n[mcp]\nforward = [\"a\"]\n[forward]\nreverse = [5037]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := loadConfig(dir); err != nil || len(cfg.warnings) != 0 {
		t.Errorf("a clean file: err %v, warnings %q", err, cfg.warnings)
	}
}

// blackhole accepts connections and never answers, as a firewall that
// drops packets looks to the CLI.
func blackhole(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
	})
	return "http://" + ln.Addr().String()
}

// A login server that does not answer gets one line on stderr, naming
// it, before the timeout ends the wait (review item 3).
func TestSlowLoginServerIsNamedBeforeTheTimeout(t *testing.T) {
	old := slowNoticeAfter
	slowNoticeAfter = 50 * time.Millisecond
	t.Cleanup(func() { slowNoticeAfter = old })
	issuer := blackhole(t)
	cfg := defaultConfig()
	cfg.LogtoIssuer = issuer
	var stderr lockedBuffer
	stdout, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = runLogin(context.Background(), t.TempDir(), cfg, &http.Client{Timeout: 500 * time.Millisecond}, loginOptions{NoBrowser: true, Stdout: stdout, Stderr: &stderr})
	if err == nil {
		t.Fatal("a login server that never answers logged in")
	}
	line := stderr.String()
	if strings.Count(line, "\n") != 1 || !strings.Contains(line, hostOf(issuer)) {
		t.Errorf("stderr %q, want one line naming %s", line, hostOf(issuer))
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Errorf("the wait ended after %s, before the timeout", time.Since(start))
	}

	// A server that answers at once gets no such line.
	var fast lockedBuffer
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	cfg.LogtoIssuer = srv.URL
	_ = runLogin(context.Background(), t.TempDir(), cfg, srv.Client(), loginOptions{NoBrowser: true, Stdout: stdout, Stderr: &fast})
	time.Sleep(2 * slowNoticeAfter)
	if fast.String() != "" {
		t.Errorf("a fast answer printed %q", fast.String())
	}
}

// `repose version update` says it waits for github.com when the latest
// release is slow to come (review item 3).
func TestSlowGitHubIsNamedBeforeTheTimeout(t *testing.T) {
	old := slowNoticeAfter
	slowNoticeAfter = 50 * time.Millisecond
	t.Cleanup(func() { slowNoticeAfter = old })
	f := newFakeRelease(t)
	installFakeCLI(t, f, "0.1.43")
	releaseLatestURL = blackhole(t) + "/releases/latest"
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	var errw lockedBuffer
	if err := VersionUpdateCmd(ctx, &out, &errw, ""); err == nil {
		t.Fatal("an update with no answer from github.com worked")
	}
	if n := strings.Count(errw.String(), "\n"); n != 1 || !strings.Contains(errw.String(), "github.com") {
		t.Errorf("stderr %q, want one line naming github.com", errw.String())
	}
}
