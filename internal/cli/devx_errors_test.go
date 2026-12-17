//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// -v logs each request's method, path, status and request id, and never
// its token (DECISIONS I-624).
func TestVerboseLogsRequests(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	var buf bytes.Buffer
	setVerbose(&buf)
	defer setVerbose(nil)
	base := fake.URL() + "/v1"
	c := newClient(base, staticToken("secret-token"))
	c.HTTP = withVerbose(&http.Client{}, base)
	if _, err := c.GetMe(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, _ = c.GetProject(context.Background(), "no-such")
	out := buf.String()
	if !strings.Contains(out, "repose: GET /v1/me -> 200 ") || !strings.Contains(out, "request req-") {
		t.Errorf("no request line: %q", out)
	}
	if !strings.Contains(out, "-> 404 ") || !strings.Contains(out, `"not_found"`) {
		t.Errorf("no refusal line with its body: %q", out)
	}
	if strings.Contains(out, "secret-token") || strings.Contains(out, "Bearer") {
		t.Errorf("the token reached the log: %q", out)
	}
	buf.Reset()
	verboseSSH([]string{"-t", "todo-app.repose"}, "tmux attach -t todo-app")
	if got := buf.String(); got != "repose: ssh -t todo-app.repose tmux\n" {
		t.Errorf("ssh line %q", got)
	}
}

// ssh failures of the laptop's own end the wait at once with the fix; a
// timeout or a refusal does not (DECISIONS I-625).
func TestLaptopSSHFaults(t *testing.T) {
	cases := []struct {
		stderr string
		fault  bool
		want   string
	}{
		{"unix_listener: path \"/Users/someone/.ssh/x\" too long for Unix domain socket", true, "ControlPath"},
		{"/Users/a/.ssh/config: line 4: Bad configuration option: usekeychainx\n/Users/a/.ssh/config: terminating, 1 bad configuration options", true, "Fix the line"},
		{"ssh: Could not resolve hostname todo-app.repose: nodename nor servname provided, or not known", true, "Include ~/.ssh/repose/config"},
		{"ssh: Could not resolve hostname ssh.repose.run: Name or service not known", true, ""},
		{"Host key verification failed.", true, "known_hosts"},
		{"Bad owner or permissions on /home/a/.ssh/config", true, "chmod 600"},
		{"ssh: connect to host 10.64.0.2 port 22: Connection refused", false, ""},
		{"Connection timed out during banner exchange", false, ""},
		{"dev@todo-app: Permission denied (publickey).", false, ""},
	}
	for _, c := range cases {
		fix, ok := laptopSSHFault(&sshError{ExitCode: 255, Stderr: c.stderr})
		if ok != c.fault || !strings.Contains(fix, c.want) {
			t.Errorf("%q: fault %v %q", c.stderr, ok, fix)
		}
	}
	if _, ok := laptopSSHFault(&sshError{ExitCode: 1, Stderr: "Host key verification failed."}); ok {
		t.Error("a remote command's exit is no laptop fault")
	}
	if got := targetName(hostTarget("todo-app")); got != "todo-app" {
		t.Errorf("targetName = %q", got)
	}
}

func TestVersionOlder(t *testing.T) {
	for _, c := range []struct {
		have, want string
		older      bool
	}{
		{"v0.1.20", "v0.1.24", true},
		{"v0.1.24", "v0.1.24", false},
		{"v0.2.0", "v0.1.99", false},
		{"v0.1.9", "v0.1.10", true},
		{"dev", "v0.1.24", false},
		{"v0.1.20-3-gabc", "v0.1.24", false},
		{"v0.1.20", "junk", false},
	} {
		if got := versionOlder(c.have, c.want); got != c.older {
			t.Errorf("versionOlder(%s, %s) = %v", c.have, c.want, got)
		}
	}
}

// An old CLI says so once per newer release, read from the api's header
// (DECISIONS I-626). Both versions read the same way: the release build
// carries 0.1.20 and the header the tag v0.1.24 (I-1088).
func TestNewerCLINoticeOncePerRelease(t *testing.T) {
	t.Setenv(envXDGConfigHome, t.TempDir())
	t.Setenv(envInGuest, "")
	defer func(v string) { cliVersion = v }(cliVersion)
	cliVersion = "0.1.20"
	defer func(f func() string) { executablePath = f }(executablePath)
	executablePath = func() string { return "/home/a/.local/bin/repose" }
	reset := func(latest string) {
		latestMu.Lock()
		latestCLI, oldestCLI, skewCmd, noticed = "", "", "", false
		latestMu.Unlock()
		h := http.Header{}
		h.Set(latestCLIHeader, latest)
		noteCLIVersions(h)
	}
	var buf bytes.Buffer
	reset("v0.1.24")
	noteNewerCLITo(&buf)
	want := "repose 0.1.20 is older than 0.1.24, the latest release. `repose version update` updates it.\n"
	if buf.String() != want {
		t.Fatalf("notice %q", buf.String())
	}
	buf.Reset()
	reset("v0.1.24")
	noteNewerCLITo(&buf)
	if buf.Len() != 0 {
		t.Fatalf("second notice for the same release: %q", buf.String())
	}
	reset("v0.1.25")
	noteNewerCLITo(&buf)
	if !strings.Contains(buf.String(), "0.1.25") {
		t.Fatalf("no notice for a newer release: %q", buf.String())
	}
	buf.Reset()
	t.Setenv(envInGuest, "1")
	reset("v0.1.26")
	noteNewerCLITo(&buf)
	if buf.Len() != 0 {
		t.Fatalf("notice on a machine: %q", buf.String())
	}
}

// A binary a package manager owns is never replaced by the CLI, so the
// notice names the package manager instead of the command (I-1086).
func TestNewerCLINoticeNamesThePackageManager(t *testing.T) {
	t.Setenv(envXDGConfigHome, t.TempDir())
	t.Setenv(envInGuest, "")
	defer func(v string) { cliVersion = v }(cliVersion)
	cliVersion = "0.1.20"
	defer func(f func() string) { executablePath = f }(executablePath)
	executablePath = func() string { return "/opt/homebrew/Cellar/repose/0.1.20/bin/repose" }
	latestMu.Lock()
	latestCLI, oldestCLI, skewCmd, noticed = "v0.1.24", "", "", false
	latestMu.Unlock()
	var buf bytes.Buffer
	noteNewerCLITo(&buf)
	want := "repose 0.1.20 is older than 0.1.24, the latest release. Update it with Homebrew.\n"
	if buf.String() != want {
		t.Fatalf("notice %q", buf.String())
	}
}

// A CLI the api no longer answers as the docs describe says so on every
// run, attach and sync, not once per release, and on no other command
// (DECISIONS I-1088).
func TestTooOldCLIWarnsOnEveryRun(t *testing.T) {
	t.Setenv(envXDGConfigHome, t.TempDir())
	t.Setenv(envInGuest, "")
	defer func(v string) { cliVersion = v }(cliVersion)
	cliVersion = "0.1.30"
	defer func(f func() string) { executablePath = f }(executablePath)
	executablePath = func() string { return "/home/a/.local/bin/repose" }
	line := func(command, latest, oldest string) string {
		latestMu.Lock()
		latestCLI, oldestCLI, skewCmd, noticed = "", "", command, false
		latestMu.Unlock()
		h := http.Header{}
		if latest != "" {
			h.Set(latestCLIHeader, latest)
		}
		if oldest != "" {
			h.Set(oldestCLIHeader, oldest)
		}
		noteCLIVersions(h)
		var buf bytes.Buffer
		noteNewerCLITo(&buf)
		return buf.String()
	}
	want := "repose 0.1.30 is too old for some of repose's answers. `repose version update` updates it.\n"
	for i, command := range []string{"run", "attach", "sync"} {
		if got := line(command, "v0.1.44", "v0.1.40"); got != want {
			t.Fatalf("%d. %s printed %q", i+1, command, got)
		}
	}
	// The first of those runs recorded v0.1.44, and the weaker line does
	// not arrive afterwards saying less about the same release.
	if got := line("ls", "v0.1.44", "v0.1.40"); got != "" {
		t.Errorf("ls printed %q", got)
	}
	// Above Oldest only the once-per-release line applies.
	t.Setenv(envXDGConfigHome, t.TempDir())
	if got := line("run", "v0.1.44", "v0.1.20"); got != "repose 0.1.30 is older than 0.1.44, the latest release. `repose version update` updates it.\n" {
		t.Errorf("above Oldest: %q", got)
	}
	// No header at all: nothing to say.
	t.Setenv(envXDGConfigHome, t.TempDir())
	if got := line("run", "", ""); got != "" {
		t.Errorf("no headers: %q", got)
	}
}

// Refusals of the argument count name what the command takes, and for a
// command that takes PROJECT only as --project, the line that works
// (DECISIONS I-628).
func TestArgRefusalsNameTheFix(t *testing.T) {
	root := docsRoot()
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"secrets", "set", "todo-app", "FOO"}, "repose secrets set takes one NAME, got 2 arguments: todo-app FOO. A project goes in --project: repose secrets set FOO --project todo-app"},
		{[]string{"open", "todo-app", "80"}, "repose open takes at most one [LOCAL:]PORT, got 2 arguments: todo-app 80. A project goes in --project: repose open 80 --project todo-app"},
		// The project is the word that is no port, wherever it is (I-635).
		{[]string{"open", "8080", "todo-app"}, "repose open takes at most one [LOCAL:]PORT, got 2 arguments: 8080 todo-app. A project goes in --project: repose open 8080 --project todo-app"},
		{[]string{"open", "8080", "3000"}, "repose open takes at most one [LOCAL:]PORT, got 2 arguments: 8080 3000"},
		// `config add` with no names lists the menu (I-633); remove still
		// needs one.
		{[]string{"config", "remove"}, "repose config remove takes one or more package names, got no arguments"},
		{[]string{"ssh", "todo-app", "uname"}, "repose ssh takes at most one PROJECT and no command, got 2 arguments: todo-app uname. To run a command: repose exec todo-app uname"},
	}
	for _, c := range cases {
		cmd, rest, err := root.Find(c.args)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		err = cmd.Args(cmd, rest)
		if err == nil || !isUsage(err) || err.Error() != c.want {
			t.Errorf("%v: %v\nwant %q", c.args, err, c.want)
		}
	}
}

