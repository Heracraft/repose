package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostmgr"
	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/billing"
)

// The three routes of api.md "Hosts you own" (DECISIONS I-1366).
//
// Most tests run as a billing-exempt account, which is allowed
// billing.ExemptHosts whatever the plans say: that is how the owner adds
// their own Mac, and test hosts beside it, without selling themselves a
// plan (I-1582). Every plan includes hosts since I-1704
// (TestEveryPlanIncludesHosts). TestHostLimit holds the limit on both
// kinds of account.

// detailOf is the error envelope's detail object.
func detailOf(t *testing.T, r resp) map[string]any {
	t.Helper()
	d, _ := r.body["error"].(map[string]any)["detail"].(map[string]any)
	return d
}

// exempt makes the signed-in account billing-exempt and returns its id.
func (e *env) exempt(t *testing.T, sub string) string {
	t.Helper()
	var uid string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "update users set billing_status = 'exempt' where logto_sub = $1 returning id", sub).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	return uid
}

// TestHostAddListRemove is the whole loop a Mac mini owner walks: add,
// read it back, remove it.
func TestHostAddListRemove(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	e.exempt(t, "sub-mac")

	if r := e.do(t, tok, "GET", "/hosts", nil); r.status != 200 || len(r.list) != 0 {
		t.Fatalf("an account that owns nothing: %d %s, want an empty list", r.status, r.raw)
	}

	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	if r.body["name"] != "mac-mini" || r.body["state"] != "registering" {
		t.Fatalf("add answered %v, want mac-mini registering", r.body)
	}
	token, _ := r.body["join_token"].(string)
	if token == "" || r.body["join_token_expires_at"] == nil {
		t.Fatalf("add answered no join token: %s", r.raw)
	}
	// The install object is always there, and its command is empty until
	// an operator records a line: a client shows the token and the page
	// rather than a line nobody serves.
	install, ok := r.body["install"].(map[string]any)
	if !ok || install["command"] != "" || install["url"] != "https://repose.run/docs/own-hardware" {
		t.Fatalf("add answered install %v, want an empty command and the docs page", r.body["install"])
	}
	id, _ := r.body["id"].(string)

	// Only the hash is kept, and the token is never in a log line.
	var stored string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select coalesce(join_token_hash, '') from hosts where id = $1", id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "" || stored == token {
		t.Fatalf("join token stored as %q, want a hash that is not the token", stored)
	}
	if strings.Contains(e.logText(), token) {
		t.Fatal("the join token reached a log line")
	}

	// The list carries the host and never the token.
	r = e.do(t, tok, "GET", "/hosts", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("list: %d %s", r.status, r.raw)
	}
	row, _ := r.list[0].(map[string]any)
	if row["name"] != "mac-mini" || row["projects"] != float64(0) || row["running_projects"] != float64(0) {
		t.Fatalf("list row %v", row)
	}
	if _, ok := row["join_token"]; ok {
		t.Fatalf("the list carries the join token: %v", row)
	}
	if _, ok := row["last_heartbeat_at"]; ok {
		t.Fatalf("a host that never registered has a heartbeat: %v", row)
	}

	// Remove, then remove again: the second answers 204 so a client that
	// lost the first answer can ask again.
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 204 {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 204 {
		t.Fatalf("remove again: %d %s, want 204", r.status, r.raw)
	}
	// Retired, with its serials and its unused token cleared, so nothing
	// that machine holds registers it again (I-432).
	var state, serials string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select state, coalesce(cert_serial, '') || coalesce(join_token_hash, '') from hosts where id = $1", id).Scan(&state, &serials); err != nil {
		t.Fatal(err)
	}
	if state != "retired" || serials != "" {
		t.Fatalf("after remove: state %q, serials+token %q", state, serials)
	}
	// The row stays, so the list is empty but the history is not lost.
	if r := e.do(t, tok, "GET", "/hosts", nil); r.status != 200 || len(r.list) != 1 || r.list[0].(map[string]any)["state"] != "retired" {
		t.Fatalf("list after remove: %d %s", r.status, r.raw)
	}
	// And the slot is free again, under the same name: the row the api
	// kept for the history is the row that takes it, because the name is
	// unique per account whatever a host's state, and telling a user the
	// name of the machine they just removed is taken is a refusal they
	// cannot act on.
	r = e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r.status != 201 || r.body["name"] != "mac-mini" || r.body["state"] != "registering" {
		t.Fatalf("adding the removed host's name again: %d %s, want 201 registering", r.status, r.raw)
	}
	if r.body["id"] != id {
		t.Fatalf("the name came back on a new row %v, want the row it kept (%s)", r.body["id"], id)
	}
	// `hosts retire` sets draining, and a revived row that kept it would
	// register, reach `ready` and take no placement.
	var draining bool
	var revivedSerial string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select draining, coalesce(cert_serial, '') from hosts where id = $1", id).Scan(&draining, &revivedSerial); err != nil {
		t.Fatal(err)
	}
	if draining || revivedSerial != "" {
		t.Fatalf("the revived host is draining=%v with serial %q", draining, revivedSerial)
	}
}

// TestHostLimit: the Own hardware plan sells any number of hosts
// (I-1594), so a paying Own hardware account adds a second and a third
// host, and /me says the same figure the route counts against. An exempt
// account has the same rule: it was refused its ninth under I-1582's
// eight, and is not now.
func TestHostLimit(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-owner", "owner")
	e.exempt(t, "sub-owner")
	if billing.ExemptHosts != billing.UnlimitedHosts {
		t.Fatalf("billing.ExemptHosts = %d, want UnlimitedHosts", billing.ExemptHosts)
	}
	for i := 1; i <= 9; i++ {
		name := fmt.Sprintf("e2e-x86-%d", i)
		if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": name}); r.status != 201 || r.body["name"] != name {
			t.Fatalf("exempt host %d: %d %s, want 201", i, r.status, r.raw)
		}
	}
	if r := e.do(t, tok, "GET", "/hosts", nil); r.status != 200 || len(r.list) != 9 {
		t.Fatalf("list: %d, %d hosts, want 9", r.status, len(r.list))
	}

	// A paying Own hardware account: a second and a third host go in.
	tok = e.signIn(t, "sub-own", "own")
	e.subscribe(t, "sub-own", "own")
	if p, _ := billing.PlanByID("own"); p.Hosts != billing.UnlimitedHosts {
		t.Fatalf("the Own hardware plan sells %d hosts, want UnlimitedHosts", p.Hosts)
	}
	for _, name := range []string{"mac-mini", "box-b", "box-c"} {
		if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": name}); r.status != 201 || r.body["name"] != name {
			t.Fatalf("Own hardware host %s: %d %s, want 201", name, r.status, r.raw)
		}
	}
	if r := e.do(t, tok, "GET", "/hosts", nil); r.status != 200 || len(r.list) != 3 {
		t.Fatalf("list: %d, %d hosts, want 3", r.status, len(r.list))
	}
	// The route's figure is /me's: a client reading limits.hosts sees
	// the number the count is made against, and it is not 0, which
	// means a plan that sells none.
	r := e.do(t, tok, "GET", "/me", nil)
	limits, _ := r.body["limits"].(map[string]any)
	if r.status != 200 || limits["hosts"] != float64(billing.UnlimitedHosts) {
		t.Fatalf("/me limits: %d %v, want hosts %d", r.status, limits, billing.UnlimitedHosts)
	}
}

// TestCreateWithSeveralOwnHosts: an account with two hosts of its own
// (an exempt one, I-1582) is told about both when neither can take the
// machine, and is placed on the one that can while the other waits.
// Naming only the first said "your host e2e-x86-1 has not registered
// yet" about a placement the second refused too.
func TestCreateWithSeveralOwnHosts(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-owner", "owner")
	uid := e.exempt(t, "sub-owner")
	for _, name := range []string{"e2e-x86-1", "e2e-x86-2"} {
		if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": name}); r.status != 201 {
			t.Fatalf("add %s: %d %s", name, r.status, r.raw)
		}
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set state = 'unreachable', last_heartbeat_at = now() - interval '14 minutes' where owner_account_id = $1 and name = 'e2e-x86-2'", uid); err != nil {
		t.Fatal(err)
	}
	// A host that can still join is waited for (I-1700); one whose token
	// expired cannot, so the create is refused and names both.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set join_token_expires_at = now() - interval '1 minute' where owner_account_id = $1 and name = 'e2e-x86-1'", uid); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "small"})
	d := detailOf(t, r)
	if r.status != 503 || d["reason"] != "no_own_host" || d["host"] != "e2e-x86-1" || d["host_state"] != "registering" {
		t.Fatalf("both hosts down: %d %s, want 503 no_own_host naming e2e-x86-1 first", r.status, r.raw)
	}
	msg, _ := r.body["error"].(map[string]any)["message"].(string)
	if want := "none of your hosts has room for a small machine (4 GB): e2e-x86-1 never finished installing; e2e-x86-2 has not answered for 14m"; msg != want {
		t.Fatalf("message %q, want %q", msg, want)
	}

	// A third host of the account's that is online takes the machine,
	// though the oldest two still cannot.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "small"})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() {
		t.Fatalf("with an online host: %d %s, want 201 on %s", r.status, r.raw, e.h.HostID)
	}
}

