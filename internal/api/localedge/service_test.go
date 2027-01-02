package localedge

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"

	"github.com/heracraft/repose/internal/api/ca"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db/testdb"
	"github.com/heracraft/repose/internal/fakes/kv"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/localaddr"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type fakeSender struct {
	mu        sync.Mutex
	connected map[uuid.UUID]bool
	sent      []*hostdv1.Command
}

func (f *fakeSender) Send(_ context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, cmd)
	return nil
}

func (f *fakeSender) Connected(hostID uuid.UUID) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected[hostID]
}

func TestOnHelloSignsOnlyHostPrincipalAndRefusesFleetAndForeignSessions(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Open(t)
	sec := secrets.New(pool, kv.New())
	if err := ca.Init(ctx, sec); err != nil {
		t.Fatal(err)
	}
	c, err := ca.Load(ctx, pool, sec)
	if err != nil {
		t.Fatal(err)
	}

	// Create owner and two hosts: one owned, one fleet.
	ownerID := uuid.New()
	if _, err := pool.Exec(ctx, `insert into users (id, logto_sub, handle, email) values ($1, 'sub-alice', 'alice', 'alice@example.com')`, ownerID); err != nil {
		t.Fatal(err)
	}
	u := &store.User{ID: ownerID, Handle: "alice"}
	ownedHostID := uuid.New()
	fleetHostID := uuid.New()
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, state, owner_account_id) values ($1, 'mac-mini', 'ready', $2)`, ownedHostID, u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, state, owner_account_id) values ($1, 'fleet-01', 'ready', null)`, fleetHostID); err != nil {
		t.Fatal(err)
	}

	// Create one project on ownedHost and one on fleetHost.
	ownedProjID := uuid.New()
	fleetProjID := uuid.New()
	if _, err := pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'app1', 'app1', 'small', 'running', $3, 21474836480)`, ownedProjID, u.ID, ownedHostID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes) values ($1, $2, 'app2', 'app2', 'small', 'running', $3, 21474836480)`, fleetProjID, u.ID, fleetHostID); err != nil {
		t.Fatal(err)
	}

	snd := &fakeSender{connected: map[uuid.UUID]bool{ownedHostID: true, fleetHostID: true}}
	svc := New(pool, c, snd, nil)

	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))

	// 1. Fleet host advertising local_edge gets NOTHING.
	svc.OnHello(ctx, fleetHostID, &hostdv1.Hello{
		HostId:          fleetHostID.String(),
		Features:        []string{Feature},
		LocalEdgeSshPub: pubLine,
	})
	if len(snd.sent) != 0 {
		t.Fatalf("fleet host received %d SyncLocalEdge commands, want 0", len(snd.sent))
	}

	// 2. Owned host gets SyncLocalEdge with host cert bound ONLY to <ownedHostID>.host.repose.
	svc.OnHello(ctx, ownedHostID, &hostdv1.Hello{
		HostId:          ownedHostID.String(),
		Features:        []string{Feature},
		LocalEdgeSshPub: pubLine,
	})
	if len(snd.sent) != 1 {
		t.Fatalf("owned host received %d commands, want 1", len(snd.sent))
	}
	syncCmd := snd.sent[0].GetSyncLocalEdge()
	if syncCmd == nil || !syncCmd.Enabled {
		t.Fatalf("expected enabled SyncLocalEdge, got %+v", syncCmd)
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(syncCmd.HostCert))
	if err != nil {
		t.Fatalf("parse signed host cert: %v", err)
	}
	cert, ok := pk.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.HostCert {
		t.Fatalf("expected SSH host cert, got %T", pk)
	}
	wantPrincipal := localaddr.HostPrincipal(ownedHostID.String())
	if len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != wantPrincipal {
		t.Fatalf("host cert principals = %v, want strictly [%s]", cert.ValidPrincipals, wantPrincipal)
	}

	// 3. Revocation pushes updated revoked_serials to owned host.
	issued, err := c.IssueUserCert(ctx, u, signer.PublicKey(), []uuid.UUID{ownedProjID})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Revoke(ctx, u.ID, issued.Serial); err != nil {
		t.Fatal(err)
	}
	svc.SyncUser(ctx, u.ID)
	if len(snd.sent) != 2 {
		t.Fatalf("expected SyncUser push, got %d total", len(snd.sent))
	}
	revSync := snd.sent[1].GetSyncLocalEdge()
	if len(revSync.RevokedSerials) != 1 || revSync.RevokedSerials[0] != issued.Serial {
		t.Fatalf("revoked_serials = %v, want [%d]", revSync.RevokedSerials, issued.Serial)
	}

	// 4. LocalSession event: accepted for ownedProjID on ownedHostID, rejected for fleetProjID (foreign_guest).
	evOwn := &hostdv1.Event{
		EventId: uuid.NewString(),
		Ts:      time.Now().Unix(),
		Ev: &hostdv1.Event_LocalSession{
			LocalSession: &hostdv1.LocalSession{
				ProjectId:  ownedProjID.String(),
				CertSerial: uint64(issued.Serial),
				SessionId:  "abcdef0123456789",
				Opened:     true,
			},
		},
	}
	if !svc.OnEvent(ctx, ownedHostID, evOwn) {
		t.Fatal("OnEvent did not handle owned LocalSession")
	}
	var count int
	if err := pool.QueryRow(ctx, "select count(*) from gateway_sessions where project_id = $1 and session_id = 'local:abcdef0123456789'", ownedProjID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected 1 local session row, got count=%d err=%v", count, err)
	}

	// Foreign project reported by ownedHostID must NOT insert a row.
	evForeign := &hostdv1.Event{
		EventId: uuid.NewString(),
		Ts:      time.Now().Unix(),
		Ev: &hostdv1.Event_LocalSession{
			LocalSession: &hostdv1.LocalSession{
				ProjectId:  fleetProjID.String(),
				CertSerial: uint64(issued.Serial),
				SessionId:  "deadbeef01234567",
				Opened:     true,
			},
		},
	}
	svc.OnEvent(ctx, ownedHostID, evForeign)
	if err := pool.QueryRow(ctx, "select count(*) from gateway_sessions where project_id = $1", fleetProjID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign_guest session leaked into gateway_sessions: count=%d err=%v", count, err)
	}

	// Close event deletes the row.
	evOwn.GetLocalSession().Opened = false
	svc.OnEvent(ctx, ownedHostID, evOwn)
	if err := pool.QueryRow(ctx, "select count(*) from gateway_sessions where project_id = $1", ownedProjID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expected local session row deleted on close, got count=%d err=%v", count, err)
	}

	// Regression: SyncAllConnected must NOT resend identical SyncLocalEdge
	// commands when nothing changed, and MUST push via the batched path when
	// a new cert is revoked or the host is retired.
	before := len(snd.sent)
	svc.SyncAllConnected(ctx)
	if after := len(snd.sent); after != before {
		t.Fatalf("SyncAllConnected sent %d redundant SyncLocalEdge command(s) when unchanged", after-before)
	}
	issued2, err := c.IssueUserCert(ctx, u, signer.PublicKey(), []uuid.UUID{ownedProjID})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Revoke(ctx, u.ID, issued2.Serial); err != nil {
		t.Fatal(err)
	}
	svc.SyncAllConnected(ctx)
	if after := len(snd.sent); after != before+1 {
		t.Fatalf("batched SyncAllConnected sent %d command(s) after new revocation, want 1", after-before)
	}
	if rev := snd.sent[len(snd.sent)-1].GetSyncLocalEdge().GetRevokedSerials(); len(rev) != 2 {
		t.Fatalf("batched SyncAllConnected revoked_serials = %v, want 2 entries", rev)
	}
}
