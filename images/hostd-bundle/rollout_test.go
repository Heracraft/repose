package hostdbundle

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/hostrollout"
)

// The rollback and the rollout channel of host/bin/repose-hostd-update
// (DECISIONS I-2063, I-2064). The channel rules are internal/hostrollout's;
// these tests run the bash twin against the same channels, so the two
// cannot drift.

func runOut(name string, args ...string) (string, error) {
	out, err := osexec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func readResult(t *testing.T, h host) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.state, "last-result.json"))
	if err != nil {
		t.Fatalf("no last-result.json: %v", err)
	}
	var r map[string]any
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// A healthy update keeps the old binary as hostd.prev and records the
// install for hostd's Hello.
func TestHostdUpdateKeepsThePreviousBinary(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	out, code := h.run(t, c)
	if code != 0 || h.version(t) != "hostd 2026.12.2" {
		t.Fatalf("exit %d, hostd %q:\n%s", code, h.version(t), out)
	}
	prev, err := runOut(h.bin+".prev", "version")
	if err != nil || prev != "hostd 2026.12.1" {
		t.Fatalf("hostd.prev answers %q (%v), want the old version", prev, err)
	}
	if r := readResult(t, h); r["outcome"] != "updated" || r["version"] != "2026.12.2" || r["from"] != "2026.12.1" {
		t.Fatalf("last-result.json is %v", r)
	}
	if !strings.Contains(out, "event=selftest_passed") || !strings.Contains(out, "direction=up") {
		t.Fatalf("no selftest or direction in:\n%s", out)
	}
}

// The Coolify beta.430 case: the new build runs, answers locally, and
// never reaches the api again. The old binary goes back, the version is
// marked bad and is not installed at the next run.
func TestHostdUpdateRollsBackABuildThatNeverReconnects(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key, "never_connects")
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	out, code := h.run(t, c)
	if code == 0 {
		t.Fatalf("a build that never reconnects exited 0:\n%s", out)
	}
	if got := h.version(t); got != "hostd 2026.12.1" {
		t.Fatalf("hostd is %q after the rollback, want 2026.12.1:\n%s", got, out)
	}
	for _, want := range []string{"event=health_failed version=2026.12.2 connected_before=1", "event=rolled_back to=2026.12.1 from=2026.12.2"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if r := readResult(t, h); r["outcome"] != "rolled_back" || r["version"] != "2026.12.2" {
		t.Fatalf("last-result.json is %v", r)
	}
	_ = os.Remove(h.restarted)
	out, code = h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=bad_version version=2026.12.2") || h.wasRestarted() {
		t.Fatalf("the next run tried the bad version again (exit %d):\n%s", code, out)
	}
	out, code = h.run(t, c, "--force")
	if code == 0 || !strings.Contains(out, "event=health_failed") {
		t.Fatalf("--force did not try the bad version again (exit %d):\n%s", code, out)
	}
}

// A host that was not connected before the update (the api down, or the
// tunnel broken: the case a new release is meant to fix) is not held to
// reconnecting; answering with the new version is enough.
func TestHostdUpdateDoesNotRequireAConnectionTheHostDidNotHave(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key, "never_connects")
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	if err := os.WriteFile(h.bin, fakeHostd("2026.12.1", "never_connects"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, code := h.run(t, c)
	if code != 0 || h.version(t) != "hostd 2026.12.2" {
		t.Fatalf("exit %d, hostd %q:\n%s", code, h.version(t), out)
	}
}

// A failed selftest refuses the binary before anything is swapped. A
// hostd older than selftest (exit 2, the usage) is installed.
func TestHostdUpdateSelftest(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key, "selftest_fails")
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	out, code := h.run(t, c)
	if code == 0 || !strings.Contains(out, "event=update_refused reason=selftest") || !strings.Contains(out, "selftest: no /dev/kvm") {
		t.Fatalf("a failing selftest: exit %d:\n%s", code, out)
	}
	if h.wasRestarted() || h.version(t) != "hostd 2026.12.1" {
		t.Fatal("a failing selftest changed hostd")
	}
	if r := readResult(t, h); r["outcome"] != "selftest_failed" {
		t.Fatalf("last-result.json is %v", r)
	}

	c2 := newChannel(t)
	c2.release("2026.12.2", false, true, c2.key, "no_selftest")
	h2 := newHost(t, "2026.12.1", c2.pubkeyFile())
	out, code = h2.run(t, c2)
	if code != 0 || h2.version(t) != "hostd 2026.12.2" || !strings.Contains(out, "event=selftest_absent") {
		t.Fatalf("a hostd without selftest: exit %d:\n%s", code, out)
	}
}

