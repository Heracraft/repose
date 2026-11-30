package cli

import (
	"context"
	"strings"
	"testing"
)

// `repose relay` against the fake api (DECISIONS I-1786): the line a
// user reads, the switch, and the count of agents' messages only.
func TestRelayShowsAndSwitches(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
	// A machine on the NixOS base has no relay, and says so.
	err := RelayCmd(context.Background(), e, p.Name, nil)
	if err == nil || !strings.Contains(err.Error(), "runs the NixOS base, which has no agent relay") {
		t.Fatalf("nix: %v", err)
	}
	fake.SetGuestRuntime(p.ID, "erofs")
	fake.AddRelayDelivery(p.ID, "codex w2 (a1b2c3d4e)")
	fake.AddRelayDelivery(p.ID, "heracraft")
	if err := RelayCmd(context.Background(), e, p.Name, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); got != "on: 1 messages between agents in the last 24 hours\n" {
		t.Fatalf("show = %q", got)
	}
	out.buf.Reset()
	off := false
	if err := RelayCmd(context.Background(), e, p.Name, &off); err != nil {
		t.Fatal(err)
	}
	if got, want := out.buf.String(), "The agent relay is now off for "+p.Slug+".\n"; got != want {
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
