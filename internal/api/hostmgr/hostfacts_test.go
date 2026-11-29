package hostmgr_test

import (
	"context"
	"crypto/tls"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// What a host has and what it is, as the api lists them (DECISIONS I-1746):
// the memory, CPUs and provider follow what hostd says at its start, and a
// removed host's row taken by a new machine forgets the old one's.

func ownerFor(t *testing.T, h *harness, handle string) uuid.UUID {
	t.Helper()
	var uid uuid.UUID
	if err := h.pool.QueryRow(context.Background(), "insert into users (id, logto_sub, email, handle) values ($1, $2, $3, $2) returning id",
		store.NewID(), handle, handle+"@example.test").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	return uid
}

func mintOwned(t *testing.T, h *harness, owner uuid.UUID, name, provider string, reissue bool) (string, uuid.UUID) {
	t.Helper()
	var token string
	var id uuid.UUID
	if err := db.InTx(context.Background(), h.pool, func(tx db.Tx) error {
		var err error
		token, id, err = hostmgr.MintJoinTokenIn(context.Background(), tx, hostmgr.JoinTokenRequest{Name: name, Provider: provider, Owner: &owner, Reissue: reissue})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return token, id
}

func hello(t *testing.T, h *harness, resp *hostdv1.RegisterResponse, hl *hostdv1.Hello) {
	t.Helper()
	cert, err := tls.X509KeyPair(resp.ClientCert, resp.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	c := hostdv1.NewHostServiceClient(h.dial(t, &cert))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream, err := c.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hl.HostId = resp.HostId
	if err := stream.Send(&hostdv1.HostMessage{Msg: &hostdv1.HostMessage_Hello{Hello: hl}}); err != nil {
		t.Fatal(err)
	}
}

// ENG-244: an appliance grown from 12 to 18 GiB after it registered was
// listed with 12 GB, because only Register wrote mem_bytes. A Hello that
// carries the figures writes them; one from an older hostd (0) keeps them.
func TestHelloRefreshesMemoryAndCPUs(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner := ownerFor(t, h, "grow")
	tok, _ := mintOwned(t, h, owner, "mac-mini", "metal", false)
	client := hostdv1.NewHostServiceClient(h.dial(t, nil))
	resp, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{Hostname: "mac-mini", MemBytes: 12536094720, Vcpus: 8, Cores: 8, Os: "linux"}})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(resp.HostId)

	hello(t, h, resp, &hostdv1.Hello{MemBytes: 19327352832, Vcpus: 10, Cores: 10, Os: "linux"})
	waitFor(t, "Hello to write the host's new memory", func() bool {
		r, err := store.GetHost(ctx, h.pool, id)
		return err == nil && r.MemBytes == 19327352832 && r.VCPUs == 10 && r.Cores == 10
	})

	// An older hostd says nothing about its memory: the figure stays.
	hello(t, h, resp, &hostdv1.Hello{})
	waitFor(t, "a second Hello to be taken", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.hello >= 2
	})
	r, err := store.GetHost(ctx, h.pool, id)
	if err != nil || r.MemBytes != 19327352832 || r.VCPUs != 10 || r.Cores != 10 {
		t.Fatalf("after an empty Hello: mem %d vcpus %d cores %d (%v), want 19327352832 10 10", r.MemBytes, r.VCPUs, r.Cores, err)
	}
}

// ENG-173: an own host's provider was the caller's word at mint, and
// `repose-admin hosts add` said "azure" for every host. What the host says
// it runs decides now: darwin is a Mac; Linux is metal unless the caller
// minted it mac; a host repose runs keeps what the operator recorded.
func TestRegisterAndHelloRecordAnOwnHostsProvider(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner := ownerFor(t, h, "prov")
	client := hostdv1.NewHostServiceClient(h.dial(t, nil))
	provider := func(id string) string {
		t.Helper()
		r, err := store.GetHost(ctx, h.pool, uuid.MustParse(id))
		if err != nil || r.Provider == nil {
			return ""
		}
		return *r.Provider
	}

	// Added from the dashboard (metal), installed on a Mac.
	tok, _ := mintOwned(t, h, owner, "studio", "metal", false)
	mac, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{MemBytes: 24 << 30, Os: "darwin"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider(mac.HostId); got != "mac" {
		t.Fatalf("a darwin host added as metal registered as %q, want mac", got)
	}

	// The row the lab left: an own host minted as azure, its hostd older
	// than I-1746 at Register, then upgraded.
	tok, _ = mintOwned(t, h, owner, "e2e-x86", "azure", false)
	x86, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{MemBytes: 64 << 30}})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider(x86.HostId); got != "azure" {
		t.Fatalf("an older hostd changed the provider to %q", got)
	}
	hello(t, h, x86, &hostdv1.Hello{Os: "linux"})
	waitFor(t, "Hello to correct an own Linux host's provider", func() bool { return provider(x86.HostId) == "metal" })

	// A Linux host whose row already says mac keeps it.
	tok, _ = mintOwned(t, h, owner, "linux-mac", "mac", false)
	app, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{Os: "linux"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider(app.HostId); got != "mac" {
		t.Fatalf("a Linux host minted mac registered as %q, want mac", got)
	}

	// A host repose runs keeps the operator's provider.
	tok, err = hostmgr.MintJoinToken(ctx, h.pool, "host-09", "azure", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	ours, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{Os: "linux"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := provider(ours.HostId); got != "azure" {
		t.Fatalf("an operator host's provider became %q, want azure", got)
	}
}

// ENG-219: a name taken again after its host was removed reused the row
// with the old machine's last heartbeat and provider, so a host that had
// never answered was listed "waiting ... 4h03m ago" and "azure".
func TestReissuingARemovedHostForgetsTheOldMachine(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	owner := ownerFor(t, h, "again")
	tok, id := mintOwned(t, h, owner, "e2e-x86-b", "azure", false)
	client := hostdv1.NewHostServiceClient(h.dial(t, nil))
	resp, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{Hostname: "old", MemBytes: 62 << 30, Vcpus: 16, Cores: 8, Arch: "x86_64"}})
	if err != nil {
		t.Fatal(err)
	}
	hello(t, h, resp, &hostdv1.Hello{Arch: "x86_64", Features: []string{"erofs"}})
	waitFor(t, "the old machine to be heard", func() bool {
		r, err := store.GetHost(ctx, h.pool, id)
		return err == nil && r.LastHeartbeatAt != nil
	})
	if _, err := h.pool.Exec(ctx, "update hosts set state = 'retired', created_at = now() - interval '4 days' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	before, err := store.GetHost(ctx, h.pool, id)
	if err != nil {
		t.Fatal(err)
	}

	_, again := mintOwned(t, h, owner, "e2e-x86-b", "metal", true)
	if again != id {
		t.Fatalf("the name took a new row %s, want the removed host's %s", again, id)
	}
	r, err := store.GetHost(ctx, h.pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if r.LastHeartbeatAt != nil || r.MemBytes != 0 || r.VCPUs != 0 || r.Cores != 0 || r.Arch != nil || r.Hostname != nil {
		t.Fatalf("the new host kept the old machine's facts: heard %v mem %d vcpus %d cores %d arch %v hostname %v",
			r.LastHeartbeatAt, r.MemBytes, r.VCPUs, r.Cores, r.Arch, r.Hostname)
	}
	if r.Provider == nil || *r.Provider != "metal" {
		t.Fatalf("provider = %v, want metal", r.Provider)
	}
	if !r.CreatedAt.After(before.CreatedAt) {
		t.Fatalf("created_at %v is the old host's (%v)", r.CreatedAt, before.CreatedAt)
	}
	var features []string
	if err := h.pool.QueryRow(ctx, "select features from hosts where id = $1", id).Scan(&features); err != nil || len(features) != 0 {
		t.Fatalf("features = %v (%v), want none", features, err)
	}
	if r.State != "registering" || r.GuestCIDR == nil {
		t.Fatalf("state %s cidr %v: the reissue must keep the row's addresses and wait for the new machine", r.State, r.GuestCIDR)
	}
}

// An operator's --reissue of a host repose runs is not a new machine
// under an old name: its sku, region and history stay (I-1746).
func TestAnOperatorReissueKeepsTheFleetHostsFacts(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	tok, err := hostmgr.MintJoinToken(ctx, h.pool, "host-05", "azure", "Standard_D16s_v7", "eastus", false)
	if err != nil {
		t.Fatal(err)
	}
	client := hostdv1.NewHostServiceClient(h.dial(t, nil))
	resp, err := client.Register(ctx, &hostdv1.RegisterRequest{JoinToken: tok, Info: &hostdv1.HostInfo{MemBytes: 64 << 30, Vcpus: 16, Cores: 8}})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(resp.HostId)
	if _, err := h.pool.Exec(ctx, "update hosts set state = 'retired' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := hostmgr.MintJoinToken(ctx, h.pool, "host-05", "azure", "", "", true); err != nil {
		t.Fatal(err)
	}
	r, err := store.GetHost(ctx, h.pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if r.SKU == nil || *r.SKU != "Standard_D16s_v7" || r.Region == nil || *r.Region != "eastus" || r.MemBytes != 64<<30 {
		t.Fatalf("an operator reissue changed the fleet host: sku %v region %v mem %d", r.SKU, r.Region, r.MemBytes)
	}
}
