package machost

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/hostrollout"
)

// The Mac's half of DECISIONS I-2063 and I-2064; the rules themselves are
// internal/hostrollout's and the Linux script's tests run the same cases.

func (f *fakeMac) withChannel(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if f.chanPub, err = hostrollout.PublicPEM(k); err != nil {
		t.Fatal(err)
	}
	return k
}

func (f *fakeMac) sign(t *testing.T, k *ecdsa.PrivateKey, c hostrollout.Channel) {
	t.Helper()
	b, err := hostrollout.Sign(c, k)
	if err != nil {
		t.Fatal(err)
	}
	f.channel = b
}

func macHostID(t *testing.T, percent int, in bool) string {
	t.Helper()
	for i := 0; i < 10000; i++ {
		id := fmt.Sprintf("mac-%d", i)
		if (hostrollout.Bucket(id) < percent) == in {
			return id
		}
	}
	t.Fatal("no id")
	return ""
}

func (f *fakeMac) lastResult(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.p.UpdateState(), "last-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMacRollsBackAHostdThatNeverReconnects(t *testing.T) {
	f := newFakeMac(t, "2026.12.1")
	f.publish("2026.12.2", "vm-2026.12.1")
	f.disconnected["2026.12.2"] = true
	if err := f.updater().Run(context.Background()); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v, want ErrRolledBack", err)
	}
	if v := f.p.CurrentVersion(); v != "2026.12.1" {
		t.Fatalf("current after the rollback is %s", v)
	}
	if r := f.lastResult(t); r["outcome"] != "rolled_back" || r["version"] != "2026.12.2" {
		t.Fatalf("last-result.json %v", r)
	}
	kicks := f.kicks
	if err := f.updater().Run(context.Background()); err != nil || f.kicks != kicks {
		t.Fatalf("the bad version was tried again: %v, kicks %d -> %d", err, kicks, f.kicks)
	}
}

func TestMacSelftestRefusesTheBundle(t *testing.T) {
	f := newFakeMac(t, "2026.12.1")
	f.publish("2026.12.2", "vm-2026.12.1")
	f.selftestFails = true
	err := f.updater().Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "selftest") || f.kicks != 0 || f.p.CurrentVersion() != "2026.12.1" {
		t.Fatalf("Run = %v, kicks %d, current %s", err, f.kicks, f.p.CurrentVersion())
	}
	if r := f.lastResult(t); r["outcome"] != "selftest_failed" {
		t.Fatalf("last-result.json %v", r)
	}
}

func TestMacFollowsTheChannel(t *testing.T) {
	ch := hostrollout.Channel{Seq: 1, Target: "2026.12.2", Percent: 10, Previous: "2026.12.1", Floor: "2026.12.1"}

	inside := newFakeMac(t, "2026.12.1")
	k := inside.withChannel(t)
	inside.hostID = macHostID(t, 10, true)
	inside.publish("2026.12.2", "vm-2026.12.1")
	inside.publish("2026.12.3", "vm-2026.12.1") // newest, which the channel does not name
	inside.sign(t, k, ch)
	if err := inside.updater().Run(context.Background()); err != nil || inside.p.CurrentVersion() != "2026.12.2" {
		t.Fatalf("inside the percent: %v, current %s", err, inside.p.CurrentVersion())
	}

	outside := newFakeMac(t, "2026.12.1")
	k = outside.withChannel(t)
	outside.hostID = macHostID(t, 10, false)
	outside.publish("2026.12.2", "vm-2026.12.1")
	outside.sign(t, k, ch)
	if err := outside.updater().Run(context.Background()); err != nil || outside.p.CurrentVersion() != "2026.12.1" || outside.kicks != 0 {
		t.Fatalf("outside the percent: %v, current %s, kicks %d", err, outside.p.CurrentVersion(), outside.kicks)
	}

	// The revert: a signed channel that names the older version.
	ch.Seq, ch.Target, ch.Percent = 2, "2026.12.1", 100
	inside.publish("2026.12.1", "vm-2026.12.1")
	inside.sign(t, k, ch) // another key than inside's
	if err := inside.updater().Run(context.Background()); err == nil || inside.p.CurrentVersion() != "2026.12.2" {
		t.Fatalf("a channel signed by another key: %v, current %s", err, inside.p.CurrentVersion())
	}
	k2 := inside.withChannel(t)
	inside.sign(t, k2, ch)
	if err := inside.updater().Run(context.Background()); err != nil || inside.p.CurrentVersion() != "2026.12.1" {
		t.Fatalf("revert: %v, current %s", err, inside.p.CurrentVersion())
	}
}

