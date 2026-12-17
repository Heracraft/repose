//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// The x86 check (I-1538): "repose has no room for this machine" was false
// there, since the user's own host was online and empty. The fake gives
// the api's answer when no host runs the kind of machine the account
// makes (internal/api/ops/place.go, I-1464): 503 capacity,
// detail.reason no_runtime_host.
func TestRunNoRuntimeHostSaysWhy(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetNoRuntimeHost("nix")
	f := newRunFixture(t, fake)
	err := runRun(context.Background(), f.env, RunOptions{NoAttach: true}, false)
	var errOut bytes.Buffer
	code := exitCodeFor(err, &errOut)
	got := strings.TrimSpace(errOut.String())
	// No host of the account's own: repose's servers are what refused,
	// so they are not named as the way out (cr-customer P2-3).
	if code != ExitCapacity || strings.Contains(got, "no room") || !strings.HasPrefix(got, "No host can run the kind of machine your account makes") || strings.Contains(got, "--host repose") || !strings.HasSuffix(got, "\n"+noRuntimeHostAction) {
		t.Fatalf("exit %d, said %q", code, got)
	}

	// Anywhere else the same answer arrives (a restore, a start), the
	// generic refusal says the same, without the run's next step.
	errOut.Reset()
	if code := apiErrorExit(&APIError{Code: "capacity", Message: "no host with capacity", Status: 503, Detail: map[string]any{"reason": "no_runtime_host"}}, &errOut); code != ExitCapacity || strings.Contains(errOut.String(), "no room") {
		t.Fatalf("generic: exit %d, said %q", code, errOut.String())
	}
}

// no_runtime_host from a host of the account's own: on a plan that runs
// machines on repose's servers, the same question as a full or offline
// host at a terminal and the same one line off one (cr-customer P3-1);
// on the Own hardware plan, neither, and the one action left.
func TestRunNoRuntimeHostOnYourHost(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		plan     string
		terminal bool
		host     string
	}{{"terminal", "solo", true, ""}, {"no terminal", "solo", false, ""}, {"named host", "solo", true, "mac-mini"}, {"own hardware", "own", true, ""}} {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			fake.SetBilling(fakeapi.BillingActive)
			fake.SetPlan(tc.plan)
			fake.AddOwnedHost("mac-mini")
			fake.SetNoRuntimeHost("nix")
			f := newRunFixture(t, fake)
			e, _, _ := freshEnv(f.env, f.local)
			asked := offerAnswers(t, tc.terminal, false)

			err := runRun(ctx, e, RunOptions{Name: "todo-app", Host: tc.host, NoSync: true, NoAttach: true}, false)
			switch tc.name {
			case "terminal":
				if want := noRuntimeHost + "\n" + hostedQuestion; len(*asked) != 1 || (*asked)[0] != want {
					t.Fatalf("asked %q, want %q", *asked, want)
				}
				if exitCodeOf(err) != ExitGeneric || err.Error() != "Not created." {
					t.Fatalf("after no: %v", err)
				}
			case "no terminal", "named host":
				if want := noRuntimeHost + "\nRun it on repose's servers: repose run --host repose"; len(*asked) != 0 || exitCodeOf(err) != ExitCapacity || err.Error() != want {
					t.Fatalf("asked %q, err %v, want %q", *asked, err, want)
				}
			case "own hardware":
				if want := noRuntimeHost + "\n" + noRuntimeHostAction; len(*asked) != 0 || exitCodeOf(err) != ExitCapacity || err.Error() != want {
					t.Fatalf("asked %q, err %v, want %q", *asked, err, want)
				}
			}
		})
	}
}

// TestCapacityRefusalOwnHost: a `capacity` refusal from the user's own
// host prints the api's sentence, which names the host and the figure
// (I-1586), on every path that prints a capacity refusal; the fleet's
// keeps I-724's sentence.
func TestCapacityRefusalOwnHost(t *testing.T) {
	own := &APIError{Code: "capacity", Status: 503, Message: "your host e2e-x86-a has 5 GB of memory free for machines, and a large machine needs 8 GB",
		Detail: map[string]any{"reason": "no_own_host", "host": "e2e-x86-a", "host_state": "ready"}}
	if got, want := capacityRefusal(own), "Your host e2e-x86-a has 5 GB of memory free for machines, and a large machine needs 8 GB."; got != want {
		t.Fatalf("own host: %q, want %q", got, want)
	}
	var buf bytes.Buffer
	if code := apiErrorExit(own, &buf); code != ExitCapacity || !strings.Contains(buf.String(), "e2e-x86-a has 5 GB") {
		t.Fatalf("apiErrorExit: %d %q", code, buf.String())
	}
	fleet := &APIError{Code: "capacity", Status: 503, Message: "no host with capacity", Detail: map[string]any{"reason": "no_capacity"}}
	if got := capacityRefusal(fleet); !strings.HasPrefix(got, "Repose has no room for this machine right now.") {
		t.Fatalf("fleet: %q", got)
	}
}
