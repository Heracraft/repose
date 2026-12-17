//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// I-2040: a line a customer reads carries no raw ssh refusal and no
// account id. The gateway's banner says why; ssh's own
// "LOGIN@ssh.repose.run: Permission denied (publickey)." adds the
// account's id and reads as a broken key.
func TestSSHDetailDropsTheLoginLine(t *testing.T) {
	stopped := "e2e-x-a is stopped; run `repose start e2e-x-a`\ne2e-x-a.user-c7fh26yzrl93@ssh.repose.run: Permission denied (publickey).\n"
	if got := sshStderrDetail(stopped); strings.Contains(got, "user-c7fh26yzrl93") || strings.Contains(got, "Permission denied") || !strings.Contains(got, "is stopped") {
		t.Errorf("stopped banner: %q", got)
	}
	alone := "job.user-abc@ssh.repose.run: Permission denied (publickey).\n"
	if got := sshStderrDetail(alone); strings.Contains(got, "user-abc") || !strings.Contains(got, "Permission denied") {
		t.Errorf("bare refusal: %q", got)
	}
}

// A machine on an offline host: the stop is queued and runs when the
// host is back, so the line says that, not "try again shortly".
func TestStopOnAnOfflineHostSaysItIsQueued(t *testing.T) {
	stderr := "e2e-m-b is on a host the control plane cannot reach right now; try again shortly\ne2e-m-b.user-c7fh26yzrl93@ssh.repose.run: Permission denied (publickey).\n"
	g := guestStatus{probeErr: "ssh_failed", probeDetail: sshStderrDetail(stderr)}
	l := stoppingLine("e2e-m-b", g)
	for _, bad := range []string{"try again", "Permission denied", "user-c7fh26yzrl93", "ssh failed"} {
		if strings.Contains(l, bad) {
			t.Errorf("stop line has %q: %s", bad, l)
		}
	}
	if !strings.Contains(l, "host") {
		t.Errorf("stop line does not name the host: %s", l)
	}
	if r := unknownReason("ssh_failed", g.probeDetail, 0); strings.Contains(r, "ssh") {
		t.Errorf("status reason for an offline host: %q", r)
	}
}

// REPOSE_TOKEN opens no ssh, so status and stop do not try: trying
// printed "ssh: Could not resolve hostname".
func TestTokenReadsNoCheckout(t *testing.T) {
	e := &Env{Client: &Client{Tokens: apiTokenSource("tok")}}
	g := e.readGuestFor(context.Background(), "job", nil, time.Second)
	if g.probeErr != "no_login" { // status --json git_error
		t.Fatalf("token read: %+v", g)
	}
	if r := unknownReason(g.probeErr, g.probeDetail, 0); strings.Contains(r, "ssh") {
		t.Errorf("token reason: %q", r)
	}
}

// I-2040: an --api-url without /v1 answered "404 page not found" from
// the api's router, and the CLI said "Repose had a problem on its side"
// (review 2026-12-06, three times). A web page that is no api reads the
// same way. Both name the URL to check instead.
func TestWrongAPIURLNamesTheURL(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/projects", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("GET /site/v1/projects", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("<html>Not here</html>"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, base := range []string{srv.URL, srv.URL + "/site/v1"} {
		_, err := newClient(base, nil).ListProjects(context.Background())
		var buf bytes.Buffer
		code := exitCodeFor(err, &buf)
		if code != ExitGeneric || strings.Contains(buf.String(), "on its side") || !strings.Contains(buf.String(), "--api-url") {
			t.Errorf("%s: exit %d, %q", base, code, buf.String())
		}
	}
	if _, err := newClient(srv.URL+"/v1", nil).ListProjects(context.Background()); err != nil {
		t.Fatalf("the right URL: %v", err)
	}
}

// I-2040: a token revoked 400 hours ago reads in days.
func TestAgesPastTwoDaysReadInDays(t *testing.T) {
	if got := humanAge(time.Now().Add(-(400*time.Hour + 19*time.Minute))); strings.Contains(got, "h") || !strings.HasPrefix(got, "16") {
		t.Errorf("400h19m ago reads %q, want 16 days", got)
	}
	if got := humanAge(time.Now().Add(-(5*time.Hour + 3*time.Minute))); !strings.HasPrefix(got, "5h") {
		t.Errorf("5h03m ago reads %q", got)
	}
}

// I-2040: `repose exec NAME nosuchcmd` printed bash's "bash: line 11:
// exec: nosuchcmd: not found", the wrapper's line number in it. The
// script, run by bash as the machine's sshd runs it, says it in one line
// and exits 127, as a shell does.
func TestExecOfAMissingCommandSaysSo(t *testing.T) {
	home := t.TempDir()
	run := func(argv ...string) (string, int) {
		c := exec.Command("bash", "-c", execScript("todo-app", "", argv))
		c.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		c.Dir = home
		out, _ := c.CombinedOutput()
		return string(out), c.ProcessState.ExitCode()
	}
	out, code := run("nosuchcmd", "--flag")
	if code != 127 || strings.Contains(out, "line ") || !strings.Contains(out, "nosuchcmd") {
		t.Errorf("missing command: exit %d, %q", code, out)
	}
	if out, code := run("true"); code != 0 || strings.Contains(out, "no command") {
		t.Errorf("true: exit %d, %q", code, out)
	}
}

