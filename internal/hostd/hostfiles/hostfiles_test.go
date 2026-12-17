package hostfiles

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// The Mac appliance's hostd.env as 2026.11.22.4 shipped it: no
// --owned-host (I-1626).
const env224 = `# hostd's flags on the Mac appliance (nix/hosts/mac.nix, DECISIONS I-1494).
HOSTD_API_ARGS=--api-addr 10.255.255.1:8443 --api-server-name api.repose.run --api-ca /etc/repose/api-ca.pem
HOSTD_ARGS=--snapshot-dir /var/lib/repose/snapshots --ready-timeout 5m --park --free-page-reporting
`

// An x86 host's, as the installer wrote it before I-1626.
const envX86 = `# hostd's flags on an x86 host (ops/install-host-x86.sh, DECISIONS I-1498).
HOSTD_API_ARGS=--api-addr 10.255.255.1:8443 --api-server-name api.repose.run --api-ca /etc/repose/api-ca.pem
# Snapshots on its own disk (DECISIONS I-1372); no park: an x86 host has
# no launcher and no Key Vault to wrap the image key with.
HOSTD_ARGS=--snapshot-dir /var/lib/repose/snapshots
`

type world struct {
	t    *testing.T
	root string
	r    *shell.Fake
	e    *Ensurer
	logs *bytes.Buffer
	// systemd's view of the units, when enabledAfter models it.
	enabled   map[string]bool
	active    map[string]string
	failStart map[string]bool
	starts    int
}

func newWorld(t *testing.T, files map[string]string) *world {
	t.Helper()
	w := &world{t: t, root: t.TempDir(), r: &shell.Fake{}, logs: &bytes.Buffer{}}
	for p, body := range files {
		full := filepath.Join(w.root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w.e = &Ensurer{Root: w.root, R: w.r, Log: slog.New(slog.NewJSONHandler(w.logs, nil))}
	return w
}

func (w *world) read(p string) string {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(w.root, p))
	if err != nil {
		w.t.Fatalf("%s: %v", p, err)
	}
	return string(b)
}

// enabledAfter models systemd for the units: `enable --now` enables a
// unit and starts it, and a start fails while failStart names the unit,
// which leaves it enabled and failed, as systemd does (the lab's
// appliance, 2026-11-26 00:20Z: the snapshot volume's unit enabled, its
// start refused by LVM). `is-enabled` and `is-active` answer from that.
func (w *world) enabledAfter() {
	if w.enabled == nil {
		w.enabled, w.active, w.failStart = map[string]bool{}, map[string]string{}, map[string]bool{}
	}
	w.r.Scripts = append(w.r.Scripts,
		shell.Script{Prefix: []string{"systemctl", "is-enabled"}, Handle: func(argv []string) (shell.Result, error) {
			if w.enabled[argv[2]] {
				return shell.Result{Stdout: []byte("enabled\n")}, nil
			}
			return shell.Result{Stdout: []byte("disabled\n"), ExitCode: 1}, &shell.ExitError{Argv: argv}
		}},
		shell.Script{Prefix: []string{"systemctl", "is-active"}, Handle: func(argv []string) (shell.Result, error) {
			st := w.active[argv[2]]
			if st == "" {
				st = "inactive"
			}
			if st == "active" {
				return shell.Result{Stdout: []byte("active\n")}, nil
			}
			return shell.Result{Stdout: []byte(st + "\n"), ExitCode: 3}, &shell.ExitError{Argv: argv}
		}},
		shell.Script{Prefix: []string{"systemctl", "enable", "--now"}, Handle: func(argv []string) (shell.Result, error) {
			u := argv[3]
			w.enabled[u] = true
			if w.failStart[u] {
				w.active[u] = "failed"
				return shell.Result{ExitCode: 1, Stderr: []byte("Job for " + u + " failed.\n")}, &shell.ExitError{Argv: argv}
			}
			if w.active[u] != "active" {
				w.starts++
			}
			w.active[u] = "active"
			return shell.Result{}, nil
		}},
	)
}

// A fleet host (NixOS or ops/install-host-x86.sh --fleet) is never eligible:
// across repeated restarts, nothing is written or run, --owned-host is never
// added, and repose-zram.service / repose-snapshots-volume.service are never
// installed (DECISIONS I-2595).
func TestFleetHostGetsNothing(t *testing.T) {
	const envFleet = `# hostd's flags on a fleet host (ops/install-host-x86.sh, fleet)
HOSTD_API_ARGS=--api-addr 10.255.255.1:8443 --api-server-name api.repose.herakraft.co --api-ca /etc/repose/api-ca.pem
HOSTD_ARGS=--blob-api --park --park-key-api --park-write-rate 400 --pause-idle --burst --freeze-after 1h --connector-proxy 10.255.255.1:8446 --nix-mode off --provider aws --region us-east-1
`
	const envFleetEditedHeader = `# hostd's flags on an x86 host (ops/install-host-x86.sh, DECISIONS I-1498).
HOSTD_API_ARGS=--api-addr 10.255.255.1:8443 --api-server-name api.repose.herakraft.co --api-ca /etc/repose/api-ca.pem
HOSTD_ARGS=--blob-api --park --park-key-api --nix-mode off
`
	for name, files := range map[string]map[string]string{
		"nixos, no /etc/repose":                 {},
		"a hostd.env of another hand":           {HostdEnv: "HOSTD_ARGS=--snapshot-dir /x\n"},
		"x86 fleet installer":                   {HostdEnv: envFleet},
		"x86 fleet installer with appliance id": {ApplianceVersion: "2026.12.1\n", HostdEnv: envFleet},
		"fleet flags without --owned-host":      {HostdEnv: envFleetEditedHeader},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, files)
			before := files[HostdEnv]
			// Two consecutive starts (double-restart non-regression check).
			for attempt := 1; attempt <= 2; attempt++ {
				res, err := w.e.Ensure(context.Background())
				if err != nil || res.Eligible || len(res.Written) != 0 || res.Restart {
					t.Fatalf("attempt %d: res %+v err %v", attempt, res, err)
				}
			}
			if len(w.r.Calls) != 0 {
				t.Fatalf("ran %v", w.r.Calls)
			}
			if _, err := os.Stat(filepath.Join(w.root, "usr")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("wrote under /usr")
			}
			for _, u := range []string{
				"etc/systemd/system/repose-zram.service",
				"etc/systemd/system/repose-snapshots-volume.service",
			} {
				if _, err := os.Stat(filepath.Join(w.root, u)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("wrote %s on fleet host", u)
				}
			}
			if b, err := os.ReadFile(filepath.Join(w.root, HostdEnv)); err == nil {
				if string(b) != before || strings.Contains(string(b), OwnedFlag) {
					t.Fatalf("hostd.env changed:\n%s", string(b))
				}
			}
		})
	}
}