// pflag reads a backticked word in a flag's usage as its value name, so
// the backticks hold one word, never a command (C2).
func TestFlagValueNamesAreOneWord(t *testing.T) {
	walkCommands(docsRoot(), func(c *cobra.Command) {
		c.Flags().VisitAll(func(f *pflag.Flag) {
			if name, _ := pflag.UnquoteUsage(f); strings.ContainsAny(name, " `") {
				t.Errorf("%s --%s: value name %q", c.CommandPath(), f.Name, name)
			}
		})
	})
}

// repose sync has no --no-sync, so its refusals do not name it.
func TestSyncPrecheckNamesNoSyncOnlyForRun(t *testing.T) {
	dir := t.TempDir()
	if err := syncPrecheck(dir, false); err == nil || strings.Contains(err.Error(), "--no-sync") {
		t.Errorf("sync: %v", err)
	}
	if err := syncPrecheck(dir, true); err == nil || !strings.Contains(err.Error(), "or pass --no-sync.") {
		t.Errorf("run: %v", err)
	}
}

// login --status names the account; logged out it exits 3 (I-627).
func TestLoginStatus(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	var out bytes.Buffer
	e := &Env{Out: &out, Cfg: Config{APIURL: fake.URL() + "/v1"}, Client: newClient(fake.URL()+"/v1", staticToken("t"))}
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	host := strings.TrimPrefix(fake.URL(), "http://")
	// The fake's account is billing-exempt: no plan, and refused nothing,
	// which is what the dashboard says of it too (ENG-40, I-1396).
	if got := out.String(); !strings.HasSuffix(got, " on "+host+", billing-exempt\n") || strings.Count(got, "\n") != 1 {
		t.Errorf("status %q", got)
	}
	fake.SetBilling(fakeapi.BillingNone)
	out.Reset()
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasSuffix(got, ", no plan\n") {
		t.Errorf("status with no plan %q", got)
	}
	fake.SetBilling(fakeapi.BillingActive)
	fake.SetPlan("plus")
	out.Reset()
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	// What it costs and when, where a customer looks for it from the CLI
	// (ENG-39): the next charge, and a trial's end.
	if got := out.String(); !regexp.MustCompile(`, Plus plan, next charge \$[0-9]+(\.[0-9]{2})? on [0-9]{4}-[0-9]{2}-[0-9]{2}\n$`).MatchString(got) {
		t.Errorf("status on a plan %q", got)
	}
	fake.SetBilling(fakeapi.BillingTrial)
	fake.SetPlan("solo")
	out.Reset()
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !regexp.MustCompile(`, Solo plan, trial until [0-9]{4}-[0-9]{2}-[0-9]{2}, then \$[0-9]+(\.[0-9]{2})?\n$`).MatchString(got) {
		t.Errorf("status on a trial %q", got)
	}
	e.Client = newClient(fake.URL()+"/v1", notLoggedInSource{})
	var errOut bytes.Buffer
	if code := exitCodeFor(loginStatus(context.Background(), e), &errOut); code != ExitNotLoggedIn || errOut.String() != "Not logged in.\n" {
		t.Errorf("logged out: exit %d %q", code, errOut.String())
	}
}

