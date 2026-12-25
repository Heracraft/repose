//go:build !desktopd

package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// DECISIONS I-1740 (ENG-107): a create the account's own host cannot
// take says so in one line and offers repose's servers instead of
// refusing, at a terminal, when the plan runs machines there; with no
// terminal the refusal names the way out as before; on the Own hardware
// plan the line names the host's state and its one action only.

// offerAnswers stands in for the terminal: whether one is there, and
// the answer to each offer, with the prompts it was asked.
func offerAnswers(t *testing.T, terminal bool, yes bool) *[]string {
	t.Helper()
	asked := &[]string{}
	oldCan, oldAsk := canAskHosted, askHosted
	canAskHosted = func() bool { return terminal }
	askHosted = func(_ context.Context, prompt string) (bool, error) {
		*asked = append(*asked, prompt)
		return yes, nil
	}
	t.Cleanup(func() { canAskHosted, askHosted = oldCan, oldAsk })
	return asked
}

func TestCreateOnAnOfflineHostOffersReposeServers(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		terminal bool
		yes      bool
	}{{"yes", true, true}, {"no", true, false}, {"no terminal", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			f := newRunFixture(t, fake)
			e, _, _ := freshEnv(f.env, f.local)
			fake.AddOwnedHost("mac-mini")
			fake.SetOwnedHostState("mac-mini", "unreachable")
			asked := offerAnswers(t, tc.terminal, tc.yes)

			err := runRun(ctx, e, RunOptions{Name: "todo-app", NoSync: true, NoAttach: true}, false)
			switch tc.name {
			case "yes":
				if err != nil {
					t.Fatalf("run after yes: %v", err)
				}
				if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], "Your Mac mac-mini has not answered for") || !strings.HasSuffix((*asked)[0], ".\nRun it on repose's servers instead? [y/N] ") {
					t.Fatalf("asked %q", *asked)
				}
				if p := bySlug(listed(t, e), "todo-app"); p == nil || p.Placement != "hosted" || p.State != "running" {
					t.Fatalf("after yes: %+v, want it running on repose's servers", p)
				}
			case "no":
				if exitCodeOf(err) != ExitGeneric || err.Error() != "Not created." {
					t.Fatalf("after no: %v, want exit 1 Not created. (I-614)", err)
				}
				if n := len(listed(t, e)); n != 0 {
					t.Fatalf("no made %d project(s)", n)
				}
			case "no terminal":
				if len(*asked) != 0 {
					t.Fatalf("asked with no terminal: %q", *asked)
				}
				if exitCodeOf(err) != ExitCapacity || !strings.Contains(err.Error(), "has not answered for") || !strings.HasSuffix(err.Error(), "\nRun it on repose's servers: repose run --host repose") {
					t.Fatalf("no terminal: %v, want the state and --host repose", err)
				}
			}
		})
	}
}

// --host mac-mini chose the place, so nothing else is offered, and the
// Own hardware plan has no servers to offer: the state and one action.
func TestCreateOnAnOfflineHostOffersNothingWhenTheresNoOtherPlace(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	e, _, _ := freshEnv(f.env, f.local)
	fake.AddOwnedHost("mac-mini")
	fake.SetOwnedHostState("mac-mini", "unreachable")
	asked := offerAnswers(t, true, true)

	err := runRun(ctx, e, RunOptions{Name: "todo-app", Host: "mac-mini", NoSync: true, NoAttach: true}, false)
	if exitCodeOf(err) != ExitCapacity || !strings.HasSuffix(err.Error(), ".\nSwitch it on, or wake it from sleep.") {
		t.Fatalf("--host mac-mini offline: %v", err)
	}
	fake.SetHostLimit(1)
	err = runRun(ctx, e, RunOptions{Name: "todo-app", NoSync: true, NoAttach: true}, false)
	if exitCodeOf(err) != ExitCapacity || !strings.HasPrefix(err.Error(), "Your Mac mac-mini has not answered for") || !strings.HasSuffix(err.Error(), ".\nSwitch it on, or wake it from sleep.") || strings.Contains(err.Error(), "repose's servers") {
		t.Fatalf("own hardware plan offline: %v", err)
	}
	if len(*asked) != 0 {
		t.Fatalf("offered repose's servers with nowhere to offer: %q", *asked)
	}
}