// I-2040: Ctrl-C while `repose start` waits printed only "Interrupted.",
// and the machine was running 4 s later. A start the api took says it
// goes on, as a stop's Ctrl-C does.
func TestInterruptedStartSaysItGoesOn(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fp, err := fake.CreateProject("api", "small")
	if err != nil {
		t.Fatal(err)
	}
	fake.SetState(fp.ID, "stopped")
	waiting := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/ops/") {
			select {
			case waiting <- struct{}{}:
			default:
			}
			<-r.Context().Done() // the op never ends while the CLI waits
			return
		}
		fake.ServeHTTP(w, r)
	}))
	defer srv.Close()
	e := newLifecycleEnv(t, fake)
	e.Client = newClient(srv.URL+"/v1", staticToken("tok"))
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-waiting; cancel() }()
	err = StartCmd(ctx, e, fp.ID)
	if exitCode(err) != ExitInterrupted || !strings.Contains(err.Error(), "api") || !strings.Contains(err.Error(), "goes on") {
		t.Fatalf("Ctrl-C during the start: %v", err)
	}
}

// I-2040: `repose host restart --json` on a signed-in Mac, which restarts
// through the api, printed only the stderr line and no JSON.
func TestHostRestartThroughTheAPIPrintsJSON(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e := newLifecycleEnv(t, fake)
	var out bytes.Buffer
	e.Out, e.ErrOut, e.JSON = &out, &bytes.Buffer{}, true
	fake.AddOwnedHost("mac-mini")
	fake.SetOwnedHostRestart("mac-mini", true, nil, false)
	ctx := context.Background()
	if _, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "api", Class: "small"}); err != nil {
		t.Fatal(err)
	}
	sock, _ := fakeHostd(t, nil, nil)
	restartWith(t, sock)
	root := t.TempDir()
	macFS = func(path string) string { return filepath.Join(root, path) }
	t.Cleanup(func() { macFS = func(p string) string { return p } })
	_ = os.MkdirAll(filepath.Join(root, macHostPaths.Root), 0o755)
	_ = os.WriteFile(filepath.Join(root, macHostPaths.Record()), []byte(`{"host":"mac-mini"}`), 0o644)
	if err := HostRestartCmd(ctx, e, false); err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal(out.Bytes(), &res); err != nil || res["parked"] == nil {
		t.Fatalf("--json printed %q: %v", out.String(), err)
	}
}

// I-2040: `repose secrets rm A B` was refused ("one NAME"), while every
// other rm takes several. Every name is checked before any is removed.
func TestSecretsRmTakesSeveralNames(t *testing.T) {
	root := newRootCmd("test")
	root.SetArgs([]string{"secrets", "rm", "STRIPE_KEY", "OPENAI_KEY", "web"})
	root.SetOut(&strings.Builder{})
	root.SetErr(&strings.Builder{})
	err := root.ExecuteContext(context.Background())
	if exitCode(err) != ExitUsage || !strings.Contains(err.Error(), `"web"`) {
		t.Fatalf("three words, the third no NAME: %v", err)
	}
}

// I-2040: `repose tokens rm NAME` printed nothing on success.
func TestTokensRmSaysWhatItRevoked(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e := newLifecycleEnv(t, fake)
	ctx := context.Background()
	if _, err := e.Client.CreateToken(ctx, CreateTokenRequest{Name: "ci", Scopes: []string{"read"}}); err != nil {
		t.Fatal(err)
	}
	out := &discardWriter{}
	e.Out = out
	if err := TokensRmCmd(ctx, e, []string{"ci"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.buf.String(), "ci") {
		t.Fatalf("tokens rm printed %q", out.buf.String())
	}
}

// Day-2 review of I-2040: a URL saved before the api refused http or a
// short ntfy.sh topic kept working with no word to its owner. `repose
// notify` names the fault beside the saved URL.
func TestNotifyNamesASavedNtfyFault(t *testing.T) {
	for raw, want := range map[string]string{"http://ntfy.example/topic": "https://", "https://ntfy.sh/x": "guess"} {
		out := &discardWriter{}
		u := raw
		me := &Me{}
		me.Notify.NtfyURL = &u
		writeNotifySettings(&Env{Out: out}, me)
		if !strings.Contains(out.buf.String(), want) {
			t.Errorf("%s: %q lacks %q", raw, out.buf.String(), want)
		}
	}
	good := "https://ntfy.sh/repose-4f9c2a7e1b"
	out := &discardWriter{}
	me := &Me{}
	me.Notify.NtfyURL = &good
	writeNotifySettings(&Env{Out: out}, me)
	if strings.Count(out.buf.String(), "\n") != 6 {
		t.Errorf("a good URL added a line: %q", out.buf.String())
	}
}
