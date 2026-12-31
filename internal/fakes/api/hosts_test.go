package api

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// The fake's half of api.md "Hosts you own" (DECISIONS I-1366): the
// shapes `repose host` and the dashboard's Hosts page read, so a client
// test that passes here passes against the api.

func TestFakeHostsWalkthrough(t *testing.T) {
	f := New(Options{})
	defer f.Close()

	var list []OwnedHost
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &list)
	if len(list) != 0 {
		t.Fatalf("an account that owns nothing has %d hosts", len(list))
	}

	var h OwnedHost
	r := call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"})
	want(t, r, 201)
	r.json(t, &h)
	if h.Name != "mac-mini" || h.State != "registering" || h.JoinToken == "" || h.JoinTokenExpiresAt == nil {
		t.Fatalf("add answered %+v", h)
	}
	if h.Install == nil || h.Install.Command == "" || h.Install.URL == "" {
		t.Fatalf("add answered install %+v, want the fake's line and the docs page", h.Install)
	}
	// The default install line carries the join bundle, which carries the
	// token (DECISIONS I-1380), so a client that prints it prints
	// something a user could paste.
	if h.Install.Argument == "" || !contains(h.Install.Command, h.Install.Argument) {
		t.Fatalf("the install line does not carry the argument: %q", h.Install.Command)
	}
	if raw, err := base64.RawURLEncoding.DecodeString(h.Install.Argument); err != nil || !contains(string(raw), `"token":"`+h.JoinToken+`"`) {
		t.Fatalf("the argument does not carry the token: %q (%v)", h.Install.Argument, err)
	}

	// The list never carries the token: it is minted once and shown once.
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &list)
	if len(list) != 1 || list[0].JoinToken != "" || list[0].Install != nil {
		t.Fatalf("list %+v", list)
	}

	// A limit of one, as the Own hardware plan sold before I-1594: the
	// refusal stays for a plan with a figure, and an older api answers it.
	f.SetHostLimit(1)
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "spare"})
	wantErr(t, r, 409, "conflict")
	if detailOf(t, r)["reason"] != "host_limit" {
		t.Fatalf("second host detail %v", detailOf(t, r))
	}
	// The name before the limit, so the account at its limit asking for
	// the name it already uses hears about the name.
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"})
	wantErr(t, r, 409, "conflict")
	if detailOf(t, r)["reason"] != "name_taken" {
		t.Fatalf("the same name twice: %v", detailOf(t, r))
	}
	// A bad name.
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "Mac Mini"})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "name" {
		t.Fatalf("a bad name: %v", detailOf(t, r))
	}

	// Remove, and remove again.
	want(t, call(t, f, "DELETE", "/v1/hosts/"+h.ID, tok, nil), 204)
	want(t, call(t, f, "DELETE", "/v1/hosts/"+h.ID, tok, nil), 204)
	// The removed host's name is free again, on the row it kept.
	var again OwnedHost
	r = call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"})
	want(t, r, 201)
	r.json(t, &again)
	if again.ID != h.ID || again.State != "registering" {
		t.Fatalf("adding the removed name again gave %+v, want the kept row %s registering", again, h.ID)
	}
	want(t, call(t, f, "DELETE", "/v1/hosts/"+h.ID, tok, nil), 204)
	wantErr(t, call(t, f, "DELETE", "/v1/hosts/01900000-0000-7000-8000-00000000ffff", tok, nil), 404, "not_found")
}

// TestFakeHostNoInstallLine is the live-today case: nothing has recorded
// an install line, so `install.command` is empty and a client shows the
// token and the page instead.
func TestFakeHostNoInstallLine(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	f.SetHostInstall("")
	var h OwnedHost
	r := call(t, f, "POST", "/v1/hosts", tok, nil)
	want(t, r, 201)
	r.json(t, &h)
	if h.Install == nil || h.Install.Command != "" || h.Install.URL == "" {
		t.Fatalf("install %+v, want an empty command and a page", h.Install)
	}
	if h.Name != "host-1" {
		t.Fatalf("an unnamed host is %q, want host-1", h.Name)
	}
}

// TestFakeHostNeedsAPlan: SetHostLimit(0) is a plan that sells no host.
func TestFakeHostNeedsAPlan(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	f.SetHostLimit(0)
	r := call(t, f, "POST", "/v1/hosts", tok, nil)
	wantErr(t, r, 402, "payment_required")
	if detailOf(t, r)["reason"] != "own_hardware_plan_required" {
		t.Fatalf("detail %v", detailOf(t, r))
	}
}