// The installer runs the script before hostd has ever started, with the
// check off.
func TestHostdUpdateHealthWaitZeroSkipsTheCheck(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key, "never_connects")
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	out, code := h.runEnv(t, c, []string{"REPOSE_HOSTD_HEALTH_WAIT=0"})
	if code != 0 || h.version(t) != "hostd 2026.12.2" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

// ---- the channel ---------------------------------------------------------

type rollout struct {
	key *ecdsa.PrivateKey
	pub string
}

func newRollout(t *testing.T, c *channel, h *host) *rollout {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := hostrollout.PublicPEM(k)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.chanPub, []byte(pub), 0o644); err != nil {
		t.Fatal(err)
	}
	return &rollout{key: k, pub: pub}
}

func (r *rollout) publish(t *testing.T, c *channel, ch hostrollout.Channel) {
	t.Helper()
	b, err := hostrollout.Sign(ch, r.key)
	if err != nil {
		t.Fatal(err)
	}
	c.setFile("/v1/public/hostd-channel", b)
}

func (h host) setID(t *testing.T, id string) {
	t.Helper()
	if err := os.WriteFile(h.hostJSON, []byte(`{"host_id":"`+id+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// hostID finds an id whose bucket is under percent (in) or not.
func hostID(t *testing.T, percent int, in bool) string {
	t.Helper()
	for i := 0; i < 10000; i++ {
		id := fmt.Sprintf("8c1f0b52-0000-4000-8000-%012d", i)
		if (hostrollout.Bucket(id) < percent) == in {
			return id
		}
	}
	t.Fatal("no id")
	return ""
}

func chan5() hostrollout.Channel {
	return hostrollout.Channel{Seq: 1, Target: "2026.12.2", Percent: 5, Previous: "2026.12.1", Floor: "2026.12.1", SignedAt: 1796680000}
}

// The bash bucket is the Go bucket: a host inside the percent takes the
// target, one outside stays on previous, for many ids.
func TestChannelBucketsAgreeWithGo(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.1", false, true, c.key)
	c.release("2026.12.2", false, true, c.key)
	for i := 0; i < 12; i++ {
		h := newHost(t, "2026.12.1", c.pubkeyFile())
		r := newRollout(t, c, &h)
		ch := chan5()
		ch.Percent = 50
		r.publish(t, c, ch)
		id := fmt.Sprintf("2b7e1516-28ae-4d2a-8f00-%012d", i)
		h.setID(t, id)
		out, code := h.run(t, c)
		want := "hostd 2026.12.1"
		if hostrollout.Bucket(id) < 50 {
			want = "hostd 2026.12.2"
		}
		if code != 0 || h.version(t) != want {
			t.Fatalf("%s (bucket %d): hostd %q, want %q (exit %d):\n%s", id, hostrollout.Bucket(id), h.version(t), want, code, out)
		}
	}
}

func TestChannelHaltStaleSeqAndForeignKey(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	h.setID(t, hostID(t, 5, true))
	r := newRollout(t, c, &h)

	ch := chan5()
	ch.Seq, ch.Halt = 7, true
	r.publish(t, c, ch)
	out, code := h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=halted seq=7") || h.wasRestarted() {
		t.Fatalf("halt: exit %d:\n%s", code, out)
	}

	ch = chan5()
	ch.Seq = 6
	r.publish(t, c, ch)
	out, code = h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=stale_seq seq=6 kept=7") || h.wasRestarted() {
		t.Fatalf("an older seq: exit %d:\n%s", code, out)
	}

	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	b, _ := hostrollout.Sign(hostrollout.Channel{Seq: 9, Target: "2026.12.2", Percent: 100, Previous: "2026.12.1", Floor: "2026.12.1"}, other)
	c.setFile("/v1/public/hostd-channel", b)
	out, code = h.run(t, c)
	if code == 0 || !strings.Contains(out, "event=channel_refused reason=signature") || h.wasRestarted() {
		t.Fatalf("a channel signed by another key: exit %d:\n%s", code, out)
	}
}

// A revert is a signed downgrade: the channel names an older version and
// the host goes back to it. Below the highest floor the host has read it
// does not.
func TestChannelDowngradeAndFloor(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.1", false, true, c.key)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.2", c.pubkeyFile())
	h.setID(t, hostID(t, 5, true))
	r := newRollout(t, c, &h)

	ch := chan5()
	ch.Seq, ch.Target, ch.Percent = 2, "2026.12.1", 100
	r.publish(t, c, ch)
	out, code := h.run(t, c)
	if code != 0 || h.version(t) != "hostd 2026.12.1" || !strings.Contains(out, "direction=down") {
		t.Fatalf("revert: hostd %q, exit %d:\n%s", h.version(t), code, out)
	}

	ch = chan5()
	ch.Seq, ch.Target, ch.Percent, ch.Previous, ch.Floor = 3, "2026.12.2", 100, "2026.12.2", "2026.12.2"
	r.publish(t, c, ch)
	if out, code := h.run(t, c); code != 0 || h.version(t) != "hostd 2026.12.2" {
		t.Fatalf("forward again: exit %d:\n%s", code, out)
	}
	// A later file with a lower floor and an older target: the kept floor
	// stands.
	ch = chan5()
	ch.Seq, ch.Target, ch.Percent, ch.Previous, ch.Floor = 4, "2026.12.1", 100, "2026.12.1", "2026.12.1"
	r.publish(t, c, ch)
	out, code = h.run(t, c)
	if code != 0 || h.version(t) != "hostd 2026.12.2" || !strings.Contains(out, "event=below_floor version=2026.12.1 floor=2026.12.2") {
		t.Fatalf("below the kept floor: hostd %q, exit %d:\n%s", h.version(t), code, out)
	}
}

