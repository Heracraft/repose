package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/ca/testca"
	"github.com/heracraft/repose/internal/localaddr"
)

func startFakeLocalHostSSH(t *testing.T, hostCA *sshca.Key, principal string) (string, func()) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cert, err := hostCA.SignHost(sshca.HostCert{
		PublicKey:   signer.PublicKey(),
		KeyID:       "owned-host:" + principal,
		Principals:  []string{principal},
		Serial:      1,
		ValidAfter:  now.Add(-time.Minute),
		ValidBefore: now.Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := ssh.NewCertSigner(cert, signer)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(cs)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				_, _, _, _ = ssh.NewServerConn(nc, cfg)
				_ = nc.Close()
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func TestVerifyHostKEXAcceptsExactPrincipalAndRejectsSpoof(t *testing.T) {
	tca, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	otherCA, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	hostID := "0193f1a2-7b4c-7000-8000-000000000001"
	wantPrincipal := localaddr.HostPrincipal(hostID)

	goodAddr, stopGood := startFakeLocalHostSSH(t, tca.Host, wantPrincipal)
	defer stopGood()
	wrongPrincipalAddr, stopWrongP := startFakeLocalHostSSH(t, tca.Host, "ssh.repose.run")
	defer stopWrongP()
	wrongCAAddr, stopWrongCA := startFakeLocalHostSSH(t, otherCA.Host, wantPrincipal)
	defer stopWrongCA()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	hostCAKey, err := sshca.ParsePublicKey(tca.Host.PublicLine())
	if err != nil {
		t.Fatal(err)
	}
	if !verifyHostKEX(ctx, goodAddr, wantPrincipal, hostCAKey) {
		t.Fatal("verifyHostKEX rejected genuine owned host cert")
	}
	if verifyHostKEX(ctx, wrongPrincipalAddr, wantPrincipal, hostCAKey) {
		t.Fatal("verifyHostKEX accepted spoofed principal ssh.repose.run")
	}
	if verifyHostKEX(ctx, wrongCAAddr, wantPrincipal, hostCAKey) {
		t.Fatal("verifyHostKEX accepted cert signed by wrong CA")
	}
}

func TestWriteSSHFilesAndRefreshRouteFlipBetweenLANAndEdge(t *testing.T) {
	tca, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	sd := filepath.Join(home, ".ssh", "repose")
	if err := os.MkdirAll(sd, 0o700); err != nil {
		t.Fatal(err)
	}

	hostID := "0193f1a2-7b4c-7000-8000-000000000001"
	lanAddr := "192.168.1.42:22220"
	proj := Project{
		ID:         "0193f1a2-7b4c-7000-8000-000000000099",
		Slug:       "todo-app",
		HostID:     hostID,
		LocalAddrs: []string{lanAddr},
	}

	origProbe := probeHostFn
	origMuxExit := muxExit
	defer func() {
		probeHostFn = origProbe
		muxExit = origMuxExit
	}()
	muxExits := 0
	muxExit = func(_ context.Context, _, _ string) { muxExits++ }

	// 1. On LAN: probe succeeds -> writes LAN IP, Port 22220, HostKeyAlias, and *.host.repose in known_hosts.
	reachable := true
	probeHostFn = func(_ context.Context, hid string, addrs []string, _ string) (string, bool) {
		if reachable && hid == hostID && len(addrs) > 0 {
			return addrs[0], true
		}
		return "", false
	}

	_, err = writeSSHFilesWithLocal(context.Background(), sd, certParams{
		Handle:   "alice",
		Projects: []Project{proj},
	}, defaultGateway, tca.Host.PublicLine(), nil)
	if err != nil {
		t.Fatalf("writeSSHFilesWithLocal: %v", err)
	}

	kh, err := os.ReadFile(filepath.Join(sd, "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(kh), "ssh.repose.run,10.64.*,*.host.repose") {
		t.Fatalf("known_hosts missing *.host.repose: %q", string(kh))
	}
	if gw := gatewayFromKnownHosts(sd); gw.Host != "ssh.repose.run" || gw.Port != 22 {
		t.Fatalf("gatewayFromKnownHosts broken by *.host.repose: %+v", gw)
	}

	hostsRaw, err := os.ReadFile(filepath.Join(sd, sshHostsName))
	if err != nil {
		t.Fatal(err)
	}
	hs := string(hostsRaw)
	for _, want := range []string{
		"HostName 192.168.1.42",
		"Port 22220",
		"HostKeyAlias " + hostID + ".host.repose",
		"ConnectTimeout 5",
	} {
		if !strings.Contains(hs, want) {
			t.Fatalf("hosts file missing %q:\n%s", want, hs)
		}
	}

	// 2. Laptop moves off LAN: force refresh flips back to ssh.repose.run and exits old master.
	reachable = false
	nextHost, changed := refreshProjectLocalRoute(context.Background(), sd, "todo-app", true)
	if !changed || nextHost != "ssh.repose.run" {
		t.Fatalf("expected flip to ssh.repose.run, got host=%q changed=%v", nextHost, changed)
	}
	if muxExits != 1 {
		t.Fatalf("expected muxExit on route flip, got %d", muxExits)
	}
	hostsRaw, _ = os.ReadFile(filepath.Join(sd, sshHostsName))
	hs = string(hostsRaw)
	if !strings.Contains(hs, "HostName ssh.repose.run") || strings.Contains(hs, "HostKeyAlias") || strings.Contains(hs, "Port 22220") || strings.Contains(hs, "ConnectTimeout") {
		t.Fatalf("hosts file did not fall back cleanly:\n%s", hs)
	}

	// 3. REPOSE_SSH_DIRECT=off keeps central edge even when LAN is reachable.
	reachable = true
	t.Setenv(envSSHDirect, "off")
	nextHost, changed = refreshProjectLocalRoute(context.Background(), sd, "todo-app", true)
	if changed || nextHost != "ssh.repose.run" {
		t.Fatalf("REPOSE_SSH_DIRECT=off should keep ssh.repose.run, got host=%q changed=%v", nextHost, changed)
	}

	// 4. Regression: if hosts still has a stale LAN HostName when local-hosts.json
	// is cleared/empty, refreshProjectLocalRoute must fall back to ssh.repose.run.
	t.Setenv(envSSHDirect, "")
	reachable = true
	if nextHost, changed = refreshProjectLocalRoute(context.Background(), sd, "todo-app", true); !changed || nextHost != "192.168.1.42" {
		t.Fatalf("expected flip back to LAN, got host=%q changed=%v", nextHost, changed)
	}
	if err := os.Remove(filepath.Join(sd, localHostsFileName)); err != nil {
		t.Fatal(err)
	}
	if nextHost, changed = refreshProjectLocalRoute(context.Background(), sd, "todo-app", true); !changed || nextHost != "ssh.repose.run" {
		t.Fatalf("cleared local-hosts.json should reset stale LAN route to ssh.repose.run, got host=%q changed=%v", nextHost, changed)
	}
}