// TestWaitingHostsAreCapped is ENG-211's per-account half: hosts that
// have not joined yet each hold one of the thousand host addresses every
// account shares, so one account may have ten at once. The eleventh is
// refused with waiting_limit; one that joins, one whose token expired
// and one removed each make room; another account is not touched.
func TestWaitingHostsAreCapped(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-owner", "owner")
	uid := e.exempt(t, "sub-owner")
	for i := 1; i <= hostmgr.MaxWaitingHosts; i++ {
		if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": fmt.Sprintf("box-%d", i)}); r.status != 201 {
			t.Fatalf("waiting host %d: %d %s, want 201", i, r.status, r.raw)
		}
	}
	refused := func(why string) {
		t.Helper()
		r := e.do(t, tok, "POST", "/hosts", nil)
		d := detailOf(t, r)
		msg, _ := r.body["error"].(map[string]any)["message"].(string)
		if r.status != 409 || d["reason"] != "waiting_limit" || d["limit"] != float64(hostmgr.MaxWaitingHosts) ||
			msg != "10 hosts have not joined yet. Finish installing one, or remove one, before you add another" {
			t.Fatalf("%s: %d %s, want 409 waiting_limit", why, r.status, r.raw)
		}
	}
	refused("an eleventh")
	stok := e.signIn(t, "sub-stranger", "stranger")
	e.exempt(t, "sub-stranger")
	if r := e.do(t, stok, "POST", "/hosts", nil); r.status != 201 {
		t.Fatalf("another account: %d %s, want 201", r.status, r.raw)
	}
	for _, c := range []struct{ why, sql string }{
		{"one joined", "update hosts set registered_at = now(), state = 'ready', join_token_hash = null where owner_account_id = $1 and name = 'box-1'"},
		{"one's token expired", "update hosts set join_token_expires_at = now() - interval '1 second' where owner_account_id = $1 and name = 'box-2'"},
		{"one removed", "update hosts set state = 'retired', join_token_hash = null where owner_account_id = $1 and name = 'box-3'"},
	} {
		if _, err := e.h.Pool.Exec(ctx, c.sql, uid); err != nil {
			t.Fatal(err)
		}
		if r := e.do(t, tok, "POST", "/hosts", nil); r.status != 201 {
			t.Fatalf("after %s: %d %s, want 201", c.why, r.status, r.raw)
		}
		refused("after " + c.why + " and one more")
	}
}

// TestHostAddWhenAddressesRunOut is ENG-215's first half: with every
// host address in the deployment held, `POST /hosts` is a plain refusal,
// 503 unavailable with host_address_exhausted, never a 500, and nothing
// is added. One address freed and the next add takes it (I-1754).
func TestHostAddWhenAddressesRunOut(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-full", "full")
	uid := e.exempt(t, "sub-full")
	for k, v := range map[string]string{
		hostmgr.SettingEdgeWGPubkey:   "dyP2l2byrPpr9ehOwYga0Ya9/qkUChpSCR0vJVRa0f8=",
		hostmgr.SettingEdgeWGEndpoint: "edge.example:51820",
	} {
		if err := store.SetSetting(ctx, e.h.Pool, k, v); err != nil {
			t.Fatal(err)
		}
	}
	// Repose's own hosts hold every slot, by the guest range allocate
	// gives slot n, and the sequence stands at the last one.
	if _, err := e.h.Pool.Exec(ctx, `insert into hosts (id, name, state, guest_cidr)
		select gen_random_uuid(), 'fill-' || n, 'ready', set_masklen('10.64.0.0'::inet + (n - 1) * 1024, 22)::cidr
		from generate_series(1, $1::int) n`, hostmgr.MaxSlots); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, "select setval('host_seq', $1)", hostmgr.MaxSlots); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	msg, _ := r.body["error"].(map[string]any)["message"].(string)
	if r.status != 503 || r.body["error"].(map[string]any)["code"] != "unavailable" || detailOf(t, r)["reason"] != "host_address_exhausted" ||
		msg != "Repose has no room for another host right now. Try again later" {
		t.Fatalf("full pool: %d %s, want 503 unavailable host_address_exhausted", r.status, r.raw)
	}
	var n int
	if err := e.h.Pool.QueryRow(ctx, "select count(*) from hosts where owner_account_id = $1", uid).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused add left %d rows (%v)", n, err)
	}
	if !strings.Contains(e.logs.String(), `"error_code":"host_address_exhausted"`) {
		t.Fatalf("no error line for the operator: %s", e.logs.String())
	}
	if _, err := e.h.Pool.Exec(ctx, "delete from hosts where name = 'fill-7'"); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"}); r.status != 201 {
		t.Fatalf("one address free: %d %s, want 201", r.status, r.raw)
	}
}

// TestUnpaidAccountWaitsForOneHost is ENG-215's second half: an account
// that pays nothing (no live plan; billing enforcement off is how one
// reaches POST /hosts today) may have one host that has not joined, and
// the refusal names it. A paid plan keeps ten (I-1754).
func TestUnpaidAccountWaitsForOneHost(t *testing.T) {
	e := newEnvWith(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, func(d *httpapi.Deps) { d.BillingEnforce = false })
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-free", "free")
	e.subscribe(t, "sub-free", "") // signIn gives every account Plus
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-free'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"}); r.status != 201 {
		t.Fatalf("first: %d %s, want 201", r.status, r.raw)
	}
	r := e.do(t, tok, "POST", "/hosts", nil)
	if r.status != 409 {
		t.Fatalf("second while one waits: %d %s, want 409", r.status, r.raw)
	}
	d := detailOf(t, r)
	msg, _ := r.body["error"].(map[string]any)["message"].(string)
	hosts, _ := d["hosts"].([]any)
	if r.status != 409 || d["reason"] != "waiting_limit" || d["limit"] != float64(hostmgr.MaxWaitingHostsUnpaid) ||
		len(hosts) != 1 || hosts[0] != "mac-mini" ||
		msg != "mac-mini has not joined yet. Remove it before you add another" {
		t.Fatalf("second while one waits: %d %s, want 409 waiting_limit naming mac-mini", r.status, r.raw)
	}
	// It joins, and the next one may wait.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set registered_at = now(), state = 'ready', join_token_hash = null where owner_account_id = $1", uid); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "POST", "/hosts", nil); r.status != 201 {
		t.Fatalf("after it joined: %d %s, want 201", r.status, r.raw)
	}
	// Three waiting from a paid plan, and the plan gone: all three must
	// go, and the sentence names them (cr-addr, P2).
	e.subscribe(t, "sub-free", "solo")
	for i := 2; i <= 3; i++ {
		if r := e.do(t, tok, "POST", "/hosts", nil); r.status != 201 {
			t.Fatalf("on Solo, waiting host %d: %d %s, want 201", i, r.status, r.raw)
		}
	}
	e.subscribe(t, "sub-free", "")
	r = e.do(t, tok, "POST", "/hosts", nil)
	msg, _ = r.body["error"].(map[string]any)["message"].(string)
	if r.status != 409 || msg != "host-1, host-2 and host-3 have not joined yet. Remove them before you add another" {
		t.Fatalf("three waiting, limit one: %d %s", r.status, r.raw)
	}
	// A paid plan: ten.
	e.subscribe(t, "sub-free", "solo")
	for i := 4; i <= hostmgr.MaxWaitingHosts; i++ {
		if r := e.do(t, tok, "POST", "/hosts", nil); r.status != 201 {
			t.Fatalf("on Solo, waiting host %d: %d %s, want 201", i, r.status, r.raw)
		}
	}
	if r := e.do(t, tok, "POST", "/hosts", nil); r.status != 409 || detailOf(t, r)["limit"] != float64(hostmgr.MaxWaitingHosts) {
		t.Fatalf("on Solo, an eleventh: %d %s, want 409 limit 10", r.status, r.raw)
	}
}