// logout says what it revoked; a failed revoke says so and exits 1.
func TestLogoutSaysWhatItRevoked(t *testing.T) {
	withHome(t)
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	cfg := defaultConfig()
	cfg.APIURL = fake.URL() + "/v1"
	dir := t.TempDir()
	seed := func() {
		if err := saveCredentials(dir, Credentials{AccessToken: "t", RefreshToken: "r", ExpiresAt: time.Now().Add(time.Hour), LogtoIssuer: cfg.LogtoIssuer}); err != nil {
			t.Fatal(err)
		}
	}
	seed()
	var out bytes.Buffer
	if err := runLogout(context.Background(), dir, cfg, http.DefaultClient, logoutOptions{AllDevices: true, Yes: true}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "Logged out. Your SSH certificates on every device are revoked;") {
		t.Errorf("logout --all-devices said %q", out.String())
	}
	out.Reset()
	if err := runLogout(context.Background(), dir, cfg, http.DefaultClient, logoutOptions{}, &out); err != nil || out.String() != "Not logged in.\n" {
		t.Errorf("second logout: %v %q", err, out.String())
	}
	seed()
	fake.FailNext("POST", "/v1/certs/revoke", "internal")
	err := runLogout(context.Background(), dir, cfg, http.DefaultClient, logoutOptions{AllDevices: true, Yes: true}, &out)
	var errOut bytes.Buffer
	if code := exitCodeFor(err, &errOut); code != ExitGeneric || !strings.Contains(errOut.String(), "the SSH certificates were not revoked") || !strings.Contains(errOut.String(), "within 24 hours") {
		t.Errorf("failed revoke: exit %d %q", code, errOut.String())
	}
	if _, ok, _ := loadCredentials(dir); ok {
		t.Error("credentials kept after a logout whose revoke failed")
	}
	_ = os.Remove(dir)
}

