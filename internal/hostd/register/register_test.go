package register

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/testca"
)

type apiStub struct {
	hostdv1.UnimplementedHostServiceServer
	ca         *testca.CA
	used       map[string]bool
	validity   time.Duration
	rotated    int
	rotateEdge *hostdv1.WireguardPeer
}

func (a *apiStub) Register(_ context.Context, req *hostdv1.RegisterRequest) (*hostdv1.RegisterResponse, error) {
	if req.JoinToken != "tok-1" || a.used[req.JoinToken] {
		return nil, status.Error(codes.PermissionDenied, "join token already used")
	}
	a.used[req.JoinToken] = true
	cert, key, err := a.ca.IssueClient("host-1", a.validity)
	if err != nil {
		return nil, err
	}
	return &hostdv1.RegisterResponse{HostId: "host-1", ClientCert: cert, ClientKey: key, GuestCidr: "10.64.4.0/22",
		LokiUrl:      "http://10.255.0.3:3100",
		HostCaPub:    "ssh-ed25519 AAAAtest repose-host-ca\n",
		WgPrivateKey: "wgpriv", Edge: &hostdv1.WireguardPeer{Endpoint: "edge:51820", PublicKey: "edgepub", Address: "10.255.0.7/16", AllowedIps: []string{"10.255.0.0/16"}}}, nil
}

func (a *apiStub) Rotate(_ context.Context, _ *hostdv1.RegisterRequest) (*hostdv1.RegisterResponse, error) {
	a.rotated++
	cert, key, err := a.ca.IssueClient("host-1", 30*24*time.Hour)
	if err != nil {
		return nil, err
	}
	return &hostdv1.RegisterResponse{HostId: "host-1", ClientCert: cert, ClientKey: key, GuestCidr: "10.64.4.0/22", Edge: a.rotateEdge}, nil
}

