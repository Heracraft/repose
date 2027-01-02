package db_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/db/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

func TestMigrateUpDownUp(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	st, err := db.MigrateStatus(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Pending) != 0 || len(st.Applied) < 2 {
		t.Fatalf("expected all applied, got %+v", st)
	}
	down, err := db.MigrateDown(ctx, pool, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(down) != 1 || down[0] != st.Applied[len(st.Applied)-1] {
		t.Fatalf("down 1 reverted %v", down)
	}
	// This test is about the downs of 0030, 0028 and 0027, so every
	// migration above each is reverted to reach it. Counted rather than
	// written out, because a version read as a constant is what makes
	// this fail on the next migration added, which says nothing about
	// any of those downs. I-806 counted the steps to 0028 that way and
	// left "0030 is the newest" written in, so 0031 broke it again
	// (I-902); nothing here names the newest version now.
	reverted := 1 // the `down 1` above
	// atOrAbove is how many applied migrations a down must revert to
	// take version v with them.
	atOrAbove := func(v int) int {
		n := 0
		for _, a := range st.Applied {
			if a >= v {
				n++
			}
		}
		return n
	}
	downTo := func(v int, what string) {
		t.Helper()
		steps := atOrAbove(v) - reverted
		if steps <= 0 {
			return
		}
		if down, err := db.MigrateDown(ctx, pool, steps); err != nil || len(down) != steps {
			t.Fatalf("down %d to %04d (%s): %v %v", steps, v, what, down, err)
		}
		reverted += steps
	}
	// 0030 (the idle pause, I-818): three defaulted columns, which its
	// own down takes and which nothing below it has.
	const idlePause = 30 // 0030_resting, I-818
	downTo(idlePause, "the idle pause")
	var n int
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name in ('projects', 'meter_samples') and column_name in ('resting_since', 'keep_awake', 'resting')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("0030's down left %d of its columns", n)
	}
	// Then down through 0028 itself, leaving 0027 the newest.
	const classVCPU = 28 // 0028_class_vcpu_ratio, I-784
	downTo(classVCPU, "the class vCPU figures")
	// 0028 (the class vCPU figures in host_reservations, I-784) only
	// replaces the view: hosts.cores and the view's own vcpus column,
	// which 0027 added, survive its down. Then 0027's down takes both.
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'hosts' and column_name = 'cores'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("0028's down took hosts.cores, which belongs to 0027")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'host_reservations' and column_name = 'vcpus'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("0028's down dropped host_reservations.vcpus, which belongs to 0027")
	}
	// The reverted view sums 0027's own 2-GB-per-vCPU figures again: an
	// xl is 8 there and 4 in 0028.
	var viewdef string
	if err := pool.QueryRow(ctx, "select pg_get_viewdef('host_reservations'::regclass)").Scan(&viewdef); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(viewdef, "ELSE 8") {
		t.Fatalf("after 0028's down the view is not 0027's:\n%s", viewdef)
	}
	if down, err = db.MigrateDown(ctx, pool, 1); err != nil || len(down) != 1 {
		t.Fatalf("down 1 again: %v %v", down, err)
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'hosts' and column_name = 'cores'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("hosts.cores is still there after 0027's down")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'host_reservations' and column_name = 'vcpus'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("host_reservations.vcpus is still there after 0027's down")
	}
	if err := pool.QueryRow(ctx, "select count(*) from pg_indexes where indexname = 'projects_guest_ip_live'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("down 1 reverted 0026 too")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.tables where table_name in ('guest_resumes', 'resume_notices')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatal("down 1 reverted 0022 too")
	}
	// Down to and including 0022 (resume after a host reboot, I-645), one
	// at a time, so this checks 0022's down whatever numbers land between
	// it and the newest.
	for {
		cur, err := db.MigrateStatus(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		newest := cur.Applied[len(cur.Applied)-1]
		if newest < 22 {
			break
		}
		if _, err := db.MigrateDown(ctx, pool, 1); err != nil {
			t.Fatal(err)
		}
	}
	// 0026's index (I-723) and 0022's two tables went with the loop, and
	// nothing below 0022 did.
	if err := pool.QueryRow(ctx, "select count(*) from pg_indexes where indexname = 'projects_guest_ip_live'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("0026's index is still there after its down")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.tables where table_name in ('guest_resumes', 'resume_notices')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("0022's tables are still there after 0022's down")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'subscriptions' and column_name = 'provider'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("the loop down to 0022 reverted 0020 too")
	}
	// Down to and including 0020, one at a time, so what follows checks
	// 0020's down whatever numbers land between them.
	for {
		cur, err := db.MigrateStatus(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		newest := cur.Applied[len(cur.Applied)-1]
		if newest < 20 {
			break
		}
		if _, err := db.MigrateDown(ctx, pool, 1); err != nil {
			t.Fatal(err)
		}
	}
	// 0021 (hosts.pool_unavailable, I-644) went with this loop; 0022 went
	// with the one before it.
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'hosts' and column_name = 'pool_unavailable'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("hosts.pool_unavailable is still there after 0021's down")
	}
	// With 0020 (Polar, I-604) reverted, its names go back to Paddle's,
	// and 0019 (projects.disk_held_bytes, I-585), 0018 (meter_samples root
	// filesystem, I-567), 0017 (projects.multiplexer, I-502), 0015 (the
	// personal layer, I-490), 0014 (CPU pressure, I-493), 0013
	// (snapshots.sha256) and 0012 (hosts.prev_cert_serial) stay.
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.tables where table_name = 'paddle_events'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("paddle_events is not back after down 1 (0020)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where (table_name = 'users' and column_name = 'paddle_customer_id') or (table_name = 'subscriptions' and column_name = 'paddle_customer_id') or (table_name = 'overage_charges' and column_name = 'paddle_transaction_id')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("%d of Paddle's three column names are back after down 1 (0020)", n)
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'subscriptions' and column_name in ('provider', 'source_modified_at')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("0020's subscriptions columns are still there after down 1")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'projects' and column_name in ('disk_held_bytes', 'disk_held_at')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatal("projects disk held columns went with down 1 (0019 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'meter_samples' and column_name in ('root_used', 'root_size')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatal("meter_samples root filesystem columns went with down 1 (0018 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'projects' and column_name = 'multiplexer'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("projects.multiplexer went with down 1 (0017 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.tables where table_name = 'personal_revisions'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("personal_revisions went with down 1 (0015 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'projects' and column_name = 'personal_opt_out'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("projects.personal_opt_out went with down 1 (0015 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'meter_samples' and column_name in ('cpu_pressure_us', 'host_cpu_wait_us', 'mem_used')").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatal("meter_samples pressure columns went with down 1 (0014 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'snapshots' and column_name = 'sha256'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("snapshots.sha256 went with down 1 (0013 must stay)")
	}
	if err := pool.QueryRow(ctx, "select count(*) from information_schema.columns where table_name = 'hosts' and column_name = 'prev_cert_serial'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("hosts.prev_cert_serial went with down 1 (0012 must stay)")
	}
	var def string
	if err := pool.QueryRow(ctx, "select pg_get_constraintdef(oid) from pg_constraint where conname = 'subscriptions_plan_check'").Scan(&def); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def, "plus") {
		t.Fatalf("subscriptions_plan_check lost plus after down 1 (0019 reverted, 0011 kept): %s", def)
	}
	// Paddle-era rows, as 0020 finds them: a live Paddle subscription on
	// a billing-suspended account with a Paddle customer id, an
	// operator-suspended one, and a Polar subscription a rollback left.
	for _, q := range []string{
		`insert into users (id, logto_sub, handle, email, billing_status, suspended_at, suspended_reason, paddle_customer_id) values
			('00000000-0000-7000-8000-0000000000c1', 'sub-c1', 'c1', 'c1@example.com', 'suspended', now(), 'billing', 'ctm_c1'),
			('00000000-0000-7000-8000-0000000000c2', 'sub-c2', 'c2', 'c2@example.com', 'suspended', now(), 'abuse', 'ctm_c2'),
			('00000000-0000-7000-8000-0000000000c3', 'sub-c3', 'c3', 'c3@example.com', 'active', null, null, 'f1d2c3b4-0000-4000-8000-000000000001')`,
		`insert into subscriptions (id, user_id, paddle_customer_id, plan, status, seats) values
			('sub_01paddle', '00000000-0000-7000-8000-0000000000c1', 'ctm_c1', 'solo', 'past_due', 1),
			('sub_02paddle', '00000000-0000-7000-8000-0000000000c2', 'ctm_c2', 'solo', 'active', 1),
			('6d1f6a2e-0000-4000-8000-000000000001', '00000000-0000-7000-8000-0000000000c3', 'f1d2c3b4-0000-4000-8000-000000000001', 'plus', 'active', 2)`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	up, err := db.MigrateUp(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(up) == 0 || up[0] != 20 || up[len(up)-1] != st.Applied[len(st.Applied)-1] {
		t.Fatalf("up reapplied %v", up)
	}
	type row struct{ status, reason, customer, sub, provider string }
	read := func(uid string) row {
		var r row
		if err := pool.QueryRow(ctx, `select u.billing_status, coalesce(u.suspended_reason, ''), coalesce(u.billing_customer_id, ''), s.status, s.provider
			from users u join subscriptions s on s.user_id = u.id where u.id = $1`, uid).Scan(&r.status, &r.reason, &r.customer, &r.sub, &r.provider); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := read("00000000-0000-7000-8000-0000000000c1"); r != (row{"none", "", "", "canceled", "paddle"}) {
		t.Fatalf("billing-suspended Paddle account after 0020: %+v", r)
	}
	if r := read("00000000-0000-7000-8000-0000000000c2"); r != (row{"suspended", "abuse", "", "canceled", "paddle"}) {
		t.Fatalf("operator-suspended Paddle account after 0020: %+v", r)
	}
	if r := read("00000000-0000-7000-8000-0000000000c3"); r != (row{"active", "", "f1d2c3b4-0000-4000-8000-000000000001", "active", "polar"}) {
		t.Fatalf("Polar subscription after a rollback and 0020 again: %+v", r)
	}
	if _, err := pool.Exec(ctx, "delete from subscriptions; delete from users where handle in ('c1', 'c2', 'c3')"); err != nil {
		t.Fatal(err)
	}
	st, err = db.MigrateStatus(ctx, pool)
	if err != nil || len(st.Pending) != 0 {
		t.Fatalf("after up: %+v %v", st, err)
	}
	// 0017 stayed through the down: every existing project reads tmux,
	// and the check keeps out any other value.
	var def17, mux string
	if err := pool.QueryRow(ctx, "select column_default from information_schema.columns where table_name = 'projects' and column_name = 'multiplexer'").Scan(&def17); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def17, "tmux") {
		t.Fatalf("projects.multiplexer default %q", def17)
	}
	if _, err := pool.Exec(ctx, "insert into users (id, logto_sub, handle, email) values ('00000000-0000-7000-8000-0000000000aa', 'sub-mux', 'mux', 'mux@example.com')"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "insert into projects (id, user_id, name, slug, class, state, volume_bytes) values ('00000000-0000-7000-8000-0000000000ab', '00000000-0000-7000-8000-0000000000aa', 'm', 'm', 'small', 'stopped', 1)"); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "select multiplexer from projects where slug = 'm'").Scan(&mux); err != nil || mux != "tmux" {
		t.Fatalf("a project inserted without multiplexer reads %q (%v)", mux, err)
	}
	if _, err := pool.Exec(ctx, "update projects set multiplexer = 'herdr' where slug = 'm'"); err != nil {
		t.Fatalf("herdr refused: %v", err)
	}
	if _, err := pool.Exec(ctx, "update projects set multiplexer = 'screen' where slug = 'm'"); err == nil {
		t.Fatal("the check let 'screen' in")
	}
	if _, err := pool.Exec(ctx, "delete from projects; delete from users"); err != nil {
		t.Fatal(err)
	}
	// Every migration's down script reverts cleanly all the way to empty.
	all, err := db.MigrateDown(ctx, pool, len(st.Applied))
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(st.Applied) {
		t.Fatalf("full down reverted %d of %d", len(all), len(st.Applied))
	}
	if _, err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
}

func TestPartitions(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	now := time.Now()
	if err := db.EnsurePartitions(ctx, pool, now); err != nil {
		t.Fatal(err)
	}
	old := now.AddDate(0, -5, 0)
	if err := db.EnsurePartitions(ctx, pool, old); err != nil {
		t.Fatal(err)
	}
	dropped, err := db.DropExpiredPartitions(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(dropped) < 2 {
		t.Fatalf("expected the five-month-old partitions dropped, got %v", dropped)
	}
	// Every partitioned table's retention is real, not only the two the
	// test was written for: a table added to the list and left out of the
	// drop grows for ever and nothing else breaks (DECISIONS I-1152).
	for _, base := range []string{"meter_samples", "proc_samples", "rest_verdicts"} {
		found := false
		for _, d := range dropped {
			if strings.HasPrefix(d, base+"_") {
				found = true
			}
		}
		if !found {
			t.Errorf("no %s partition was dropped; its retention deletes nothing: %v", base, dropped)
		}
	}
	if _, err := pool.Exec(ctx, "insert into meter_samples (ts, project_id, state, class) values ($1, '00000000-0000-7000-8000-000000000000', 'running', 'large')", now); err != nil {
		t.Fatalf("insert into current partition: %v", err)
	}
}

func TestAdvisoryLock(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	rel, ok, err := db.TryLock(ctx, pool, db.LockRollup)
	if err != nil || !ok {
		t.Fatalf("first lock: %v %v", ok, err)
	}
	_, ok2, err := db.TryLock(ctx, pool, db.LockRollup)
	if err != nil || ok2 {
		t.Fatalf("second lock should fail: %v %v", ok2, err)
	}
	rel()
	rel3, ok3, err := db.TryLock(ctx, pool, db.LockRollup)
	if err != nil || !ok3 {
		t.Fatalf("relock after release: %v %v", ok3, err)
	}
	rel3()
}

// 0057 (I-1746, ENG-173): an own host minted as 'azure' reads 'metal';
// a host repose runs keeps 'azure', and an own Mac keeps 'mac'.
func TestOwnedHostsAreNeverAzure(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const ownedProvider = 57 // 0057_owned_host_provider, I-1746
	if _, err := db.MigrateTo(ctx, pool, ownedProvider-1); err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := pool.QueryRow(ctx, `insert into users (id, logto_sub, email, handle) values (gen_random_uuid(), 's', 'o@example.test', 'o') returning id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into hosts (id, name, provider, owner_account_id) values
		(gen_random_uuid(), 'box', 'azure', $1), (gen_random_uuid(), 'studio', 'mac', $1), (gen_random_uuid(), 'host-01', 'azure', null)`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"box": "metal", "studio": "mac", "host-01": "azure"} {
		var got string
		if err := pool.QueryRow(ctx, "select provider from hosts where name = $1", name).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: provider %q (%v), want %q", name, got, err, want)
		}
	}
}

// 0068 (I-1908): a GitHub grant recorded as standing on a project with no
// standing grant of that connector was App mode's, and becomes automatic;
// a real standing grant, of GitHub or any other connector, stays standing.
func TestGitHubAutomaticRelabel(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const automatic = 68 // 0068_github_automatic, I-1908
	if _, err := db.MigrateTo(ctx, pool, automatic-1); err != nil {
		t.Fatal(err)
	}
	var uid string
	if err := pool.QueryRow(ctx, `insert into users (id, logto_sub, email, handle) values (gen_random_uuid(), 's', 'o@example.test', 'o') returning id`).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`insert into projects (id, user_id, name, slug, class, state, volume_bytes) values
			('00000000-0000-7000-8000-0000000000a1', $1, 'auto', 'auto', 'small', 'stopped', 1),
			('00000000-0000-7000-8000-0000000000a2', $1, 'set', 'set', 'small', 'stopped', 1)`,
		`insert into connectors (id, user_id, name, kind) values
			('00000000-0000-7000-8000-0000000000c1', $1, 'github', 'github'),
			('00000000-0000-7000-8000-0000000000c2', $1, 'coolify', 'coolify')`,
		`insert into connector_standing (connector_id, project_id, scope, max_duration_s) values
			('00000000-0000-7000-8000-0000000000c1', '00000000-0000-7000-8000-0000000000a2', 'viewer', 3600),
			('00000000-0000-7000-8000-0000000000c2', '00000000-0000-7000-8000-0000000000a1', 'viewer', 3600)`,
		`insert into connector_grants (id, connector_id, project_id, guest_id, scope, expires_at, granted_via) values
			('00000000-0000-7000-8000-0000000000e1', '00000000-0000-7000-8000-0000000000c1', '00000000-0000-7000-8000-0000000000a1', gen_random_uuid(), 'editor', now(), 'standing'),
			('00000000-0000-7000-8000-0000000000e2', '00000000-0000-7000-8000-0000000000c1', '00000000-0000-7000-8000-0000000000a2', gen_random_uuid(), 'viewer', now(), 'standing'),
			('00000000-0000-7000-8000-0000000000e3', '00000000-0000-7000-8000-0000000000c2', '00000000-0000-7000-8000-0000000000a1', gen_random_uuid(), 'viewer', now(), 'standing'),
			('00000000-0000-7000-8000-0000000000e4', '00000000-0000-7000-8000-0000000000c1', '00000000-0000-7000-8000-0000000000a1', gen_random_uuid(), 'editor', now(), 'dashboard')`,
	}
	for _, s := range stmts {
		args := []any{}
		if strings.Contains(s, "$1") {
			args = append(args, uid)
		}
		if _, err := pool.Exec(ctx, s, args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"e1": "automatic", "e2": "standing", "e3": "standing", "e4": "dashboard"} {
		var got string
		if err := pool.QueryRow(ctx, "select granted_via from connector_grants where id = $1", "00000000-0000-7000-8000-0000000000"+id).Scan(&got); err != nil || got != want {
			t.Fatalf("grant %s: granted_via %q (%v), want %q", id, got, err, want)
		}
	}
	var on bool
	if err := pool.QueryRow(ctx, "select github_automatic from users where id = $1", uid).Scan(&on); err != nil || !on {
		t.Fatalf("github_automatic %v (%v), want on", on, err)
	}
}

// 0071 (I-1924): email notifications are off by default. An existing on
// goes off where the account has another working channel, and stays on
// where email is its only one; an off stays off.
func TestNotifyEmailOff(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const emailOff = 71 // 0071_notify_email_off, I-1924
	if _, err := db.MigrateTo(ctx, pool, emailOff-1); err != nil {
		t.Fatal(err)
	}
	users := map[string]string{
		"only":   `insert into users (id, logto_sub, email, handle) values (gen_random_uuid(), 'only', 'only@example.test', 'only') returning id`,
		"ntfy":   `insert into users (id, logto_sub, email, handle, ntfy_url) values (gen_random_uuid(), 'ntfy', 'ntfy@example.test', 'ntfy', 'https://ntfy.example.test/t') returning id`,
		"gchat":  `insert into users (id, logto_sub, email, handle, gchat_url) values (gen_random_uuid(), 'gchat', 'gchat@example.test', 'gchat', 'https://chat.example.test/x') returning id`,
		"broken": `insert into users (id, logto_sub, email, handle, gchat_url, gchat_broken_at) values (gen_random_uuid(), 'broken', 'broken@example.test', 'broken', 'https://chat.example.test/x', now()) returning id`,
		"slack":  `insert into users (id, logto_sub, email, handle) values (gen_random_uuid(), 'slack', 'slack@example.test', 'slack') returning id`,
		"off":    `insert into users (id, logto_sub, email, handle, notify_email) values (gen_random_uuid(), 'off', 'off@example.test', 'off', false) returning id`,
	}
	ids := map[string]string{}
	for name, q := range users {
		var id string
		if err := pool.QueryRow(ctx, q).Scan(&id); err != nil {
			t.Fatal(name, err)
		}
		ids[name] = id
	}
	if _, err := pool.Exec(ctx, `insert into slack_installs (user_id, team_id, team_name, app_id, bot_user_id, installer, ciphertext, dek_wrapped, kv_key_version)
		values ($1, 'T', 'Acme', 'A', 'B', 'U', '\x00', '\x00', 'v1')`, ids["slack"]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.MigrateUp(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"only": true, "ntfy": false, "gchat": false, "broken": true, "slack": false, "off": false} {
		var got bool
		if err := pool.QueryRow(ctx, "select notify_email from users where id = $1", ids[name]).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: notify_email %v (%v), want %v", name, got, err, want)
		}
	}
	var fresh bool
	if err := pool.QueryRow(ctx, `insert into users (id, logto_sub, email, handle) values (gen_random_uuid(), 'new', 'new@example.test', 'new') returning notify_email`).Scan(&fresh); err != nil || fresh {
		t.Fatalf("a new account: notify_email %v (%v), want off", fresh, err)
	}
}
