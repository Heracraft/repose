//go:build !desktopd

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
// person at the terminal, fast polls, no browser, a desktop that cannot
// be a host, and the answers given in turn, then the end of input.
func firstRunStubs(t *testing.T, answers ...string) (asked *[]string, opened *[]string) {
	t.Helper()
	oldW, oldP, oldO, oldA, oldH, oldL, oldX, oldS := planWaitable, planPoll, openForPlan, firstRunAsk, hostPoll, thisIsLaptop, onLinuxX86, onAppleSilicon
	t.Cleanup(func() {
		planWaitable, planPoll, openForPlan, firstRunAsk, hostPoll, thisIsLaptop, onLinuxX86, onAppleSilicon = oldW, oldP, oldO, oldA, oldH, oldL, oldX, oldS
	})
	planWaitable = func(*Env) bool { return true }
	planPoll, hostPoll = 10*time.Millisecond, 10*time.Millisecond
	thisIsLaptop = func() bool { return false }
	onLinuxX86 = func() bool { return false }
	onAppleSilicon = func() bool { return false }
	t.Setenv(envNoBrowser, "")
	t.Setenv(envDisplay, ":0")
	t.Setenv(envInGuest, "")
	var a, o []string
	openForPlan = func(u string) error { o = append(o, u); return nil }
	firstRunAsk = func(_ context.Context, e *Env, prompt string) (string, bool, error) {
		a = append(a, prompt)
		_, _ = io.WriteString(e.ErrOut, prompt)
		if len(answers) == 0 {
			return "", true, nil
		}
		next := answers[0]
		answers = answers[1:]
		_, _ = io.WriteString(e.ErrOut, next+"\n")
		return next, false, nil
	}
	return &a, &o
}

// The question as an api from before I-1814 makes it: no Free plan, so
// the second choice says what a host of your own costs, from the api's
// plan table. The tests that use it set the fake's host limit to 0.
const firstRunQuestionToday = "Where should todo-app run?\n" +
	"  1. Repose cloud: 7-day free trial; runs while your laptop is closed\n" +
	"  2. Your own hardware: $10/month\n" +
	"     on a Linux machine or Mac mini you leave on\n"

// The second choice's step, today.
const firstRunOwnStep = "Choose Own hardware at https://repose.run/billing. Then, on your Linux machine or Mac mini, install repose (curl -fsSL https://repose.run/install.sh | sh), then run repose host add.\n"

// ENG-289, I-1750: the first run of an account with no plan and no host
// asks where the machine runs, cloud first, and choice 1 waits for the
// checkout as I-634 did, then creates. A wrong answer says so and asks
// again; Enter alone asks again.
func TestFirstRunPromptOffersCloudAndOwnHardware(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	fake.SetHostLimit(0) // an api from before I-1814: no Free plan
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	_, opened := firstRunStubs(t, "3", "", "1")

	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
		fake.SetHostLimit(-1)
	}()
	p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
	if err != nil {
		t.Fatalf("after choosing the cloud: %v (%s)", err, errOut.String())
	}
	if p.Slug != "todo-app" {
		t.Fatalf("created %q", p.Slug)
	}
	want := firstRunQuestionToday +
		"Choose 1 or 2: 3\nType 1 or 2.\n" +
		"Choose 1 or 2: \n" +
		"Choose 1 or 2: 1\n" +
		"Waiting for a plan at " + billingURL + "...\n"
	if errOut.String() != want {
		t.Fatalf("stderr %q, want %q", errOut.String(), want)
	}
	if len(*opened) != 1 || (*opened)[0] != billingURL {
		t.Fatalf("opened %v", *opened)
	}
}

// The cloud's choice, then Own hardware bought on the billing page: Own
// hardware runs nothing on repose's servers (the api refuses the create
// with "no host of your own yet"), so the run goes on as the second
// choice does and creates once a host joins.
func TestFirstRunCloudChoiceThenOwnHardwareWaitsForTheHost(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	fake.SetHostLimit(0) // an api from before I-1814: no Free plan
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	firstRunStubs(t, "1")

	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
		fake.SetPlan("own")
		fake.SetHostLimit(-1)
		time.Sleep(60 * time.Millisecond)
		fake.AddOwnedHost("box-1")
	}()
	p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
	if err != nil {
		t.Fatalf("%v (%s)", err, errOut.String())
	}
	if p.HostName != "box-1" {
		t.Fatalf("created on %q, want box-1", p.HostName)
	}
	want := firstRunQuestionToday + "Choose 1 or 2: 1\n" +
		"Waiting for a plan at " + billingURL + "...\n" +
		"Own hardware runs machines on a host of your own. On your Linux machine or Mac mini, install repose (curl -fsSL https://repose.run/install.sh | sh), then run repose host add.\n" +
		"Waiting for a host to join your account...\n"
	if errOut.String() != want {
		t.Fatalf("stderr %q, want %q", errOut.String(), want)
	}
}

