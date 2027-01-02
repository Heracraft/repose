package localedge

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/ca/sshca"
	"github.com/heracraft/repose/internal/ca/testca"
	"github.com/heracraft/repose/internal/gateway"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/localaddr"
)

type fakeBackend struct {
	mu           sync.Mutex
	guests       map[string]*GuestInfo
	wakeCalls    int
	ensureCalls  int
	sessionDelta int
}

func (b *fakeBackend) LookupLocalGuest(slug string) (*GuestInfo, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	g, ok := b.guests[slug]
	if !ok {
		return nil, false
	}
	cp := *g
	return &cp, true
}

func (b *fakeBackend) WakeLocal(_ context.Context, guestID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.wakeCalls++
	for _, g := range b.guests {
		if g.GuestID == guestID {
			g.Resting = false
		}
	}
	return nil
}

func (b *fakeBackend) EnsureLocalUserCA(_ context.Context, _ string) error {
	b.mu.Lock()
	b.ensureCalls++
	b.mu.Unlock()
	return nil
}

func (b *fakeBackend) LocalSessionDelta(_ string, delta int) {
	b.mu.Lock()
	b.sessionDelta += delta
	b.mu.Unlock()
}

// startMockGuestSSHD runs an in-process SSH server trusting userCAPub and
// presenting a host certificate signed by hostCA for principal login.
func startMockGuestSSHD(t *testing.T, hostCA *sshca.Key, userCAPub, login, projectID string, clock func() time.Time) (string, func()) {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	now := clock()
	hcert, err := hostCA.SignHost(sshca.HostCert{
		PublicKey:   hostSigner.PublicKey(),
		KeyID:       "guest:" + login,
		Principals:  []string{login},
		Serial:      1,
		ValidAfter:  now.Add(-time.Minute),
		ValidBefore: now.Add(2 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	certSigner, err := ssh.NewCertSigner(hcert, hostSigner)
	if err != nil {
		t.Fatal(err)
	}

	trustedKeys := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(userCAPub), "\n") {
		if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
			trustedKeys[string(k.Marshal())] = true
		}
	}

	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			cert, ok := key.(*ssh.Certificate)
			if !ok {
				return nil, errors.New("cert required")
			}
			checker := &ssh.CertChecker{
				Clock: clock,
				IsUserAuthority: func(auth ssh.PublicKey) bool {
					return trustedKeys[string(auth.Marshal())]
				},
			}
			if err := checker.CheckCert(projectID, cert); err != nil {
				return nil, err
			}
			return &ssh.Permissions{}, nil
		},
	}
	cfg.AddHostKey(certSigner)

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
				sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
				if err != nil {
					_ = nc.Close()
					return
				}
				defer func() { _ = sc.Close() }()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					switch ch.ChannelType() {
					case "session":
						channel, creqs, err := ch.Accept()
						if err != nil {
							continue
						}
						go func() {
							defer func() { _ = channel.Close() }()
							for r := range creqs {
								switch r.Type {
								case "exec":
									_ = r.Reply(true, nil)
									var payload struct{ Cmd string }
									_ = ssh.Unmarshal(r.Payload, &payload)
									if payload.Cmd == "sleep" {
										<-time.After(30 * time.Second)
									} else {
										_, _ = io.WriteString(channel, "ok:"+payload.Cmd+"\n")
									}
									_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{0}))
									return
								case "auth-agent-req@openssh.com":
									_ = r.Reply(true, nil) // should be blocked by localedge before reaching here
								default:
									_ = r.Reply(false, nil)
								}
							}
						}()
					case "direct-streamlocal@openssh.com":
						var p struct {
							SocketPath string
							Reserved1  string
							Reserved2  uint32
						}
						_ = ssh.Unmarshal(ch.ExtraData(), &p)
						uc, err := net.Dial("unix", p.SocketPath)
						if err != nil {
							_ = ch.Reject(ssh.ConnectionFailed, err.Error())
							continue
						}
						channel, creqs, err := ch.Accept()
						if err != nil {
							_ = uc.Close()
							continue
						}
						go ssh.DiscardRequests(creqs)
						go func() {
							defer func() { _ = uc.Close(); _ = channel.Close() }()
							go func() { _, _ = io.Copy(uc, channel) }()
							_, _ = io.Copy(channel, uc)
						}()
					default:
						_ = ch.Reject(ssh.UnknownChannelType, "unsupported")
					}
				}
			}(c)
		}
	}()
	return ln.Addr().String(), func() { _ = ln.Close() }
}

