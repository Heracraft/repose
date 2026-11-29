package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// sellOwn makes the fake a deployment that sells Own hardware, as
// production does.
func sellOwn(t *testing.T, fake *fakeapi.Fake) {
	t.Helper()
	on := true
	if err := fake.SetBillingState(fakeapi.BillingState{OwnForSale: &on}); err != nil {
		t.Fatal(err)
	}
}

// firstRunStubs makes the first-run question answerable in a test: a
// person at the terminal, fast polls, no browser, and the answer given.
func firstRunStubs(t *testing.T, answer string) (asked *[]string, opened *[]string) {
	t.Helper()
	oldW, oldP, oldO, oldA, oldH, oldL, oldX, oldS := planWaitable, planPoll, openForPlan, firstRunAsk, hostPoll, macIsLaptop, onLinuxX86, onAppleSilicon
	t.Cleanup(func() {
		planWaitable, planPoll, openForPlan, firstRunAsk, hostPoll, macIsLaptop, onLinuxX86, onAppleSilicon = oldW, oldP, oldO, oldA, oldH, oldL, oldX, oldS
	})
	planWaitable = func(*Env) bool { return true }
	planPoll, hostPoll = 10*time.Millisecond, 10*time.Millisecond
	macIsLaptop = func() bool { return false }
	onLinuxX86 = func() bool { return false }
	onAppleSilicon = func() bool { return false }
	t.Setenv(envNoBrowser, "")
	t.Setenv(envDisplay, ":0")
	t.Setenv(envInGuest, "")
	var a, o []string
	openForPlan = func(u string) error { o = append(o, u); return nil }
	firstRunAsk = func(_ context.Context, _ *Env, prompt string) (string, error) {
		a = append(a, prompt)
		return answer, nil
	}
	return &a, &o
}

// ENG-289, I-1750: the first run of an account with no plan and no host
// asks where the machine runs, cloud first, and choice 1 waits for the
// checkout as I-634 did, then creates.
func TestFirstRunPromptOffersCloudAndOwnHardware(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	asked, opened := firstRunStubs(t, "1")

	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
	}()
	p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
	if err != nil {
		t.Fatalf("after choosing the cloud: %v (%s)", err, errOut.String())
	}
	if p.Slug != "todo-app" {
		t.Fatalf("created %q", p.Slug)
	}
	// Today, with no Free plan, the second choice says what a host of
	// your own costs, from the api's plan table.
	want := "Where should todo-app run?\n" +
		"  1. Repose cloud — 7-day free trial; keeps running when your laptop closes\n" +
		"  2. Your own hardware — $10/month after a 7-day trial (a Linux box or Mac mini you leave on)\n" +
		"Choose 1 or 2: "
	if len(*asked) != 1 || (*asked)[0] != want {
		t.Fatalf("asked %q, want %q", *asked, want)
	}
	if want := "Waiting for a plan at " + billingURL + "...\n"; errOut.String() != want {
		t.Fatalf("stderr %q, want %q", errOut.String(), want)
	}
	if len(*opened) != 1 || (*opened)[0] != billingURL {
		t.Fatalf("opened %v", *opened)
	}
}

// Choice 2 names the step for the always-on box and waits until a host
// joins, then creates there. Without the Free plan the step starts at
// the Own hardware checkout. It never suggests this computer unless it
// can be a host, and on a MacBook it says what the lid does.
func TestFirstRunOwnHardwareWaitsForTheHost(t *testing.T) {
	for _, c := range []struct {
		name          string
		laptop, linux bool
		extra         string
	}{
		{"elsewhere", false, false, ""},
		{"linux box", false, true, "To use this computer instead, run repose host add here.\n"},
		{"macbook", true, false, "To use this MacBook instead, run repose host add here; closing its lid puts its machines to sleep.\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			fake.SetBilling(fakeapi.BillingNone)
			sellOwn(t, fake)
			e := newLifecycleEnv(t, fake)
			var errOut strings.Builder
			e.ErrOut = &errOut
			_, opened := firstRunStubs(t, "2")
			macIsLaptop = func() bool { return c.laptop }
			onLinuxX86 = func() bool { return c.linux }

			go func() {
				time.Sleep(40 * time.Millisecond)
				fake.SetBilling(fakeapi.BillingTrial)
				fake.SetPlan("own")
				fake.AddOwnedHost("box-1")
			}()
			p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
			if err != nil {
				t.Fatalf("after the host joined: %v (%s)", err, errOut.String())
			}
			if p.Slug != "todo-app" {
				t.Fatalf("created %q", p.Slug)
			}
			want := "Choose Own hardware at " + billingURL + ", then run repose host add on your Linux box or Mac mini.\n" +
				c.extra +
				"Waiting for your host to finish installing...\n"
			if errOut.String() != want {
				t.Fatalf("stderr %q, want %q", errOut.String(), want)
			}
			if len(*opened) != 1 || (*opened)[0] != billingURL {
				t.Fatalf("opened %v", *opened)
			}
		})
	}
}