func TestRegisterThenRotate(t *testing.T) {
	ca, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	srvCert, err := ca.ServerTLS("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	stub := &apiStub{ca: ca, used: map[string]bool{}, validity: 6 * 24 * time.Hour}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{srvCert}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: ca.Pool(), MinVersion: tls.VersionTLS13})))
	hostdv1.RegisterHostServiceServer(gs, stub)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(ln) }()
	defer gs.Stop()

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "join-token")
	_ = os.WriteFile(tokenPath, []byte("tok-1\n"), 0o600)
	cfg := Config{Dir: filepath.Join(dir, "hostd"), TokenPath: tokenPath, APIAddr: ln.Addr().String(), ServerName: "127.0.0.1", Roots: ca.Pool(), Info: &hostdv1.HostInfo{Hostname: "h"}}
	if _, err := Load(cfg.Dir); !os.IsNotExist(err) {
		t.Fatalf("expected no identity yet, got %v", err)
	}
	id, err := Register(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if id.Host.HostID != "host-1" || id.Host.GuestCIDR != "10.64.4.0/22" || id.Host.WG.EdgeEndpoint != "edge:51820" {
		t.Fatalf("host.json %+v", id.Host)
	}
	// loki_url reaches host.json, which is what repose-host-net renders
	// LOKI_HOST from and what fluent-bit.service refuses to start without
	// (DECISIONS I-95).
	if id.Host.LokiURL != "http://10.255.0.3:3100" {
		t.Fatalf("host.json loki_url %q", id.Host.LokiURL)
	}
	// host_ca_pub is what repose-host-net renders into /run/repose/
	// host_ca.pub for sshd's TrustedUserCAKeys (I-139).
	if id.Host.HostCAPub != "ssh-ed25519 AAAAtest repose-host-ca" {
		t.Fatalf("host.json host_ca_pub %q", id.Host.HostCAPub)
	}
	for _, f := range []string{CertFile, KeyFile, HostFile} {
		st, err := os.Stat(filepath.Join(cfg.Dir, f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	// host.json is the only network input the host takes (I-18); the
	// wg0.conf hostd used to write beside it was the review's M-5 (I-137).
	if _, err := os.Stat(filepath.Join(cfg.Dir, "wg0.conf")); !os.IsNotExist(err) {
		t.Fatalf("hostd wrote wg0.conf: %v", err)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatal("join token not deleted")
	}
	if got, want := WGConf(id.Host.WG), "[Interface]\nPrivateKey = wgpriv\nAddress = 10.255.0.7/16\n\n[Peer]\nPublicKey = edgepub\nEndpoint = edge:51820\nAllowedIPs = 10.255.0.0/16\nPersistentKeepalive = 25\n"; got != want {
		t.Fatalf("WGConf:\n%s", got)
	}
	loaded, err := Load(cfg.Dir)
	if err != nil || loaded.Host.HostID != "host-1" {
		t.Fatalf("load: %v %v", loaded, err)
	}
	// A 6-day certificate is inside the 5-day rotation window from day 2.
	if loaded.ShouldRotate(time.Now()) {
		t.Fatal("6-day cert should not rotate on day 0")
	}
	if !loaded.ShouldRotate(time.Now().Add(2 * 24 * time.Hour)) {
		t.Fatal("6-day cert should rotate on day 2")
	}
	rotated, err := Rotate(context.Background(), cfg, loaded)
	if err != nil {
		t.Fatal(err)
	}
	if stub.rotated != 1 || rotated.NotAfter.Before(time.Now().Add(29*24*time.Hour)) {
		t.Fatalf("rotate: %d %v", stub.rotated, rotated.NotAfter)
	}
	if rotated.Host.WG.EdgeEndpoint != "edge:51820" {
		t.Fatal("rotation lost host.json fields")
	}
	// The stub's Rotate sends no loki_url, as an api older than I-95
	// would; the host keeps the one it has rather than losing its log
	// sink at the 30-day rotation.
	if rotated.Host.LokiURL != "http://10.255.0.3:3100" {
		t.Fatalf("rotation cleared loki_url: %q", rotated.Host.LokiURL)
	}
	// The rotated cert authenticates against the api.
	if _, err := Rotate(context.Background(), cfg, rotated); err != nil {
		t.Fatalf("second rotate with the new certificate: %v", err)
	}
	// Reused token exits with the token error.
	_ = os.WriteFile(tokenPath, []byte("tok-1"), 0o600)
	_, err = Register(context.Background(), cfg)
	if err == nil || err.Error() != "register: join token already used: join token already used" {
		t.Fatalf("reused token: %v", err)
	}
	_ = os.Remove(tokenPath)
	if _, err := Register(context.Background(), cfg); err != ErrNoToken {
		t.Fatalf("no token: %v", err)
	}
	_ = x509.NewCertPool
}

// Regression test (BF-2, DECISIONS I-2596): Rotate carries an updated
// resp.Edge with resp.WgPrivateKey empty; write() must preserve the host's
// existing wg.private_key (and any omitted edge fields) instead of wiping it.
func TestRotateWithEdgePreservesWGPrivateKey(t *testing.T) {
	ca, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	srvCert, err := ca.ServerTLS("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	stub := &apiStub{
		ca:       ca,
		used:     map[string]bool{},
		validity: 6 * 24 * time.Hour,
		rotateEdge: &hostdv1.WireguardPeer{
			Endpoint:   "ssh.repose.run:51820",
			PublicKey:  "edgepub-new",
			Address:    "10.255.0.7/16",
			AllowedIps: []string{"10.255.0.0/16"},
		},
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{srvCert},
		ClientAuth:   tls.VerifyClientCertIfGiven,
		ClientCAs:    ca.Pool(),
		MinVersion:   tls.VersionTLS13,
	})))
	hostdv1.RegisterHostServiceServer(gs, stub)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(ln) }()
	defer gs.Stop()

	dir := t.TempDir()
	tokenPath := filepath.Join(dir, "join-token")
	if err := os.WriteFile(tokenPath, []byte("tok-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Dir:        filepath.Join(dir, "hostd"),
		TokenPath:  tokenPath,
		APIAddr:    ln.Addr().String(),
		ServerName: "127.0.0.1",
		Roots:      ca.Pool(),
		Info:       &hostdv1.HostInfo{Hostname: "aws-host-01"},
	}
	id, err := Register(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if id.Host.WG.PrivateKey != "wgpriv" {
		t.Fatalf("initial private key = %q, want wgpriv", id.Host.WG.PrivateKey)
	}

	rotated, err := Rotate(context.Background(), cfg, id)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Host.WG.PrivateKey != "wgpriv" {
		t.Fatalf("Rotate with resp.Edge wiped WG.PrivateKey: got %q, want wgpriv", rotated.Host.WG.PrivateKey)
	}
	if rotated.Host.WG.EdgeEndpoint != "ssh.repose.run:51820" || rotated.Host.WG.EdgePubkey != "edgepub-new" {
		t.Fatalf("Rotate did not apply updated edge fields: %+v", rotated.Host.WG)
	}
	if rotated.Host.WG.Address != "10.255.0.7/16" || len(rotated.Host.WG.AllowedIPs) != 1 || rotated.Host.WG.AllowedIPs[0] != "10.255.0.0/16" {
		t.Fatalf("Rotate altered WG address/allowed_ips: %+v", rotated.Host.WG)
	}

	// Re-read from disk to confirm host.json persisted both the preserved
	// private key and the updated edge endpoint/pubkey.
	reloaded, err := Load(cfg.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Host.WG.PrivateKey != "wgpriv" || reloaded.Host.WG.EdgeEndpoint != "ssh.repose.run:51820" || reloaded.Host.WG.EdgePubkey != "edgepub-new" {
		t.Fatalf("reloaded host.json mismatch: %+v", reloaded.Host.WG)
	}

	// Partial resp.Edge (omitting Address and AllowedIps) preserves prior values.
	stub.rotateEdge = &hostdv1.WireguardPeer{Endpoint: "ssh2.repose.run:51820"}
	rotated2, err := Rotate(context.Background(), cfg, reloaded)
	if err != nil {
		t.Fatal(err)
	}
	if rotated2.Host.WG.PrivateKey != "wgpriv" || rotated2.Host.WG.Address != "10.255.0.7/16" || rotated2.Host.WG.EdgePubkey != "edgepub-new" || rotated2.Host.WG.EdgeEndpoint != "ssh2.repose.run:51820" {
		t.Fatalf("partial edge update lost previous WG fields: %+v", rotated2.Host.WG)
	}
}