// Tab completion and the hidden helpers that ssh and the session run
// throw their stderr away, so the once-per-release notice waits for a
// command the user typed (I-631).
func TestNoticeAfterSkipsCompletion(t *testing.T) {
	root := newRootCmd("v0.0.1")
	// cobra adds these two while it executes.
	root.AddCommand(&cobra.Command{Use: cobra.ShellCompRequestCmd}, &cobra.Command{Use: cobra.ShellCompNoDescRequestCmd})
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"ls"}, true},
		{[]string{"__complete", "attach", ""}, false},
		{[]string{"__completeNoDesc", "ls", ""}, false},
		{[]string{"ssh-prepare", "x"}, false},
	} {
		cmd, _, err := root.Find(tc.args)
		if err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if got := noticeAfter(cmd); got != tc.want {
			t.Errorf("noticeAfter(%s) = %v, want %v", cmd.CommandPath(), got, tc.want)
		}
	}
	if !noticeAfter(nil) {
		t.Error("noticeAfter(nil)")
	}
}

// I-634: a command that found the machine running waits 15 s for ssh,
// not a minute, and shows the wait once the first attempt fails; one
// that booted it waits the minute.
func TestSlowSSHShowsConnecting(t *testing.T) {
	var errOut bytes.Buffer
	e := &Env{ErrOut: &errOut}
	if e.sshWait() != sshWaitShort || sshWaitShort != 15*time.Second {
		t.Fatalf("wait %s for a running machine", e.sshWait())
	}
	e.longSSHWait = true
	if e.sshWait() != sshWaitTimeout {
		t.Fatalf("wait %s after a boot", e.sshWait())
	}
	slow, done := e.connectingPhase(&Project{Slug: "todo-app", State: "running"})
	target := sshTarget{Args: []string{"-o", "ConnectTimeout=1", "-p", "1", "127.0.0.1"}}
	err := waitForSSH(context.Background(), target, 1500*time.Millisecond, slow, nil)
	done()
	if err == nil || !strings.Contains(err.Error(), "did not answer in 1 s") {
		t.Fatalf("err %v", err)
	}
	if got := errOut.String(); got != "Connecting to todo-app...\n" {
		t.Fatalf("stderr %q", got)
	}
	// A frozen machine's slow connect is its thaw (DECISIONS I-1818).
	errOut.Reset()
	slow, done = e.connectingPhase(&Project{Slug: "todo-app", State: "running", Resting: &ProjectResting{Tier: "frozen"}})
	_ = waitForSSH(context.Background(), target, 1500*time.Millisecond, slow, nil)
	done()
	if got := errOut.String(); got != "Thawing todo-app...\n" {
		t.Fatalf("frozen stderr %q", got)
	}
}