// A 2026.11.22.4 appliance and a pre-I-1626 x86 host get the files, the
// two units enabled and started, and --owned-host, once; a second start
// does nothing and asks for no restart.
func TestOldHostsGetTheFilesOnce(t *testing.T) {
	for name, setup := range map[string]map[string]string{
		"appliance 2026.11.22.4": {ApplianceVersion: "2026.11.22.4\n", HostdEnv: env224},
		"x86 installer":          {HostdEnv: envX86},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, setup)
			w.enabledAfter()
			before := setup[HostdEnv]
			res, err := w.e.Ensure(context.Background())
			if err != nil || !res.Eligible || !res.Restart {
				t.Fatalf("res %+v err %v", res, err)
			}
			for _, f := range files {
				if !slices.Contains(res.Written, f.dst) {
					t.Fatalf("%s not written: %v", f.dst, res.Written)
				}
				st, err := os.Stat(filepath.Join(w.root, f.dst))
				if err != nil || st.Mode().Perm() != f.mode {
					t.Fatalf("%s: %v %v", f.dst, st, err)
				}
			}
			if !strings.HasPrefix(w.read("usr/local/lib/repose/repose-snapshots-volume"), "#!/bin/bash") {
				t.Fatal("script body")
			}
			env := w.read(HostdEnv)
			want := strings.Replace(before, "HOSTD_ARGS=--snapshot-dir", "HOSTD_ARGS=--owned-host --snapshot-dir", 1)
			if env != want {
				t.Fatalf("hostd.env:\n%s\nwant:\n%s", env, want)
			}
			calls := w.r.CallsWithPrefix("systemctl")
			for _, u := range units {
				if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Equal(c, []string{"systemctl", "enable", "--now", u}) }) {
					t.Fatalf("%s not enabled: %v", u, calls)
				}
			}
			if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Equal(c, []string{"systemctl", "daemon-reload"}) }) {
				t.Fatalf("no daemon-reload: %v", calls)
			}
			// One event per file written.
			if n := strings.Count(w.logs.String(), `"event":"host_file"`); n != len(files)+len(units)+1 {
				t.Fatalf("%d host_file events:\n%s", n, w.logs.String())
			}
			left, _ := filepath.Glob(filepath.Join(w.root, "etc/repose/.*"))
			if len(left) != 0 {
				t.Fatalf("temporary files left: %v", left)
			}

			n := len(w.r.Calls) // systemd remembers what was enabled
			res, err = w.e.Ensure(context.Background())
			if err != nil || len(res.Written) != 0 || res.Restart {
				t.Fatalf("second start: %+v %v", res, err)
			}
			for _, c := range w.r.Calls[n:] {
				if len(c) > 1 && c[1] != "is-enabled" && c[1] != "is-active" {
					t.Fatalf("second start ran %v", c)
				}
			}
		})
	}
}

