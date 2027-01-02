package httpapi_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

func TestLocalEdgeHTTPAPI(t *testing.T) {
	e := newEnv(t)
	aliceTok := e.signIn(t, "sub-alice-le", "alice")
	aliceID := e.exempt(t, "sub-alice-le")
	bobTok := e.signIn(t, "sub-bob-le", "bob")
	bobID := e.exempt(t, "sub-bob-le")

	// Add an owned host for Alice, mark it ready with private LAN + VPN addrs.
	r := e.do(t, aliceTok, "POST", "/hosts", map[string]any{"name": "mac-mini", "provider": "mac"})
	if r.status != 201 {
		t.Fatalf("POST /hosts: %d %s", r.status, r.raw)
	}
	hostID, _ := r.body["id"].(string)
	if _, err := e.h.Pool.Exec(e.h.Ctx, `
		update hosts
		set state = 'ready',
		    mem_bytes = 24000000000,
		    vcpus = 10,
		    cores = 10,
		    arch = 'aarch64',
		    local_addrs = array['192.168.1.42:22220', '100.64.0.9:22220'],
		    last_heartbeat_at = now()
		where id = $1`, hostID); err != nil {
		t.Fatal(err)
	}

	// Also mark the test fleet host with local_addrs to verify fleet hosts NEVER leak local_addrs.
	if _, err := e.h.Pool.Exec(e.h.Ctx, `
		update hosts set local_addrs = array['10.0.0.5:22220']
		where owner_account_id is null`); err != nil {
		t.Fatal(err)
	}

	// 1. GET /hosts returns local_addrs for Alice's owned host.
	r = e.do(t, aliceTok, "GET", "/hosts", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("GET /hosts: %d %s", r.status, r.raw)
	}
	row := r.list[0].(map[string]any)
	addrs, _ := row["local_addrs"].([]any)
	if len(addrs) != 2 || addrs[0] != "192.168.1.42:22220" || addrs[1] != "100.64.0.9:22220" {
		t.Fatalf("GET /hosts local_addrs = %v", row["local_addrs"])
	}

	// Create a project placed on Alice's owned host directly in DB so we don't depend on hostd stream.
	projID := uuid.NewString()
	if _, err := e.h.Pool.Exec(e.h.Ctx, `
		insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
		values ($1, $2, 'todo-app', 'todo-app', 'small', 'running', $3, 10737418240)`, projID, aliceID, hostID); err != nil {
		t.Fatal(err)
	}

	// 2. GET /projects and GET /projects/:id carry local_addrs for owned-host projects.
	r = e.do(t, aliceTok, "GET", "/projects/"+projID, nil)
	if r.status != 200 {
		t.Fatalf("GET /projects/:id: %d %s", r.status, r.raw)
	}
	pAddrs, _ := r.body["local_addrs"].([]any)
	if len(pAddrs) != 2 || pAddrs[0] != "192.168.1.42:22220" {
		t.Fatalf("GET /projects/:id local_addrs = %v", r.body["local_addrs"])
	}

	r = e.do(t, aliceTok, "GET", "/projects", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("GET /projects: %d %s", r.status, r.raw)
	}
	lpAddrs, _ := r.list[0].(map[string]any)["local_addrs"].([]any)
	if len(lpAddrs) != 2 || lpAddrs[0] != "192.168.1.42:22220" {
		t.Fatalf("GET /projects local_addrs = %v", r.list[0])
	}

	// 3. POST /certs returns local_hosts for Alice (only her owned host) and empty for Bob.
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}

	r = e.do(t, aliceTok, "POST", "/certs", map[string]any{
		"public_key":  string(sshMarshal(sshPub)),
		"project_ids": []string{projID},
	})
	if r.status != 200 {
		t.Fatalf("Alice POST /certs: %d %s", r.status, r.raw)
	}
	lh, _ := r.body["local_hosts"].(map[string]any)
	if len(lh) != 1 {
		t.Fatalf("Alice local_hosts = %v, want 1 entry", lh)
	}
	entry, _ := lh[hostID].([]any)
	if len(entry) != 2 || entry[0] != "192.168.1.42:22220" {
		t.Fatalf("Alice local_hosts[%s] = %v", hostID, entry)
	}

	// Bob has a project on the fleet host (even though fleet host has local_addrs in DB);
	// neither GET /projects nor POST /certs may expose fleet or Alice's local_addrs.
	var fleetHostID string
	if err := e.h.Pool.QueryRow(e.h.Ctx, `select id from hosts where owner_account_id is null limit 1`).Scan(&fleetHostID); err != nil {
		t.Fatal(err)
	}
	bobProjID := uuid.NewString()
	if _, err := e.h.Pool.Exec(e.h.Ctx, `
		insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
		values ($1, $2, 'fleet-app', 'fleet-app', 'small', 'running', $3, 10737418240)`, bobProjID, bobID, fleetHostID); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, bobTok, "GET", "/projects/"+bobProjID, nil)
	if r.status != 200 {
		t.Fatalf("Bob GET /projects/:id: %d %s", r.status, r.raw)
	}
	if _, ok := r.body["local_addrs"]; ok {
		t.Fatalf("fleet project leaked local_addrs: %v", r.body["local_addrs"])
	}
	r = e.do(t, bobTok, "POST", "/certs", map[string]any{
		"public_key":  string(sshMarshal(sshPub)),
		"project_ids": []string{bobProjID},
	})
	if r.status != 200 {
		t.Fatalf("Bob POST /certs: %d %s", r.status, r.raw)
	}
	if bobLH, ok := r.body["local_hosts"]; ok && bobLH != nil {
		t.Fatalf("Bob local_hosts leaked: %v", bobLH)
	}
}