// Choice 2 names the step for the always-on box, the install first, and
// waits until a host joins, then creates there. Without the Free plan the
// step starts at the Own hardware checkout. It offers this computer only
// where it can be a host, and on a laptop it says what the lid does; an
// Intel Mac is never offered.
func TestFirstRunOwnHardwareWaitsForTheHost(t *testing.T) {
	for _, c := range []struct {
		name                 string
		laptop, linux, apple bool
		extra                string
	}{
		{"elsewhere", false, false, false, ""},
		{"linux box", false, true, false, "To use this computer instead, run repose host add here.\n"},
		{"linux laptop", true, true, false, "To use this laptop instead, run repose host add here; closing its lid puts its machines to sleep.\n"},
		{"mac mini", false, false, true, "To use this computer instead, run repose host add here.\n"},
		{"macbook", true, false, true, "To use this MacBook instead, run repose host add here; closing its lid puts its machines to sleep.\n"},
		{"intel macbook", true, false, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			fake.SetBilling(fakeapi.BillingNone)
			fake.SetHostLimit(0) // an api from before I-1814: no Free plan
			sellOwn(t, fake)
			e := newLifecycleEnv(t, fake)
			var errOut strings.Builder
			e.ErrOut = &errOut
			_, opened := firstRunStubs(t, "2")
			thisIsLaptop = func() bool { return c.laptop }
			onLinuxX86 = func() bool { return c.linux }
			onAppleSilicon = func() bool { return c.apple }

			go func() {
				time.Sleep(40 * time.Millisecond)
				fake.SetBilling(fakeapi.BillingTrial)
				fake.SetPlan("own")
				fake.SetHostLimit(-1)
				fake.AddOwnedHost("box-1")
			}()
			p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
			if err != nil {
				t.Fatalf("after the host joined: %v (%s)", err, errOut.String())
			}
			if p.HostName != "box-1" {
				t.Fatalf("created on %q, want box-1", p.HostName)
			}
			want := firstRunQuestionToday + "Choose 1 or 2: 2\n" + firstRunOwnStep + c.extra +
				"Waiting for a host to join your account...\n"
			if errOut.String() != want {
				t.Fatalf("stderr %q, want %q", errOut.String(), want)
			}
			if len(*opened) != 1 || (*opened)[0] != billingURL {
				t.Fatalf("opened %v", *opened)
			}
		})
	}
}

// Choice 2, then a cloud plan bought on the billing page it opened: the
// wait reads the plan too, and the machine is created on repose's servers
// at once instead of waiting for a host that is not coming.
func TestFirstRunOwnHardwareChoiceThenCloudPlanCreatesNow(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	firstRunStubs(t, "2")
	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	p, err := createProjectForRun(ctx, e, "", RunOptions{Name: "todo-app"}, nil)
	if err != nil {
		t.Fatalf("%v (%s)", err, errOut.String())
	}
	if p.HostName != "" {
		t.Fatalf("created on %q, want repose's servers", p.HostName)
	}
}