// TestFakeHostFixtures covers the three fixtures a client test starts
// from: a host that has registered, one that has gone quiet, and a
// project placed on it.
func TestFakeHostFixtures(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	id := f.AddOwnedHost("mac-mini")
	p, err := f.CreateProject("todo", "large")
	if err != nil {
		t.Fatal(err)
	}
	f.SetProjectHost(p.ID, id)

	var list []OwnedHost
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &list)
	if len(list) != 1 {
		t.Fatalf("list %+v", list)
	}
	got := list[0]
	if got.State != "ready" || got.Arch != "aarch64" || got.MemBytes == 0 || got.RegisteredAt == nil {
		t.Fatalf("a registered host reads %+v", got)
	}
	if got.Projects != 1 || got.RunningProjects != 1 {
		t.Fatalf("counts %d/%d, want 1/1", got.Projects, got.RunningProjects)
	}
	// A host still holding a machine is not removed without force.
	r := call(t, f, "DELETE", "/v1/hosts/"+id, tok, nil)
	wantErr(t, r, 409, "conflict")
	if detailOf(t, r)["reason"] != "host_has_projects" {
		t.Fatalf("detail %v", detailOf(t, r))
	}

	f.SetOwnedHostOffline(id, 14*time.Minute)
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &list)
	if list[0].State != "unreachable" || list[0].LastHeartbeatAt == nil {
		t.Fatalf("an offline host reads %+v", list[0])
	}
	if quiet := time.Since(*list[0].LastHeartbeatAt); quiet < 13*time.Minute || quiet > 16*time.Minute {
		t.Fatalf("quiet for %s, want about 14m", quiet)
	}
}

func TestFakeHostForceDeleteDestroysMachines(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	id := f.AddOwnedHost("mac-mini")
	p, err := f.CreateProject("nuru", "large")
	if err != nil {
		t.Fatal(err)
	}
	f.SetProjectHost(p.ID, id)

	r := call(t, f, "DELETE", "/v1/hosts/"+id+"?force=true", tok, nil)
	want(t, r, 204)

	var hosts []OwnedHost
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &hosts)
	if len(hosts) != 1 || hosts[0].State != "retired" {
		t.Fatalf("host after force delete: %+v", hosts)
	}
	var projects []Project
	call(t, f, "GET", "/v1/projects", tok, nil).json(t, &projects)
	if len(projects) != 0 {
		t.Fatalf("projects after force host delete: %+v, want empty", projects)
	}
}

// TestFakeProjectPlacement: the fake answers `placement` and refuses a
// value that is not one of the two.
func TestFakeProjectPlacement(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	var p Project
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "one", "class": "small"})
	want(t, r, 201)
	r.json(t, &p)
	if p.Placement != "own" {
		t.Fatalf("placement %q, want own", p.Placement)
	}
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "two", "class": "small", "placement": "hosted"})
	want(t, r, 201)
	r.json(t, &p)
	if p.Placement != "hosted" {
		t.Fatalf("placement %q, want hosted", p.Placement)
	}
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "three", "class": "small", "placement": "somewhere"})
	wantErr(t, r, 400, "invalid")
	if detailOf(t, r)["reason"] != "placement" {
		t.Fatalf("detail %v", detailOf(t, r))
	}
}

