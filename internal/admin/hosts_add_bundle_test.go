package admin_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/store"
)

func seedEdgeSettings(t *testing.T, h *apitest.Harness) {
	t.Helper()
	for k, v := range map[string]string{
		hostmgr.SettingEdgeWGPubkey:   "dyP2l2byrPpr9ehOwYga0Ya9/qkUChpSCR0vJVRa0f8=",
		hostmgr.SettingEdgeWGEndpoint: "ssh.repose.run:51820",
	} {
		if err := store.SetSetting(h.Ctx, h.Pool, k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHostsAddFleetBundleAndInstallCmd(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	seedEdgeSettings(t, h)
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)

	t.Run("non-azure fleet host defaults to JoinBundle", func(t *testing.T) {
		var out, errb bytes.Buffer
		e.Stdout, e.Stderr = &out, &errb
		if err := admin.Run(context.Background(), e, []string{
			"hosts", "add", "--name", "aws-host-01", "--provider", "aws", "--region", "us-east-1", "--sku", "m8i.8xlarge",
		}); err != nil {
			t.Fatalf("hosts add aws: %v (%s)", err, errb.String())
		}
		b, err := hostmgr.DecodeJoinBundle(strings.TrimSpace(out.String()))
		if err != nil || b.Token == "" || b.WG == nil || b.WG.EdgeEndpoint != "ssh.repose.run:51820" {
			t.Fatalf("stdout %q is not a fleet JoinBundle: %+v %v", out.String(), b, err)
		}
		if !strings.Contains(errb.String(), "--fleet") {
			t.Fatalf("stderr %q should mention --fleet", errb.String())
		}
	})

	t.Run("bare-token retains legacy output for non-azure host", func(t *testing.T) {
		var out, errb bytes.Buffer
		e.Stdout, e.Stderr = &out, &errb
		if err := admin.Run(context.Background(), e, []string{
			"hosts", "add", "--name", "hetzner-nix-01", "--provider", "hetzner", "--bare-token",
		}); err != nil {
			t.Fatalf("hosts add --bare-token: %v (%s)", err, errb.String())
		}
		tok := strings.TrimSpace(out.String())
		if len(tok) < 40 {
			t.Fatalf("expected bare token, got %q", tok)
		}
		if _, err := hostmgr.DecodeJoinBundle(tok); err == nil {
			t.Fatalf("bare-token should not emit a JoinBundle, got %q", tok)
		}
	})

	t.Run("install-cmd emits copy-pasteable --fleet command with bundle and facts", func(t *testing.T) {
		var out, errb bytes.Buffer
		e.Stdout, e.Stderr = &out, &errb
		if err := admin.Run(context.Background(), e, []string{
			"hosts", "add", "--name", "aws-host-02", "--provider", "aws", "--region", "us-east-1", "--sku", "r8i.4xlarge",
			"--device", "/dev/nvme1n1", "--park-write-rate", "400", "--install-cmd",
		}); err != nil {
			t.Fatalf("hosts add --install-cmd: %v (%s)", err, errb.String())
		}
		line := strings.TrimSpace(out.String())
		for _, want := range []string{
			"https://repose.run/install-host.sh",
			"--fleet",
			"--join-file /tmp/repose-join-bundle",
			"--provider 'aws'",
			"--region 'us-east-1'",
			"--sku 'r8i.4xlarge'",
			"--device '/dev/nvme1n1'",
			"--park-write-rate 400",
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("install-cmd %q missing %q", line, want)
			}
		}
		// Extract the embedded bundle from printf '%s\n' '<bundle>' and decode it.
		_, after, ok := strings.Cut(line, "printf '%s\\n' '")
		if !ok {
			t.Fatalf("could not locate bundle in %q", line)
		}
		bundleStr, _, ok := strings.Cut(after, "'")
		if !ok {
			t.Fatalf("unterminated bundle quote in %q", line)
		}
		b, err := hostmgr.DecodeJoinBundle(bundleStr)
		if err != nil || b.Token == "" || b.WG == nil {
			t.Fatalf("embedded bundle %q invalid: %+v %v", bundleStr, b, err)
		}
	})

	t.Run("azure host can explicitly opt into --bundle", func(t *testing.T) {
		var out, errb bytes.Buffer
		e.Stdout, e.Stderr = &out, &errb
		if err := admin.Run(context.Background(), e, []string{
			"hosts", "add", "--name", "az-ubuntu-01", "--provider", "azure", "--bundle",
		}); err != nil {
			t.Fatalf("hosts add azure --bundle: %v (%s)", err, errb.String())
		}
		if b, err := hostmgr.DecodeJoinBundle(strings.TrimSpace(out.String())); err != nil || b.Token == "" || b.WG == nil {
			t.Fatalf("expected JoinBundle, got %+v %v", b, err)
		}
	})

	t.Run("conflicting flags rejected with ErrUsage", func(t *testing.T) {
		h.NewUser("alice")
		cases := [][]string{
			{"hosts", "add", "--name", "x1", "--bundle", "--bare-token"},
			{"hosts", "add", "--name", "x2", "--install-cmd", "--bare-token"},
			{"hosts", "add", "--name", "x3", "--owner", "alice", "--install-cmd"},
			{"hosts", "add", "--name", "x4", "--provider", "aws", "--park-write-rate", "5"},
		}
		for _, argv := range cases {
			var out, errb bytes.Buffer
			e.Stdout, e.Stderr = &out, &errb
			if err := admin.Run(context.Background(), e, argv); !errors.Is(err, admin.ErrUsage) {
				t.Fatalf("argv %v: got %v, want ErrUsage", argv, err)
			}
		}
	})
}
