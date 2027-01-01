package httpapi_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/api/idle"
	"github.com/heracraft/repose/internal/api/resting"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
)

// restingEnv is a signed-in user with one running machine on the fake
// host, which carries the `pause` feature in its Hello.
type restingEnv struct {
	e   *env
	tok string
	u   *store.User
	p   *store.Project
}

func newRestingEnv(t *testing.T, handle string) *restingEnv {
	t.Helper()
	e := newEnv(t)
	tok := e.signIn(t, "sub-"+handle, handle)
	me := e.do(t, tok, "GET", "/me", nil)
	u, err := store.GetUser(e.h.Ctx, e.h.Pool, uuid.MustParse(me.body["id"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	p := e.h.CreateRunning(u, handle+"-box")
	return &restingEnv{e: e, tok: tok, u: u, p: p}
}

// sample inserts one minute of a project's history. resting is the marker
// hostd sets for a paused guest, which keeps guestd_ok true and repeats
// the last guest-written signals (DECISIONS I-818).
func (r *restingEnv) sample(t *testing.T, ts time.Time, s sampleRow) {
	t.Helper()
	ctx := r.e.h.Ctx
	if err := db.EnsurePartitions(ctx, r.e.h.Pool, ts); err != nil {
		t.Fatal(err)
	}
	var tier, held *string
	if s.tier != "" {
		tier = &s.tier
	}
	if s.held != "" {
		held = &s.held
	}
	if _, err := r.e.h.Pool.Exec(ctx, `insert into meter_samples
		(ts, project_id, host_id, state, class, cpu_ns, net_rx, net_tx, ssh_sessions, tmux_clients, agents, guestd_ok, resting, resting_tier, freeze_held)
		values ($1, $2, $3, 'running', 'large', $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12, $13)`,
		ts, r.p.ID, r.p.HostID, s.cpuNs, s.netRx, s.netTx, s.ssh, s.tmux, s.agents(), s.guestdOK(), s.resting, tier, held); err != nil {
		t.Fatal(err)
	}
}

type sampleRow struct {
	cpuNs, netRx, netTx int64
	ssh, tmux           int
	agent               string
	noGuestd            bool
	resting             bool
	// tier is resting_tier (DECISIONS I-1818): "" for null.
	tier string
	// held is freeze_held (DECISIONS I-2022): "" for null.
	held string
}

func (s sampleRow) agents() string {
	if s.agent == "" {
		return `[]`
	}
	return fmt.Sprintf(`[{"agent":"claude","window":"claude","state":%q}]`, s.agent)
}

func (s sampleRow) guestdOK() bool { return !s.noGuestd }

// quiet is a minute that counts toward a rest: nobody attached, the agent
// at its prompt, no CPU and no network.
var quiet = sampleRow{agent: "idle"}

// quietStretch writes the Samples quiet minutes the rule asks for, newest
// one minute old.
func (r *restingEnv) quietStretch(t *testing.T, s sampleRow) {
	t.Helper()
	now := time.Now().UTC()
	for i := resting.Samples; i >= 1; i-- {
		r.sample(t, now.Add(-time.Duration(i)*time.Minute), s)
	}
}

// upFor backdates started_at so the machine has been running long enough
// to rest.
func (r *restingEnv) upFor(t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set started_at = $2 where id = $1", r.p.ID, time.Now().Add(-d)); err != nil {
		t.Fatal(err)
	}
}

// events counts the project's event rows, the ones `repose events` and
// the dashboard show.
func eventRows(t *testing.T, r *restingEnv) int {
	t.Helper()
	var n int
	if err := r.e.h.Pool.QueryRow(r.e.h.Ctx, "select count(*) from events where project_id = $1", r.p.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *restingEnv) project(t *testing.T) map[string]any {
	t.Helper()
	res := r.e.do(t, r.tok, "GET", "/projects/"+r.p.ID.String(), nil)
	if res.status != 200 {
		t.Fatalf("get project: %d %s", res.status, res.raw)
	}
	return res.body
}

// TestRestRuleSendsOnePausePerQuietMachine is the §3 rule as one read:
// fifteen quiet minutes in a row, no op, no gateway session, keep_awake
// off, on a host whose Hello named `pause` (DECISIONS I-818).
func TestRestRuleSendsOnePausePerQuietMachine(t *testing.T) {
	r := newRestingEnv(t, "resta")
	ctx := r.e.h.Ctx
	r.upFor(t, time.Hour)
	r.quietStretch(t, quiet)

	cs, err := r.e.h.Resting.Candidates(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].ProjectID != r.p.ID {
		t.Fatalf("candidates %+v, want just %s", cs, r.p.ID)
	}
	before := eventRows(t, r)
	n, err := r.e.h.Resting.Once(ctx)
	if err != nil || n != 1 {
		t.Fatalf("pass sent %d err %v", n, err)
	}
	// hostd pauses, raises GuestResting, and the marker lands on the row
	// and on the Project, with no event a user reads and no notification
	// (the brief's S6).
	r.e.h.WaitFor("the resting marker", func() bool { return r.e.h.Project(r.p.ID).RestingSince != nil })
	body := r.project(t)
	v, ok := body["resting"].(map[string]any)
	if !ok || v["since"] == nil {
		t.Fatalf("no resting on the project: %v", body["resting"])
	}
	if body["state"] != "running" {
		t.Fatalf("state %v, want running: resting is a marker, never a state", body["state"])
	}
	if after := eventRows(t, r); after != before {
		t.Fatalf("a pause wrote %d events a user reads", after-before)
	}
	// Already resting: the rule does not ask again.
	if cs, err := r.e.h.Resting.Candidates(ctx, time.Now()); err != nil || len(cs) != 0 {
		t.Fatalf("candidates while resting: %+v %v", cs, err)
	}
}

// TestRestRuleHoldsEveryTerm: each term of §3 on its own keeps a machine
// awake. Every case is the quiet stretch with one thing changed.
func TestRestRuleHoldsEveryTerm(t *testing.T) {
	cases := []struct {
		name  string
		rows  sampleRow
		setup func(t *testing.T, r *restingEnv)
	}{
		{"an ssh session", sampleRow{agent: "idle", ssh: 1}, nil},
		{"a tmux client", sampleRow{agent: "idle", tmux: 1}, nil},
		{"an agent at work", sampleRow{agent: "working"}, nil},
		{"an agent in an unknown state", sampleRow{agent: "unknown"}, nil},
		{"guestd not answering", sampleRow{agent: "idle", noGuestd: true}, nil},
		{"CPU over the threshold", sampleRow{agent: "idle", cpuNs: resting.CPUNsPerSample}, nil},
		{"network over the threshold", sampleRow{agent: "idle", netRx: resting.NetBytesPerSample / 2, netTx: resting.NetBytesPerSample / 2}, nil},
		{"keep_awake", quiet, func(t *testing.T, r *restingEnv) {
			if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set keep_awake = true where id = $1", r.p.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"an open gateway session", quiet, func(t *testing.T, r *restingEnv) {
			if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "insert into gateway_sessions (project_id, cert_serial, session_id) values ($1, 7, 'relay')", r.p.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"recent interactive workspace activity", quiet, func(t *testing.T, r *restingEnv) {
			if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set workspace_active_at = now() - interval '5 minutes' where id = $1", r.p.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"an op in flight", quiet, func(t *testing.T, r *restingEnv) {
			if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "insert into ops (id, project_id, kind, state, params, created_at) values ($1, $2, 'snapshot', 'pending', '{}'::jsonb, now())", store.NewID(), r.p.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"up for less than the window", quiet, func(t *testing.T, r *restingEnv) {
			r.upFor(t, time.Minute)
		}},
		// An open repose-ask question holds a machine awake (I-822): the
		// guest's clock keeps running while it rests while the sweep
		// that expires questions cannot, so a machine that rested an
		// hour comes back with every open question already past its
		// expiry and the agent waiting on one is told nobody answered.
		// The agent is in needs_input, which the rule otherwise lets
		// rest, so this term is what makes that safe -- and it was the
		// one term with no test.
		{"an open repose-ask question", quiet, func(t *testing.T, r *restingEnv) {
			if _, err := r.e.h.Pool.Exec(r.e.h.Ctx,
				`insert into questions (id, project_id, guest_id, event_id, agent, text, state, expires_at)
				 values ($1, $2, $3, $4, 'claude', 'which branch?', 'pending', now() + interval '20 minutes')`,
				store.NewID(), r.p.ID, store.NewID(), store.NewID()); err != nil {
				t.Fatal(err)
			}
		}},
		{"the host unreachable", quiet, func(t *testing.T, r *restingEnv) {
			if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set host_unreachable = true where id = $1", r.p.ID); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRestingEnv(t, fmt.Sprintf("term%d", i))
			r.upFor(t, time.Hour)
			r.quietStretch(t, c.rows)
			if c.setup != nil {
				c.setup(t, r)
			}
			cs, err := r.e.h.Resting.Candidates(r.e.h.Ctx, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if len(cs) != 0 {
				t.Fatalf("%s: the machine was asked to rest anyway", c.name)
			}
		})
	}
}

// TestRestRuleNeedsAFullStretch: fourteen quiet minutes are not fifteen,
// and fifteen spread over an hour are a sampler that skipped.
func TestRestRuleNeedsAFullStretch(t *testing.T) {
	r := newRestingEnv(t, "stretch")
	ctx := r.e.h.Ctx
	r.upFor(t, 3*time.Hour)
	now := time.Now().UTC()
	for i := resting.Samples - 1; i >= 1; i-- {
		r.sample(t, now.Add(-time.Duration(i)*time.Minute), quiet)
	}
	if cs, err := r.e.h.Resting.Candidates(ctx, now); err != nil || len(cs) != 0 {
		t.Fatalf("14 samples: %+v %v", cs, err)
	}
	// The fifteenth, an hour back: the count is right and the window is not.
	r.sample(t, now.Add(-time.Hour), quiet)
	if cs, err := r.e.h.Resting.Candidates(ctx, now); err != nil || len(cs) != 0 {
		t.Fatalf("15 samples over an hour: %+v %v", cs, err)
	}
	r.sample(t, now.Add(-time.Duration(resting.Samples)*time.Minute), quiet)
	if cs, err := r.e.h.Resting.Candidates(ctx, now); err != nil || len(cs) != 1 {
		t.Fatalf("15 quiet minutes in a row: %+v %v", cs, err)
	}
}

// TestRestRuleToleratesADroppedMinuteButNotAStaleSampler: the api drops a
// whole minute for every guest on a host when it cannot write that
// minute's partition, and hostd's own 60 s tick slips because it samples
// guests in series. Window carries slack for a few such minutes; what it
// must not tolerate is a sampler that stopped, because silence says
// nothing about who is attached.
func TestRestRuleToleratesADroppedMinuteButNotAStaleSampler(t *testing.T) {
	r := newRestingEnv(t, "gap")
	ctx := r.e.h.Ctx
	r.upFor(t, 3*time.Hour)
	now := time.Now().UTC()
	// Fifteen quiet samples with two minutes missing in the middle.
	at := 0
	for i := 0; i < resting.Samples; i++ {
		if i == 7 {
			at += 2 // the minutes the sampler did not send
		}
		r.sample(t, now.Add(-time.Duration(at)*time.Minute), quiet)
		at++
	}
	cs, err := r.e.h.Resting.Candidates(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 {
		t.Fatalf("a stretch with two dropped minutes was refused: %+v", cs)
	}
	// The same stretch, but nothing since: a host that stopped reporting.
	r2 := newRestingEnv(t, "stale")
	r2.upFor(t, 3*time.Hour)
	for i := 0; i < resting.Samples; i++ {
		r2.sample(t, now.Add(-time.Duration(i+12)*time.Minute), quiet)
	}
	cs2, err := r2.e.h.Resting.Candidates(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(cs2) != 0 {
		t.Fatalf("a machine whose newest sample is 12 minutes old was asked to rest: %+v", cs2)
	}
}

// TestStartOnAFrozenMachineDoesNotRebootIt is the §5 checklist item: a
// resting sample leaves guestdDead false, so `repose start` and the
// dashboard's Start refuse as "already running" instead of enqueueing
// the restart, which is a stop and a start and would lose every process
// (DECISIONS I-818).
func TestStartOnAFrozenMachineDoesNotRebootIt(t *testing.T) {
	// The control first: the same sample without the marker is a dead
	// guestd, and that does reboot.
	dead := newRestingEnv(t, "deadg")
	dead.upFor(t, time.Hour) // a sample older than started_at says nothing (I-225)
	dead.sample(t, time.Now().UTC().Add(-30*time.Second), sampleRow{agent: "idle", noGuestd: true})
	res := dead.e.do(t, dead.tok, "POST", "/projects/"+dead.p.ID.String()+"/start", nil)
	if res.status != 202 || res.body["restart"] != true {
		t.Fatalf("a dead guestd must still restart: %d %s", res.status, res.raw)
	}

	r := newRestingEnv(t, "frozen")
	r.upFor(t, time.Hour)
	// The one sample shape a paused guest produces, and the shape that
	// would still be wrong if hostd ever stopped keeping guestd_ok true:
	// resting with guestd not answering.
	r.sample(t, time.Now().UTC().Add(-30*time.Second), sampleRow{agent: "idle", noGuestd: true, resting: true})
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	res = r.e.do(t, r.tok, "POST", "/projects/"+r.p.ID.String()+"/start", nil)
	if res.status != 409 {
		t.Fatalf("start on a frozen machine: %d %s, want 409 conflict and no restart", res.status, res.raw)
	}
	var ops int
	if err := r.e.h.Pool.QueryRow(r.e.h.Ctx, "select count(*) from ops where project_id = $1 and kind = 'start'", r.p.ID).Scan(&ops); err != nil {
		t.Fatal(err)
	}
	if ops != 0 {
		t.Fatalf("%d start ops were enqueued for a frozen machine", ops)
	}
	if p := r.e.h.Project(r.p.ID); p.State != "running" || p.RestingSince == nil {
		t.Fatalf("after the refused start: state %s resting_since %v", p.State, p.RestingSince)
	}
}

// TestKeepAwakeHostedRefusedAndOwnHostAllowed: hosted fleet machines cannot be
// pinned awake via PATCH /projects/:id {keep_awake: true} (400 invalid), while
// keep_awake: false stays allowed everywhere and own-hardware projects keep the
// switch and wake immediately (DECISIONS I-820, I-2354).
func TestKeepAwakeTakesEffectAtOnce(t *testing.T) {
	r := newRestingEnv(t, "keepa")
	if v := r.project(t)["keep_awake"]; v != false {
		t.Fatalf("keep_awake %v, want false by default", v)
	}
	// Hosted fleet project: keep_awake: true is refused.
	if res := r.e.do(t, r.tok, "PATCH", "/projects/"+r.p.ID.String(), map[string]any{"keep_awake": true}); res.status != 400 {
		t.Fatalf("hosted keep_awake=true: %d %s, want 400", res.status, res.raw)
	}
	if r.e.h.Project(r.p.ID).KeepAwake {
		t.Fatal("refused hosted patch wrote keep_awake")
	}
	// Turning keep_awake off remains accepted on hosted projects.
	if res := r.e.do(t, r.tok, "PATCH", "/projects/"+r.p.ID.String(), map[string]any{"keep_awake": false}); res.status != 200 {
		t.Fatalf("hosted keep_awake=false: %d %s, want 200", res.status, res.raw)
	}
	// Own-hardware project: keep_awake: true is stored and wakes a resting guest.
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update hosts set owner_account_id = $1 where id = $2", r.u.ID, r.e.h.HostID); err != nil {
		t.Fatal(err)
	}
	r.e.h.Fake.SetResting(r.p.GuestID.String(), true)
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	res := r.e.do(t, r.tok, "PATCH", "/projects/"+r.p.ID.String(), map[string]any{"keep_awake": true})
	if res.status != 200 {
		t.Fatalf("own-host patch: %d %s", res.status, res.raw)
	}
	p := r.e.h.Project(r.p.ID)
	if !p.KeepAwake {
		t.Fatal("keep_awake was not stored")
	}
	if p.RestingSince != nil {
		t.Fatal("the machine was left frozen after keep_awake went on")
	}
	for _, g := range r.e.h.Fake.Guests() {
		if g.Resting {
			t.Fatal("the guest was left paused on its host")
		}
	}
	if v := r.project(t)["keep_awake"]; v != true {
		t.Fatalf("keep_awake %v after the patch", v)
	}
}

// TestInternalRouteAndWake is the gateway's half: the route carries the
// flag, and the wake resumes the machine and answers whether it was
// frozen (DECISIONS I-818).
func TestInternalRouteAndWake(t *testing.T) {
	r := newRestingEnv(t, "gwwake")
	login := r.p.Slug + ".gwwake"
	route := r.e.internalDo(t, "GET", "/internal/route?login="+login, nil)
	if route.status != 200 || route.body["resting"] != false {
		t.Fatalf("route of an awake machine: %d %s", route.status, route.raw)
	}

	r.e.h.Fake.SetResting(r.p.GuestID.String(), true)
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	route = r.e.internalDo(t, "GET", "/internal/route?login="+login, nil)
	if route.body["resting"] != true || route.body["state"] != "running" {
		t.Fatalf("route of a frozen machine: %s", route.raw)
	}

	res := r.e.internalDo(t, "POST", "/internal/wake", map[string]any{"project_id": r.p.ID.String(), "reason": "connect"})
	if res.status != 200 || res.body["was_resting"] != true {
		t.Fatalf("wake: %d %s", res.status, res.raw)
	}
	if p := r.e.h.Project(r.p.ID); p.RestingSince != nil {
		t.Fatal("the marker survived the wake")
	}
	// Idempotent: asked for again on a machine that is awake, it answers
	// was_resting false rather than failing, which is what makes the
	// gateway's five-second route cache harmless in both directions.
	res = r.e.internalDo(t, "POST", "/internal/wake", map[string]any{"project_id": r.p.ID.String()})
	if res.status != 200 || res.body["was_resting"] != false {
		t.Fatalf("second wake: %d %s", res.status, res.raw)
	}
}

// TestFrozenStretchStillRaisesTheUnusedNotice is the §5 checklist item:
// a machine that rests still counts as unused, so the 24-hour notice
// (I-262, I-617) still fires once for a forgotten machine. It is what
// keeps the pause from hiding exactly the machines it targets.
func TestFrozenStretchStillRaisesTheUnusedNotice(t *testing.T) {
	r := newRestingEnv(t, "unused")
	ctx := r.e.h.Ctx
	now := time.Now().UTC().Truncate(time.Second)
	started := now.Add(-30 * time.Hour)
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set started_at = $2 where id = $1", r.p.ID, started); err != nil {
		t.Fatal(err)
	}
	// Quiet for fifteen minutes, then frozen for the rest of the day:
	// hostd keeps guestd_ok true and repeats the last signals, so every
	// one of these minutes reads as unused.
	for i := 29; i >= 1; i-- {
		r.sample(t, now.Add(-time.Duration(i)*time.Hour), sampleRow{agent: "idle", resting: true})
	}
	r.sample(t, now.Add(-time.Minute), sampleRow{agent: "idle", resting: true})
	warner := &idle.Warner{Pool: r.e.h.Pool, Events: r.e.h.Events}
	n, err := warner.Run(ctx, now)
	if err != nil || n != 1 {
		t.Fatalf("warner over a frozen stretch: n=%d err=%v", n, err)
	}
	// Once per stretch, as before.
	if n, err := warner.Run(ctx, now.Add(time.Hour)); err != nil || n != 0 {
		t.Fatalf("warned twice: n=%d err=%v", n, err)
	}
	body := r.project(t)
	if v, ok := body["idle"].(map[string]any); !ok || v["since"] == nil {
		t.Fatalf("a frozen machine stopped being unused: %v", body["idle"])
	}
}

// TestRestingMarkerIsReconciledFromHello: the marker must survive an api
// restart and a lost event, so hostd carries it on every Hello and the
// api writes what the host says (DECISIONS I-818, CLAUDE.md's reconcile
// rule).
func TestRestingMarkerIsReconciledFromHello(t *testing.T) {
	r := newRestingEnv(t, "reconc")
	ctx := r.e.h.Ctx
	// The host has the guest paused and the api's row says nothing: the
	// event went missing, or this api process never saw it.
	r.e.h.Fake.SetResting(r.p.GuestID.String(), true)
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_since = null where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	r.e.h.ReconnectHost(t)
	r.e.h.WaitFor("the marker from Hello", func() bool { return r.e.h.Project(r.p.ID).RestingSince != nil })

	// The other way round: the row says frozen and the host says awake.
	r.e.h.Fake.SetResting(r.p.GuestID.String(), false)
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	r.e.h.ReconnectHost(t)
	r.e.h.WaitFor("the marker cleared from Hello", func() bool { return r.e.h.Project(r.p.ID).RestingSince == nil })
}

// TestHelloAndEventReconcileFrozenTier verifies ENG-456 (DECISIONS I-2098):
// Hello and GuestResting reconcile projects.resting_tier ("frozen") even when
// resting_since was already set (e.g. after a failed thaw cleared resting_tier)
// or was missing, GET /projects reflects tier="frozen" immediately without
// waiting for a meter sample, and waking clears resting_tier cleanly.
func TestHelloAndEventReconcileFrozenTier(t *testing.T) {
	r := newRestingEnv(t, "reconfz")
	ctx := r.e.h.Ctx

	// 1. GuestResting event with tier="frozen" sets projects.resting_tier
	// immediately and GET /projects reports tier="frozen" with no sample.
	r.e.h.Fake.SetRestingTier(r.p.GuestID.String(), true, "frozen")
	r.e.h.WaitFor("frozen tier from GuestResting", func() bool {
		p := r.e.h.Project(r.p.ID)
		return p.RestingSince != nil && p.RestingTier != nil && *p.RestingTier == "frozen"
	})
	body := r.project(t)
	rest, ok := body["resting"].(map[string]any)
	if !ok || rest["tier"] != "frozen" {
		t.Fatalf("GET /projects after frozen GuestResting: resting=%v, want tier=frozen", body["resting"])
	}

	// 2. Simulate a failed thaw (billing.Gate.Thaw clears resting_tier = null,
	// resting_tier_at = now() while resting_since stays set). Reconnecting host
	// sends Hello with resting_tier="frozen" and reconciles projects.resting_tier.
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_tier = null, resting_tier_at = now() - interval '1 second' where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	r.e.h.ReconnectHost(t)
	r.e.h.WaitFor("frozen tier reconciled from Hello", func() bool {
		p := r.e.h.Project(r.p.ID)
		return p.RestingSince != nil && p.RestingTier != nil && *p.RestingTier == "frozen"
	})
	body = r.project(t)
	if rest, ok := body["resting"].(map[string]any); !ok || rest["tier"] != "frozen" {
		t.Fatalf("GET /projects after Hello reconcile: resting=%v, want tier=frozen", body["resting"])
	}

	// 3. Simulate missing both resting_since and resting_tier on the API DB
	// while the host holds the guest frozen. Hello restores both.
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_since = null, resting_tier = null, resting_tier_at = null where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	r.e.h.ReconnectHost(t)
	r.e.h.WaitFor("resting_since and frozen tier restored from Hello", func() bool {
		p := r.e.h.Project(r.p.ID)
		return p.RestingSince != nil && p.RestingTier != nil && *p.RestingTier == "frozen" && p.RestingTierAt != nil && !p.RestingTierAt.Before(*p.RestingSince)
	})

	// 4. Host reports awake in Hello: resting_since, resting_tier, and
	// resting_tier_at are all cleared.
	r.e.h.Fake.SetResting(r.p.GuestID.String(), false)
	r.e.h.WaitFor("resting cleared", func() bool {
		p := r.e.h.Project(r.p.ID)
		return p.RestingSince == nil && p.RestingTier == nil && p.RestingTierAt == nil
	})
}

// TestAnswerWakesAFrozenMachineFirst: a paused agent waiting at
// `needs_input` is only safe to leave because the answer wakes it
// (DECISIONS I-818). The delivery goes straight to the host, outside the
// op engine, so the wake is asked for there too.
func TestAnswerWakesAFrozenMachineFirst(t *testing.T) {
	a := newAskEnv(t, "frozenask")
	qid := a.ask(t, "Drop the legacy sessions table?", []string{"yes", "no"}, 1800)
	// The machine freezes while the question waits.
	a.h.Fake.SetResting(a.p.GuestID.String(), true)
	a.h.WaitFor("the resting marker", func() bool { return a.h.Project(a.p.ID).RestingSince != nil })
	r := a.do(t, a.tok, "POST", "/projects/"+a.p.ID.String()+"/questions/"+qid.String()+"/answer", map[string]any{"answer": "yes"})
	if r.status != 200 {
		t.Fatalf("answer: %d %s", r.status, r.raw)
	}
	// The question is still the project's: the pause is not a state
	// change, so nothing cancelled it.
	var state string
	if err := a.h.Pool.QueryRow(a.h.Ctx, "select state from questions where id = $1", qid).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "answered" {
		t.Fatalf("question state %s: a pause must not cancel a pending question", state)
	}
	if err := a.h.Questions.Once(a.h.Ctx); err != nil {
		t.Fatal(err)
	}
	a.h.WaitFor("the answer at the guest", func() bool {
		got := a.h.Fake.Answer(qid.String())
		return got != nil && got.Status == "answered" && got.Answer == "yes"
	})
	for _, g := range a.h.Fake.Guests() {
		if g.Resting {
			t.Fatal("the answer was delivered without waking the machine")
		}
	}
}

// TestRestRuleCountsAHostThatDoesNotPause is the dry run (DECISIONS
// I-844): the rule evaluates for every running project, and a project
// whose host does not take pauses is picked, counted and sent nothing.
// Before this the feature sat in the rule's WHERE clause, so a fleet with
// the switch off produced no rows and the days before a release said
// nothing about what the rule would do.
func TestRestRuleCountsAHostThatDoesNotPause(t *testing.T) {
	r := newRestingEnv(t, "dryrun")
	ctx := r.e.h.Ctx
	r.upFor(t, time.Hour)
	r.quietStretch(t, quiet)

	// The host stops naming the feature, which is what every host does
	// until `repose.host.pauseIdle` is set on it.
	if _, err := r.e.h.Pool.Exec(ctx,
		"update hosts set features = array_remove(features, $1) where id = (select host_id from projects where id = $2)",
		resting.Feature, r.p.ID); err != nil {
		t.Fatal(err)
	}

	cs, err := r.e.h.Resting.Candidates(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].ProjectID != r.p.ID {
		t.Fatalf("the rule stopped seeing the machine: %+v", cs)
	}
	if cs[0].HostPauses {
		t.Fatal("the candidate says its host pauses; the feature was removed")
	}

	var paused, would int
	r.e.h.Resting.CountCandidates = func(p, w int) { paused, would = p, w }
	n, err := r.e.h.Resting.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("Once sent %d pauses to a host that does not take them", n)
	}
	if paused != 0 || would != 1 {
		t.Fatalf("counted paused=%d would_rest=%d, want 0 and 1", paused, would)
	}
	// And nothing touched the machine: no marker, so no client reads it
	// as frozen.
	if r.e.h.Project(r.p.ID).RestingSince != nil {
		t.Fatal("a machine on a host that does not pause was marked resting")
	}
}

// POST /projects/:id/wake (DECISIONS I-1682): the CLI asks for the wake
// the moment it reads a resting machine, beside its ssh handshake; a
// machine that is not resting answers was_resting false and nothing is
// sent to its host.
func TestWakeRouteWakesAFrozenMachine(t *testing.T) {
	r := newRestingEnv(t, "wakeme")
	res := r.e.do(t, r.tok, "POST", "/projects/"+r.p.ID.String()+"/wake", nil)
	if res.status != 200 || res.body["was_resting"] != false {
		t.Fatalf("awake machine: %d %s", res.status, res.raw)
	}
	r.e.h.Fake.SetResting(r.p.GuestID.String(), true)
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	res = r.e.do(t, r.tok, "POST", "/projects/"+r.p.ID.String()+"/wake", nil)
	if res.status != 200 || res.body["was_resting"] != true {
		t.Fatalf("frozen machine: %d %s", res.status, res.raw)
	}
	if p := r.e.h.Project(r.p.ID); p.RestingSince != nil {
		t.Fatal("still frozen after the wake")
	}
	other := r.e.signIn(t, "sub-wake-other", "stranger")
	if res := r.e.do(t, other, "POST", "/projects/"+r.p.ID.String()+"/wake", nil); res.status != 404 {
		t.Fatalf("another user's wake: %d %s", res.status, res.raw)
	}
}

// DECISIONS I-1712: a wake of a machine resting as a save its locked Mac
// cannot read is answered at once, 409 with what it waits for, and the
// machine stays resting.
func TestWakeRouteSaysWhatAHeldMachineWaitsFor(t *testing.T) {
	r := newRestingEnv(t, "heldm")
	r.e.h.Fake.SetResting(r.p.GuestID.String(), true)
	r.e.h.Fake.SetWakeWaits("unlock")
	if _, err := r.e.h.Pool.Exec(r.e.h.Ctx, "update projects set resting_since = now() where id = $1", r.p.ID); err != nil {
		t.Fatal(err)
	}
	res := r.e.do(t, r.tok, "POST", "/projects/"+r.p.ID.String()+"/wake", nil)
	if res.status != 409 || detailOf(t, res)["reason"] != "waits_for_unlock" {
		t.Fatalf("held wake: %d %s", res.status, res.raw)
	}
	if msg, _ := res.body["error"].(map[string]any)["message"].(string); msg != r.p.Slug+" is frozen and wakes once you unlock its Mac; its memory is kept" {
		t.Fatalf("message %q", msg)
	}
	if p := r.e.h.Project(r.p.ID); p.RestingSince == nil {
		t.Fatal("a held wake cleared resting")
	}
}

// TestRestingSaysItsTier: a resting machine is `paused` until its newest
// sample from this rest says `frozen` (DECISIONS I-1818); a frozen sample
// from before the rest began says nothing about this one, and a hostd
// that sends no tier reads as paused.
func TestRestingSaysItsTier(t *testing.T) {
	r := newRestingEnv(t, "tiers")
	ctx := r.e.h.Ctx
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-2 * time.Hour)
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_since = $2, started_at = $3 where id = $1", r.p.ID, since, now.Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	tier := func() any {
		t.Helper()
		rest, ok := r.project(t)["resting"].(map[string]any)
		if !ok {
			t.Fatal("no resting on a resting machine")
		}
		return rest["tier"]
	}
	r.sample(t, since.Add(-time.Hour), sampleRow{agent: "idle", resting: true, tier: "frozen"})
	if got := tier(); got != "paused" {
		t.Fatalf("a frozen sample from an earlier rest: tier %v, want paused", got)
	}
	r.sample(t, now.Add(-90*time.Minute), sampleRow{agent: "idle", resting: true})
	if got := tier(); got != "paused" {
		t.Fatalf("a hostd that sends no tier: %v, want paused", got)
	}
	r.sample(t, now.Add(-time.Minute), sampleRow{agent: "idle", resting: true, tier: "frozen"})
	if got := tier(); got != "frozen" {
		t.Fatalf("frozen sample in this rest: tier %v, want frozen", got)
	}
}

// I-2352: a machine with a webhook URL is no longer banned from freezing:
// Candidates returns StayPaused=false whether or not the project has routes,
// and incoming webhook deliveries wake frozen machines on demand.
func TestRestRuleAllowsMachineWithAWebhookToFreeze(t *testing.T) {
	r := newRestingEnv(t, "hooked")
	ctx := r.e.h.Ctx
	r.upFor(t, time.Hour)
	r.quietStretch(t, quiet)
	stay := func() bool {
		t.Helper()
		cs, err := r.e.h.Resting.Candidates(ctx, time.Now())
		if err != nil || len(cs) != 1 {
			t.Fatalf("candidates %+v %v", cs, err)
		}
		return cs[0].StayPaused
	}
	if stay() {
		t.Fatal("a machine with no webhook URL kept paused")
	}
	if _, err := r.e.h.Pool.Exec(ctx, `insert into webhook_routes (id, project_id, name, port, path, token_sha256, ciphertext, dek_wrapped, kv_key_version) values ($1, $2, 'gh', 8080, '/', $3, '\x00', '\x00', 'v1')`,
		store.NewID(), r.p.ID, []byte("0123456789abcdef0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	if stay() {
		t.Fatal("a machine with a webhook URL was still marked stay_paused")
	}
}

// ENG-402 (DECISIONS I-2022): a machine kept paused past the freeze line
// says why, in `resting.not_frozen` and in one not_frozen event per rest.
// A word from an earlier rest says nothing about this one, and a frozen
// machine carries none.
func TestRestingSaysWhyItIsNotFrozen(t *testing.T) {
	r := newRestingEnv(t, "held")
	ctx := r.e.h.Ctx
	now := time.Now().UTC().Truncate(time.Second)
	since := now.Add(-2 * time.Hour)
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_since = $2, started_at = $3 where id = $1", r.p.ID, since, now.Add(-5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	notFrozen := func() any {
		t.Helper()
		rest, ok := r.project(t)["resting"].(map[string]any)
		if !ok {
			t.Fatal("no resting on a resting machine")
		}
		return rest["not_frozen"]
	}
	warner := &resting.HeldWarner{Pool: r.e.h.Pool, Events: r.e.h.Events}
	r.sample(t, since.Add(-time.Hour), sampleRow{agent: "idle", resting: true, tier: "paused", held: "webhook"})
	if got := notFrozen(); got != nil {
		t.Fatalf("a word from an earlier rest: not_frozen %v", got)
	}
	if n, err := warner.Run(ctx, now); err != nil || n != 0 {
		t.Fatalf("event from an earlier rest: n=%d err=%v", n, err)
	}
	r.sample(t, now.Add(-2*time.Minute), sampleRow{agent: "idle", resting: true, tier: "paused", held: "webhook"})
	if got := notFrozen(); got != "webhook" {
		t.Fatalf("not_frozen %v, want webhook", got)
	}
	if n, err := warner.Run(ctx, now); err != nil || n != 1 {
		t.Fatalf("event: n=%d err=%v, want one", n, err)
	}
	r.sample(t, now.Add(-time.Minute), sampleRow{agent: "idle", resting: true, tier: "paused", held: "webhook"})
	if n, err := warner.Run(ctx, now.Add(time.Minute)); err != nil || n != 0 {
		t.Fatalf("second event in one rest: n=%d err=%v", n, err)
	}
	var kind string
	if err := r.e.h.Pool.QueryRow(ctx, "select kind from events where project_id = $1 and kind = $2", r.p.ID, resting.HeldKind).Scan(&kind); err != nil {
		t.Fatalf("no not_frozen event: %v", err)
	}
	r.sample(t, now, sampleRow{agent: "idle", resting: true, tier: "frozen"})
	if got := notFrozen(); got != nil {
		t.Fatalf("a frozen machine: not_frozen %v", got)
	}
}

// ENG-414 (DECISIONS I-2026): `repose ls` read an agent working 35 s
// after it went idle, because the agent's state came from the minute's
// sample only. A hook event since the sample says the state now; one
// from before the sample says nothing.
func TestAgentStateFollowsHookEventsSinceTheSample(t *testing.T) {
	r := newRestingEnv(t, "hooks")
	ctx := r.e.h.Ctx
	now := time.Now().UTC().Truncate(time.Second)
	state := func() any {
		t.Helper()
		sig, _ := r.project(t)["signals"].(map[string]any)
		agents, _ := sig["agents"].([]any)
		if len(agents) != 1 {
			t.Fatalf("agents %v", sig["agents"])
		}
		return agents[0].(map[string]any)["state"]
	}
	insert := func(ts time.Time, kind string) {
		t.Helper()
		if _, _, err := r.e.h.Events.Insert(ctx, events.Incoming{ProjectID: r.p.ID, TS: ts, Kind: kind, Agent: "claude", Window: "claude", Summary: "turn", Source: "hook"}); err != nil {
			t.Fatal(err)
		}
	}
	insert(now.Add(-2*time.Minute), "completed")
	r.sample(t, now.Add(-40*time.Second), sampleRow{agent: "working"})
	if got := state(); got != "working" {
		t.Fatalf("an event before the sample changed the state: %v", got)
	}
	insert(now.Add(-5*time.Second), "completed")
	if got := state(); got != "idle" {
		t.Fatalf("state %v after a turn ended since the sample, want idle", got)
	}
	insert(now.Add(-2*time.Second), "agent_prompted")
	if got := state(); got != "working" {
		t.Fatalf("state %v after a prompt since the sample, want working", got)
	}
}

// TestWindowlessAgentEventDoesNotClobberSameNamedTmuxWindow verifies DECISIONS
// I-2584: a windowless agent event (which carries a non-empty agent_id and
// tmux_window set to the agent name, e.g. "agy") must never overwrite the live
// state of a real tmux window literally named "agy".
func TestWindowlessAgentEventDoesNotClobberSameNamedTmuxWindow(t *testing.T) {
	r := newRestingEnv(t, "hooks-agy")
	ctx := r.e.h.Ctx
	now := time.Now().UTC().Truncate(time.Second)

	sampleTS := now.Add(-40 * time.Second)
	if err := db.EnsurePartitions(ctx, r.e.h.Pool, sampleTS); err != nil {
		t.Fatal(err)
	}
	agentsJSON := `[{"agent":"agy","window":"agy","state":"working","agent_id":"tmux:agy","terminal":"tmux:agy"}]`
	if _, err := r.e.h.Pool.Exec(ctx, `insert into meter_samples
		(ts, project_id, host_id, state, class, cpu_ns, net_rx, net_tx, ssh_sessions, tmux_clients, agents, guestd_ok, resting)
		values ($1, $2, $3, 'running', 'large', 0, 0, 0, 0, 0, $4::jsonb, true, false)`,
		sampleTS, r.p.ID, r.p.HostID, agentsJSON); err != nil {
		t.Fatal(err)
	}

	windowState := func() any {
		t.Helper()
		sig, _ := r.project(t)["signals"].(map[string]any)
		agents, _ := sig["agents"].([]any)
		if len(agents) != 1 {
			t.Fatalf("agents = %v", sig["agents"])
		}
		return agents[0].(map[string]any)["state"]
	}

	// Windowless agy completed event (non-empty agent_id, tmux_window="agy"):
	// must NOT overwrite tmux window "agy".
	if _, _, err := r.e.h.Events.Insert(ctx, events.Incoming{
		ProjectID: r.p.ID, TS: now.Add(-10 * time.Second), Kind: "completed",
		Agent: "agy", Window: "agy", AgentID: "a0000000000000001", Summary: "subagent done", Source: "hook",
	}); err != nil {
		t.Fatal(err)
	}
	if got := windowState(); got != "working" {
		t.Fatalf("windowless agy event clobbered tmux window agy: state = %v, want working", got)
	}

	// Real windowed agy completed event (empty agent_id): DOES update tmux window "agy" to idle.
	if _, _, err := r.e.h.Events.Insert(ctx, events.Incoming{
		ProjectID: r.p.ID, TS: now.Add(-5 * time.Second), Kind: "completed",
		Agent: "agy", Window: "agy", Summary: "window done", Source: "hook",
	}); err != nil {
		t.Fatal(err)
	}
	if got := windowState(); got != "idle" {
		t.Fatalf("windowed agy event state = %v, want idle", got)
	}

	// Pass 2 P1-2: Workspace/windowless agent_prompted (non-empty agent_id)
	// must NOT flip the idle tmux window "agy" to working.
	if _, _, err := r.e.h.Events.Insert(ctx, events.Incoming{
		ProjectID: r.p.ID, TS: now.Add(-3 * time.Second), Kind: "agent_prompted",
		Agent: "agy", Window: "agy", AgentID: "a0000000000000002", Summary: "claude", Source: "hook",
	}); err != nil {
		t.Fatal(err)
	}
	if got := windowState(); got != "idle" {
		t.Fatalf("Workspace agent_prompted clobbered idle tmux window agy: state = %v, want idle", got)
	}

	// Real tmux agent_prompted (empty agent_id, matching relay.emit for windowed
	// targets) DOES update tmux window "agy" to working (I-2026).
	if _, _, err := r.e.h.Events.Insert(ctx, events.Incoming{
		ProjectID: r.p.ID, TS: now.Add(-1 * time.Second), Kind: "agent_prompted",
		Agent: "agy", Window: "agy", Summary: "claude", Source: "hook",
	}); err != nil {
		t.Fatal(err)
	}
	if got := windowState(); got != "working" {
		t.Fatalf("tmux agent_prompted state = %v, want working", got)
	}
}

// The day-2 review of I-2022: a machine on a host with no key rests
// several times a day and can never freeze, so a not_frozen event at
// every rest is noise the user can do nothing about. A reason that holds
// every rest (no_key, webhook) is said once per machine until it changes;
// one a retry can clear (failed) is said once per rest.
func TestNotFrozenForGoodIsSaidOncePerMachine(t *testing.T) {
	r := newRestingEnv(t, "nokey")
	ctx := r.e.h.Ctx
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := r.e.h.Pool.Exec(ctx, "update projects set started_at = $2 where id = $1", r.p.ID, now.Add(-30*time.Hour)); err != nil {
		t.Fatal(err)
	}
	warner := &resting.HeldWarner{Pool: r.e.h.Pool, Events: r.e.h.Events}
	// rest is one rest: it begins at `since`, and its sample says why.
	rest := func(since time.Time, why string) int {
		t.Helper()
		if _, err := r.e.h.Pool.Exec(ctx, "update projects set resting_since = $2 where id = $1", r.p.ID, since); err != nil {
			t.Fatal(err)
		}
		r.sample(t, since.Add(70*time.Minute), sampleRow{agent: "idle", resting: true, tier: "paused", held: why})
		n, err := warner.Run(ctx, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Events take the api's clock (Insert moves a time over 5 minutes
	// off to now), so the rests are laid out after now, each after the
	// last one's event.
	base := now.Add(time.Hour)
	for i, c := range []struct {
		why  string
		want int
	}{
		{"no_key", 1}, // the first rest says it
		{"no_key", 0}, // every later rest with the same reason does not
		{"no_key", 0},
		{"failed", 1}, // a different reason is said
		{"failed", 1}, // and a reason a retry can clear, at each rest
		{"no_key", 1}, // the reason changed back
		{"no_key", 0},
	} {
		if got := rest(base.Add(time.Duration(i)*3*time.Hour), c.why); got != c.want {
			t.Fatalf("rest %d (%s): %d events, want %d", i+1, c.why, got, c.want)
		}
	}
}