// TestCreateOnANamedHost: `host` on POST /projects puts the machine on
// that host of the account's own or refuses it as that host, never on
// another (DECISIONS I-1584). Without it the scheduler picks, as before.
func TestCreateOnANamedHost(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-owner", "owner")
	uid := e.exempt(t, "sub-owner")
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "e2e-x86-b"}); r.status != 201 {
		t.Fatalf("add e2e-x86-b: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set state = 'unreachable', last_heartbeat_at = now() - interval '14 minutes' where owner_account_id = $1 and name = 'e2e-x86-b'", uid); err != nil {
		t.Fatal(err)
	}
	// The env's online host becomes the account's second, as e2e-x86-a.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1, name = 'e2e-x86-a' where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}

	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-b", "class": "small", "host": "e2e-x86-b"})
	d := detailOf(t, r)
	msg, _ := r.body["error"].(map[string]any)["message"].(string)
	if r.status != 503 || d["reason"] != "no_own_host" || d["host"] != "e2e-x86-b" || d["host_state"] != "unreachable" || msg != "your host e2e-x86-b has not answered for 14m" {
		t.Fatalf("offline named host: %d %s, want 503 naming e2e-x86-b", r.status, r.raw)
	}
	var n int
	if err := e.h.Pool.QueryRow(ctx, "select count(*) from projects where name = 'on-b'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused create left %d rows (%v)", n, err)
	}

	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-a", "class": "small", "host": "e2e-x86-a"})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() || r.body["host_name"] != "e2e-x86-a" {
		t.Fatalf("named online host: %d %s, want 201 on e2e-x86-a", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "by-id", "class": "small", "host": e.h.HostID.String()})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() {
		t.Fatalf("host by id: %d %s, want 201 on e2e-x86-a", r.status, r.raw)
	}

	// Full: the named host is refused as that host, with its figure
	// (I-1586). By its size, which only Register writes: the fake host's
	// heartbeat rewrites free_mem_bytes every 100 ms, so a free figure
	// set here could be gone before the pick or between the pick and the
	// sentence (ENG-214). 2 GiB is all reserve, so 0 GB is free.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set mem_bytes = 2::bigint << 30 where id = $1", e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "full", "class": "small", "host": "e2e-x86-a"})
	msg, _ = r.body["error"].(map[string]any)["message"].(string)
	if r.status != 503 || detailOf(t, r)["host"] != "e2e-x86-a" || !strings.HasPrefix(msg, "your host e2e-x86-a is full") {
		t.Fatalf("full named host: %d %s, want 503 naming e2e-x86-a", r.status, r.raw)
	}

	for _, c := range []struct {
		why  string
		body map[string]any
	}{
		{"a name the account has no host under", map[string]any{"name": "x1", "class": "small", "host": "e2e-x86-z"}},
		{"a host with placement hosted", map[string]any{"name": "x2", "class": "small", "host": "e2e-x86-a", "placement": "hosted"}},
	} {
		r = e.do(t, tok, "POST", "/projects", c.body)
		if r.status != 400 || detailOf(t, r)["reason"] != "host" {
			t.Fatalf("%s: %d %s, want 400 invalid host", c.why, r.status, r.raw)
		}
	}

	// Another account's host, by id or by its name, is no host of this
	// account's: the same 400, which says nothing about the host.
	stok := e.signIn(t, "sub-stranger", "stranger")
	e.exempt(t, "sub-stranger")
	for _, h := range []string{e.h.HostID.String(), "e2e-x86-a"} {
		r = e.do(t, stok, "POST", "/projects", map[string]any{"name": "theirs", "class": "small", "host": h})
		if r.status != 400 || detailOf(t, r)["reason"] != "host" {
			t.Fatalf("stranger naming %s: %d %s, want 400 invalid host", h, r.status, r.raw)
		}
	}
}

// TestHostNames: the api names a host the caller did not name, a bad
// name is refused, and a name is free per account rather than globally
// (migration 0048) -- two users may both call their machine mac-mini and
// neither is told the other exists.
func TestHostNames(t *testing.T) {
	e := newEnv(t)
	a := e.signIn(t, "sub-a", "ana")
	e.exempt(t, "sub-a")
	b := e.signIn(t, "sub-b", "bo")
	e.exempt(t, "sub-b")

	if r := e.do(t, a, "POST", "/hosts", map[string]any{"name": "Mac Mini"}); r.status != 400 || detailOf(t, r)["reason"] != "name" {
		t.Fatalf("a bad name: %d %s, want invalid name", r.status, r.raw)
	}
	r := e.do(t, a, "POST", "/hosts", nil)
	if r.status != 201 || r.body["name"] != "host-1" {
		t.Fatalf("no name: %d %s, want host-1", r.status, r.raw)
	}
	if r := e.do(t, a, "POST", "/hosts", map[string]any{"name": "host-1"}); r.status != 409 || detailOf(t, r)["reason"] != "name_taken" {
		t.Fatalf("the same name twice: %d %s, want conflict name_taken", r.status, r.raw)
	}
	// Another account may take the name, and its first unnamed host is
	// host-1 too.
	r = e.do(t, b, "POST", "/hosts", map[string]any{"name": "host-1"})
	if r.status != 201 {
		t.Fatalf("another account's host-1: %d %s, want 201", r.status, r.raw)
	}
}

// TestHostIsNotAnotherAccounts: a host that is not the caller's is not
// found, so the route says nothing at all about another account's
// machines, and cannot be removed by its id.
func TestHostIsNotAnotherAccounts(t *testing.T) {
	e := newEnv(t)
	a := e.signIn(t, "sub-a", "ana")
	e.exempt(t, "sub-a")
	b := e.signIn(t, "sub-b", "bo")
	e.exempt(t, "sub-b")
	r := e.do(t, a, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)
	if r := e.do(t, b, "GET", "/hosts", nil); r.status != 200 || len(r.list) != 0 {
		t.Fatalf("another account's list: %d %s, want empty", r.status, r.raw)
	}
	if r := e.do(t, b, "DELETE", "/hosts/"+id, nil); r.status != 404 {
		t.Fatalf("another account's remove: %d %s, want 404", r.status, r.raw)
	}
	// The host that repose runs is on nobody's list either: these routes
	// are about hardware a user owns, and the fleet is the operator's.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "insert into hosts (id, name, state) values ($1, 'fleet-01', 'ready')", store.NewID()); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, a, "GET", "/hosts", nil); r.status != 200 || len(r.list) != 1 {
		t.Fatalf("list with a fleet host present: %d %s, want only the owned one", r.status, r.raw)
	}
}

// TestHostWithMachinesIsNotRemoved: a machine moves host only by
// restoring a snapshot (DESIGN.md §6), so retiring a host under its
// machines would orphan them. The refusal names them.
func TestHostWithMachinesIsNotRemoved(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
		values ($1, $2, 'todo', 'todo', 'large', 'running', $3, 1)`, store.NewID(), uid, id); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "DELETE", "/hosts/"+id, nil)
	if r.status != 409 || detailOf(t, r)["reason"] != "host_has_projects" {
		t.Fatalf("remove with a machine on it: %d %s, want conflict host_has_projects", r.status, r.raw)
	}
	slugs, _ := detailOf(t, r)["projects"].([]any)
	if len(slugs) != 1 || slugs[0] != "todo" {
		t.Fatalf("the refusal named %v, want [todo]", detailOf(t, r)["projects"])
	}
	// The list says so too, which is what the dashboard's Remove button
	// reads before it offers to remove anything.
	if r := e.do(t, tok, "GET", "/hosts", nil); r.list[0].(map[string]any)["running_projects"] != float64(1) {
		t.Fatalf("list %v, want running_projects 1", r.list[0])
	}
}

// TestEveryPlanIncludesHosts: since I-1704 the hosted plans include
// hosts of the user's own at no extra price, so a Plus subscriber adds
// one. An account with no plan adds hosts in its Own hardware trial
// (I-1814) and is refused once that has ended. The refusal names
// the price from the plan table, because it is one of the few places
// the product tells a buyer what a host costs (ENG-39); a literal here
// would be a second price.
func TestEveryPlanIncludesHosts(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-plus", "plus") // signIn subscribes to Plus
	if r := e.do(t, tok, "POST", "/hosts", nil); r.status != 201 {
		t.Fatalf("a Plus subscriber: %d %s, want a host", r.status, r.raw)
	}
	e.subscribe(t, "sub-plus", "")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update users set own_trial_ends_at = now() - interval '1 day' where logto_sub = 'sub-plus'"); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/hosts", nil)
	if r.status != 402 || detailOf(t, r)["reason"] != "own_hardware_plan_required" || detailOf(t, r)["limit"] != float64(0) {
		t.Fatalf("no plan, trial over: %d %s, want payment_required own_hardware_plan_required, limit 0", r.status, r.raw)
	}
	msg, _ := r.body["error"].(map[string]any)["message"].(string)
	if want := billing.Dollars(billing.Own.PriceCents) + " a month for any number of hosts, and Solo, Plus and Pro include them"; !strings.Contains(msg, want) {
		t.Fatalf("the refusal %q does not say %q", msg, want)
	}
}

// TestHostedPlanCreatesOnOwnHostPastItsMemory: a machine placement puts
// on a host the account owns counts nothing against a hosted plan
// (I-1704). With Plus's 16 GB used on repose's servers, a create that
// goes to the user's own host is made there, and one that asks for
// repose's servers is still refused by the plan.
func TestHostedPlanCreatesOnOwnHostPastItsMemory(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-both", "both") // Plus: 16 GB
	var uid string
	if err := e.h.Pool.QueryRow(ctx, "select id from users where logto_sub = 'sub-both'").Scan(&uid); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"fleet-a", "fleet-b"} {
		if _, err := e.h.Pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes)
			values ($1, $2, $3, $3, 'large', 'running', 1)`, store.NewID(), uid, slug); err != nil {
			t.Fatal(err)
		}
	}
	if r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "before", "class": "large"}); r.status != 402 || detailOf(t, r)["reason"] != "plan_limit" {
		t.Fatalf("no host of its own yet: %d %s, want plan_limit", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-mine", "class": "large"})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() {
		t.Fatalf("a create on the account's own host with the plan's memory used: %d %s, want 201 there", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-fleet", "class": "large", "placement": "hosted"})
	if r.status != 402 || detailOf(t, r)["reason"] != "plan_limit" {
		t.Fatalf("a create on repose's servers with the plan's memory used: %d %s, want plan_limit", r.status, r.raw)
	}
}

// TestPlacementField: POST /projects takes it, the project carries it,
// and a bad value is refused. Where it sends a machine is
// internal/api/scheduler's test; this is the contract api.md states.
func TestPlacementField(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "one", "class": "small"})
	if r.status != 201 || r.body["placement"] != "own" {
		t.Fatalf("default placement: %d %s, want own", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "two", "class": "small", "placement": "hosted"})
	if r.status != 201 || r.body["placement"] != "hosted" {
		t.Fatalf("placement hosted: %d %s", r.status, r.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "three", "class": "small", "placement": "somewhere"})
	if r.status != 400 || detailOf(t, r)["reason"] != "placement" {
		t.Fatalf("a bad placement: %d %s, want invalid placement", r.status, r.raw)
	}
}

