package hostmgr_test

import (
	"context"
	"crypto/tls"
	"testing"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/store"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func strPtrVal(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// TestRegisterRotateHelloPersistHostFacts verifies that provider, region, sku,
// and cpu_model persist on Register, Rotate, and Hello, while empty values
// preserve operator-supplied columns and owned Mac hosts keep provider="mac"
// (DECISIONS I-1746, I-2592, I-2596).
func TestRegisterRotateHelloPersistHostFacts(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	client := hostdv1.NewHostServiceClient(h.dial(t, nil))

	// 1. Fleet host registers with IMDS-free AWS facts.
	tok, err := hostmgr.MintJoinToken(ctx, h.pool, "aws-host-01", "azure", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	regResp, err := client.Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: tok,
		Info: &hostdv1.HostInfo{
			Hostname: "aws-host-01",
			MemBytes: 128 << 30,
			Vcpus:    32,
			Cores:    16,
			Arch:     "x86_64",
			Os:       "linux",
			Provider: "aws",
			Region:   "us-east-1",
			Sku:      "m8i.8xlarge",
			CpuModel: "Intel(R) Xeon(R) Platinum 8488C",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(regResp.HostId)
	row, err := store.GetHost(ctx, h.pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row.Provider) != "aws" || strPtrVal(row.Region) != "us-east-1" || strPtrVal(row.SKU) != "m8i.8xlarge" || strPtrVal(row.CPUModel) != "Intel(R) Xeon(R) Platinum 8488C" {
		t.Fatalf("after Register: provider=%q region=%q sku=%q cpu=%q",
			strPtrVal(row.Provider), strPtrVal(row.Region), strPtrVal(row.SKU), strPtrVal(row.CPUModel))
	}

	// 2. Empty Hello from an older hostd preserves all recorded facts.
	hello(t, h, regResp, &hostdv1.Hello{})
	waitFor(t, "empty Hello accepted", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.hello >= 1
	})
	row, err = store.GetHost(ctx, h.pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row.Provider) != "aws" || strPtrVal(row.Region) != "us-east-1" || strPtrVal(row.SKU) != "m8i.8xlarge" || strPtrVal(row.CPUModel) != "Intel(R) Xeon(R) Platinum 8488C" {
		t.Fatalf("after empty Hello: provider=%q region=%q sku=%q cpu=%q",
			strPtrVal(row.Provider), strPtrVal(row.Region), strPtrVal(row.SKU), strPtrVal(row.CPUModel))
	}

	// 3. Hello with non-empty updated facts updates them while keeping omitted
	// columns intact.
	hello(t, h, regResp, &hostdv1.Hello{
		Sku:      "r8i.4xlarge",
		CpuModel: "Intel(R) Xeon(R) Platinum 8488C Rev2",
	})
	waitFor(t, "Hello updated sku and cpu_model", func() bool {
		r, err := store.GetHost(ctx, h.pool, id)
		return err == nil && strPtrVal(r.SKU) == "r8i.4xlarge" && strPtrVal(r.CPUModel) == "Intel(R) Xeon(R) Platinum 8488C Rev2"
	})
	row, err = store.GetHost(ctx, h.pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row.Provider) != "aws" || strPtrVal(row.Region) != "us-east-1" {
		t.Fatalf("Hello cleared omitted provider/region: provider=%q region=%q", strPtrVal(row.Provider), strPtrVal(row.Region))
	}

	// 4. Operator-supplied values survive empty host facts on Register.
	tok2, err := hostmgr.MintJoinToken(ctx, h.pool, "azure-host-03", "azure", "Standard_D16s_v7", "eastus", false)
	if err != nil {
		t.Fatal(err)
	}
	reg2, err := client.Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: tok2,
		Info: &hostdv1.HostInfo{
			Hostname: "azure-host-03",
			MemBytes: 64 << 30,
			Vcpus:    16,
			Cores:    8,
			Os:       "linux",
			CpuModel: "AMD EPYC 9V45 96-Core Processor",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	row2, err := store.GetHost(ctx, h.pool, uuid.MustParse(reg2.HostId))
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row2.Provider) != "azure" || strPtrVal(row2.Region) != "eastus" || strPtrVal(row2.SKU) != "Standard_D16s_v7" || strPtrVal(row2.CPUModel) != "AMD EPYC 9V45 96-Core Processor" {
		t.Fatalf("operator-supplied facts overwritten: provider=%q region=%q sku=%q cpu=%q",
			strPtrVal(row2.Provider), strPtrVal(row2.Region), strPtrVal(row2.SKU), strPtrVal(row2.CPUModel))
	}

	// 5. Owned Mac host keeps provider="mac" even if a Linux VM inside it
	// reports provider="metal" (I-1746).
	owner := ownerFor(t, h, "macowner")
	tok3, _ := mintOwned(t, h, owner, "mini-1", "mac", false)
	reg3, err := client.Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: tok3,
		Info: &hostdv1.HostInfo{
			Hostname: "mini-1",
			Os:       "linux",
			Provider: "metal",
			CpuModel: "Apple M4",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	row3, err := store.GetHost(ctx, h.pool, uuid.MustParse(reg3.HostId))
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row3.Provider) != "mac" || strPtrVal(row3.CPUModel) != "Apple M4" {
		t.Fatalf("owned mac host: provider=%q cpu=%q, want mac / Apple M4", strPtrVal(row3.Provider), strPtrVal(row3.CPUModel))
	}

	// 6. Fleet host minted with a specific bare-metal provider (e.g. latitude)
	// is not downgraded to generic "metal" if hostd runs without --provider.
	tok4, err := hostmgr.MintJoinToken(ctx, h.pool, "lat-host-01", "latitude", "", "ashburn-1", false)
	if err != nil {
		t.Fatal(err)
	}
	reg4, err := client.Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: tok4,
		Info: &hostdv1.HostInfo{
			Hostname: "lat-host-01",
			Os:       "linux",
			Provider: "metal",
			Sku:      "Dell Inc. PowerEdge R650",
			CpuModel: "AMD EPYC 9354P",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	row4, err := store.GetHost(ctx, h.pool, uuid.MustParse(reg4.HostId))
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row4.Provider) != "latitude" || strPtrVal(row4.Region) != "ashburn-1" || strPtrVal(row4.SKU) != "Dell Inc. PowerEdge R650" {
		t.Fatalf("latitude fleet host downgraded: provider=%q region=%q sku=%q",
			strPtrVal(row4.Provider), strPtrVal(row4.Region), strPtrVal(row4.SKU))
	}
}

// TestRotateReturnsEdgeEndpointAndPubkey verifies BF-2 (DECISIONS I-2596):
// hostmgr.Rotate returns resp.Edge populated from current edge settings with
// resp.WgPrivateKey empty and persists updated HostInfo facts.
func TestRotateReturnsEdgeEndpointAndPubkey(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	if err := store.SetSetting(ctx, h.pool, hostmgr.SettingEdgeWGPubkey, "old-edge-pubkey"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, h.pool, hostmgr.SettingEdgeWGEndpoint, "203.0.113.10:51820"); err != nil {
		t.Fatal(err)
	}

	tok, err := hostmgr.MintJoinToken(ctx, h.pool, "aws-host-02", "aws", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	unauth := hostdv1.NewHostServiceClient(h.dial(t, nil))
	regResp, err := unauth.Register(ctx, &hostdv1.RegisterRequest{
		JoinToken: tok,
		Info: &hostdv1.HostInfo{
			Hostname: "aws-host-02",
			MemBytes: 128 << 30,
			Vcpus:    32,
			Cores:    16,
			Arch:     "x86_64",
			Os:       "linux",
			Provider: "aws",
			Region:   "us-east-1",
			Sku:      "m8i.8xlarge",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if regResp.Edge == nil || regResp.Edge.Endpoint != "203.0.113.10:51820" || regResp.WgPrivateKey == "" {
		t.Fatalf("Register edge=%+v wgPriv=%q", regResp.Edge, regResp.WgPrivateKey)
	}

	// Update edge settings before Rotate (e.g. cutover to hostname endpoint).
	if err := store.SetSetting(ctx, h.pool, hostmgr.SettingEdgeWGPubkey, "new-edge-pubkey"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, h.pool, hostmgr.SettingEdgeWGEndpoint, "ssh.repose.run:51820"); err != nil {
		t.Fatal(err)
	}

	cert, err := tls.X509KeyPair(regResp.ClientCert, regResp.ClientKey)
	if err != nil {
		t.Fatal(err)
	}
	authed := hostdv1.NewHostServiceClient(h.dial(t, &cert))
	rotResp, err := authed.Rotate(ctx, &hostdv1.RegisterRequest{
		Info: &hostdv1.HostInfo{
			Provider: "aws",
			Region:   "us-east-1",
			Sku:      "m8i.8xlarge",
			CpuModel: "Intel(R) Xeon(R) Platinum 8488C",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rotResp.WgPrivateKey != "" {
		t.Fatalf("Rotate must leave WgPrivateKey empty, got %q", rotResp.WgPrivateKey)
	}
	if rotResp.Edge == nil {
		t.Fatal("Rotate returned nil Edge")
	}
	if rotResp.Edge.Endpoint != "ssh.repose.run:51820" || rotResp.Edge.PublicKey != "new-edge-pubkey" {
		t.Fatalf("Rotate Edge = %+v, want ssh.repose.run:51820 / new-edge-pubkey", rotResp.Edge)
	}
	if rotResp.Edge.Address != regResp.Edge.Address {
		t.Fatalf("Rotate Edge.Address = %q, want %q", rotResp.Edge.Address, regResp.Edge.Address)
	}
	if len(rotResp.Edge.AllowedIps) != 1 || rotResp.Edge.AllowedIps[0] != "10.255.0.0/16" {
		t.Fatalf("Rotate Edge.AllowedIps = %v", rotResp.Edge.AllowedIps)
	}

	row, err := store.GetHost(ctx, h.pool, uuid.MustParse(regResp.HostId))
	if err != nil {
		t.Fatal(err)
	}
	if strPtrVal(row.CPUModel) != "Intel(R) Xeon(R) Platinum 8488C" {
		t.Fatalf("Rotate did not persist cpu_model: got %q", strPtrVal(row.CPUModel))
	}
}