func makeUserSigner(t *testing.T, ca *sshca.Key, userID, handle, projectID string, serial uint64, validAfter, validBefore time.Time) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.SignUser(sshca.UserCert{
		PublicKey:   s.PublicKey(),
		KeyID:       userID + ":" + handle,
		Principals:  []string{projectID},
		Serial:      serial,
		ValidAfter:  validAfter,
		ValidBefore: validBefore,
	})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := ssh.NewCertSigner(cert, s)
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestLocalEdgeEndToEndSecurityAndRevocation(t *testing.T) {
	tca, err := testca.New()
	if err != nil {
		t.Fatal(err)
	}
	hostID := "0193f1a2-7b4c-7000-8000-000000000001"
	ownerID := "0193f1a2-7b4c-7000-8000-000000000010"
	ownerHandle := "alice"
	projectID := "0193f1a2-7b4c-7000-8000-000000000099"
	guestID := "0193f1a2-7b4c-7000-8000-000000000088"
	slug := "todo-app"

	stateDir := t.TempDir()
	now := time.Now()
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	backend := &fakeBackend{
		guests: map[string]*GuestInfo{
			slug: {
				GuestID:   guestID,
				ProjectID: projectID,
				UserID:    ownerID,
				Slug:      slug,
				State:     "running",
				IP:        "10.64.0.2",
				Resting:   true, // exercise local wake too
			},
		},
	}

	var openedCount, closedCount atomic.Int32
	var guestAddr string
	srv, err := New(Options{
		HostID:       hostID,
		StateDir:     stateDir,
		Port:         localaddr.DefaultPort,
		OfflineGrace: 15 * time.Minute,
		Backend:      backend,
		Clock:        clock,
		DialGuest: func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", guestAddr)
		},
		ReportSession: func(_ string, _ uint64, _ string, opened bool) {
			if opened {
				openedCount.Add(1)
			} else {
				closedCount.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start mock guest sshd trusting platform UserCA + host's local Guest CA.
	combinedCA := AppendUserCA(tca.User.PublicLine(), srv.LocalGuestCAPub())
	var stopGuest func()
	guestAddr, stopGuest = startMockGuestSSHD(t, tca.Host, combinedCA, slug+"."+ownerHandle, projectID, clock)
	defer stopGuest()

	// Sign <host-id>.host.repose host cert and sync localedge.
	pub, err := sshca.ParsePublicKey(srv.HostSSHPubKey())
	if err != nil {
		t.Fatal(err)
	}
	hostCert, err := tca.Host.SignHost(sshca.HostCert{
		PublicKey:   pub,
		KeyID:       "owned-host:" + hostID,
		Principals:  []string{localaddr.HostPrincipal(hostID)},
		Serial:      10,
		ValidAfter:  now.Add(-time.Minute),
		ValidBefore: now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	syncCmd := &hostdv1.SyncLocalEdge{
		Enabled:     true,
		UserCaPub:   tca.User.PublicLine(),
		HostCaPub:   tca.Host.PublicLine(),
		HostCert:    sshca.Marshal(hostCert),
		OwnerId:     ownerID,
		OwnerHandle: ownerHandle,
		SyncedAt:    now.Unix(),
	}
	if err := srv.ApplySync(syncCmd); err != nil {
		t.Fatal(err)
	}

	// Bind a loopback test listener and feed connections to HandleConn.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer func() { _ = ln.Close() }()
	go srv.acceptLoop(ctx, ln)
	addr := ln.Addr().String()

	hostCAPubKey, err := sshca.ParsePublicKey(tca.Host.PublicLine())
	if err != nil {
		t.Fatal(err)
	}
	hostChecker := &ssh.CertChecker{
		IsHostAuthority: func(auth ssh.PublicKey, _ string) bool {
			return gateway.KeysEqual(auth, hostCAPubKey)
		},
		Clock: clock,
	}

	dialWith := func(login string, signer ssh.Signer) (*ssh.Client, error) {
		cc := &ssh.ClientConfig{
			User:            login,
			Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
			HostKeyCallback: hostChecker.CheckHostKey,
			Timeout:         5 * time.Second,
		}
		raw, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			return nil, err
		}
		c, chans, reqs, err := ssh.NewClientConn(raw, localaddr.HostPrincipal(hostID)+":22220", cc)
		if err != nil {
			_ = raw.Close()
			return nil, err
		}
		return ssh.NewClient(c, chans, reqs), nil
	}

	// 1. Happy path: wakes resting guest, runs exec, blocks agent-forwarding,
	//    supports direct-streamlocal@openssh.com (Workspace/Desktop).
	goodSigner := makeUserSigner(t, tca.User, ownerID, ownerHandle, projectID, 101, now.Add(-time.Minute), now.Add(24*time.Hour))
	cl, err := dialWith(slug+"."+ownerHandle, goodSigner)
	if err != nil {
		t.Fatalf("valid LAN SSH failed: %v", err)
	}
	sess, err := cl.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if ok, _ := sess.SendRequest("auth-agent-req@openssh.com", true, nil); ok {
		t.Fatalf("auth-agent-req@openssh.com was allowed; must be blocked")
	}
	out, err := sess.Output("hello-lan")
	if err != nil || strings.TrimSpace(string(out)) != "ok:hello-lan" {
		t.Fatalf("exec output = %q err = %v, want ok:hello-lan", string(out), err)
	}
	_ = sess.Close()
	if backend.wakeCalls != 1 {
		t.Fatalf("expected local wake to run once, got %d", backend.wakeCalls)
	}

	// Verify direct-streamlocal@openssh.com (used by Repose Desktop Workspace tunnel).
	sockPath := filepath.Join(t.TempDir(), "ws.sock")
	uln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uln.Close() }()
	go func() {
		uc, err := uln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = uc.Close() }()
		_, _ = io.WriteString(uc, "workspace-pong")
	}()
	uconn, err := cl.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("direct-streamlocal@openssh.com failed over localedge: %v", err)
	}
	gotPong, _ := io.ReadAll(uconn)
	_ = uconn.Close()
	if string(gotPong) != "workspace-pong" {
		t.Fatalf("unix forward got %q, want workspace-pong", string(gotPong))
	}
	_ = cl.Close()

	// Wait briefly for close session report.
	deadline := time.Now().Add(2 * time.Second)
	for closedCount.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if openedCount.Load() < 1 || closedCount.Load() < 1 {
		t.Fatalf("session reports opened=%d closed=%d, want >=1 each", openedCount.Load(), closedCount.Load())
	}

	// 2. Security: another user's valid platform cert must be refused on this owned host.
	otherSigner := makeUserSigner(t, tca.User, "0193f1a2-7b4c-7000-8000-000000000020", "mallory", projectID, 102, now.Add(-time.Minute), now.Add(24*time.Hour))
	if c, err := dialWith(slug+".mallory", otherSigner); err == nil {
		_ = c.Close()
		t.Fatal("other user cert was accepted on owned host")
	}

	// 3. Security: cert missing project principal must be refused.
	wrongProjSigner := makeUserSigner(t, tca.User, ownerID, ownerHandle, "0193f1a2-7b4c-7000-8000-000000000777", 103, now.Add(-time.Minute), now.Add(24*time.Hour))
	if c, err := dialWith(slug+"."+ownerHandle, wrongProjSigner); err == nil {
		_ = c.Close()
		t.Fatal("wrong project principal was accepted")
	}

	// 4. Live revocation: open session is killed immediately when serial 101 is revoked.
	cl2, err := dialWith(slug+"."+ownerHandle, goodSigner)
	if err != nil {
		t.Fatalf("second LAN SSH failed: %v", err)
	}
	s2, err := cl2.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	doneWait := make(chan error, 1)
	go func() {
		_, err := s2.Output("sleep")
		doneWait <- err
	}()
	time.Sleep(100 * time.Millisecond)
	syncRevoked := proto.Clone(syncCmd).(*hostdv1.SyncLocalEdge)
	syncRevoked.RevokedSerials = []int64{101}
	if err := srv.ApplySync(syncRevoked); err != nil {
		t.Fatal(err)
	}
	select {
	case <-doneWait:
	case <-time.After(3 * time.Second):
		t.Fatal("active SSH relay survived live revocation")
	}
	_ = cl2.Close()

	// Revoked cert must also be refused on new connection.
	if c, err := dialWith(slug+"."+ownerHandle, goodSigner); err == nil {
		_ = c.Close()
		t.Fatal("revoked cert accepted on new connection")
	}

	// 5. KEX-only probes (25 in a row) must NOT trigger the 20-failure IP ban.
	freshSigner := makeUserSigner(t, tca.User, ownerID, ownerHandle, projectID, 104, now.Add(-time.Minute), now.Add(24*time.Hour))
	for i := 0; i < 25; i++ {
		raw, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatalf("probe %d dial: %v", i, err)
		}
		probeErr := errors.New("probe-ok")
		_, _, _, _ = ssh.NewClientConn(raw, localaddr.HostPrincipal(hostID)+":22220", &ssh.ClientConfig{
			User: "probe",
			HostKeyCallback: func(_ string, remote net.Addr, key ssh.PublicKey) error {
				if err := hostChecker.CheckHostKey(localaddr.HostPrincipal(hostID)+":22220", remote, key); err != nil {
					t.Errorf("probe %d host cert failed: %v", i, err)
				}
				return probeErr
			},
		})
		_ = raw.Close()
	}
	cl3, err := dialWith(slug+"."+ownerHandle, freshSigner)
	if err != nil {
		t.Fatalf("valid SSH after 25 KEX-only probes failed (false ban!): %v", err)
	}
	_ = cl3.Close()

	// 6. Offline grace: advancing clock past 15m fails closed; TouchSync restores.
	advance(20 * time.Minute)
	if c, err := dialWith(slug+"."+ownerHandle, freshSigner); err == nil {
		_ = c.Close()
		t.Fatal("localedge accepted connection past OfflineGrace")
	}
	srv.TouchSync()
	cl4, err := dialWith(slug+"."+ownerHandle, freshSigner)
	if err != nil {
		t.Fatalf("localedge should accept after TouchSync: %v", err)
	}
	s4, err := cl4.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out4, err := s4.Output("after-touch")
	if err != nil || string(out4) != "ok:after-touch\n" {
		t.Fatalf("exec after TouchSync = %q, %v", string(out4), err)
	}
	_ = s4.Close()
	_ = cl4.Close()

	// 7. Host removal (Disable) fails closed.
	srv.Disable("host_revoked")
	if c, err := dialWith(slug+"."+ownerHandle, freshSigner); err == nil {
		_ = c.Close()
		t.Fatal("localedge accepted connection after Disable")
	}
}

func TestAppendUserCAIdempotent(t *testing.T) {
	base := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBaseKey platform\n"
	local := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILocalKey local"
	once := AppendUserCA(base, local)
	twice := AppendUserCA(once, local)
	if once != twice {
		t.Fatalf("AppendUserCA not idempotent:\nonce=%q\ntwice=%q", once, twice)
	}
	lines := bytes.Split(bytes.TrimSpace([]byte(once)), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("want 2 CA lines, got %d: %q", len(lines), once)
	}
	_ = os.DevNull
}