// TestEdgeAskForItsPeersIsHeldUntilTheyChange: an ask that names the
// version the edge has is answered when a host is added or removed, and
// at the end of its wait when nothing happened (DECISIONS I-2734).
func TestEdgeAskForItsPeersIsHeldUntilTheyChange(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-held", "held")
	e.exempt(t, "sub-held")
	for k, v := range map[string]string{
		hostmgr.SettingEdgeWGPubkey:   "dyP2l2byrPpr9ehOwYga0Ya9/qkUChpSCR0vJVRa0f8=",
		hostmgr.SettingEdgeWGEndpoint: "edge.example:51820",
	} {
		if err := store.SetSetting(e.h.Ctx, e.h.Pool, k, v); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(since, wait string) (version string, names string) {
		r := e.internalDo(t, "GET", "/internal/hosts?since="+since+"&wait="+wait, nil)
		if r.status != 200 {
			t.Errorf("ask: %d %s", r.status, r.raw)
		}
		version, _ = r.body["version"].(string)
		rows, _ := r.body["hosts"].([]any)
		for _, row := range rows {
			if m, _ := row.(map[string]any); m["state"] != "retired" {
				names += m["name"].(string) + " "
			}
		}
		return version, names
	}
	version, _ := ask("", "20s")
	start := time.Now()
	if v, _ := ask(version, "300ms"); v != version || time.Since(start) < 300*time.Millisecond {
		t.Fatalf("nothing changed: version %s after %s, want %s after 300 ms", v, time.Since(start), version)
	}
	var id string
	for _, step := range []struct {
		do   func()
		here bool
	}{
		{func() {
			r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-held"})
			if r.status != 201 {
				t.Fatalf("add: %d %s", r.status, r.raw)
			}
			id = r.body["id"].(string)
		}, true},
		{func() {
			if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status/100 != 2 {
				t.Fatalf("remove: %d %s", r.status, r.raw)
			}
		}, false},
	} {
		type answer struct {
			version, names string
			at             time.Time
		}
		got := make(chan answer, 1)
		go func() {
			v, n := ask(version, "20s")
			got <- answer{v, n, time.Now()}
		}()
		time.Sleep(200 * time.Millisecond) // the ask is held
		done := time.Now()
		step.do()
		a := <-got
		if a.version == version || strings.Contains(a.names, "mac-held") != step.here {
			t.Fatalf("answer %+v, want the host there: %v", a, step.here)
		}
		if d := a.at.Sub(done); d > 5*time.Second {
			t.Fatalf("answered %s after the change", d)
		}
		version = a.version
	}
	// Bad wait is refused with 400 invalid.
	if bad := e.internalDo(t, "GET", "/internal/hosts?wait=nope", nil); bad.status != 400 {
		t.Fatalf("bad wait: %d %s, want 400", bad.status, bad.raw)
	}
	// Without wait, an older edge still gets the bare JSON array.
	if bare := e.internalDo(t, "GET", "/internal/hosts", nil); bare.status != 200 || bare.list == nil {
		t.Fatalf("bare /internal/hosts: status %d list=%v raw=%s", bare.status, bare.list != nil, bare.raw)
	}
	// Two accounts with the same host name keep a stable version across
	// row updates (ListHosts orders by name, id).
	tok2 := e.signIn(t, "sub-held-2", "held2")
	e.exempt(t, "sub-held-2")
	r1 := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	r2 := e.do(t, tok2, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r1.status != 201 || r2.status != 201 {
		t.Fatalf("same-name hosts: %d, %d", r1.status, r2.status)
	}
	vBefore, _ := ask("", "5s")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set last_heartbeat_at = now() where id = $1", r1.body["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set last_heartbeat_at = now() where id = $1", r2.body["id"]); err != nil {
		t.Fatal(err)
	}
	vAfter, _ := ask("", "5s")
	if vAfter != vBefore {
		t.Fatalf("version moved across heartbeats of two same-named hosts: %s -> %s", vBefore, vAfter)
	}
	// Draining (SetReady(false)) wakes a held ask at once with 200 so
	// shutdown does not wait 25 s.
	e.srv.SetReady(true)
	drainDone := make(chan time.Duration, 1)
	go func() {
		t0 := time.Now()
		v, _ := ask(vAfter, "20s")
		if v != vAfter {
			t.Errorf("drain answer version %s, want %s", v, vAfter)
		}
		drainDone <- time.Since(t0)
	}()
	time.Sleep(150 * time.Millisecond)
	drainStart := time.Now()
	e.srv.SetReady(false)
	select {
	case <-drainDone:
		if d := time.Since(drainStart); d > 2*time.Second {
			t.Fatalf("drain took %s to release held peer wait", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("held peer wait did not wake on SetReady(false)")
	}
	// Waiter cap: with 4 asks held, a 5th answers at once without blocking
	// or exhausting the pool.
	e.srv.SetReady(true)
	var wgWaiters [4]chan struct{}
	for i := range wgWaiters {
		ch := make(chan struct{})
		wgWaiters[i] = ch
		go func() {
			defer close(ch)
			_, _ = ask(vAfter, "20s")
		}()
	}
	time.Sleep(200 * time.Millisecond)
	tCap := time.Now()
	vCap, _ := ask(vAfter, "20s")
	if vCap != vAfter || time.Since(tCap) > 2*time.Second {
		t.Fatalf("5th concurrent waiter: version=%s after %s, want fast %s", vCap, time.Since(tCap), vAfter)
	}
	e.srv.SetReady(false)
	for _, ch := range wgWaiters {
		select {
		case <-ch:
		case <-time.After(3 * time.Second):
			t.Fatal("capped peer waiters did not wake on SetReady(false)")
		}
	}
}

// TestEdgePeerWaitBeforeSetReadyStillWakesOnDrain: a held /internal/hosts
// ask that connects between internalSrv bind and SetReady(true) must still
// wake immediately when SetReady(false) drains the server (DECISIONS I-2734).
func TestEdgePeerWaitBeforeSetReadyStillWakesOnDrain(t *testing.T) {
	e := newEnv(t)
	// newEnv calls SetReady(true) in its helper; build a fresh httpapi.Server
	// (ready=false, draining=false) matching real startup before SetReady(true).
	fresh := httpapi.New(httpapi.Deps{Pool: e.h.Pool, Log: e.h.Log, Metrics: e.h.Metrics})
	srv := httptest.NewServer(fresh.InternalHandler())
	defer srv.Close()
	do := func(path string) (int, string) {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Errorf("GET %s: %v", path, err)
			return 0, ""
		}
		defer func() { _ = res.Body.Close() }()
		var body struct {
			Version string `json:"version"`
		}
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res.StatusCode, body.Version
	}
	st, ver := do("/v1/internal/hosts?wait=5s")
	if st != 200 || ver == "" {
		t.Fatalf("initial ask: status=%d version=%q", st, ver)
	}
	type result struct {
		status  int
		version string
	}
	done := make(chan result, 1)
	go func() {
		s, v := do("/v1/internal/hosts?since=" + ver + "&wait=20s")
		done <- result{s, v}
	}()
	time.Sleep(150 * time.Millisecond)
	// Startup finishes and marks the server ready; the pre-ready waiter must
	// not be orphaned on a replaced drainCh.
	fresh.SetReady(true)
	time.Sleep(50 * time.Millisecond)
	drainStart := time.Now()
	fresh.SetReady(false)
	select {
	case r := <-done:
		if r.status != 200 || r.version != ver {
			t.Fatalf("pre-ready waiter answered %d version=%q, want 200 %q", r.status, r.version, ver)
		}
		if d := time.Since(drainStart); d > 2*time.Second {
			t.Fatalf("pre-ready waiter took %s after SetReady(false)", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pre-ready waiter was orphaned across SetReady(true) -> SetReady(false)")
	}
}

// TestHostAddPeersTheHubBeforeRegistration: the install step's argument
// is the join bundle with the token and the hub material in it, and the
// edge's host list carries the new host from the moment it is added, so
// the tunnel exists before the machine first boots (DECISIONS I-1380).
func TestHostAddPeersTheHubBeforeRegistration(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-hub", "hub")
	e.exempt(t, "sub-hub")
	for k, v := range map[string]string{
		hostmgr.SettingEdgeWGPubkey:   "dyP2l2byrPpr9ehOwYga0Ya9/qkUChpSCR0vJVRa0f8=",
		hostmgr.SettingEdgeWGEndpoint: "edge.example:51820",
		httpapi.SettingHostInstall:    "curl -fsSL https://repose.run/mac | sh -s -- %s",
	} {
		if err := store.SetSetting(e.h.Ctx, e.h.Pool, k, v); err != nil {
			t.Fatal(err)
		}
	}
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	token, _ := r.body["join_token"].(string)
	install, _ := r.body["install"].(map[string]any)
	arg, _ := install["argument"].(string)
	command, _ := install["command"].(string)
	if arg == "" || command != "curl -fsSL https://repose.run/mac | sh -s -- "+arg {
		t.Fatalf("install %v: want the command with the bundle where %%s was", install)
	}
	if strings.Contains(command, token) {
		t.Fatal("the bare token is in the install step; the bundle carries it")
	}
	b, err := hostmgr.DecodeJoinBundle(arg)
	if err != nil || b.Token != token || b.WG == nil || b.WG.EdgeEndpoint != "edge.example:51820" || b.WG.PrivateKey == "" {
		t.Fatalf("bundle %+v (%v): want the token and the hub material", b, err)
	}
	// Nothing of the bundle reaches a log line: it is the machine's key.
	if strings.Contains(e.logText(), b.WG.PrivateKey) || strings.Contains(e.logText(), arg) {
		t.Fatal("the hub bootstrap reached a log line")
	}

	// The edge's list, which wgsync peers from, has the host already.
	ih := e.internalDo(t, "GET", "/internal/hosts", nil)
	if ih.status != 200 {
		t.Fatalf("internal hosts: %d %s", ih.status, ih.raw)
	}
	var found map[string]any
	for _, row := range ih.list {
		if m, _ := row.(map[string]any); m != nil && m["name"] == "mac-mini" {
			found = m
		}
	}
	if found == nil || found["wg_pubkey"] == "" || found["wg_ip"] == nil || found["guest_cidr"] == nil || found["state"] != "registering" {
		t.Fatalf("the unregistered host is not a peer: %v", found)
	}
	if b.WG.Address != found["wg_ip"].(string)+"/16" {
		t.Fatalf("bundle address %s, listed wg_ip %v", b.WG.Address, found["wg_ip"])
	}

	// A bundle nobody used dies with its token: once the token has
	// expired, or the host was removed, the edge stops peering the key.
	listed := func() bool {
		r := e.internalDo(t, "GET", "/internal/hosts", nil)
		for _, row := range r.list {
			if m, _ := row.(map[string]any); m != nil && m["name"] == "mac-mini" {
				return true
			}
		}
		return false
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set join_token_expires_at = now() - interval '1 minute' where id = $1", r.body["id"]); err != nil {
		t.Fatal(err)
	}
	if listed() {
		t.Fatal("an unregistered host whose token expired is still a peer")
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set join_token_expires_at = now() + interval '1 hour' where id = $1", r.body["id"]); err != nil {
		t.Fatal(err)
	}
	if !listed() {
		t.Fatal("a host with a live token is not a peer")
	}
	if rr := e.do(t, tok, "DELETE", "/hosts/"+r.body["id"].(string), nil); rr.status != 204 {
		t.Fatalf("remove: %d %s", rr.status, rr.raw)
	}
	if listed() {
		t.Fatal("a removed host is still a peer")
	}
}

// TestARemovedHostKeepsItsTunnelUntilItHeard: the refusal of a removed
// host's next heartbeat crosses the tunnel, and `--uninstall` waits for it.
// Dropping the peer with the retire left every host deaf (DECISIONS I-2820).
func TestARemovedHostKeepsItsTunnelUntilItHeard(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-grace", "grace")
	e.exempt(t, "sub-grace")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "box"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id := r.body["id"].(string)
	exec := func(q string) {
		if _, err := e.h.Pool.Exec(e.h.Ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	exec(`update hosts set registered_at = now(), state = 'ready', wg_pubkey = 'dyP2l2byrPpr9ehOwYga0Ya9/qkUChpSCR0vJVRa0f8=',
		wg_ip = '10.255.1.9', guest_cidr = '10.64.8.0/22' where id = $1`)
	peered := func() (bool, string) {
		a := e.internalDo(t, "GET", "/internal/hosts?wait=0s", nil)
		rows, _ := a.body["hosts"].([]any)
		v, _ := a.body["version"].(string)
		for _, row := range rows {
			if m, _ := row.(map[string]any); m["host_id"] == id {
				return m["state"] != "retired", v
			}
		}
		return false, v
	}
	if rr := e.do(t, tok, "DELETE", "/hosts/"+id, nil); rr.status != 204 {
		t.Fatalf("remove: %d %s", rr.status, rr.raw)
	}
	up, before := peered()
	if !up {
		t.Fatal("the edge drops a host in the same moment it is removed; it never hears")
	}
	// Two minutes on. The trigger would stamp now() over it.
	for _, q := range []string{"alter table hosts disable trigger hosts_updated_at", "update hosts set updated_at = now() - interval '2 minutes'", "alter table hosts enable trigger hosts_updated_at"} {
		if _, err := e.h.Pool.Exec(e.h.Ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if up, after := peered(); up || after == before {
		t.Fatalf("two minutes after its removal the host is still a peer (%v), version %s then %s", up, before, after)
	}
}

// TestCreateRefusedBeforeTheRowIsWritten is the shape I-1390 settles for
// ENG-66: placement answers inside the create request, so a project no
// host can take is refused with the sentence the op used to fail with,
// and nothing is written. Until this the row went in as `creating`, the
// op refused it afterwards, and a customer whose Mac had not registered
// yet stranded one project in `error` per attempt. The way out the
// refusal names, `placement: "hosted"`, then makes the project on
// repose's own host.
//
// Since I-1700 a host that can still join is waited for instead
// (TestCreateWaitsForAnInstallingHost); the refusal stands for one that
// cannot, a host whose join token expired before it joined.
func TestCreateRefusedBeforeTheRowIsWritten(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"}); r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set join_token_expires_at = now() - interval '1 minute' where owner_account_id = $1", uid); err != nil {
		t.Fatal(err)
	}
	rows := func() int {
		var n int
		if err := e.h.Pool.QueryRow(ctx, "select count(*) from projects where user_id = $1", uid).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for attempt := 1; attempt <= 2; attempt++ {
		r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "small"})
		d := detailOf(t, r)
		if r.status != 503 || d["reason"] != "no_own_host" || d["host"] != "mac-mini" || d["host_state"] != "registering" || d["host_count"] != float64(1) || d["hosted_allowed"] != true {
			t.Fatalf("attempt %d while the host waits: %d %s, want 503 capacity no_own_host for mac-mini, its one host (I-1742)", attempt, r.status, r.raw)
		}
		if msg, _ := r.body["error"].(map[string]any)["message"].(string); msg != "your host mac-mini never finished installing. Remove it and add it again: repose host rm mac-mini, then repose host add" {
			t.Fatalf("attempt %d: message %q does not name the host and its state", attempt, msg)
		}
		if n := rows(); n != 0 {
			t.Fatalf("attempt %d stranded %d project row(s)", attempt, n)
		}
	}
	var ops int
	if err := e.h.Pool.QueryRow(ctx, "select count(*) from ops o join projects p on p.id = o.project_id where p.user_id = $1", uid).Scan(&ops); err != nil {
		t.Fatal(err)
	}
	if ops != 0 {
		t.Fatalf("a refused create enqueued %d op(s)", ops)
	}
	// The way out: repose's own host, named in the 201 as host_id.
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "small", "placement": "hosted"})
	if r.status != 201 || r.body["host_id"] != e.h.HostID.String() || r.body["placement"] != "hosted" {
		t.Fatalf("hosted: %d %s, want 201 on %s", r.status, r.raw, e.h.HostID)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("hosted create: %s %+v", op.State, op.Error)
	}
	if n := rows(); n != 1 {
		t.Fatalf("%d rows after one accepted create", n)
	}
	// host_name beside host_id (I-1392): absent on a host repose runs,
	// the name the account gave it once the host is theirs.
	pid := r.body["id"].(string)
	if _, has := r.body["host_name"]; has {
		t.Fatalf("a host repose runs carried host_name: %s", r.raw)
	}
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "GET", "/projects/"+pid, nil); r.status != 200 || r.body["host_name"] != "host-01" {
		t.Fatalf("own host: %d %s, want host_name host-01", r.status, r.raw)
	}
	if r := e.do(t, tok, "GET", "/projects", nil); r.status != 200 || len(r.list) != 1 || r.list[0].(map[string]any)["host_name"] != "host-01" {
		t.Fatalf("list: %d %s, want host_name host-01", r.status, r.raw)
	}
}

// TestRemovingAHostClearsWhatItLeftOnTheMachines is ENG-33, from the
// customer review: adding a host captured every new project, the host
// never registered, the creates failed with `your host host-1 has not
// registered yet`, and removing the host left five project rows naming
// a host Settings → Hosts said the customer did not have.
//
// A placement failure frees the project's host and leaves the sentence
// on the row (ops/phases.go), so the sentence outlives the host. It is
// the api's to clear: the op keeps the history, and a row that asserts
// something false about hardware the customer no longer owns is the one
// thing they cannot act on.
func TestRemovingAHostClearsWhatItLeftOnTheMachines(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "host-1"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)

	// Two machines the host's absence left in error, with the host freed
	// as a failed placement frees it, and one left in error by something
	// else, which is none of the host's business.
	mk := func(slug, lastErr string) {
		t.Helper()
		if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, volume_bytes, last_error)
			values ($1, $2, $3, $3, 'large', 'error', 1, $4)`, store.NewID(), uid, slug, lastErr); err != nil {
			t.Fatal(err)
		}
	}
	mk("todo", "capacity: your host host-1 has not registered yet")
	mk("notes", "capacity: your host host-1 has not registered yet")
	mk("api", "build_failed: nixpkgs has no package \"ghc9999\"")

	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 204 {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}

	errs := map[string]*string{}
	rows, err := e.h.Pool.Query(e.h.Ctx, "select slug, last_error from projects where user_id = $1", uid)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var slug string
		var last *string
		if err := rows.Scan(&slug, &last); err != nil {
			t.Fatal(err)
		}
		errs[slug] = last
	}
	rows.Close()
	for _, slug := range []string{"todo", "notes"} {
		if errs[slug] != nil {
			t.Errorf("%s still says %q after its host was removed", slug, *errs[slug])
		}
	}
	if errs["api"] == nil || !strings.Contains(*errs["api"], "ghc9999") {
		t.Errorf("a machine in error for its own reasons lost it: %v", errs["api"])
	}
}

// A destroy says whether it will take a final snapshot, because the CLI
// prints what is kept the moment this route answers, before any phase
// runs. On a host nobody expects back every phase including the snapshot
// is skipped (I-924), so a destroy there keeps nothing, and the CLI said
// "its final snapshot is kept until <date>" anyway -- twice, on the
// owner's own account, for a machine whose snapshot count was 0 and had
// never been anything else (ENG-119, DECISIONS I-1418).
func TestDestroySaysWhetherASnapshotIsKept(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	hostID, _ := r.body["id"].(string)

	newProject := func(slug string) string {
		id := store.NewID()
		if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, guest_id, volume_bytes)
			values ($1, $2, $3, $3, 'small', 'stopped', $4, $5, 1)`, id, uid, slug, hostID, store.NewID()); err != nil {
			t.Fatal(err)
		}
		return id.String()
	}

	// The host is there: the snapshot phase runs and the promise is true.
	live := newProject("live")
	r = e.do(t, tok, "DELETE", "/projects/"+live, nil)
	if r.status != 202 {
		t.Fatalf("destroy on a live host: %d %s", r.status, r.raw)
	}
	if r.body["final_snapshot"] != true {
		t.Errorf("a destroy on a host that is there says final_snapshot %v, want true: %s", r.body["final_snapshot"], r.raw)
	}

	// The user removed the Mac. Nobody expects it back, so the snapshot
	// phase is skipped and nothing is kept.
	gone := newProject("gone")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'lost' where id = $1", hostID); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "DELETE", "/projects/"+gone, nil)
	if r.status != 202 {
		t.Fatalf("destroy on a lost host: %d %s", r.status, r.raw)
	}
	if r.body["final_snapshot"] != false {
		t.Errorf("a destroy whose host is gone says final_snapshot %v, want false; the CLI promises a snapshot on that answer: %s", r.body["final_snapshot"], r.raw)
	}
}

