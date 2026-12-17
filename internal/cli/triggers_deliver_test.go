//go:build !desktopd

package cli

import (
	"context"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// `triggers rm -y` removes, as every other rm takes -y; it was refused as
// an unknown flag and the trigger stayed (ENG-440, DECISIONS I-2020).
func TestTriggersRmTakesYes(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, p := newRoundtripEnv(t, fake)
	e.Out, e.ErrOut = &discardWriter{}, &discardWriter{}
	for _, n := range []string{"sweep", "nightly"} {
		if err := TriggersAddCmd(ctx, e, "", n, TriggerAddOptions{Every: "daily 03:00"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"rm", "sweep", "-y"}, {"rm", "--yes", "nightly"}} {
		if _, _, err := triggersCLI(e, args...); err != nil {
			t.Fatalf("triggers %v: %v", args, err)
		}
	}
	ts, err := e.Client.ListTriggers(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 0 {
		t.Fatalf("%d triggers left after rm -y", len(ts))
	}
}

// `--every 15m` is a schedule: the flag's own name reads that way
// (ENG-426, I-2020).
func TestTriggersAddEveryTakesABareInterval(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	t.Cleanup(fake.Close)
	e, p := newRoundtripEnv(t, fake)
	e.Out, e.ErrOut = &discardWriter{}, &discardWriter{}
	if _, _, err := triggersCLI(e, "add", "head1", "--every", "15m"); err != nil {
		t.Fatalf("add --every 15m: %v", err)
	}
	tr, err := e.Client.GetTrigger(ctx, p.ID, "head1")
	if err != nil {
		t.Fatal(err)
	}
	if tr.Spec != "every 15m" {
		t.Fatalf("stored spec %q, want every 15m", tr.Spec)
	}
}