// Off a terminal, or with --json, the first run exits 7 at once in two
// plain lines naming both ways in (I-1724's shape), and so does a person
// who answers nothing.
func TestNonTTYFirstRunWithNoPlanAndNoHostExits7Plainly(t *testing.T) {
	want := "Could not start todo-app: this account has no cloud plan and no host of your own.\n" +
		"Start a 7-day cloud trial at " + billingURL + ", or choose Own hardware ($10/month) there for a Linux box or Mac mini, then run repose host add on it.\n"
	for _, c := range []struct {
		name     string
		waitable bool
		answer   string
	}{{"no terminal", false, ""}, {"no answer", true, ""}} {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			fake.SetBilling(fakeapi.BillingNone)
			sellOwn(t, fake)
			e := newLifecycleEnv(t, fake)
			asked, opened := firstRunStubs(t, c.answer)
			planWaitable = func(*Env) bool { return c.waitable }
			_, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
			var out strings.Builder
			if code := exitCodeFor(err, &out); code != ExitPaymentRequired || out.String() != want {
				t.Fatalf("exit %d, printed %q, want 7 and %q", code, out.String(), want)
			}
			if !c.waitable && len(*asked) != 0 {
				t.Fatalf("asked with no terminal: %q", *asked)
			}
			if len(*opened) != 0 {
				t.Fatalf("opened %v", *opened)
			}
		})
	}
}

// An account that has a host already, or a plan, is not a first run: a
// no-plan refusal there waits for a plan as I-634 does, with no question.
func TestFirstRunAsksOnlyWithNoPlanAndNoHost(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	fake.AddOwnedHost("box-1")
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	asked, _ := firstRunStubs(t, "1")
	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
	}()
	if _, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil); err != nil {
		t.Fatalf("%v (%s)", err, errOut.String())
	}
	if len(*asked) != 0 {
		t.Fatalf("asked an account with a host: %q", *asked)
	}
	if want := "Waiting for a plan at " + billingURL + "...\n"; errOut.String() != want {
		t.Fatalf("stderr %q, want %q", errOut.String(), want)
	}
}