// With a key but no channel published (404) and none kept, the newest
// release, as before I-2064.
func TestMacWithoutAChannelTakesTheNewestRelease(t *testing.T) {
	f := newFakeMac(t, "2026.12.1")
	f.withChannel(t)
	f.publish("2026.12.2", "vm-2026.12.1")
	if err := f.updater().Run(context.Background()); err != nil || f.p.CurrentVersion() != "2026.12.2" {
		t.Fatalf("%v, current %s", err, f.p.CurrentVersion())
	}
}

// Hardening regressions: hold works in releases mode; host_id comes from
// host.json even when hostd status fails; stale_seq does not clobber kept
// channel.json; rollback removes the failed version dir; force reinstalls
// the current version under a channel.
func TestMacRolloutHardeningRegressions(t *testing.T) {
	// 1. Hold enforced in releases mode (no channel key).
	f := newFakeMac(t, "2026.12.1")
	f.publish("2026.12.2", "vm-2026.12.1")
	if err := os.MkdirAll(f.p.UpdateState(), 0o700); err != nil {
		t.Fatal(err)
	}
	holdUntil := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	if err := os.WriteFile(filepath.Join(f.p.UpdateState(), "hold"), []byte(holdUntil+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.updater().Run(context.Background()); err != nil || f.p.CurrentVersion() != "2026.12.1" {
		t.Fatalf("hold in releases mode: %v, current %s", err, f.p.CurrentVersion())
	}

	// 2. host_id read from host.json even when Status fails -> keeps canary bucket.
	f2 := newFakeMac(t, "2026.12.1")
	k := f2.withChannel(t)
	canaryID := macHostID(t, 5, true)
	if err := os.MkdirAll(f2.p.State(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f2.p.State(), "host.json"), []byte(`{"host_id":"`+canaryID+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f2.publish("2026.12.2", "vm-2026.12.1")
	ch2 := hostrollout.Channel{Seq: 2, Target: "2026.12.2", Percent: 5, Previous: "2026.12.1", Floor: "2026.12.1"}
	f2.sign(t, k, ch2)
	u := f2.updater()
	origStatus := u.Status
	calls := 0
	u.Status = func(ctx context.Context) (StatusAnswer, error) {
		calls++
		if calls == 1 {
			return StatusAnswer{}, errors.New("socket down")
		}
		return origStatus(ctx)
	}
	if err := u.Run(context.Background()); err != nil || f2.p.CurrentVersion() != "2026.12.2" {
		t.Fatalf("host.json bucket fallback: %v, current %s", err, f2.p.CurrentVersion())
	}

	// 3. Stale seq must NOT overwrite kept channel.json.
	keptBefore, err := os.ReadFile(filepath.Join(f2.p.UpdateState(), "channel.json"))
	if err != nil {
		t.Fatal(err)
	}
	ch1 := hostrollout.Channel{Seq: 1, Target: "2026.12.1", Percent: 100, Previous: "2026.12.1", Floor: "2026.12.1"}
	f2.sign(t, k, ch1)
	if err := f2.updater().Run(context.Background()); err != nil {
		t.Fatalf("stale seq: %v", err)
	}
	keptAfter, _ := os.ReadFile(filepath.Join(f2.p.UpdateState(), "channel.json"))
	if string(keptAfter) != string(keptBefore) {
		t.Fatalf("stale seq overwrote kept channel.json")
	}

	// 4. Force reinstalls current version under a channel.
	f2.sign(t, k, ch2)
	uf := f2.updater()
	uf.Force = true
	kicksBefore := f2.kicks
	if err := uf.Run(context.Background()); err != nil || f2.kicks <= kicksBefore {
		t.Fatalf("force reinstall under channel: err=%v kicks=%d->%d", err, kicksBefore, f2.kicks)
	}

	// 5. Rollback deletes the failed version directory.
	f3 := newFakeMac(t, "2026.12.1")
	f3.publish("2026.12.2", "vm-2026.12.1")
	f3.disconnected["2026.12.2"] = true
	if err := f3.updater().Run(context.Background()); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("want ErrRolledBack, got %v", err)
	}
	if _, err := os.Stat(f3.p.Version("2026.12.2")); !os.IsNotExist(err) {
		t.Fatalf("failed version dir still exists after rollback: %v", err)
	}
}

// `repose host add` installs what the updater would choose for the new
// host, so the updater has nothing to replace once it runs (I-2674).
func TestANewMacGetsTheVersionItsUpdaterWouldChoose(t *testing.T) {
	f := newFakeMac(t, "")
	f.publish("2026.12.3", "vm")
	m, err := f.updater().ForNewHost(context.Background(), "")
	if err != nil || m.Version != "2026.12.3" {
		t.Fatalf("no channel: %s, %v; want the newest release", m.Version, err)
	}

	k := f.withChannel(t)
	f.publish("2026.12.1", "vm")
	f.sign(t, k, hostrollout.Channel{Seq: 1, Target: "2026.12.3", Percent: 10, Previous: "2026.12.1", Floor: "2026.12.1"})
	for id, want := range map[string]string{macHostID(t, 10, true): "2026.12.3", macHostID(t, 10, false): "2026.12.1", "": "2026.12.1"} {
		if m, err := f.updater().ForNewHost(context.Background(), id); err != nil || m.Version != want {
			t.Errorf("host %q: %s, %v; want %s", id, m.Version, err, want)
		}
	}
}

// launchd runs the updater as the install loads it (I-2674). A join token
// works once, so hostd is left alone until it has used it.
func TestTheUpdaterWaitsForTheFirstJoin(t *testing.T) {
	f := newFakeMac(t, "2026.12.1")
	f.publish("2026.12.2", "vm")
	if err := os.MkdirAll(f.p.State(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.p.JoinToken(), []byte("t"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(want string) {
		t.Helper()
		if err := f.updater().Run(context.Background()); err != nil || f.p.CurrentVersion() != want {
			t.Fatalf("%v, current %s, want %s", err, f.p.CurrentVersion(), want)
		}
	}
	run("2026.12.1")
	if f.kicks != 0 {
		t.Fatal("hostd was restarted while it joined")
	}
	// A hostd that has not joined after joinGrace may need the update.
	old := time.Now().Add(-joinGrace - time.Minute)
	if err := os.Chtimes(f.p.JoinToken(), old, old); err != nil {
		t.Fatal(err)
	}
	run("2026.12.2")
}

// At a boot launchd starts hostd and the updater together. The updater
// waits for hostd to connect, or a new hostd that never reconnects would
// count as good.
func TestAtBootTheUpdaterWaitsForHostdToConnect(t *testing.T) {
	f := newFakeMac(t, "2026.12.1")
	f.publish("2026.12.2", "vm-2026.12.1")
	f.disconnected["2026.12.2"] = true
	u := f.updater()
	u.HealthWait = 3 * time.Second
	status, asked := u.Status, 0
	u.Status = func(ctx context.Context) (StatusAnswer, error) {
		if asked++; asked == 1 {
			return StatusAnswer{}, errors.New("hostd has not started")
		}
		return status(ctx)
	}
	if err := u.Run(context.Background()); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("Run = %v, want ErrRolledBack", err)
	}
}
