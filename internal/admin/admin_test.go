package admin_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
	"golang.org/x/crypto/ssh"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

func run(t *testing.T, e *admin.Env, args ...string) (string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	e.Stdout, e.Stderr = &out, &errb
	err := admin.Run(context.Background(), e, args)
	return out.String() + errb.String(), err
}

// Every subcommand named in DECISIONS I-9 and the runbook exists and
// does its work against the database; ops-backed commands complete
// through the harness's engine and fake host.
func TestAdminSurface(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	ctx := h.Ctx
	// db
	out, err := run(t, e, "db", "status")
	if err != nil || !strings.Contains(out, "pending: []") {
		t.Fatalf("db status: %s %v", out, err)
	}
	if out, err := run(t, e, "db", "verify"); err != nil || !strings.Contains(out, "users") {
		t.Fatalf("db verify: %s %v", out, err)
	}
	if _, err := run(t, e, "db", "down", "1"); err != nil {
		t.Fatal(err)
	}
	// The newest migration is the one pending, whichever number another
	// workstream has reached.
	ms, err := db.Migrations()
	if err != nil || len(ms) == 0 {
		t.Fatalf("migrations: %v %v", ms, err)
	}
	if out, err := run(t, e, "db", "status"); err != nil || !strings.Contains(out, fmt.Sprintf("pending: [%d]", ms[len(ms)-1].Version)) {
		t.Fatalf("after down: %s %v", out, err)
	}
	if _, err := run(t, e, "db", "migrate"); err != nil {
		t.Fatal(err)
	}
	// ca
	if _, err := run(t, e, "ca", "init"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, e, "ca", "init"); err == nil {
		t.Fatal("second ca init should refuse")
	}
	// operator-cert --pubkey - reads the key from stdin, the shape
	// `docker exec -i` gives ops/dev/operator-cert.sh (I-177).
	opPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(opPub)
	if err != nil {
		t.Fatal(err)
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = pw.Write(ssh.MarshalAuthorizedKey(sshPub))
	_ = pw.Close()
	oldStdin := os.Stdin
	os.Stdin = pr
	out, err = run(t, e, "operator-cert", "--pubkey", "-", "--name", "conductor", "--ttl", "1h")
	os.Stdin = oldStdin
	if err != nil || !strings.HasPrefix(out, "ssh-ed25519-cert-v01@openssh.com ") {
		t.Fatalf("operator-cert from stdin: %q %v", out, err)
	}
	// hosts add mints a single-use token and refuses a second without --reissue once registered.
	out, err = run(t, e, "hosts", "add", "--name", "host-02", "--sku", "Standard_D16s_v7")
	if err != nil || len(strings.TrimSpace(strings.Split(out, "\n")[0])) < 40 {
		t.Fatalf("hosts add: %q %v", out, err)
	}
	if out, err := run(t, e, "hosts", "list"); err != nil || !strings.Contains(out, "host-02") || !strings.Contains(out, "host-01") {
		t.Fatalf("hosts list: %s %v", out, err)
	}
	if _, err := run(t, e, "hosts", "add", "--name", "host-01"); err == nil {
		t.Fatal("hosts add for a registered host without --reissue should refuse")
	}
	if _, err := run(t, e, "hosts", "add", "--name", "host-02", "--reissue"); err != nil {
		t.Fatalf("reissue: %v", err)
	}
	// users
	u := h.NewUser("zed")
	if out, err := run(t, e, "users", "list"); err != nil || !strings.Contains(out, "zed") {
		t.Fatalf("users list: %s %v", out, err)
	}
	if _, err := run(t, e, "users", "exempt", "zed"); err != nil {
		t.Fatal(err)
	}
	// --projects only raises the account cap (I-569).
	if _, err := run(t, e, "users", "limits", "zed", "--projects", "10"); err == nil {
		t.Fatal("--projects below the cap should refuse")
	}
	if out, err := run(t, e, "users", "limits", "zed", "--projects", "150", "--xl", "10"); err != nil || !strings.Contains(out, "zed: 150 projects, 10 xl") {
		t.Fatalf("limits: %s %v", out, err)
	}
	// rename: only while the user has no projects; the new handle must be
	// a valid handle (I-100).
	h.NewUser("user-abc123")
	if _, err := run(t, e, "users", "rename", "user-abc123", "Not Valid"); err == nil {
		t.Fatal("rename to an invalid handle should refuse")
	}
	if out, err := run(t, e, "users", "rename", "user-abc123", "octocat"); err != nil || !strings.Contains(out, "is now octocat") {
		t.Fatalf("rename: %s %v", out, err)
	}
	if out, err := run(t, e, "users", "show", "octocat"); err != nil || !strings.Contains(out, "octocat") {
		t.Fatalf("show after rename: %s %v", out, err)
	}
	uu, _ := store.GetUser(ctx, h.Pool, u.ID)
	if uu.BillingStatus != "exempt" || uu.ProjectLimit != 150 || uu.XLLimit != 10 {
		t.Fatalf("user after admin: %+v", uu)
	}
	// projects driven through the engine
	p := h.CreateRunning(u, "zp")
	if out, err := run(t, e, "projects", "show", p.ID.String()); err != nil || !strings.Contains(out, "running") {
		t.Fatalf("projects show: %s %v", out, err)
	}
	if out, err := run(t, e, "projects", "list", "--host", "host-01"); err != nil || !strings.Contains(out, "zp") {
		t.Fatalf("projects list: %s %v", out, err)
	}
	if _, err := run(t, e, "projects", "snapshot", "zp"); err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if out, err := run(t, e, "exec", "zp", "--", "uptime"); err != nil || !strings.Contains(out, "fake") {
		t.Fatalf("exec: %s %v", out, err)
	}
	if out, err := run(t, e, "audit", "--action", "exec"); err != nil || !strings.Contains(out, "uptime") {
		t.Fatalf("audit: %s %v", out, err)
	}
	if _, err := run(t, e, "projects", "restart", "zp"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if h.Project(p.ID).State != "running" {
		t.Fatal("not running after restart")
	}
	if _, err := run(t, e, "projects", "stop", "zp", "--no-snapshot"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if _, err := run(t, e, "projects", "restore", "zp", "--latest"); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if h.Project(p.ID).State != "running" {
		t.Fatal("not running after restore")
	}
	if out, err := run(t, e, "ops", "list", "--project", "zp"); err != nil || !strings.Contains(out, "restore") {
		t.Fatalf("ops list: %s %v", out, err)
	}
	if _, err := run(t, e, "users", "rename", "zed", "zed2"); err == nil {
		t.Fatal("rename of a user with projects should refuse")
	}
	// destroy: the DELETE /projects op from the admin, for a row an owner
	// cannot or will not remove (I-100).
	p2 := h.CreateRunning(u, "zq")
	if out, err := run(t, e, "projects", "destroy", "zq"); err != nil || !strings.Contains(out, "destroy zq: done") {
		t.Fatalf("destroy: %s %v", out, err)
	}
	if st := h.Project(p2.ID).State; st != "destroyed" {
		t.Fatalf("state after destroy: %s", st)
	}
	// A destroyed project no longer pins the handle.
	u3 := h.NewUser("user-tmp3")
	p3 := h.CreateRunning(u3, "zr")
	if _, err := run(t, e, "projects", "destroy", p3.ID.String()); err != nil {
		t.Fatalf("destroy zr: %v", err)
	}
	if out, err := run(t, e, "users", "rename", "user-tmp3", "tmp3"); err != nil || !strings.Contains(out, "is now tmp3") {
		t.Fatalf("rename after destroy: %s %v", out, err)
	}
	if _, err := run(t, e, "users", "suspend", "zed", "--reason", "abuse"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	h.WaitFor("project stopped after suspend", func() bool { return h.Project(p.ID).State == "stopped" })
	if _, err := run(t, e, "users", "unsuspend", "zed"); err != nil {
		t.Fatal(err)
	}
	// base
	// A short sha is refused before anything is written (I-173); a full
	// one the repository has on main is published.
	if out, err := run(t, e, "base", "publish", "--rev", "abc123", "--changelog", "first", "--version", "2026.09.20"); err == nil || !strings.Contains(err.Error(), "not a full commit sha") {
		t.Fatalf("short rev: %s %v", out, err)
	}
	fullRev := strings.Repeat("ab", 20)
	var checked string
	e.RevCheck = func(_ context.Context, repo, branch, sha string) error {
		checked = repo + " " + branch + " " + sha
		return nil
	}
	if _, err := run(t, e, "base", "publish", "--rev", fullRev, "--changelog", "first", "--version", "2026.09.20"); err != nil {
		t.Fatal(err)
	}
	if checked != admin.DefaultBaseRepo+" main "+fullRev {
		t.Fatalf("checked %q", checked)
	}
	if out, err := run(t, e, "base", "list"); err != nil || !strings.Contains(out, "2026.09.20") {
		t.Fatalf("base list: %s %v", out, err)
	}
	if out, err := run(t, e, "base", "status", "2026.09.20"); err != nil || !strings.Contains(out, "zp") || strings.Contains(out, "0x") {
		t.Fatalf("base status (the BASE column printed a pointer on host-01): %s %v", out, err)
	}
	// Without --version a publish is named for the UTC date; a second one
	// the same day takes date.1, then date.2 (the bare date collided on the
	// primary key, 2026-09-23).
	day := time.Now().UTC().Format("2006.01.02")
	for _, want := range []string{day, day + ".1", day + ".2"} {
		if out, err := run(t, e, "base", "publish", "--rev", fullRev, "--changelog", "same day"); err != nil || !strings.Contains(out, "base "+want+" ") {
			t.Fatalf("same-day publish, want %s: %s %v", want, out, err)
		}
	}
	// projects create (I-113): a synthetic exempt user gets a project and
	// a create op the engine drives; the slug follows the api's rule.
	if _, err := run(t, e, "projects", "create", "--user", "repose-m3", "--name", "Iso_A", "--host", "host-01"); err == nil {
		t.Fatal("projects create for an unknown user without --create-user should refuse")
	}
	out, err = run(t, e, "projects", "create", "--user", "repose-m3", "--create-user", "--name", "Iso_A", "--class", "small", "--host", "host-01", "--wait")
	if err != nil || !strings.Contains(out, "user repose-m3 created") || !strings.Contains(out, "\nrunning") {
		t.Fatalf("projects create: %s %v", out, err)
	}
	var createdSlug, createdState, createdBilling string
	if err := h.Pool.QueryRow(ctx, "select p.slug, p.state, u.billing_status from projects p join users u on u.id = p.user_id where u.handle = 'repose-m3'").Scan(&createdSlug, &createdState, &createdBilling); err != nil {
		t.Fatal(err)
	}
	if createdSlug != "iso-a" || createdState != "running" || createdBilling != "exempt" {
		t.Fatalf("created project: slug %q state %q billing %q", createdSlug, createdState, createdBilling)
	}
	if out, err := run(t, e, "audit", "--action", "project_create"); err != nil || !strings.Contains(out, "project_create") {
		t.Fatalf("audit project_create: %s %v", out, err)
	}
	if _, err := run(t, e, "projects", "create", "--user", "repose-m3", "--name", "bad class", "--class", "huge"); err == nil {
		t.Fatal("projects create with a bad class should refuse")
	}
	// projects destroy is the counterpart: the destroy op runs and the row
	// keeps its destroyed_at (no delete of projects rows, db-schema.md).
	if _, err := run(t, e, "projects", "destroy", "iso-a"); err != nil {
		t.Fatalf("projects destroy: %v", err)
	}
	var destroyedState string
	var destroyedAt *time.Time
	if err := h.Pool.QueryRow(ctx, "select state, destroyed_at from projects where slug = 'iso-a'").Scan(&destroyedState, &destroyedAt); err != nil {
		t.Fatal(err)
	}
	if destroyedAt == nil || destroyedState != "destroyed" {
		t.Fatalf("after destroy: state %q destroyed_at %v", destroyedState, destroyedAt)
	}
	// A destroyed row is history: restoring or starting it in place ran a
	// guest nothing listed and whose snapshots expired (found live on
	// 2026-09-23). The id still resolves, so the refusal must be explicit.
	var isoID string
	if err := h.Pool.QueryRow(ctx, "select id::text from projects where slug = 'iso-a'").Scan(&isoID); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range [][]string{{"projects", "restore", isoID, "--latest"}, {"projects", "start", isoID}} {
		if _, err := run(t, e, cmd...); err == nil || !strings.Contains(err.Error(), "repose restore iso-a") {
			t.Fatalf("%v on a destroyed project: err %v, want a refusal naming `repose restore iso-a`", cmd, err)
		}
	}
	// smoke: create, snapshot, stop, start, destroy on host-01
	if out, err := run(t, e, "hosts", "smoke", "host-01"); err != nil || !strings.Contains(out, "destroy   ok") {
		t.Fatalf("smoke: %s %v", out, err)
	}
	var smokeDestroys int
	_ = h.Pool.QueryRow(ctx, `select count(*) from audit_log where action = 'project_destroy'
		and actor = 'admin:test' and detail->>'reason' = 'host_smoke' and detail ? 'op_id'`).Scan(&smokeDestroys)
	if smokeDestroys != 1 {
		t.Fatalf("smoke destroy audit rows: %d, want 1", smokeDestroys)
	}
	// drain, reconcile, retire refusing while projects remain, mark-lost
	if _, err := run(t, e, "hosts", "drain", "host-01"); err != nil {
		t.Fatalf("drain: %v", err)
	}
	h.WaitFor("host draining", func() bool {
		hr, _ := store.GetHost(ctx, h.Pool, h.HostID)
		return hr != nil && hr.Draining
	})
	if out, err := run(t, e, "hosts", "reconcile", "host-01"); err != nil || !strings.Contains(out, "zp") {
		t.Fatalf("reconcile: %s %v", out, err)
	}
	if _, err := run(t, e, "hosts", "retire", "host-01"); err == nil {
		t.Fatal("retire with projects should refuse")
	}
	if out, err := run(t, e, "hosts", "undrain", "host-01"); err != nil || !strings.Contains(out, "hostd") {
		t.Fatalf("undrain: %s %v", out, err)
	}
	// secrets rewrap and certs revoke
	if _, err := run(t, e, "secrets", "rewrap"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, e, "certs", "revoke", "--user", "zed"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, e, "billing", "rollup"); err != nil || !strings.Contains(out, "rolled up") {
		t.Fatalf("rollup: %s %v", out, err)
	}
	if _, err := run(t, e, "edge", "init", "--endpoint", "1.2.3.4:51820", "--pubkey", "abc="); err != nil {
		t.Fatal(err)
	}
	// ca show prints the public halves only; sign-server issues a leaf the
	// CA certificate verifies, with IP names as IP SANs.
	if out, err := run(t, e, "ca", "show"); err != nil || !strings.Contains(out, "-----BEGIN CERTIFICATE-----") || strings.Contains(out, "PRIVATE KEY") || !strings.Contains(out, "# user ca: ssh-ed25519") {
		t.Fatalf("ca show: %q %v", out, err)
	}
	if out, err := run(t, e, "ca", "sign-server", "--name", "10.255.0.1,edge.internal"); err != nil || !strings.Contains(out, "-----BEGIN CERTIFICATE-----") || !strings.Contains(out, "PRIVATE KEY") {
		t.Fatalf("ca sign-server: %q %v", out, err)
	} else {
		leaf, _ := pem.Decode([]byte(out))
		cert, err := x509.ParseCertificate(leaf.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if len(cert.IPAddresses) != 1 || cert.IPAddresses[0].String() != "10.255.0.1" || len(cert.DNSNames) != 1 {
			t.Fatalf("sign-server SANs: ip %v dns %v", cert.IPAddresses, cert.DNSNames)
		}
		show, _ := run(t, e, "ca", "show")
		caBlock, _ := pem.Decode([]byte(show[strings.Index(show, "-----BEGIN"):]))
		caCert, err := x509.ParseCertificate(caBlock.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if err := cert.CheckSignatureFrom(caCert); err != nil {
			t.Fatalf("leaf not signed by the shown CA: %v", err)
		}
	}
	if _, err := run(t, e, "ca", "sign-server"); err == nil {
		t.Fatal("sign-server without --name should refuse")
	}
	// --csr signs a request made elsewhere and prints the certificate alone:
	// the private key never travels (the edge's gateway key, I-92).
	csrKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	csrDER, _ := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, csrKey)
	csrFile := filepath.Join(t.TempDir(), "gateway.csr")
	if err := os.WriteFile(csrFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"ca", "sign-client", "--name", "gateway", "--csr", csrFile}, {"ca", "sign-server", "--name", "10.255.0.1", "--csr", csrFile}} {
		out, err := run(t, e, args...)
		if err != nil || !strings.Contains(out, "-----BEGIN CERTIFICATE-----") || strings.Contains(out, "PRIVATE KEY") {
			t.Fatalf("%v: %q %v", args, out, err)
		}
		blk, _ := pem.Decode([]byte(out[strings.Index(out, "-----BEGIN"):]))
		crt, err := x509.ParseCertificate(blk.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if !csrKey.PublicKey.Equal(crt.PublicKey) {
			t.Fatalf("%v: certificate is not for the request's key", args)
		}
	}
	if v, _ := store.Setting(ctx, h.Pool, "edge_wg_endpoint"); v != "1.2.3.4:51820" {
		t.Fatalf("edge setting %q", v)
	}
	// edge loki: prints, records, refuses a URL with no scheme, clears
	// (DECISIONS I-95). Every host's Fluent Bit output address, so a typo
	// here is a fleet that ships nowhere.
	if out, err := run(t, e, "edge", "loki"); err != nil || !strings.Contains(out, "no Loki recorded") {
		t.Fatalf("edge loki (empty): %q %v", out, err)
	}
	if _, err := run(t, e, "edge", "loki", "10.255.0.3:3100"); err == nil {
		t.Fatal("edge loki should refuse a URL with no scheme")
	}
	if out, err := run(t, e, "edge", "loki", "http://10.255.0.3:3100"); err != nil || !strings.Contains(out, "Loki recorded") {
		t.Fatalf("edge loki: %q %v", out, err)
	}
	if v, _ := store.Setting(ctx, h.Pool, hostmgr.SettingLokiURL); v != "http://10.255.0.3:3100" {
		t.Fatalf("loki setting %q", v)
	}
	if out, err := run(t, e, "edge", "loki"); err != nil || !strings.Contains(out, "http://10.255.0.3:3100") {
		t.Fatalf("edge loki (show): %q %v", out, err)
	}
	// The last heartbeat's count, which a lost host never sends again.
	if _, err := h.Pool.Exec(ctx, "update hosts set running_guests = 1 where name = 'host-02'"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, e, "hosts", "mark-lost", "host-02"); err != nil {
		t.Fatal(err)
	}
	// A lost host keeps no certificate serial the api would admit, and
	// rotate-cert refuses it (I-432); it runs nothing (ENG-132, I-1952).
	if lost, err := store.GetHostByName(ctx, h.Pool, "host-02"); err != nil || lost.CertSerial != nil || lost.PrevCertSerial != nil || lost.RunningGuests != 0 {
		t.Fatalf("host-02 after mark-lost: %+v %v", lost, err)
	}
	if _, err := run(t, e, "hosts", "rotate-cert", "host-02"); err == nil || !strings.Contains(err.Error(), "--reissue") {
		t.Fatalf("rotate-cert on a lost host: %v", err)
	}
	if _, err := run(t, e, "nope"); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("unknown command: %v", err)
	}
	var audits int
	_ = h.Pool.QueryRow(ctx, "select count(*) from audit_log where actor = 'admin:test'").Scan(&audits)
	if audits < 15 {
		t.Fatalf("admin actions audited: %d", audits)
	}
}

// A move gives the project back in the state it was in. The move path
// read p.State to decide whether to stop-and-snapshot and then passed
// start=true regardless, so moving a stopped project started it: on
// 2026-11-02 migrating host-01's sixteen stopped projects left nine
// guests running. On a billing-exempt account that is noise; on a paying
// one it bills hours nobody asked for and can breach the plan's
// running-memory cap, since a host migration moves every project at once
// (DECISIONS I-964).
func TestMoveKeepsAStoppedProjectStopped(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	u := h.NewUser("mover")
	p := h.CreateRunning(u, "stays-stopped")
	pid := p.ID

	if _, err := run(t, e, "projects", "stop", pid.String()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	h.WaitIdle(pid)
	// The second host joins only once the project is settled: connecting
	// it earlier lets placement put the project there and leaves nowhere
	// to move it to.
	h.AddHost(t, "host-02", fakehostd.Options{})
	if got := h.Project(pid).State; got != "stopped" {
		t.Fatalf("precondition: state %q, want stopped", got)
	}

	if _, err := run(t, e, "projects", "move", pid.String(), "--to", "host-02"); err != nil {
		t.Fatalf("move: %v", err)
	}
	h.WaitIdle(pid)

	if got := h.Project(pid).State; got != "stopped" {
		t.Errorf("after a move of a STOPPED project: state %q, want stopped -- the move started it", got)
	}
	// A stopped machine comes back stopped on a host the user never
	// named, so there is nothing for them to be told (DECISIONS I-964).
	n, err := store.CountEvents(h.Ctx, h.Pool, pid, "host_moved")
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("host_moved notifications: %d, want 0 for a stopped project", n)
	}
}

// TestFindHostResolvesAnOwnedHostByName is ENG-121: host names are unique
// per owner since migration 0048, so an owned host's name did not resolve
// and `hosts mark-lost mac-rig2` answered "no host" while the account it
// belonged to was wedged. A bare name finds the one live owned host of
// that name; HANDLE/NAME picks the owner's; a name two accounts use is
// refused with both ways to say it.
func TestFindHostResolvesAnOwnedHostByName(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	ctx := h.Ctx
	ann, bob := h.NewUser("ann"), h.NewUser("bob")
	mk := func(owner uuid.UUID, name string) uuid.UUID {
		id := store.NewID()
		if _, err := h.Pool.Exec(ctx, "insert into hosts (id, name, provider, state, owner_account_id) values ($1, $2, 'mac', 'unreachable', $3)", id, name, owner); err != nil {
			t.Fatal(err)
		}
		return id
	}
	rig := mk(ann.ID, "mac-rig2")
	if out, err := run(t, e, "hosts", "mark-lost", "mac-rig2"); err != nil {
		t.Fatalf("mark-lost by an owned host's name: %s %v", out, err)
	}
	var state string
	if err := h.Pool.QueryRow(ctx, "select state from hosts where id = $1", rig).Scan(&state); err != nil || state != "lost" {
		t.Fatalf("mac-rig2 is %q %v, want lost", state, err)
	}
	mk(ann.ID, "studio")
	other := mk(bob.ID, "studio")
	out, err := run(t, e, "hosts", "drain", "studio")
	if err == nil || !strings.Contains(err.Error()+out, "ann/studio") || !strings.Contains(err.Error()+out, "bob/studio") {
		t.Fatalf("an ambiguous name: %q %v, want a refusal naming ann/studio and bob/studio", out, err)
	}
	if out, err := run(t, e, "hosts", "drain", "bob/studio"); err != nil {
		t.Fatalf("drain bob/studio: %s %v", out, err)
	}
	var draining bool
	if err := h.Pool.QueryRow(ctx, "select draining from hosts where id = $1", other).Scan(&draining); err != nil || !draining {
		t.Fatalf("bob's studio draining %v %v", draining, err)
	}
}

func TestHostsMarkLostPreservesBYOSnapshots(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	ctx := h.Ctx
	u := h.NewUser("byo-admin-u")

	storeID := store.NewID()
	if _, err := h.Pool.Exec(ctx, `insert into snapshot_stores (id, account_id, bucket, region, access_key_ciphertext, secret_key_ciphertext, wrapped_dek, dek_version, access_key_hint)
		values ($1, $2, 'adm-bkt', 'us-east-1', '\x01', '\x02', '\x03', 'v1', '...ABCD')`, storeID, u.ID); err != nil {
		t.Fatal(err)
	}
	hostID := store.NewID()
	if _, err := h.Pool.Exec(ctx, "insert into hosts (id, name, provider, state, owner_account_id, snapshot_store_id) values ($1, 'mac-byo-lost', 'mac', 'unreachable', $2, $3)",
		hostID, u.ID, storeID); err != nil {
		t.Fatal(err)
	}
	pid := store.NewID()
	if _, err := h.Pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id) values ($1, $2, 'proj-lost', 'proj-lost', 'small', 'running', 10737418240, $3)",
		pid, u.ID, hostID); err != nil {
		t.Fatal(err)
	}
	localSnapID := store.NewID()
	byoSnapID := store.NewID()
	if _, err := h.Pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at, snapshot_store_id, storage_backend) values
		($1, $3, $4, 'u/p/local-lost.img.zst', 100, 'manual', now(), null, null),
		($2, $3, $4, 'u/p/byo-lost.img.zst', 100, 'manual', now(), $5, 'byo_s3')`,
		localSnapID, byoSnapID, pid, hostID, storeID); err != nil {
		t.Fatal(err)
	}

	out, err := run(t, e, "hosts", "mark-lost", "mac-byo-lost")
	if err != nil {
		t.Fatalf("hosts mark-lost: %s %v", out, err)
	}
	if !strings.Contains(out, "restore with:") {
		t.Fatalf("expected mark-lost output to recognize surviving BYO snapshot, got: %s", out)
	}
	var localGone, byoGone *string
	if err := h.Pool.QueryRow(ctx, "select gone_with_host from snapshots where id = $1", localSnapID).Scan(&localGone); err != nil || localGone == nil || *localGone != "mac-byo-lost" {
		t.Fatalf("local snapshot gone_with_host = %v %v, want mac-byo-lost", localGone, err)
	}
	if err := h.Pool.QueryRow(ctx, "select gone_with_host from snapshots where id = $1", byoSnapID).Scan(&byoGone); err != nil || byoGone != nil {
		t.Fatalf("BYO snapshot gone_with_host = %v %v, want nil", byoGone, err)
	}
}

// TestHostsAddForAnOwnerPrintsTheJoinBundle is ENG-35: a host added on an
// account's behalf joins the way the account's own `POST /hosts` makes it
// join, over the hub (I-1380), so the operator gets what `repose host add
// --join-file` takes: the join bundle with the token and the WireGuard
// place inside, not a bare token that command refuses.
func TestHostsAddForAnOwnerPrintsTheJoinBundle(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	h.NewUser("zed")
	// The deployment's edge, as `repose-admin edge init` records it.
	for k, v := range map[string]string{
		hostmgr.SettingEdgeWGPubkey:   "dyP2l2byrPpr9ehOwYga0Ya9/qkUChpSCR0vJVRa0f8=",
		hostmgr.SettingEdgeWGEndpoint: "edge.example:51820",
	} {
		if err := store.SetSetting(h.Ctx, h.Pool, k, v); err != nil {
			t.Fatal(err)
		}
	}
	var out, errb bytes.Buffer
	e.Stdout, e.Stderr = &out, &errb
	if err := admin.Run(context.Background(), e, []string{"hosts", "add", "--name", "mac-mini", "--owner", "zed"}); err != nil {
		t.Fatalf("hosts add --owner: %v (%s)", err, errb.String())
	}
	b, err := hostmgr.DecodeJoinBundle(strings.TrimSpace(out.String()))
	if err != nil || b.Token == "" || b.WG == nil {
		t.Fatalf("stdout %q is no join bundle with a hub place: %+v %v", out.String(), b, err)
	}
	if !strings.Contains(errb.String(), "repose host add --join-file") {
		t.Fatalf("stderr %q does not say what takes it", errb.String())
	}
}

// TestHostsAddForAnOwnerDefaultsToMetal is ENG-173's operator half: the
// flag's old default wrote "azure" on every host it made, an account's
// own Mac included (I-1746). A fleet host keeps azure.
func TestHostsAddForAnOwnerDefaultsToMetal(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	h.NewUser("zed")
	var out, errb bytes.Buffer
	e.Stdout, e.Stderr = &out, &errb
	provider := func(name string) string {
		t.Helper()
		var hst store.Host
		err := h.Pool.QueryRow(h.Ctx, "select provider from hosts where name = $1", name).Scan(&hst.Provider)
		if err != nil || hst.Provider == nil {
			t.Fatalf("host %s: %v", name, err)
		}
		return *hst.Provider
	}
	if err := admin.Run(context.Background(), e, []string{"hosts", "add", "--name", "box-a", "--owner", "zed"}); err != nil {
		t.Fatalf("hosts add --owner: %v (%s)", err, errb.String())
	}
	if got := provider("box-a"); got != "metal" {
		t.Fatalf("an own host was minted %q, want metal", got)
	}
	if err := admin.Run(context.Background(), e, []string{"hosts", "add", "--name", "host-07"}); err != nil {
		t.Fatalf("hosts add: %v (%s)", err, errb.String())
	}
	if got := provider("host-07"); got != "azure" {
		t.Fatalf("a fleet host was minted %q, want azure", got)
	}
	if err := admin.Run(context.Background(), e, []string{"hosts", "add", "--name", "box-b", "--owner", "zed", "--provider", "azure"}); !errors.Is(err, admin.ErrUsage) {
		t.Fatalf("an own host as azure: %v, want a usage error", err)
	}
}

// TestMarkLostFreesTheMachinesAddresses: a host rebuilt under its own name
// hands out its range from the first address, and a restore onto it failed
// on projects_guest_ip_live while another lost project still held one
// (DECISIONS I-2820).
func TestMarkLostFreesTheMachinesAddresses(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	u := h.NewUser("bea")
	host := store.NewID()
	if _, err := h.Pool.Exec(h.Ctx, "insert into hosts (id, name, provider, state) values ($1, 'fleet-9', 'aws', 'ready')", host); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(h.Ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id, guest_ip, vsock_cid) values ($1, $2, 'p', 'p', 'small', 'running', 1, $3, '10.64.0.2', 3)`, store.NewID(), u.ID, host); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, e, "hosts", "mark-lost", "fleet-9"); err != nil {
		t.Fatalf("mark-lost: %s %v", out, err)
	}
	var held int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from projects where guest_ip is not null or vsock_cid is not null").Scan(&held); err != nil || held != 0 {
		t.Fatalf("%d lost projects still hold an address (%v)", held, err)
	}
}

// TestMarkLostPromisesNoRestoreWithoutASnapshot is ENG-122's second half:
// mark-lost told the user "the platform will restore it from the latest
// snapshot" and the operator `projects restore --latest` for a project
// that had no snapshot to restore. Now each says the disk is gone when
// no snapshot survives the host, and a host the account owns takes the
// snapshots on its disk with it, as removing it does (I-1542).
func TestMarkLostPromisesNoRestoreWithoutASnapshot(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	ctx := h.Ctx
	ann := h.NewUser("ann")
	host := store.NewID()
	if _, err := h.Pool.Exec(ctx, "insert into hosts (id, name, provider, state, owner_account_id) values ($1, 'rig2', 'mac', 'unreachable', $2)", host, ann.ID); err != nil {
		t.Fatal(err)
	}
	mk := func(slug string) uuid.UUID {
		id := store.NewID()
		if _, err := h.Pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, host_id) values ($1, $2, $3, $3, 'large', 'running', 1, $4)`, id, ann.ID, slug, host); err != nil {
			t.Fatal(err)
		}
		return id
	}
	rig1, kept := mk("rig1"), mk("kept")
	if _, err := h.Pool.Exec(ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason, taken_at) values ($1, $2, $3, 'local:x', 1, 'manual', now())`, store.NewID(), kept, host); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, e, "hosts", "mark-lost", "rig2")
	if err != nil {
		t.Fatalf("mark-lost: %s %v", out, err)
	}
	// Both were on the host's disk only, its snapshots included.
	for _, slug := range []string{"rig1", "kept"} {
		if !strings.Contains(out, slug+" (") || !strings.Contains(out, "no snapshot survives the host; its disk is gone") {
			t.Fatalf("output %q for %s", out, slug)
		}
	}
	if strings.Contains(out, "--latest") {
		t.Fatalf("an operator line names a restore that cannot happen: %q", out)
	}
	var summary string
	if err := h.Pool.QueryRow(ctx, "select summary from events where project_id = $1 and kind = 'host_moved'", rig1).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(summary, "restore") || !strings.Contains(summary, "its disk is gone") {
		t.Fatalf("the user's event %q", summary)
	}
}