// TestFakeHostFollowsTheBillingMode: the fake refuses a host exactly
// where the api does, from its own billing mode, rather than handing one
// to every account. The api reads the plan (billing.Gate.HostsAllowed:
// exempt or enforcement off gets any number, no live subscription gets
// none, otherwise the plan's Hosts, any number on Own hardware since
// I-1594 and on every plan since I-1704), and a fake that said yes where the api says no is how a
// reviewer reports "nothing stopped me" against a contract that does
// stop them (ENG-36).
func TestFakeHostFollowsTheBillingMode(t *testing.T) {
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	for _, c := range []struct {
		name  string
		mode  string
		plan  string
		trial string // own_trial_ends_at
		sells bool
		hosts int // hosts added before /me is read
	}{
		{"billing off is the exempt account", BillingOff, "", "", true, 3},
		{"a billing-exempt account", BillingExempt, "", "", true, 3},
		// No plan: the first host starts the Own hardware trial, which
		// is Own hardware's any number (I-1814); the cap on hosts that
		// have not joined is one for an account that pays nothing.
		{"no plan, the trial to come", BillingNone, "", "", true, 1},
		{"no plan, the trial ended", BillingNone, "", past, false, 0},
		{"a hosted plan includes hosts (I-1704)", BillingActive, "solo", "", true, 3},
		{"Pro includes hosts too", BillingActive, "pro", "", true, 3},
		{"the Own hardware plan", BillingActive, "own", "", true, 3},
		{"on trial on Own hardware", BillingTrial, "own", "", true, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := New(Options{})
			defer f.Close()
			state := BillingState{Mode: &c.mode}
			if c.plan != "" {
				on := true
				state.Plan, state.OwnForSale = &c.plan, &on
			}
			if c.trial != "" {
				state.OwnTrialEndsAt = &c.trial
			}
			if err := f.SetBillingState(state); err != nil {
				t.Fatal(err)
			}
			if !c.sells {
				r := call(t, f, "POST", "/v1/hosts", tok, nil)
				wantErr(t, r, 402, "payment_required")
				if detailOf(t, r)["reason"] != "own_hardware_plan_required" {
					t.Fatalf("mode %s plan %q: detail %v", c.mode, c.plan, detailOf(t, r))
				}
				return
			}
			for i := 1; i <= c.hosts; i++ {
				if r := call(t, f, "POST", "/v1/hosts", tok, nil); r.status != 201 {
					t.Fatalf("mode %s plan %q: host %d: %d %s, want a host", c.mode, c.plan, i, r.status, r.body)
				}
			}
			wantHosts := unlimitedHosts
			if c.mode == BillingNone {
				wantHosts = ownTrialHosts // the trial's three (I-1814)
			}
			r := call(t, f, "GET", "/v1/me", tok, nil)
			if !strings.Contains(string(r.body), fmt.Sprintf(`"hosts":%d`, wantHosts)) {
				t.Fatalf("mode %s plan %q: /me %s, want limits.hosts %d", c.mode, c.plan, r.body, wantHosts)
			}
		})
	}
}

// TestFakePlacementWithSeveralOwnHosts: as the api, an `own` project
// goes to a host of the account's that is online whichever of its hosts
// that is, and a refusal while none is names every one (I-1582).
func TestFakePlacementWithSeveralOwnHosts(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	for _, name := range []string{"e2e-x86-1", "e2e-x86-2"} {
		want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": name}), 201)
	}
	var list []OwnedHost
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &list)
	f.SetOwnedHostOffline(list[1].ID, 14*time.Minute)
	// A host that can still join is waited for (I-1700); one whose token
	// expired cannot, so the create is refused and names both.
	f.ExpireJoinToken("e2e-x86-1")
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "one", "class": "small"})
	wantErr(t, r, 503, "capacity")
	if d := detailOf(t, r); d["reason"] != "no_own_host" || d["host"] != "e2e-x86-1" || d["host_state"] != "registering" {
		t.Fatalf("detail %v", d)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	r.json(t, &body)
	if want := "none of your hosts has room: e2e-x86-1 never finished installing; e2e-x86-2 has not answered for 14m"; body.Error.Message != want {
		t.Fatalf("message %q, want %q", body.Error.Message, want)
	}

	third := f.AddOwnedHost("e2e-x86-3")
	var p Project
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "one", "class": "small"})
	want(t, r, 201)
	r.json(t, &p)
	if p.HostID != third {
		t.Fatalf("placed on %q, want the online host %q", p.HostID, third)
	}
}

// TestSetOwnedHostStateLeavesRemovedHostsRemoved: a name is the live
// host's, as in the api. A removed mac-mini stays removed when a test
// moves the new mac-mini, so a create names one waiting host, not every
// mac-mini the account ever had (main 49b140b0).
func TestSetOwnedHostStateLeavesRemovedHostsRemoved(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	old := f.AddOwnedHost("mac-mini")
	if r := call(t, f, "DELETE", "/v1/hosts/"+old, tok, nil); r.status != 204 {
		t.Fatalf("remove: %d %s", r.status, r.body)
	}
	f.AddOwnedHost("mac-mini")
	f.SetOwnedHostState("mac-mini", "registering")
	var list []OwnedHost
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &list)
	for _, h := range list {
		if h.ID == old && h.State != "retired" {
			t.Fatalf("the removed mac-mini is %s again", h.State)
		}
	}
	// The create waits for the one live mac-mini (I-1700).
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "one", "class": "small"})
	want(t, r, 201)
	var p Project
	r.json(t, &p)
	if p.State != "creating" || p.WaitingForHost == nil || p.WaitingForHost.Name != "mac-mini" {
		t.Fatalf("create while mac-mini waits: %+v", p)
	}
}