// The owner's hold keeps the target off, unless the channel marks it a
// security release.
func TestChannelHoldAndSecurity(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	h.setID(t, hostID(t, 5, true))
	r := newRollout(t, c, &h)
	if err := os.MkdirAll(h.state, 0o700); err != nil {
		t.Fatal(err)
	}
	until := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	if err := os.WriteFile(filepath.Join(h.state, "hold"), []byte(until+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.publish(t, c, chan5())
	out, code := h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=held version=2026.12.2") || h.wasRestarted() {
		t.Fatalf("hold: exit %d:\n%s", code, out)
	}
	ch := chan5()
	ch.Seq, ch.Security = 2, true
	r.publish(t, c, ch)
	if out, code := h.run(t, c); code != 0 || h.version(t) != "hostd 2026.12.2" {
		t.Fatalf("a security target under a hold: exit %d:\n%s", code, out)
	}
}

// No channel published yet (404) and none kept: the releases lookup, as
// before. A channel that cannot be fetched later uses the kept one.
func TestChannelMissingAndUnreachable(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	newRollout(t, c, &h)
	out, code := h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=no_channel status=404") || !strings.Contains(out, "event=release_found") || h.version(t) != "hostd 2026.12.2" {
		t.Fatalf("no channel: exit %d:\n%s", code, out)
	}

	c2 := newChannel(t)
	c2.release("2026.12.2", false, true, c2.key)
	c2.release("2026.12.3", false, true, c2.key)
	h2 := newHost(t, "2026.12.1", c2.pubkeyFile())
	h2.setID(t, hostID(t, 5, false))
	r2 := newRollout(t, c2, &h2)
	ch := chan5()
	ch.Previous = "2026.12.2"
	ch.Target = "2026.12.3"
	r2.publish(t, c2, ch)
	if out, code := h2.run(t, c2); code != 0 || h2.version(t) != "hostd 2026.12.2" {
		t.Fatalf("outside the percent: hostd %q, exit %d:\n%s", h2.version(t), code, out)
	}
	out, code = h2.runEnv(t, c2, []string{"REPOSE_HOSTD_CHANNEL_URL=http://127.0.0.1:1/unreachable"})
	if code != 0 || !strings.Contains(out, "event=channel_fetch_failed status=000 using=kept") || !strings.Contains(out, "event=up_to_date version=2026.12.2") {
		t.Fatalf("an unreachable channel: exit %d:\n%s", code, out)
	}
	if strings.Contains(out, "release_found") {
		t.Fatalf("an unreachable channel fell back to the newest release:\n%s", out)
	}
}