// A hostd killed after the files and before the units (the units step
// failed here) has not touched hostd.env; the next start finishes the
// rest and only then adds the flag.
func TestAStartThatStoppedHalfwayIsFinishedByTheNext(t *testing.T) {
	w := newWorld(t, map[string]string{ApplianceVersion: "2026.11.22.4\n", HostdEnv: env224})
	w.r.Scripts = []shell.Script{{Prefix: []string{"systemctl", "enable"}, Err: errors.New("killed")}}
	if _, err := w.e.Ensure(context.Background()); err == nil {
		t.Fatal("the failed enable was not reported")
	}
	if w.read(HostdEnv) != env224 {
		t.Fatal("hostd.env changed before the units were in place")
	}
	w.r.Scripts = nil
	w.enabledAfter()
	res, err := w.e.Ensure(context.Background())
	if err != nil || !res.Restart || !strings.Contains(w.read(HostdEnv), "HOSTD_ARGS=--owned-host --snapshot-dir") {
		t.Fatalf("second start %+v %v\n%s", res, err, w.read(HostdEnv))
	}
	// The files were already right: only hostd.env was written this time.
	if !slices.Equal(res.Written, []string{HostdEnv}) {
		t.Fatalf("written %v", res.Written)
	}
}

// A host that already has the flag (an image built from main) keeps its
// hostd.env byte for byte.
func TestAHostWithTheFlagIsLeftAlone(t *testing.T) {
	env := strings.Replace(env224, "HOSTD_ARGS=--snapshot-dir", "HOSTD_ARGS=--owned-host --snapshot-dir", 1)
	w := newWorld(t, map[string]string{ApplianceVersion: "2026.11.26\n", HostdEnv: env})
	w.enabledAfter()
	res, err := w.e.Ensure(context.Background())
	if err != nil || res.Restart || slices.Contains(res.Written, HostdEnv) || w.read(HostdEnv) != env {
		t.Fatalf("res %+v err %v", res, err)
	}
}

// The lab's 2026.11.22.4 appliance (2026-11-26 00:20Z): the snapshot
// volume's unit was enabled and its start failed. The next start must
// start it again, and write --owned-host only once it is active; while it
// keeps failing, hostd.env stays as it was (DECISIONS I-1638).
func TestAUnitThatFailedIsRetriedBeforeTheFlag(t *testing.T) {
	w := newWorld(t, map[string]string{ApplianceVersion: "2026.11.22.4\n", HostdEnv: env224})
	w.enabledAfter()
	vol := "repose-snapshots-volume.service"
	w.failStart[vol] = true
	if _, err := w.e.Ensure(context.Background()); err == nil {
		t.Fatal("the failed start was not reported")
	}
	if w.read(HostdEnv) != env224 {
		t.Fatal("hostd.env changed with a unit failed")
	}
	// Still failing: no flag.
	if res, err := w.e.Ensure(context.Background()); err == nil || res.Restart || w.read(HostdEnv) != env224 {
		t.Fatalf("second start with the unit still failing: %+v %v\n%s", res, err, w.read(HostdEnv))
	}
	w.failStart[vol] = false
	n := len(w.r.Calls)
	res, err := w.e.Ensure(context.Background())
	if err != nil || !res.Restart || !strings.Contains(w.read(HostdEnv), "HOSTD_ARGS=--owned-host --snapshot-dir") {
		t.Fatalf("third start %+v %v\n%s", res, err, w.read(HostdEnv))
	}
	if !slices.ContainsFunc(w.r.Calls[n:], func(c []string) bool { return slices.Equal(c, []string{"systemctl", "enable", "--now", vol}) }) {
		t.Fatalf("the failed unit was not started again: %v", w.r.Calls[n:])
	}
	if w.active[vol] != "active" {
		t.Fatalf("%s is %q", vol, w.active[vol])
	}
}