// Off a terminal the first run exits 7 at once in two plain lines naming
// both ways in (I-1724's shape), and so does a person whose input ends
// without an answer.
func TestNonTTYFirstRunWithNoPlanAndNoHostExits7Plainly(t *testing.T) {
	want := "Could not start todo-app: no cloud plan and no host of your own.\n" +
		"Choose Repose cloud or Own hardware at " + billingURL + ".\n"
	for _, c := range []struct {
		name     string
		waitable bool
	}{{"no terminal", false}, {"input ends", true}} {
		t.Run(c.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			fake.SetBilling(fakeapi.BillingNone)
			fake.SetHostLimit(0) // an api from before I-1814: no Free plan
			sellOwn(t, fake)
			e := newLifecycleEnv(t, fake)
			e.ErrOut = io.Discard
			asked, opened := firstRunStubs(t)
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
// A removed host is not a host.
func TestFirstRunAsksOnlyWithNoPlanAndNoHost(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	fake.SetHostLimit(0) // an api from before I-1814: no Free plan
	fake.AddOwnedHost("box-1")
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	asked, _ := firstRunStubs(t, "1")
	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
		fake.SetHostLimit(-1)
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
	if n := liveHosts([]Host{{State: "retired"}, {State: "lost"}}); n != 0 {
		t.Fatalf("removed hosts counted: %d", n)
	}
	if n := liveHosts([]Host{{State: "registering"}, {State: "ready"}}); n != 2 {
		t.Fatalf("live hosts: %d", n)
	}
}

// With the Own hardware trial (I-1814), /me's limits.hosts is above 0 on
// an account with no plan and billing.own_trial has its days, and the same
// code offers the host 14 days free; the cloud's trial and the Own
// hardware price come from GET /billing, and a cloud with no free seat
// says so.
func TestFirstRunWordsFollowTheApi(t *testing.T) {
	trial := firstRun{hostsNow: unlimitedHosts, trialDays: 14, cloudOpen: true, cloudTrialDays: 7, ownCents: 1000}
	if got, want := trial.question("todo-app"), "Where should todo-app run?\n"+
		"  1. Repose cloud: 7-day free trial; runs while your laptop is closed\n"+
		"  2. Your own hardware: 14 days free, then $10/month\n"+
		"     on a Linux machine or Mac mini you leave on\n"; got != want {
		t.Errorf("trial question %q, want %q", got, want)
	}
	var out strings.Builder
	exitCodeFor(trial.refusal("todo-app"), &out)
	if want := "Could not start todo-app: no cloud plan and no host of your own.\n" +
		"Cloud at " + billingURL + ", or 14 days free: repose host add\n"; out.String() != want {
		t.Errorf("trial refusal %q, want %q", out.String(), want)
	}
	for _, c := range []struct {
		f    firstRun
		want string
	}{
		{firstRun{hostsNow: unlimitedHosts, trialDays: 14}, "14 days free"},
		{firstRun{hostsNow: unlimitedHosts, ownCents: 1000}, "in your free trial"},
		{firstRun{ownCents: 1000}, "$10/month"},
		{firstRun{ownCents: 1050, ownTrialDays: 7}, "$10.50/month after a 7-day trial"},
	} {
		if got := c.f.ownTerms(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.f, got, c.want)
		}
	}
	if got := (firstRun{cloudOpen: true}).cloudTerms(); got != "free trial; runs while your laptop is closed" {
		t.Errorf("no trial figure: %q", got)
	}
	if got := (firstRun{cloudTrialDays: 7}).cloudTerms(); got != "full now; the billing page has the waitlist" {
		t.Errorf("no seat: %q", got)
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
func TestLoginStatusNamesTheOwnTrial(t *testing.T) {
	ends := time.Now().Add(10 * 24 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/billing") {
			_, _ = io.WriteString(w, `{"subscription":null,"plans":[{"id":"own","price_cents":1000}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"u","handle":"ada","email":"ada@example.com","billing":{"status":"none","plan":null,"own_trial":{"days":14,"ends_at":"`+ends.UTC().Format(time.RFC3339)+`"}},"limits":{"projects":100,"hosts":2147483647}}`)
	}))
	defer srv.Close()
	var out bytes.Buffer
	e := &Env{Out: &out, Cfg: Config{APIURL: srv.URL + "/v1"}, Client: newClient(srv.URL+"/v1", staticToken("t"))}
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if want := ", Own hardware trial until " + ends.UTC().Format("2 January") + ", then $10/month\n"; !strings.HasSuffix(out.String(), want) {
		t.Fatalf("status %q, want it to end %q", out.String(), want)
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

// `repose host add` on an account with no plan, at a terminal, opens the
// billing page and adds the host once a plan is chosen, as `repose run`'s
// second choice does, rather than refusing after the login that made the
// account (I-1750). Off a terminal it refuses with exit 7, as before.
func TestHostAddWithNoPlanWaitsForOne(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	fake.SetHostLimit(0) // an api from before I-1814: no Free plan
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var out, errOut strings.Builder
	e.Out, e.ErrOut = &out, &errOut
	_, opened := firstRunStubs(t)

	planWaitable = func(*Env) bool { return false }
	var refusal strings.Builder
	if code := exitCodeFor(HostAddCmd(context.Background(), e, "box-1"), &refusal); code != ExitPaymentRequired {
		t.Fatalf("off a terminal: exit %d (%s)", code, refusal.String())
	}

	planWaitable = func(*Env) bool { return true }
	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.SetBilling(fakeapi.BillingTrial)
		fake.SetPlan("own")
		fake.SetHostLimit(-1)
	}()
	if err := HostAddCmd(context.Background(), e, "box-1"); err != nil {
		t.Fatalf("after the plan: %v (%s)", err, errOut.String())
	}
	// The api's sentence, without the address the wait line says next.
	if want := "A host of your own needs a plan. Own hardware is $10 a month for any number of hosts, and Solo, Plus and Pro include them.\nWaiting for a plan at " + billingURL + "...\n"; !strings.HasPrefix(errOut.String(), want) {
		t.Fatalf("stderr %q, want it to start %q", errOut.String(), want)
	}
	if strings.TrimSpace(out.String()) == "" {
		t.Fatalf("no install step printed")
	}
	if len(*opened) != 1 || (*opened)[0] != billingURL {
		t.Fatalf("opened %v", *opened)
	}
}

// TestFirstRunOffersTheOwnTrial: with the Own hardware trial (I-1814) the
// fake's /me says limits.hosts any number and own_trial 14 days with no
// plan, as the api does, so the second choice says 14 days free, opens no
// checkout, and the run goes on once a host joins; off a terminal the
// refusal names the trial. I-1750's code reads it from the api.
func TestFirstRunOffersTheOwnTrial(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingNone)
	sellOwn(t, fake)
	e := newLifecycleEnv(t, fake)
	var errOut strings.Builder
	e.ErrOut = &errOut
	_, opened := firstRunStubs(t, "2")
	thisIsLaptop = func() bool { return false }
	onLinuxX86 = func() bool { return false }
	onAppleSilicon = func() bool { return false }
	go func() {
		time.Sleep(40 * time.Millisecond)
		fake.AddOwnedHost("box-1")
		ends := time.Now().Add(14 * 24 * time.Hour).UTC().Format(time.RFC3339)
		if err := fake.SetBillingState(fakeapi.BillingState{OwnTrialEndsAt: &ends}); err != nil {
			panic(err)
		}
	}()
	p, err := createProjectForRun(context.Background(), e, "", RunOptions{Name: "todo-app"}, nil)
	if err != nil {
		t.Fatalf("after the host joined: %v (%s)", err, errOut.String())
	}
	if p.HostName != "box-1" {
		t.Fatalf("created on %q, want box-1", p.HostName)
	}
	want := "Where should todo-app run?\n" +
		"  1. Repose cloud: 7-day free trial; runs while your laptop is closed\n" +
		"  2. Your own hardware: 14 days free, then $10/month\n" +
		"     on a Linux machine or Mac mini you leave on\n" +
		"Choose 1 or 2: 2\n" +
		"On your Linux machine or Mac mini, install repose (curl -fsSL https://repose.run/install.sh | sh), then run repose host add.\n" +
		"Waiting for a host to join your account...\n"
	if errOut.String() != want {
		t.Fatalf("stderr %q, want %q", errOut.String(), want)
	}
	if len(*opened) != 0 {
		t.Fatalf("the trial opened %v; there is nothing to buy first", *opened)
	}

	// Off a terminal, on a new account.
	fake2 := fakeapi.New(fakeapi.Options{})
	defer fake2.Close()
	fake2.SetBilling(fakeapi.BillingNone)
	e2 := newLifecycleEnv(t, fake2)
	e2.ErrOut = io.Discard
	planWaitable = func(*Env) bool { return false }
	_, err = createProjectForRun(context.Background(), e2, "", RunOptions{Name: "todo-app"}, nil)
	var out strings.Builder
	wantOut := "Could not start todo-app: no cloud plan and no host of your own.\n" +
		"Cloud at " + billingURL + ", or 14 days free: repose host add\n"
	if code := exitCodeFor(err, &out); code != ExitPaymentRequired || out.String() != wantOut {
		t.Fatalf("exit %d, printed %q, want 7 and %q", code, out.String(), wantOut)
	}
}
