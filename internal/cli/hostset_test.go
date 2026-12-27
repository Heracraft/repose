//go:build !desktopd

package cli

import (
	"context"
	"strings"
	"testing"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// DECISIONS I-2722: `repose host set NAME --freeze on|off`. A host without
// a TPM is turned on only by somebody who was told what that means.
func TestHostSetFreeze(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, _ := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out = out
	fake.AddOwnedLinuxHost("box")
	state := func() string {
		t.Helper()
		hosts, err := e.Client.ListHosts(ctx)
		if err != nil || len(hosts) != 1 {
			t.Fatalf("hosts: %+v %v", hosts, err)
		}
		if hosts[0].Freeze == nil {
			return ""
		}
		return hosts[0].Freeze.State
	}
	if err := HostSetCmd(ctx, e, "box", "on", true); err == nil || state() != "" {
		t.Fatalf("a host without the setting: %v", err)
	}
	fake.SetOwnedHostFreezeTPM("box", "no_tpm", false)
	if err := HostSetCmd(ctx, e, "box", "on", false); err == nil || state() != "no_tpm" {
		t.Fatalf("turned on with nobody to ask: %v, %s", err, state())
	}
	if err := HostSetCmd(ctx, e, "box", "on", true); err != nil || state() != "on" {
		t.Fatalf("on: %v, %s", err, state())
	}
	if err := HostSetCmd(ctx, e, "box", "off", false); err != nil || state() != "off" {
		t.Fatalf("off: %v, %s", err, state())
	}
	// Bypass path 3: turning a no-TPM host back on after off still requires confirmation.
	if err := HostSetCmd(ctx, e, "box", "on", false); err == nil || state() != "off" {
		t.Fatalf("turned no-TPM host back on after off without confirmation: %v, %s", err, state())
	}
	if err := HostSetCmd(ctx, e, "box", "on", true); err != nil || state() != "on" {
		t.Fatalf("turned no-TPM host back on with -y: %v, %s", err, state())
	}
	// Bypass paths 1 & 2: no_tools without a TPM-sealed key (either a TPM host
	// lacking tpm2-tools or a non-TPM host lacking cryptsetup/btrfs-progs) must
	// require confirmation instead of saving choice="on" silently.
	fake.SetOwnedHostFreezeTPM("box", "no_tools", false)
	if err := HostSetCmd(ctx, e, "box", "on", false); err == nil {
		t.Fatal("no_tools without TPM-sealed key turned on without confirmation")
	}
	out.buf.Reset()
	if err := HostSetCmd(ctx, e, "box", "on", true); err != nil || !strings.Contains(out.buf.String(), "installer") {
		t.Fatalf("no_tools without TPM-sealed key with -y: %v\n%s", err, out.buf.String())
	}
	// A host WITH a TPM-sealed key does not require the no-TPM disk-exposure confirmation.
	fake.SetOwnedHostFreezeTPM("box", "on", true)
	if err := HostSetCmd(ctx, e, "box", "off", false); err != nil || state() != "off" {
		t.Fatalf("TPM host off: %v, %s", err, state())
	}
	if err := HostSetCmd(ctx, e, "box", "on", false); err != nil || state() != "on" {
		t.Fatalf("TPM host back on without -y: %v, %s", err, state())
	}
	fake.SetOwnedHostFreezeTPM("box", "no_tools", true)
	out.buf.Reset()
	if err := HostSetCmd(ctx, e, "box", "on", false); err != nil || !strings.Contains(out.buf.String(), "installer") {
		t.Fatalf("TPM host lacking cryptsetup: %v\n%s", err, out.buf.String())
	}
	if err := HostSetCmd(ctx, e, "box", "maybe", false); err == nil {
		t.Fatal("took maybe")
	}
}
