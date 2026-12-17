package main

import (
	"net"
	"path/filepath"
	"testing"
)

func TestResolveRelayBridgeSocketFromSocketFD(t *testing.T) {
	tmp := t.TempDir()
	sockPath := filepath.Join(tmp, "workspace.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() { _ = ln.Close() }()

	if got, want := resolveRelayBridgeSocket("", ln), filepath.Join(tmp, "relay.sock"); got != want {
		t.Fatalf("resolveRelayBridgeSocket(\"\", unixLn) = %q, want %q", got, want)
	}
	explicit := filepath.Join(tmp, "custom.sock")
	if got := resolveRelayBridgeSocket(explicit, ln); got != explicit {
		t.Fatalf("resolveRelayBridgeSocket(explicit, unixLn) = %q, want %q", got, explicit)
	}
	if got := resolveRelayBridgeSocket("", nil); got != "" {
		t.Fatalf("resolveRelayBridgeSocket(\"\", nil) = %q, want empty", got)
	}
}
