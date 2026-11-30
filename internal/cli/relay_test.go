package cli

import (
	"context"
	"testing"
)

// `repose relay` against the fake api (DECISIONS I-1786): the line a
// user reads, the switch, and the count of agents' messages only.
func TestRelayShowsAndSwitches(t *testing.T) {
	e, p, fake, out := sayTestEnv(t)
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
	if got, want := out.buf.String(), "The agent relay is off on "+p.Slug+" from its next start.\n"; got != want {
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