// A full host: the api's line, then the offer.
func TestCreateOnAFullHostOffersReposeServers(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	e, _, _ := freshEnv(f.env, f.local)
	fake.AddOwnedHost("mac-mini")
	fake.SetOwnedHostFree("mac-mini", 100<<20)
	asked := offerAnswers(t, true, true)

	if err := runRun(ctx, e, RunOptions{Name: "todo-app", NoSync: true, NoAttach: true}, false); err != nil {
		t.Fatalf("run after yes: %v", err)
	}
	// No machine of the account's is on it, so stopping one frees
	// nothing: what it has and what a machine needs (cr-customer P3-4).
	if len(*asked) != 1 || !strings.HasPrefix((*asked)[0], "Your Mac mac-mini has 0.1 GB free and a machine needs 1 GB.\nFree memory on it.\nRun it on repose's servers instead?") {
		t.Fatalf("asked %q", *asked)
	}
	if p := bySlug(listed(t, e), "todo-app"); p == nil || p.Placement != "hosted" {
		t.Fatalf("after yes: %+v", p)
	}
}

// A host still installing: the wait line, then the offer; yes takes the
// waiting create back and makes it on repose's servers.
func TestCreateWaitingForAnInstallOffersReposeServers(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	e, _, _ := freshEnv(f.env, f.local)
	if _, err := e.Client.CreateHost(ctx, CreateHostRequest{Name: "mac-mini", Provider: "mac"}); err != nil {
		t.Fatal(err)
	}
	asked := offerAnswers(t, true, true)

	if err := runRun(ctx, e, RunOptions{Name: "todo-app", NoSync: true, NoAttach: true}, false); err != nil {
		t.Fatalf("run after yes: %v", err)
	}
	want := "Waiting for your Mac (mac-mini) to finish installing. This project starts there when it's ready.\nRun it on repose's servers instead? [y/N] "
	if len(*asked) != 1 || (*asked)[0] != want {
		t.Fatalf("asked %q, want %q", *asked, want)
	}
	ps := listed(t, e)
	if len(ps) != 1 || ps[0].Placement != "hosted" || ps[0].State != "running" || ps[0].WaitingForHost != nil {
		t.Fatalf("after yes: %+v, want one machine running on repose's servers", ps)
	}
	// The waiting create is gone: the Mac joining starts nothing.
	fake.SetOwnedHostState("mac-mini", "ready")
	if ps := listed(t, e); len(ps) != 1 || ps[0].Placement != "hosted" {
		t.Fatalf("after the Mac joined: %+v", ps)
	}
}

// The Own hardware plan sells no server memory: the wait is offered
// nothing and says its one line, as before.
func TestCreateWaitingOnTheOwnHardwarePlanOffersNothing(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	e, _, _ := freshEnv(f.env, f.local)
	fake.SetHostLimit(1)
	if _, err := e.Client.CreateHost(ctx, CreateHostRequest{Name: "mac-mini", Provider: "mac"}); err != nil {
		t.Fatal(err)
	}
	asked := offerAnswers(t, true, true)
	p, err := e.Client.CreateProject(ctx, CreateProjectRequest{Name: "probe", Class: "small"})
	if err != nil || p.WaitingForHost == nil || p.WaitingForHost.HostedAllowed {
		t.Fatalf("waiting_for_host on the Own hardware plan: %+v %v, want hosted_allowed false", p.WaitingForHost, err)
	}
	if len(*asked) != 0 {
		t.Fatalf("asked %q", *asked)
	}
}

// Two hosts on the Own hardware plan, one offline and one full: the
// api's sentence names each, and no one host's action is added, because
// stopping a machine on the full one would make room (I-1742, host_count).
func TestCreateOnSeveralHostsAddsNoOneHostsAction(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	e, _, _ := freshEnv(f.env, f.local)
	fake.SetHostLimit(1)
	a := fake.AddOwnedHost("box-a")
	fake.AddOwnedHost("box-b")
	fake.SetOwnedHostOffline(a, 14*time.Minute)
	fake.SetOwnedHostFree("box-b", 100<<20)
	offerAnswers(t, true, true)

	err := runRun(ctx, e, RunOptions{Name: "todo-app", NoSync: true, NoAttach: true}, false)
	if exitCodeOf(err) != ExitCapacity || !strings.Contains(err.Error(), "box-a has not answered for 14m") || strings.Contains(err.Error(), "Switch it on") {
		t.Fatalf("two hosts, one offline: %v", err)
	}
}

// `repose host add` beside another host says the placement rule, not
// that new projects run on the new one (I-1742).
func TestHostAddBesideAnotherHostSaysTheRule(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	f := newRunFixture(t, fake)
	e, _, _ := freshEnv(f.env, f.local)
	if got := newProjectsLine(ctx, e, "box-a", ""); got != "Your new projects run on box-a." {
		t.Fatalf("no host yet: %q", got)
	}
	fake.AddOwnedHost("box-a")
	if got := newProjectsLine(ctx, e, "box-a", ""); got != "Your new projects run on box-a." {
		t.Fatalf("its only host: %q", got)
	}
	fake.AddOwnedHost("box-b")
	if got := newProjectsLine(ctx, e, "box-b", ""); got != newProjectsSeveral {
		t.Fatalf("beside box-a: %q", got)
	}
}