// TestFakeCreateWaitsForAnInstallingHost is the api's I-1700 in the
// fake: a create whose only host is still installing is made, creating,
// with waiting_for_host naming it, and the machine starts there when it
// registers; removing the host, or its token expiring, ends the wait
// and the project with a sentence that says which; a destroy while it
// waits ends the create and goes ahead.
func TestFakeCreateWaitsForAnInstallingHost(t *testing.T) {
	type created struct {
		Project
		OpID string `json:"op_id"`
	}
	setup := func(t *testing.T) (*Fake, OwnedHost, created) {
		f := New(Options{})
		t.Cleanup(f.Close)
		var h OwnedHost
		r := call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini", "provider": "mac"})
		want(t, r, 201)
		r.json(t, &h)
		r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "todo-app", "class": "small"})
		want(t, r, 201)
		var p created
		r.json(t, &p)
		if p.State != "creating" || p.HostID != "" || p.WaitingForHost == nil || *p.WaitingForHost != (WaitingForHost{Name: "mac-mini", Provider: "mac", HostedAllowed: true}) {
			t.Fatalf("create while mac-mini installs: %+v", p.Project)
		}
		var o Op
		call(t, f, "GET", "/v1/projects/"+p.ID+"/ops/"+p.OpID, tok, nil).json(t, &o)
		if o.State != "running" {
			t.Fatalf("the waiting create's op is %q, want running", o.State)
		}
		return f, h, p
	}
	t.Run("registers", func(t *testing.T) {
		f, h, p := setup(t)
		f.SetOwnedHostState("mac-mini", "ready")
		var got Project
		call(t, f, "GET", "/v1/projects/"+p.ID, tok, nil).json(t, &got)
		if got.State != "running" || got.HostID != h.ID || got.WaitingForHost != nil {
			t.Fatalf("after mac-mini registered: %+v", got)
		}
		var o Op
		call(t, f, "GET", "/v1/projects/"+p.ID+"/ops/"+p.OpID, tok, nil).json(t, &o)
		if o.State != "done" {
			t.Fatalf("op %q, want done", o.State)
		}
	})
	for _, c := range []struct {
		name, why string
		end       func(f *Fake, h OwnedHost)
	}{
		{"removed", "your host mac-mini was removed before it finished installing", func(f *Fake, h OwnedHost) {
			want(t, call(t, f, "DELETE", "/v1/hosts/"+h.ID, tok, nil), 204)
		}},
		{"never joins", "your host mac-mini did not finish installing within 24 hours of `repose host add`", func(f *Fake, h OwnedHost) {
			f.ExpireJoinToken("mac-mini")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, h, p := setup(t)
			c.end(f, h)
			var o Op
			call(t, f, "GET", "/v1/projects/"+p.ID+"/ops/"+p.OpID, tok, nil).json(t, &o)
			if o.State != "error" || o.Error != c.why {
				t.Fatalf("op %+v, want error %q", o, c.why)
			}
			r := call(t, f, "GET", "/v1/projects/"+p.ID, tok, nil)
			wantErr(t, r, 404, "not_found")
			if !strings.Contains(string(r.body), "todo-app was not created: "+c.why) {
				t.Fatalf("read after: %s", r.body)
			}
		})
	}
	t.Run("destroyed while it waits", func(t *testing.T) {
		f, _, p := setup(t)
		want(t, call(t, f, "DELETE", "/v1/projects/"+p.ID, tok, nil), 202)
		var o Op
		call(t, f, "GET", "/v1/projects/"+p.ID+"/ops/"+p.OpID, tok, nil).json(t, &o)
		if o.State != "error" {
			t.Fatalf("the waiting create after a destroy: %+v", o)
		}
		f.SetOwnedHostState("mac-mini", "ready")
		if r := call(t, f, "GET", "/v1/projects/"+p.ID, tok, nil); r.status != 404 {
			t.Fatalf("the destroyed project came back when the host registered: %d %s", r.status, r.body)
		}
	})
}