// A non-zero exit from $restart must still roll back under set -e, and
// last-result.json must already be written BEFORE the rollback restart
// runs so the old hostd's first Hello reports it.
func TestHostdUpdateRollsBackWhenRestartFailsAndWritesResultFirst(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	// Restart script fails on the first call (new broken binary), then on
	// the second call (rollback) verifies last-result.json already says rolled_back.
	seenResult := filepath.Join(t.TempDir(), "seen-result.json")
	countFile := filepath.Join(t.TempDir(), "restart-count")
	restartScript := filepath.Join(t.TempDir(), "restart.sh")
	body := fmt.Sprintf(`#!/bin/bash
n=$(cat %q 2>/dev/null || echo 0)
n=$((n + 1))
echo "$n" > %q
if [ "$n" = 1 ]; then
  exit 1
fi
cp %q %q 2>/dev/null || true
exit 0
`, countFile, countFile, filepath.Join(h.state, "last-result.json"), seenResult)
	if err := os.WriteFile(restartScript, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	out, code := h.runEnv(t, c, []string{"REPOSE_HOSTD_RESTART=" + restartScript})
	if code == 0 {
		t.Fatalf("failed restart exited 0:\n%s", out)
	}
	if got := h.version(t); got != "hostd 2026.12.1" {
		t.Fatalf("hostd is %q after failed restart, want 2026.12.1:\n%s", got, out)
	}
	if !strings.Contains(out, "reason=restart_failed") || !strings.Contains(out, "event=rolled_back") {
		t.Fatalf("missing restart_failed or rolled_back:\n%s", out)
	}
	b, err := os.ReadFile(seenResult)
	if err != nil || !strings.Contains(string(b), `"outcome": "rolled_back"`) {
		t.Fatalf("last-result.json was not written BEFORE rollback restart: %q (%v)", string(b), err)
	}
}

// An owner hold must be honoured in releases mode too (before any rollout
// channel is published), and a halted channel must still install previous
// on a brand-new host with no hostd binary yet.
func TestHostdUpdateHoldInReleasesModeAndHaltOnFreshInstall(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key)
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	if err := os.MkdirAll(h.state, 0o700); err != nil {
		t.Fatal(err)
	}
	until := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	if err := os.WriteFile(filepath.Join(h.state, "hold"), []byte(until+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, code := h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=held") || h.version(t) != "hostd 2026.12.1" {
		t.Fatalf("hold in releases mode: exit %d, hostd %q:\n%s", code, h.version(t), out)
	}

	// Fresh install (no binary yet) while channel is halted -> installs previous.
	c2 := newChannel(t)
	c2.release("2026.12.1", false, true, c2.key)
	c2.release("2026.12.2", false, true, c2.key)
	h2 := newHost(t, "", c2.pubkeyFile())
	_ = os.Remove(h2.bin)
	r2 := newRollout(t, c2, &h2)
	ch := chan5()
	ch.Halt = true
	r2.publish(t, c2, ch)
	out, code = h2.runEnv(t, c2, []string{"REPOSE_HOSTD_RESTART=true", "REPOSE_HOSTD_HEALTH_WAIT=0"})
	if code != 0 || h2.version(t) != "hostd 2026.12.1" {
		t.Fatalf("fresh install during halt: exit %d, hostd %q:\n%s", code, h2.version(t), out)
	}
}

// Concurrent updater runs skip cleanly via flock without clobbering state,
// and bad versions are not duplicated in $state/bad on repeated --force runs.
func TestHostdUpdateFlockAndBadDedupe(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.2", false, true, c.key, "selftest_fails")
	h := newHost(t, "2026.12.1", c.pubkeyFile())
	// Run twice with --force: bad file should contain 2026.12.2 once.
	_, _ = h.run(t, c, "--force")
	_, _ = h.run(t, c, "--force")
	bad, err := os.ReadFile(filepath.Join(h.state, "bad"))
	if err != nil || strings.Count(string(bad), "2026.12.2") != 1 {
		t.Fatalf("bad file = %q (%v), want 2026.12.2 once", string(bad), err)
	}

	// Hold flock from another process; updater must exit 0 with event=locked.
	lockPath := filepath.Join(h.state, "lock")
	locker := osexec.Command("flock", lockPath, "sleep", "5")
	if err := locker.Start(); err != nil {
		t.Skip("flock not available:", err)
	}
	defer func() { _ = locker.Process.Kill(); _ = locker.Wait() }()
	// Wait briefly until flock holds the file.
	time.Sleep(150 * time.Millisecond)
	out, code := h.run(t, c)
	if code != 0 || !strings.Contains(out, "event=locked") {
		t.Fatalf("while locked: exit %d:\n%s", code, out)
	}
}

// A candidate binary that lacks any flag configured in /etc/repose/hostd.env
// (such as an older GitHub release lacking --blob-api / --park-key-api on a
// fleet host) is refused BEFORE swapping or restarting hostd, marked bad, and
// reported as selftest_failed; a candidate supporting every flag installs
// cleanly (DECISIONS I-2595).
func TestHostdUpdateRefusesBinaryMissingHostdEnvFlags(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.11.1", false, true, c.key, "old_flags")
	h := newHost(t, "dev", c.pubkeyFile())
	fleetEnv := `# hostd's flags on a fleet host (ops/install-host-x86.sh, fleet)
HOSTD_API_ARGS=--api-addr 10.255.255.1:8443 --api-server-name api.repose.herakraft.co --api-ca /etc/repose/api-ca.pem
HOSTD_ARGS=--blob-api --park --park-key-api --park-write-rate 400 --free-page-reporting --pause-idle --burst --freeze-after 1h --connector-proxy 10.255.255.1:8446 --nix-mode off --provider aws --region us-east-1 --sku m8i.8xlarge
`
	if err := os.WriteFile(h.hostdEnv, []byte(fleetEnv), 0o644); err != nil {
		t.Fatal(err)
	}
	out, code := h.run(t, c)
	if code == 0 || !strings.Contains(out, "event=update_refused reason=unsupported_flag version=2026.12.11.1 flag=--blob-api") {
		t.Fatalf("incompatible candidate was not refused: exit %d:\n%s", code, out)
	}
	if h.wasRestarted() || h.version(t) != "hostd dev" {
		t.Fatalf("incompatible candidate changed hostd or restarted it: version=%q restarted=%v", h.version(t), h.wasRestarted())
	}
	if r := readResult(t, h); r["outcome"] != "selftest_failed" || r["version"] != "2026.12.11.1" {
		t.Fatalf("last-result.json is %v", r)
	}

	// A newer candidate that supports all fleet flags succeeds.
	c.release("2026.12.17.1", false, true, c.key, "fleet_flags")
	out, code = h.run(t, c)
	if code != 0 || h.version(t) != "hostd 2026.12.17.1" || !h.wasRestarted() {
		t.Fatalf("compatible candidate failed: exit %d version=%q restarted=%v:\n%s", code, h.version(t), h.wasRestarted(), out)
	}
}

// A candidate binary that passes flag validation and selftest but crashes on
// startup triggers immediate rollback via service_failed without waiting the
// full health_wait timeout, restoring the previous binary and marking the
// crashed release bad (DECISIONS I-2595).
func TestHostdUpdateRollsBackImmediatelyWhenServiceFails(t *testing.T) {
	c := newChannel(t)
	c.release("2026.12.17.2", false, true, c.key, "fleet_flags", "status_fails")
	h := newHost(t, "2026.12.17.1", c.pubkeyFile())
	fleetEnv := "HOSTD_API_ARGS=--api-addr 10.255.255.1:8443\nHOSTD_ARGS=--blob-api --park-key-api\n"
	if err := os.WriteFile(h.hostdEnv, []byte(fleetEnv), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, code := h.runEnv(t, c, []string{
		"REPOSE_HOSTD_HEALTH_WAIT=60",
		"REPOSE_HOSTD_HEALTH_INTERVAL=0.1",
		"REPOSE_HOSTD_SERVICE_FAILED=true",
	})
	elapsed := time.Since(start)
	if code == 0 {
		t.Fatalf("crashing candidate exited 0:\n%s", out)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("service_failed rollback took %v, expected immediate rollback well under 60s health_wait", elapsed)
	}
	if got := h.version(t); got != "hostd 2026.12.17.1" {
		t.Fatalf("hostd is %q after rollback, want 2026.12.17.1:\n%s", got, out)
	}
	for _, want := range []string{"event=health_failed version=2026.12.17.2", "reason=service_failed", "event=rolled_back to=2026.12.17.1 from=2026.12.17.2"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if r := readResult(t, h); r["outcome"] != "rolled_back" || r["version"] != "2026.12.17.2" {
		t.Fatalf("last-result.json is %v", r)
	}
	bad, err := os.ReadFile(filepath.Join(h.state, "bad"))
	if err != nil || !strings.Contains(string(bad), "2026.12.17.2") {
		t.Fatalf("bad file = %q (%v), want 2026.12.17.2", string(bad), err)
	}
}