// Once the Free plan ships (ENG-283), /me's limits.hosts is above 0 on an
// account with no plan, and the same code offers the host for free; the
// cloud's trial and the Own hardware price come from GET /billing.
func TestFirstRunWordsFollowTheApi(t *testing.T) {
	free := firstRun{freeHosts: 1, cloudTrialDays: 7, ownCents: 1000, ownTrialDays: 7}
	if got, want := free.question("todo-app"), "Where should todo-app run?\n"+
		"  1. Repose cloud — 7-day free trial; keeps running when your laptop closes\n"+
		"  2. Your own hardware — free for 1 host (a Linux box or Mac mini you leave on)\n"+
		"Choose 1 or 2: "; got != want {
		t.Errorf("free question %q, want %q", got, want)
	}
	var out strings.Builder
	exitCodeFor(free.refusal("todo-app"), &out)
	if want := "Could not start todo-app: this account has no cloud plan and no host of your own.\n" +
		"Start a 7-day cloud trial at " + billingURL + ", or add a Linux box or Mac mini for free: repose host add\n"; out.String() != want {
		t.Errorf("free refusal %q, want %q", out.String(), want)
	}
	for _, c := range []struct {
		f    firstRun
		want string
	}{
		{firstRun{freeHosts: 2}, "free for 2 hosts"},
		{firstRun{freeHosts: unlimitedHosts}, "free"},
		{firstRun{ownCents: 1000}, "$10/month"},
	} {
		if got := c.f.ownTerms(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
	if got := (firstRun{}).cloudTrial(); got != "free trial" {
		t.Errorf("no trial figure: %q", got)
	}
	for n, want := range map[int]string{1: "Free (1 host of your own)", 2: "Free (2 hosts of your own)", unlimitedHosts: "Free (any number of hosts of your own)"} {
		if got := freePlanLine(n); got != want {
			t.Errorf("freePlanLine(%d) %q, want %q", n, got, want)
		}
	}
}

// A new user's first command may be `repose host add` on the box that
// becomes the host: at a terminal it logs in first, as `repose run`
// does (I-627), and goes on with the new login, instead of exiting 3.
// With --join it does not: the argument is the login.
func TestHostAddRunsLoginFirstOnTTY(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	oldT, oldL, oldX, oldS := loginFirstAtTerminal, loginFirstLogin, onLinuxX86, onAppleSilicon
	t.Cleanup(func() { loginFirstAtTerminal, loginFirstLogin, onLinuxX86, onAppleSilicon = oldT, oldL, oldX, oldS })
	onLinuxX86 = func() bool { return false }
	onAppleSilicon = func() bool { return false }
	loginFirstAtTerminal = func() bool { return true }
	logins := 0
	loginFirstLogin = func(context.Context, string, Config, *http.Client, loginOptions) error {
		logins++
		return nil
	}
	var out, errOut bytes.Buffer
	env := func() (*Env, error) {
		var tokens TokenSource = notLoggedInSource{}
		if logins > 0 {
			tokens = staticToken("t")
		}
		return &Env{Out: &out, ErrOut: &errOut, Cfg: Config{APIURL: fake.URL() + "/v1"}, Client: newClient(fake.URL()+"/v1", tokens)}, nil
	}
	cmd := newHostCmd(env, &globalFlags{})
	cmd.SetArgs([]string{"add", "box-1"})
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("host add after the inline login: %v (%s)", err, errOut.String())
	}
	if logins != 1 {
		t.Fatalf("logged in %d times", logins)
	}
	if strings.TrimSpace(out.String()) == "" {
		t.Fatalf("no install step printed: stderr %q", errOut.String())
	}

	// --join is the Mac finishing an install another computer started:
	// no login is asked for.
	logins = 0
	cmd = newHostCmd(env, &globalFlags{})
	cmd.SetArgs([]string{"add", "--join", "not-an-argument"})
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	_ = cmd.Execute()
	if logins != 0 {
		t.Fatalf("--join logged in")
	}
}

// `repose login` names no plan and no billing page (ENG-289): every
// account can start with a host of its own, and a run that needs a plan
// says so itself.
func TestLoginPrintsNoBillingNagOnFreeAccount(t *testing.T) {
	withHome(t)
	oidc := newFakeOIDC()
	defer oidc.Close()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	cfg := defaultConfig()
	cfg.APIURL = fake.URL() + "/v1"
	cfg.LogtoIssuer = oidc.Issuer()
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := runLogin(context.Background(), t.TempDir(), cfg, http.DefaultClient, loginOptions{Browser: true, GOOS: "linux", Display: ":0", Open: openViaGet, Stdout: f}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f.Name())
	// The device code's lines, then the one line that says who: nothing
	// after it.
	if got := string(b); !strings.HasSuffix(got, "Logged in as heracraft (dev@example.com)\n") || strings.Contains(got, "billing") || strings.Contains(got, "plan") {
		t.Fatalf("login printed %q", got)
	}
}

// `repose login --status` on an account with no plan that may add a host
// names the Free plan (ENG-289; the figure is /me's limits.hosts, which is
// 0 until ENG-283 ships, when the line stays "no plan").
func TestLoginStatusNamesTheFreePlan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"id":"u","handle":"ada","email":"ada@example.com","billing":{"status":"none","plan":null},"limits":{"projects":100,"hosts":1}}`)
	}))
	defer srv.Close()
	var out bytes.Buffer
	e := &Env{Out: &out, Cfg: Config{APIURL: srv.URL + "/v1"}, Client: newClient(srv.URL+"/v1", staticToken("t"))}
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasSuffix(got, ", Free (1 host of your own)\n") {
		t.Fatalf("status %q", got)
	}
}

// `--host repose` has answered the question: the run waits for a plan.
func TestFirstRunWithHostReposeIsNotAsked(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	asked, _ := firstRunStubs(t, "2")
	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
	}()
	if _, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app", Host: hostRepose}, nil); err != nil {
		t.Fatalf("%v (%s)", err, errOut.String())
	}
	if len(*asked) != 0 {
		t.Fatalf("asked with --host repose: %q", *asked)
	}
}