// TestFakeOwnHostFullNamesTheFigure: as the api (I-1586, I-1630), a host
// of the account's own takes any number of machines of any class while
// it reports a gigabyte free, says they have no size and what a running
// one uses, and refuses the next once it reports less, with the host's
// name, what it has and what a start needs.
func TestFakeOwnHostFullNamesTheFigure(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	mac := f.AddOwnedHost("mac-mini")
	for i, class := range []string{"xl", "xl", "large", "small"} { // 48 GiB of classes on a 24 GiB Mac
		var p Project
		r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": fmt.Sprintf("m%d", i), "class": class})
		want(t, r, 201)
		r.json(t, &p)
		if p.HostID != mac || p.Sized {
			t.Fatalf("%s placed on %q sized %v, want mac-mini and no size", class, p.HostID, p.Sized)
		}
	}
	f.SetOwnedHostFree("mac-mini", 900<<20)
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "m4", "class": "tiny"})
	wantErr(t, r, 503, "capacity")
	if d := detailOf(t, r); d["reason"] != "no_own_host" || d["host"] != "mac-mini" || d["host_state"] != "ready" {
		t.Fatalf("detail %v", d)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	r.json(t, &body)
	if want := "your Mac mac-mini is full. Stop a machine there"; body.Error.Message != want {
		t.Fatalf("message %q, want %q", body.Error.Message, want)
	}
	f.SetOwnedHostFree("mac-mini", 1<<30)
	want(t, call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "m5", "class": "xl"}), 201)
}

// TestFakeCapsWaitingHosts mirrors the api's cap on hosts that have not
// joined yet (ENG-211): the eleventh is refused with waiting_limit, and
// one that joins makes room for the next.
func TestFakeCapsWaitingHosts(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	for i := 1; i <= maxWaitingHosts; i++ {
		want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": fmt.Sprintf("box-%d", i)}), 201)
	}
	r := call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "box-11"})
	wantErr(t, r, 409, "conflict")
	if d := detailOf(t, r); d["reason"] != "waiting_limit" || d["limit"] != float64(maxWaitingHosts) {
		t.Fatalf("eleventh waiting host: %v", d)
	}
	f.SetOwnedHostState("box-1", "ready")
	want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "box-11"}), 201)
}

// TestFakeUnpaidAccountWaitsForOneHost mirrors the api's cap for an
// account that pays nothing (ENG-215, I-1754): with billing off and no
// plan (and a host limit, as billing enforcement off gives the api), the
// second waiting host is refused naming the first; on a paid plan the
// cap is ten again.
func TestFakeUnpaidAccountWaitsForOneHost(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	f.SetBilling(BillingNone)
	f.SetHostLimit(5)
	want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"}), 201)
	r := call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "spare"})
	wantErr(t, r, 409, "conflict")
	d := detailOf(t, r)
	if hosts, _ := d["hosts"].([]any); d["reason"] != "waiting_limit" || d["limit"] != float64(maxWaitingHostsUnpaid) || len(hosts) != 1 || hosts[0] != "mac-mini" {
		t.Fatalf("second waiting host while unpaid: %v", d)
	}
	var body struct {
		Error struct{ Message string } `json:"error"`
	}
	r.json(t, &body)
	if want := "mac-mini has not joined yet. Remove it before you add another"; body.Error.Message != want {
		t.Fatalf("message %q, want %q", body.Error.Message, want)
	}
	f.SetBilling(BillingActive)
	want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "spare"}), 201)
	want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "third"}), 201)
	// Three waiting and the plan gone: all three must go (cr-addr, P2).
	f.SetBilling(BillingNone)
	r = call(t, f, "POST", "/v1/hosts", tok, nil)
	wantErr(t, r, 409, "conflict")
	r.json(t, &body)
	if want := "mac-mini, spare and third have not joined yet. Remove them before you add another"; body.Error.Message != want {
		t.Fatalf("three waiting: %q, want %q", body.Error.Message, want)
	}
}

// TestFakeHostAddressesFull mirrors the api when every host address is
// held (ENG-215, I-1754): 503 unavailable, host_address_exhausted, and
// nothing added.
func TestFakeHostAddressesFull(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	f.SetHostAddressesFull(true)
	r := call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"})
	wantErr(t, r, 503, "unavailable")
	if d := detailOf(t, r); d["reason"] != "host_address_exhausted" {
		t.Fatalf("full pool: %v", d)
	}
	var hosts []map[string]any
	call(t, f, "GET", "/v1/hosts", tok, nil).json(t, &hosts)
	if len(hosts) != 0 {
		t.Fatalf("a refused add left %d hosts", len(hosts))
	}
	f.SetHostAddressesFull(false)
	want(t, call(t, f, "POST", "/v1/hosts", tok, map[string]any{"name": "mac-mini"}), 201)
}

