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

// DECISIONS I-2819, I-2822: `repose host set NAME --voice on|off`. Neither
// choice asks for confirmation (-y stays accepted), x86 hosts without voice
// support are refused, and turning off removes model files.
func TestHostSetVoice(t *testing.T) {
	ctx := context.Background()
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	e, _ := newRoundtripEnv(t, fake)
	out := &discardWriter{}
	e.Out = out

	fake.AddOwnedLinuxHost("x86-box")
	fake.AddOwnedLinuxHost("mac-mini")
	fake.SetOwnedHostVoice("mac-mini", "off")

	// x86 host without voice capability is refused.
	if err := HostSetVoiceCmd(ctx, e, "x86-box", "on", true); err == nil {
		t.Fatal("expected refusal on x86 host without voice support")
	}
	// Turning on succeeds in one step without -y.
	if err := HostSetVoiceCmd(ctx, e, "mac-mini", "on", false); err != nil {
		t.Fatalf("HostSetVoiceCmd(on): %v", err)
	}
	if !strings.Contains(out.buf.String(), "You can dictate in Workspace.") {
		t.Fatalf("unexpected on output: %q", out.buf.String())
	}
	// -y stays accepted as a no-op.
	out.buf.Reset()
	if err := HostSetVoiceCmd(ctx, e, "mac-mini", "on", true); err != nil {
		t.Fatalf("HostSetVoiceCmd(on, -y): %v", err)
	}
	// Turning off requires no confirmation.
	out.buf.Reset()
	if err := HostSetVoiceCmd(ctx, e, "mac-mini", "off", false); err != nil {
		t.Fatalf("HostSetVoiceCmd(off): %v", err)
	}
	if !strings.Contains(out.buf.String(), "You turned off voice dictation on mac-mini.") {
		t.Fatalf("unexpected off output: %q", out.buf.String())
	}
	if err := HostSetVoiceCmd(ctx, e, "mac-mini", "maybe", true); err == nil {
		t.Fatal("expected usage error for invalid --voice value")
	}
}
