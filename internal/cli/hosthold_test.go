//go:build !desktopd

package cli

import (
	"context"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// DECISIONS I-2066: `repose host hold NAME` keeps new hostd releases off
// the host for --hours and says until when; --clear ends it; a hostd that
// cannot hold is named.
func TestHostHold(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, _ := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out = out
	fake.AddOwnedLinuxHost("box")
	if err := HostHoldCmd(ctx, e, "box", 48, false); err != nil {
		t.Fatal(err)
	}
	if got := out.buf.String(); !strings.Contains(got, "box holds updates until") || !strings.Contains(got, "except security releases") {
		t.Fatalf("hold:\n%s", got)
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil || len(hosts) != 1 || hosts[0].UpdateHoldUntil == nil {
		t.Fatalf("hosts after a hold: %+v %v", hosts, err)
	}
	// `repose host ls` shows the active hold in human output.
	out.buf.Reset()
	if err := HostLsCmd(ctx, e); err != nil || !strings.Contains(out.buf.String(), "box: updates held until") {
		t.Fatalf("host ls with hold: %v\n%s", err, out.buf.String())
	}
	out.buf.Reset()
	if err := HostHoldCmd(ctx, e, "box", 0, true); err != nil || !strings.Contains(out.buf.String(), "takes new updates again") {
		t.Fatalf("clear: %v\n%s", err, out.buf.String())
	}
	if err := HostHoldCmd(ctx, e, "box", 200, false); err == nil || !strings.Contains(err.Error(), "1 to 168") {
		t.Fatalf("200 hours: %v", err)
	}
	if err := HostHoldCmd(ctx, e, "nope", 24, false); err == nil || !strings.Contains(err.Error(), "no host named nope") {
		t.Fatalf("an unknown host: %v", err)
	}
	fake.SetOwnedHostNoHold("box")
	if err := HostHoldCmd(ctx, e, "box", 24, false); err == nil || !strings.Contains(err.Error(), "cannot hold updates") {
		t.Fatalf("an old hostd: %v", err)
	}
}