// TestFakeOldHostdPlacesByClass: as the api, an owned host whose hostd
// does not share keeps the class arithmetic and its machines keep their
// size (I-1630): the fake's 24 GiB Mac takes 21 GiB of classes.
func TestFakeOldHostdPlacesByClass(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	f.AddOwnedHost("mac-mini")
	f.SetOwnedHostOldHostd("mac-mini", true)
	for i, class := range []string{"xl", "small"} {
		var p Project
		r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": fmt.Sprintf("m%d", i), "class": class})
		want(t, r, 201)
		r.json(t, &p)
		if !p.Sized {
			t.Fatalf("%s on an old hostd: sized false, want true", class)
		}
	}
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "m2", "class": "tiny"})
	wantErr(t, r, 503, "capacity")
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	r.json(t, &body)
	if want := "your Mac mac-mini is full. Stop a machine there"; body.Error.Message != want {
		t.Fatalf("message %q, want %q", body.Error.Message, want)
	}
}

// The fake's refusal of a live grow on a Mac is hostd's own sentence, so
// a dashboard or CLI test reads what a customer reads.
func TestMacLiveGrowRefusalIsHostdsWords(t *testing.T) {
	src, err := os.ReadFile("../../hostd/guest/stop.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), `"`+MacLiveGrowRefusal+`"`) {
		t.Fatalf("hostd's refusal no longer reads %q; update MacLiveGrowRefusal", MacLiveGrowRefusal)
	}
}

// TestFakeHostedPlanRunsOwnHostPastItsMemory mirrors the api's
// TestHostedPlanCreatesOnOwnHostPastItsMemory (I-1704): on Solo with its
// 8 GB used on repose's servers, a machine that goes to the account's own
// host is made and started, and one on repose's servers is refused.
func TestFakeHostedPlanRunsOwnHostPastItsMemory(t *testing.T) {
	f := New(Options{})
	defer f.Close()
	mode, plan := BillingActive, "solo"
	if err := f.SetBillingState(BillingState{Mode: &mode, Plan: &plan}); err != nil {
		t.Fatal(err)
	}
	want(t, call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "fleet", "class": "large"}), 201)
	mac := f.AddOwnedHost("mac-mini")
	var p Project
	r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "mine", "class": "large"})
	want(t, r, 201)
	r.json(t, &p)
	if p.HostID != mac {
		t.Fatalf("placed on %q, want mac-mini", p.HostID)
	}
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/stop", tok, nil), 202)
	want(t, call(t, f, "POST", "/v1/projects/"+p.ID+"/start", tok, nil), 202)
	r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "fleet-2", "class": "small", "placement": "hosted"})
	wantErr(t, r, 402, "payment_required")
	if detailOf(t, r)["reason"] != "plan_limit" {
		t.Fatalf("detail %v, want plan_limit", detailOf(t, r))
	}
}

// TestFakeOwnPlanAllowsNoHostedOffer: on the Own hardware plan the fake
// answers hosted_allowed false, as billing.Gate.FleetAllowed does from
// the plan's memory (I-1742), whether the plan came from SetPlan("own")
// or a host limit; a hosted plan, billing off and an exempt account
// answer true. A fake that said true here offered a button the api
// refuses.
func TestFakeOwnPlanAllowsNoHostedOffer(t *testing.T) {
	for _, c := range []struct {
		mode, plan string
		allowed    bool
	}{
		{BillingActive, "own", false},
		{BillingTrial, "own", false},
		{BillingActive, "solo", true},
		{BillingOff, "", true},
		{BillingExempt, "own", true},
	} {
		t.Run(c.mode+"/"+c.plan, func(t *testing.T) {
			f := New(Options{})
			defer f.Close()
			f.SetBilling(c.mode)
			if c.plan != "" {
				f.SetPlan(c.plan)
			}
			f.AddOwnedHost("mac-mini")
			f.SetOwnedHostState("mac-mini", "unreachable")
			r := call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "one", "class": "small"})
			wantErr(t, r, 503, "capacity")
			if d := detailOf(t, r); d["hosted_allowed"] != c.allowed || d["host_count"] != float64(1) {
				t.Fatalf("detail %v, want hosted_allowed %v and host_count 1", d, c.allowed)
			}
			r = call(t, f, "POST", "/v1/projects", tok, map[string]any{"name": "two", "class": "small", "placement": "hosted"})
			if c.allowed {
				want(t, r, 201)
			} else {
				wantErr(t, r, 402, "payment_required")
			}
		})
	}
}
