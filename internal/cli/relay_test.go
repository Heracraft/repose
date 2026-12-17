//go:build !desktopd

package cli

import (
	"context"
	"errors"
	fakeapi "github.com/heracraft/repose/internal/fakes/api"
	"strings"
	"testing"
)

// `repose relay` against the fake api (DECISIONS I-1786): the line a
// user reads, the switch, and the count of agents' messages only.
func TestRelayShowsAndSwitches(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	// A machine on the NixOS base has no relay, and says so.
	err := RelayCmd(context.Background(), e, p.Name, nil)
	if err == nil || !strings.Contains(err.Error(), "no agent relay on") {
		t.Fatalf("nix: %v", err)
	}
	fake.SetGuestRuntime(p.ID, "erofs")
	fake.AddRelayDelivery(p.ID, "codex w2 (a1b2c3d4e)")
	fake.AddRelayDelivery(p.ID, "heracraft")
	if err := RelayCmd(context.Background(), e, p.Name, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); got != "on: 1 message between agents in the last 24 hours\n" {
		t.Fatalf("show = %q", got)
	}
	out.buf.Reset()
	off := false
	if err := RelayCmd(context.Background(), e, p.Name, &off); err != nil {
		t.Fatal(err)
	}
	if got, want := out.buf.String(), "Turned the agent relay off for "+p.Slug+".\n"; got != want {
		t.Fatalf("off = %q, want %q", got, want)
	}
	out.buf.Reset()
	e.JSON = true
	if err := RelayCmd(context.Background(), e, p.Name, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); got != "{\n  \"on\": false,\n  \"messages_24h\": 1\n}\n" {
		t.Fatalf("json = %q", got)
	}
}

// rv-cli pass 2 P3-2: an api refusal that opens with the project's name
// keeps the name as the user wrote it; the CLI capitalises a sentence,
// never a user's name ("todo-app" had a hyphen and was spared; a plain
// slug was not). The name is the one the CLI read from the api. The
// refusal is a start of a machine that is stopping, which opens with
// its slug (internal/api/lifecycle's answer, which the fake mirrors).
func TestARefusalKeepsTheProjectsName(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e := newLifecycleEnv(t, fake)
	p, err := e.Client.CreateProject(context.Background(), CreateProjectRequest{Name: "nixapp", Class: "large"})
	if err != nil {
		t.Fatal(err)
	}
	fake.SetState(p.ID, "stopping")
	_, err = e.Client.StartProject(context.Background(), p.ID)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("start of a stopping machine: %v", err)
	}
	if got := apiRefusal(apiErr); got != "nixapp is stopping; wait for it to settle." {
		t.Fatalf("refusal = %q", got)
	}
	if got := capitalFirst("the machine is not running"); got != "The machine is not running" {
		t.Fatalf("a plain sentence = %q", got)
	}
}