// I-635: an unknown flag gets the flag the user meant, by its other
// tools' spelling or by a typo, on the line that names it.
func TestUnknownFlagSuggestions(t *testing.T) {
	cases := map[string]string{
		"run --detach":    "unknown flag: --detach. Did you mean -d (--no-attach)?\n`repose run --help` shows its usage.",
		"stop --force":    "unknown flag: --force. Did you mean -y (--yes)?\n`repose stop --help` shows its usage.",
		"rm --force":      "unknown flag: --force. Did you mean -y (--yes)?\n`repose rm --help` shows its usage.",
		"ps -a":           "unknown shorthand flag: 'a' in -a. repose ps lists every window.\n`repose ps --help` shows its usage.",
		"ls -a":           "unknown shorthand flag: 'a' in -a. repose ls lists every project, stopped ones too.\n`repose ls --help` shows its usage.",
		"exec -w wt-1 ls": "unknown shorthand flag: 'w' in -w. Did you mean --workdir?\n`repose exec --help` shows its usage.",
		"run --promt x":   "unknown flag: --promt. Did you mean -p (--prompt)?\n`repose run --help` shows its usage.",
		"status -q":       "unknown shorthand flag: 'q' in -q\n`repose status --help` shows its usage.",
	}
	for args, want := range cases {
		root := newRootCmd("test")
		root.SetArgs(strings.Fields(args))
		root.SetOut(&bytes.Buffer{})
		_, err := root.ExecuteC()
		if err == nil || err.Error() != want {
			t.Errorf("%s:\n got %v\nwant %s", args, err, want)
		}
	}
}