// A host that is not answering can be removed although it still holds
// machines, because refusing left the account with no way out at all:
// the host could not be removed while it held a project, and the project
// could not be destroyed while the host was not gone (ENG-119, DECISIONS
// I-1420). A host that IS answering keeps the refusal, because its
// machines are really there.
func TestAHostThatIsGoneCanBeRemovedWithItsMachines(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-rig2"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
		values ($1, $2, 'rig1', 'rig1', 'small', 'error', $3, 1)`, store.NewID(), uid, id); err != nil {
		t.Fatal(err)
	}

	// Still answering: the refusal stands.
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 409 || detailOf(t, r)["reason"] != "host_has_projects" {
		t.Fatalf("a host that answers: %d %s, want 409 host_has_projects", r.status, r.raw)
	}

	// The user removed the appliance, so the host stopped answering.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'unreachable' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 204 {
		t.Fatalf("a host that is not answering: %d %s, want 204; the account has no other way out", r.status, r.raw)
	}

	// Retired, and its credentials cleared, which is what makes this
	// safe: the host cannot come back on them, so the guest whose volume
	// I-924 worried about cannot reappear under a destroyed record.
	var state string
	var serial, token *string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select state, cert_serial, join_token_hash from hosts where id = $1", id).Scan(&state, &serial, &token); err != nil {
		t.Fatal(err)
	}
	if state != "retired" || serial != nil || token != nil {
		t.Errorf("after removal: state %q, cert_serial %v, join_token_hash %v; want retired and both cleared", state, serial, token)
	}
}

// Removing a host that has stopped answering takes its machines with it,
// as the confirmation, own-hardware.md and the CLI's help say (review-mac
// 2026-12-06, ENG-406, DECISIONS I-2010). Before, the rows stayed and
// `repose ls` read them "running" on a host that no longer existed.
func TestRemovingAGoneHostDestroysItsMachines(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-gone", "gone")
	uid := e.exempt(t, "sub-gone")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "review-mac"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)
	var pids []string
	for _, slug := range []string{"e2e-m-a", "e2e-m-r"} {
		pid := store.NewID()
		pids = append(pids, pid.String())
		if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
			values ($1, $2, $3, $3, 'small', 'running', $4, 1)`, pid, uid, slug, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'unreachable' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 204 {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	for _, pid := range pids {
		var state string
		var destroyed *time.Time
		deadline := time.Now().Add(10 * time.Second)
		for {
			if err := e.h.Pool.QueryRow(e.h.Ctx, "select state, destroyed_at from projects where id = $1", pid).Scan(&state, &destroyed); err != nil {
				t.Fatal(err)
			}
			if destroyed != nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("%s: state %s destroyed %v", pid, state, destroyed != nil)
		if destroyed == nil {
			t.Fatalf("a machine of the removed host reads %q and is not destroyed", state)
		}
	}
	// A second remove is the same answer and destroys nothing twice.
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 204 {
		t.Fatalf("second remove: %d %s", r.status, r.raw)
	}
}

// DELETE /hosts/{id}?force=true retires an answering host even while
// machines are still on it, marks its local snapshots gone_with_host,
// and destroys its machines in the same transaction (DECISIONS I-2773).
func TestForceRemoveAnsweringHostDestroysItsMachines(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-force", "force")
	uid := e.exempt(t, "sub-force")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-force"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'ready', last_heartbeat_at = now() where id = $1", id); err != nil {
		t.Fatal(err)
	}
	pid := store.NewID()
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
		values ($1, $2, 'nuru', 'nuru', 'small', 'running', $3, 1)`, pid, uid, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, `insert into snapshots (id, project_id, host_id, blob_path, bytes, reason)
		values ($1, $2, $3, 'local/nuru/1.img.zst', 128, 'stop')`, store.NewID(), pid, id); err != nil {
		t.Fatal(err)
	}

	// Default DELETE without force keeps the 409 host_has_projects refusal.
	if r := e.do(t, tok, "DELETE", "/hosts/"+id, nil); r.status != 409 || detailOf(t, r)["reason"] != "host_has_projects" {
		t.Fatalf("default delete: %d %s, want 409 host_has_projects", r.status, r.raw)
	}

	// Forced DELETE retires the host and destroys its machines immediately.
	if r := e.do(t, tok, "DELETE", "/hosts/"+id+"?force=true", nil); r.status != 204 {
		t.Fatalf("force delete: %d %s, want 204", r.status, r.raw)
	}

	var hostState string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select state from hosts where id = $1", id).Scan(&hostState); err != nil {
		t.Fatal(err)
	}
	if hostState != "retired" {
		t.Fatalf("host state %q, want retired", hostState)
	}
	var goneWith *string
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select gone_with_host from snapshots where project_id = $1", pid).Scan(&goneWith); err != nil {
		t.Fatal(err)
	}
	if goneWith == nil || *goneWith != "mac-force" {
		t.Fatalf("snapshot gone_with_host %v, want mac-force", goneWith)
	}

	deadline := time.Now().Add(10 * time.Second)
	for {
		var pState string
		var destroyed *time.Time
		if err := e.h.Pool.QueryRow(e.h.Ctx, "select state, destroyed_at from projects where id = $1", pid).Scan(&pState, &destroyed); err != nil {
			t.Fatal(err)
		}
		if destroyed != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("project state %q, not destroyed after force host delete", pState)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Idempotent repeat.
	if r := e.do(t, tok, "DELETE", "/hosts/"+id+"?force=true", nil); r.status != 204 {
		t.Fatalf("repeat force delete: %d %s, want 204", r.status, r.raw)
	}
}

// GET /hosts reports the CPU architecture from hosts.arch and never leaks a
// /nix/store/... closure path from hosts.nixos_system (ENG-89, DECISIONS
// I-1448). Before this fix, hostJSON sliced nixos_system on `-`, turning
// `/nix/store/<hash>-nixos-system-...` into `arch: "/nix/store/<hash>"`.
func TestHostArchNeverReturnsStorePath(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-arch", "archuser")
	e.exempt(t, "sub-arch")
	r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-clean"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)

	// Legacy row: registered before I-1448, nixos_system holds the closure
	// path and arch is null. GET /hosts must omit arch rather than emit the
	// store path.
	storePath := "/nix/store/b9khbvcckcvs6mmjrb77kp0yhznh41s1-nixos-system-repose-hostd-25.05"
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'ready', nixos_system = $2, arch = null where id = $1", id, storePath); err != nil {
		t.Fatal(err)
	}
	list := e.do(t, tok, "GET", "/hosts", nil)
	if list.status != 200 || len(list.list) != 1 {
		t.Fatalf("list: %d %s", list.status, list.raw)
	}
	row := list.list[0].(map[string]any)
	if got, has := row["arch"]; has {
		t.Fatalf("legacy row with store path emitted arch=%q, want arch omitted", got)
	}

	// Once hostd reports arch (Register/Hello/Rotate), GET /hosts returns it
	// even though nixos_system still holds the closure path.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set arch = 'aarch64' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	list = e.do(t, tok, "GET", "/hosts", nil)
	row = list.list[0].(map[string]any)
	if row["arch"] != "aarch64" {
		t.Fatalf("registered host arch = %v, want aarch64", row["arch"])
	}

	// Old-shape compatibility: a non-path Nix system tuple in nixos_system
	// when arch is null still yields its architecture prefix.
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set arch = null, nixos_system = 'x86_64-linux' where id = $1", id); err != nil {
		t.Fatal(err)
	}
	list = e.do(t, tok, "GET", "/hosts", nil)
	row = list.list[0].(map[string]any)
	if row["arch"] != "x86_64" {
		t.Fatalf("tuple nixos_system arch = %v, want x86_64", row["arch"])
	}
}

// TestCreateOnAFullOwnHostNamesTheFigure is the x86 pass's F3 refusal
// (DECISIONS I-1586): a host of the account's own that is full answers
// with its name, the memory it has and the memory the machine needs, and
// not with "no host with capacity", which the CLI turned into "repose has
// no room" about servers the customer does not use.
func TestCreateOnAFullOwnHostNamesTheFigure(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-owner", "owner")
	uid := e.exempt(t, "sub-owner")
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	var name string
	var mem int64
	if err := e.h.Pool.QueryRow(ctx, "select name, mem_bytes from hosts where id = $1", e.h.HostID).Scan(&name, &mem); err != nil {
		t.Fatal(err)
	}
	// Running xl machines until less than a large's 8 GiB is left.
	placeable := mem - scheduler.HostReserve(mem)
	for i := 0; placeable >= 8<<30; i++ {
		if _, err := e.h.Pool.Exec(ctx, `insert into projects (id, user_id, name, slug, class, state, host_id, volume_bytes)
			values ($1, $2, $3, $3, 'xl', 'running', $4, 1)`, store.NewID(), uid, fmt.Sprintf("big-%d", i), e.h.HostID); err != nil {
			t.Fatal(err)
		}
		placeable -= 16 << 30
	}
	var free int64
	if err := e.h.Pool.QueryRow(ctx, "select greatest(least(free_mem_bytes, $2::bigint - (select coalesce(sum(reserved_bytes), 0) from host_reservations where host_id = $1)), 0) from hosts where id = $1",
		e.h.HostID, mem-scheduler.HostReserve(mem)).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free >= 8<<30 {
		t.Fatalf("free %d after filling, want under 8 GiB", free)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "large"})
	if d := detailOf(t, r); r.status != 503 || d["reason"] != "no_own_host" || d["host"] != name || d["host_state"] != "ready" {
		t.Fatalf("a large on a full own host: %d %s, want 503 no_own_host naming %s", r.status, r.raw, name)
	}
	_ = free
	want := "your host " + name + " is full. Stop a machine there"
	if msg, _ := r.body["error"].(map[string]any)["message"].(string); msg != want {
		t.Fatalf("message %q, want %q", msg, want)
	}
	// An xl reads the same: a full host is full whatever the size (I-1724).
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-xl", "class": "xl"})
	if msg, _ := r.body["error"].(map[string]any)["message"].(string); r.status != 503 || !strings.HasPrefix(msg, want) {
		t.Fatalf("an xl on a full own host: %d %q, want 503 starting %q", r.status, msg, want)
	}
}

// TestStartRefusedOnAFullOwnHostNamesTheFigure: a start that hostd
// refuses for memory on a host the user owns names the host and hostd's
// figures, not "the host has no free memory" (I-1586). A start keeps its
// host, so placement never answers it; hostd does.
func TestStartRefusedOnAFullOwnHostNamesTheFigure(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-owner", "owner")
	uid := e.exempt(t, "sub-owner")
	if _, err := e.h.Pool.Exec(ctx, "update hosts set owner_account_id = $1 where id = $2", uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "small"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/stop", nil); r.status != 202 {
		t.Fatalf("stop: %d %s", r.status, r.raw)
	} else if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("stop op: %+v", op.Error)
	}
	e.h.Fake.SetFail("StartGuest", "insufficient_capacity")
	e.h.Fake.SetFailMessage("StartGuest", "not enough free memory for a small guest")
	var name string
	if err := e.h.Pool.QueryRow(ctx, "select name from hosts where id = $1", e.h.HostID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	st := e.do(t, tok, "POST", "/projects/"+pid+"/start", nil)
	if st.status != 202 {
		t.Fatalf("start: %d %s", st.status, st.raw)
	}
	op := e.waitOp(t, st)
	// The free figure is the fake hostd's last heartbeat, which this
	// test does not pin; the host and the need are the point.
	msg, _ := op.Error["message"].(string)
	if op.State != "error" || msg != "your host "+name+" is full. Stop a machine there" {
		t.Fatalf("start op %s %v, want the host's name and figures", op.State, op.Error)
	}
}

// TestCreateWaitsForAnInstallingHost is ENG-131 (DECISIONS I-1700): a
// create whose only destination is a host of the account's own that is
// still installing is written with no host and waits for it, with
// `waiting_for_host` naming the host and what the caller said it is; the
// machine is made there once it registers. Removing the host, or its
// join token expiring, ends the wait: the create fails, the project goes
// (I-1648), and a read says why it was not created. A destroy while it
// waits ends the create and goes ahead.
func TestCreateWaitsForAnInstallingHost(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-mac", "mac")
	uid := e.exempt(t, "sub-mac")

	// The harness's host stands in for the Mac: the account's own, and
	// not registered yet, with a token still good.
	var registeredAt *time.Time
	if err := e.h.Pool.QueryRow(ctx, "select registered_at from hosts where id = $1", e.h.HostID).Scan(&registeredAt); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, `update hosts set owner_account_id = $1, name = 'mac-mini', provider = 'mac', state = 'registering',
		registered_at = null, join_token_hash = 'pending', join_token_expires_at = now() + interval '1 hour' where id = $2`, uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "todo-app", "class": "small"})
	if r.status != 201 || r.body["state"] != "creating" || r.body["host_id"] != nil {
		t.Fatalf("create while mac-mini installs: %d %s, want 201 creating with no host", r.status, r.raw)
	}
	if w, _ := r.body["waiting_for_host"].(map[string]any); w["name"] != "mac-mini" || w["provider"] != "mac" || w["hosted_allowed"] != true {
		// hosted_allowed: the plan runs machines on repose's servers, so
		// the wait may offer them (I-1742).
		t.Fatalf("waiting_for_host %v, want mac-mini, mac, hosted_allowed", r.body["waiting_for_host"])
	}
	pid := r.body["id"].(string)
	opID := uuid.MustParse(r.body["op_id"].(string))
	time.Sleep(1500 * time.Millisecond) // several engine ticks
	if op, err := store.GetOp(ctx, e.h.Pool, opID); err != nil || (op.State != "pending" && op.State != "running") {
		t.Fatalf("the waiting create: %+v %v, want it open", op, err)
	}
	if g := e.do(t, tok, "GET", "/projects/"+pid, nil); g.body["state"] != "creating" || g.body["waiting_for_host"] == nil {
		t.Fatalf("read while it waits: %s", g.raw)
	}
	// The Mac registers: the machine is made there.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set state = 'ready', registered_at = $2, join_token_hash = null where id = $1", e.h.HostID, registeredAt); err != nil {
		t.Fatal(err)
	}
	e.h.Engine.Kick()
	if op := e.h.WaitOp(opID); op.State != "done" {
		t.Fatalf("create after the host registered: %s %+v", op.State, op.Error)
	}
	if g := e.do(t, tok, "GET", "/projects/"+pid, nil); g.body["state"] != "running" || g.body["host_id"] != e.h.HostID.String() || g.body["waiting_for_host"] != nil {
		t.Fatalf("after: %s, want running on %s", g.raw, e.h.HostID)
	}

	// A second Mac that never makes it: removed, or its token runs out.
	for _, c := range []struct {
		name, why string
		end       func(hostID string)
	}{
		{"studio", "your host studio was removed before it finished installing", func(hostID string) {
			if d := e.do(t, tok, "DELETE", "/hosts/"+hostID, nil); d.status != 204 {
				t.Fatalf("remove: %d %s", d.status, d.raw)
			}
		}},
		{"air", "your host air did not finish installing within 24 hours of `repose host add`", func(hostID string) {
			if _, err := e.h.Pool.Exec(ctx, "update hosts set join_token_expires_at = now() - interval '1 second' where id = $1", hostID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		h := e.do(t, tok, "POST", "/hosts", map[string]any{"name": c.name})
		if h.status != 201 {
			t.Fatalf("add %s: %d %s", c.name, h.status, h.raw)
		}
		hostID := h.body["id"].(string)
		r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "on-" + c.name, "class": "small", "host": c.name})
		if r.status != 201 || r.body["waiting_for_host"] == nil {
			t.Fatalf("create on %s: %d %s, want it to wait", c.name, r.status, r.raw)
		}
		c.end(hostID)
		e.h.Engine.Kick()
		op := e.waitOp(t, r)
		if op.State != "error" || op.Error["code"] != "capacity" || op.Error["message"] != c.why {
			t.Fatalf("%s: op %s %+v, want capacity %q", c.name, op.State, op.Error, c.why)
		}
		g := e.do(t, tok, "GET", "/projects/"+r.body["id"].(string), nil)
		if msg, _ := g.body["error"].(map[string]any)["message"].(string); g.status != 404 || !strings.Contains(msg, "was not created: "+c.why) {
			t.Fatalf("%s: read after: %d %s", c.name, g.status, g.raw)
		}
	}

	// A destroy while it waits is not refused behind the create.
	if h := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mini-2"}); h.status != 201 {
		t.Fatalf("add mini-2: %d %s", h.status, h.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "notes", "class": "small", "host": "mini-2"})
	if r.status != 201 || r.body["waiting_for_host"] == nil {
		t.Fatalf("create on mini-2: %d %s", r.status, r.raw)
	}
	waiting := uuid.MustParse(r.body["op_id"].(string))
	d := e.do(t, tok, "DELETE", "/projects/"+r.body["id"].(string), nil)
	if d.status != 202 {
		t.Fatalf("destroy while it waits: %d %s, want 202", d.status, d.raw)
	}
	if op := e.waitOp(t, d); op.State != "done" {
		t.Fatalf("destroy: %s %+v", op.State, op.Error)
	}
	if op, err := store.GetOp(ctx, e.h.Pool, waiting); err != nil || op.State != "error" || op.Error["code"] != "cancelled" {
		t.Fatalf("the waiting create after the destroy: %+v %v", op, err)
	}
}

// TestCreateWaitsWhileItsHostFinishesJoining is ENG-404 (DECISIONS
// I-2024): registration spends the join token and leaves the host
// `registering` until its first heartbeat. A create that waited for the
// host read that gap as "never finished installing", was refused and its
// project went, with nothing on the user's channels. It waits through
// the gap now and is made once the host is ready; and a waiting create
// that does fail leaves an event on its project, which notifies.
func TestCreateWaitsWhileItsHostFinishesJoining(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	tok := e.signIn(t, "sub-x86", "box")
	uid := e.exempt(t, "sub-x86")
	var registeredAt *time.Time
	if err := e.h.Pool.QueryRow(ctx, "select registered_at from hosts where id = $1", e.h.HostID).Scan(&registeredAt); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(ctx, `update hosts set owner_account_id = $1, name = 'review-x86', provider = 'linux', state = 'registering',
		registered_at = null, join_token_hash = 'pending', join_token_expires_at = now() + interval '1 hour' where id = $2`, uid, e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "e2e-x-c", "class": "small"})
	if r.status != 201 || r.body["waiting_for_host"] == nil {
		t.Fatalf("create while review-x86 installs: %d %s, want it to wait", r.status, r.raw)
	}
	pid := r.body["id"].(string)
	opID := uuid.MustParse(r.body["op_id"].(string))
	// The box registers: its token is spent, and it is not ready until
	// its first heartbeat.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set registered_at = now(), join_token_hash = null where id = $1", e.h.HostID); err != nil {
		t.Fatal(err)
	}
	e.h.Engine.Kick()
	time.Sleep(1500 * time.Millisecond) // several engine ticks
	if op, err := store.GetOp(ctx, e.h.Pool, opID); err != nil || (op.State != "pending" && op.State != "running") {
		t.Fatalf("the create between registration and the first heartbeat: %+v %v, want it open", op, err)
	}
	if g := e.do(t, tok, "GET", "/projects/"+pid, nil); g.status != 200 || g.body["state"] != "creating" {
		t.Fatalf("read between registration and the first heartbeat: %d %s, want creating", g.status, g.raw)
	}
	// The first heartbeat: ready, and the machine is made there.
	if _, err := e.h.Pool.Exec(ctx, "update hosts set state = 'ready', registered_at = $2 where id = $1", e.h.HostID, registeredAt); err != nil {
		t.Fatal(err)
	}
	e.h.Engine.Kick()
	if op := e.h.WaitOp(opID); op.State != "done" {
		t.Fatalf("create after the host was ready: %s %+v", op.State, op.Error)
	}
	if g := e.do(t, tok, "GET", "/projects/"+pid, nil); g.body["state"] != "running" || g.body["host_id"] != e.h.HostID.String() {
		t.Fatalf("after: %s, want running on the host", g.raw)
	}

	// A host removed while a create waits: the create fails, and the
	// project's events say so.
	h := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "studio"})
	if h.status != 201 {
		t.Fatalf("add studio: %d %s", h.status, h.raw)
	}
	r = e.do(t, tok, "POST", "/projects", map[string]any{"name": "e2e-x-d", "class": "small", "host": "studio"})
	if r.status != 201 || r.body["waiting_for_host"] == nil {
		t.Fatalf("create on studio: %d %s, want it to wait", r.status, r.raw)
	}
	if d := e.do(t, tok, "DELETE", "/hosts/"+h.body["id"].(string), nil); d.status != 204 {
		t.Fatalf("remove studio: %d %s", d.status, d.raw)
	}
	e.h.Engine.Kick()
	if op := e.waitOp(t, r); op.State != "error" {
		t.Fatalf("create on a removed host: %s, want error", op.State)
	}
	var kind, summary string
	if err := e.h.Pool.QueryRow(ctx, "select kind, summary from events where project_id = $1 order by ts desc limit 1", r.body["id"]).Scan(&kind, &summary); err != nil {
		t.Fatalf("no event on the project that was not created: %v", err)
	}
	if kind != "error" || !strings.Contains(summary, "e2e-x-d") {
		t.Fatalf("event %s %q, want an error naming e2e-x-d", kind, summary)
	}
}

// TestHostListSaysUntilWhenAHostCanJoin is ENG-60: a host that has not
// joined carries join_token_expires_at on GET /hosts, so the clients can
// say an install that never finished instead of "waiting" for ever; a
// host that registered carries none.
func TestHostListSaysUntilWhenAHostCanJoin(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-wait", "wait")
	e.exempt(t, "sub-wait")
	if r := e.do(t, tok, "POST", "/hosts", map[string]any{"name": "mac-mini"}); r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	r := e.do(t, tok, "GET", "/hosts", nil)
	if r.status != 200 || len(r.list) != 1 {
		t.Fatalf("list: %d %s", r.status, r.raw)
	}
	row := r.list[0].(map[string]any)
	if row["state"] != "registering" || row["join_token_expires_at"] == nil || row["join_token"] != nil {
		t.Fatalf("a waiting host: %v, want registering with join_token_expires_at and no token", row)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set state = 'ready', registered_at = now() where name = 'mac-mini'"); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, tok, "GET", "/hosts", nil)
	if row := r.list[0].(map[string]any); row["join_token_expires_at"] != nil {
		t.Fatalf("a registered host carries join_token_expires_at: %v", row)
	}
}

// A name taken again after its host was removed is audited as the reuse
// it is (I-1746): the row, and its id, are the removed host's.
func TestReAddingARemovedHostsNameIsAuditedAsAReuse(t *testing.T) {
	e := newEnv(t)
	a := e.signIn(t, "sub-a", "ana")
	e.exempt(t, "sub-a")
	r := e.do(t, a, "POST", "/hosts", map[string]any{"name": "box-b"})
	if r.status != 201 {
		t.Fatalf("add: %d %s", r.status, r.raw)
	}
	id, _ := r.body["id"].(string)
	if r := e.do(t, a, "DELETE", "/hosts/"+id, nil); r.status/100 != 2 {
		t.Fatalf("remove: %d %s", r.status, r.raw)
	}
	if r = e.do(t, a, "POST", "/hosts", map[string]any{"name": "box-b"}); r.status != 201 || r.body["id"] != id {
		t.Fatalf("add again: %d %s, want 201 with id %s", r.status, r.raw, id)
	}
	if _, ok := r.body["last_heartbeat_at"]; ok {
		t.Fatalf("a host that has never answered carries last_heartbeat_at: %s", r.raw)
	}
	var first, again int
	if err := e.h.Pool.QueryRow(e.h.Ctx, `select count(*) filter (where detail->>'reissue' = 'false'), count(*) filter (where detail->>'reissue' = 'true')
		from audit_log where action = 'host_add' and target = 'box-b'`).Scan(&first, &again); err != nil || first != 1 || again != 1 {
		t.Fatalf("host_add audit rows: first %d, reuse %d (%v), want 1 and 1", first, again, err)
	}
}
