//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/machost"
)

// ENG-141, DECISIONS I-1440. `repose host rm --local` said "with every
// machine and snapshot on its disk" to a customer with three machines
// and to one with none, and said nothing at all about the account, where
// the removal leaves a machine whose destroy needs the host that just
// went. Twice on 2026-11-20 that wedged the owner's account and an
// operator had to run `repose-admin hosts mark-lost` to free it.
func TestHostRmLocalSaysWhatGoesWithIt(t *testing.T) {
	cases := []struct {
		name   string
		local  string
		host   *Host
		unread bool
		want   []string
		not    []string
	}{
		{
			name:  "three machines are counted",
			local: "mac-park3",
			host:  &Host{Name: "mac-park3", Projects: 3},
			want:  []string{"Remove mac-park3 from this Mac?", "The 3 machines on it cannot be recovered", "their disks are on this Mac"},
			not:   []string{"every machine and snapshot"},
		},
		{
			name:  "one machine is not 1 machines",
			local: "mac-rig2",
			host:  &Host{Name: "mac-rig2", Projects: 1},
			want:  []string{"The machine on it cannot be recovered", "its disk is on this Mac"},
			not:   []string{"1 machines", "machines on it"},
		},
		{
			name:  "a host with none keeps the plain question",
			local: "mac-empty",
			host:  &Host{Name: "mac-empty", Projects: 0},
			want:  []string{"with every machine and snapshot on its disk?"},
			not:   []string{"cannot be recovered", "could not be read"},
		},
		{
			// The case that reached the wedge: an expired login refuses
			// the two account commands and `--local` still runs, which
			// is correct. What it must not do is imply it checked.
			name:   "an account that cannot be read is said, not implied",
			local:  "mac-park3",
			unread: true,
			want:   []string{"Your account could not be read, so this cannot say how many machines go with it"},
			not:    []string{"cannot be recovered"},
		},
		{
			name:  "repose added with --join has no name to look up",
			local: "",
			want:  []string{"Remove repose from this Mac, with every machine and snapshot on its disk?"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := localRemovePrompt(c.local, c.host, c.unread)
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("prompt does not say %q:\n%s", w, got)
				}
			}
			for _, n := range c.not {
				if strings.Contains(got, n) {
					t.Errorf("prompt still says %q:\n%s", n, got)
				}
			}
			if !strings.HasSuffix(got, "[y/N] ") {
				t.Errorf("prompt does not end in the answer it wants:\n%s", got)
			}
		})
	}
}

// The line after the removal is the one that unblocks the account: the
// host is still there, its machines have nowhere to run, and I-1420 is
// what gets rid of it. Without this the customer has three documented
// commands that all refuse (ENG-119, ENG-120, ENG-141).
func TestHostRmLocalNamesTheWayOutOfTheWedge(t *testing.T) {
	e, _, m := newD2Mac(t)
	var errOut strings.Builder
	e.ErrOut = &errOut
	root := m.mapped(macHostPaths.Root)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"mac-park3","user":"dev","uid":501}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "volumes.raw"), []byte("a machine's disk"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/hosts" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"h1","name":"mac-park3","state":"up","projects":2,"mem_bytes":0,"vcpus":0,"cores":0,"last_heartbeat_at":null,"registered_at":null,"created_at":"2026-11-20T00:00:00Z"}]`))
	}))
	defer srv.Close()
	e.Client = newClient(srv.URL+"/v1", staticToken("tok"))
	// Before srv.Close, which otherwise waits five seconds on the
	// keep-alive this one request leaves open.
	defer e.Client.HTTP.CloseIdleConnections()

	var asked string
	confirm := func(prompt string) (bool, error) { asked = prompt; return true, nil }
	if err := HostRmLocalCmd(context.Background(), e, false, confirm); err != nil {
		t.Fatalf("rm --local: %v", err)
	}
	if !strings.Contains(asked, "The 2 machines on it cannot be recovered") {
		t.Errorf("the question did not count the machines:\n%s", asked)
	}
	said := errOut.String()
	for _, w := range []string{"mac-park3 is still on your account", "with 2 machines that no longer have a host.", "repose host rm mac-park3 --force"} {
		if !strings.Contains(said, w) {
			t.Errorf("after the removal, nothing says %q:\n%s", w, said)
		}
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("repose's directory is still there")
	}
}

// A login that cannot answer makes the command say less, never refuse:
// `--local` is the one command that works when the api does not, and
// that is deliberate (ENG-141).
func TestHostRmLocalRunsWithNoSession(t *testing.T) {
	e, _, m := newD2Mac(t)
	var errOut strings.Builder
	e.ErrOut = &errOut
	root := m.mapped(macHostPaths.Root)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"mac-park3","user":"dev","uid":501}`), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"unauthorized"}`))
	}))
	defer srv.Close()
	e.Client = newClient(srv.URL+"/v1", staticToken("tok"))
	defer e.Client.HTTP.CloseIdleConnections()

	var asked string
	confirm := func(prompt string) (bool, error) { asked = prompt; return true, nil }
	if err := HostRmLocalCmd(context.Background(), e, false, confirm); err != nil {
		t.Fatalf("rm --local with no session must still run: %v", err)
	}
	if !strings.Contains(asked, "could not be read") {
		t.Errorf("the question claimed to know what it could not read:\n%s", asked)
	}
	if strings.Contains(errOut.String(), "account") {
		t.Errorf("it told the user about an account it could not read: %q", errOut.String())
	}
	if _, err := os.Stat(root); err == nil {
		t.Error("repose's directory is still there")
	}
}

// The machines' launchd plists are root's (mode 0700), so a listing of
// that directory as the user found nothing, and `repose host rm --local`
// left both VMs running, 9.7 GB, with their files deleted (review-mac
// 2026-12-06, ENG-407). The jobs come from launchd, in either domain, and
// none is left after the removal.
func TestHostRmLocalStopsEveryMachine(t *testing.T) {
	e, _, m := newD2Mac(t)
	var errOut strings.Builder
	e.ErrOut = &errOut
	if err := os.MkdirAll(m.mapped(macHostPaths.Root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"review-mac","user":"dev","uid":501}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// No plist the user can read: only launchd knows the jobs.
	m.jobs = map[string]bool{
		"gui/501/" + machost.GuestPrefix + "01a24b74": true,
		"system/" + machost.GuestPrefix + "01a24b99":  true,
	}
	if err := HostRmLocalCmd(context.Background(), e, true, nil); err != nil {
		t.Fatalf("rm --local: %v", err)
	}
	t.Logf("jobs left %v; said %q", m.jobs, errOut.String())
	if len(m.jobs) != 0 {
		t.Fatalf("machines still loaded after the removal: %v\nsudo: %v", m.jobs, m.sudo)
	}
	for _, j := range []string{"gui/501/" + machost.GuestPrefix + "01a24b74", "system/" + machost.GuestPrefix + "01a24b99"} {
		if !m.sudoed("/bin/launchctl kill SIGKILL " + j) {
			t.Errorf("%s was not killed: %v", j, m.sudo)
		}
	}
	if errOut.Len() == 0 {
		t.Error("the removal said nothing")
	}
}

// A job launchd will not let go of is said, never passed over in silence.
func TestHostRmLocalSaysAMachineStillRuns(t *testing.T) {
	e, _, m := newD2Mac(t)
	if err := os.MkdirAll(m.mapped(macHostPaths.Root), 0o755); err != nil {
		t.Fatal(err)
	}
	m.jobs = map[string]bool{"gui/501/" + machost.GuestPrefix + "stuck": true}
	sudo := macSudo
	macSudo = func(args ...string) error {
		if len(args) == 3 && args[1] == "bootout" && strings.HasSuffix(args[2], "stuck") {
			return errors.New("exit status 5")
		}
		return sudo(args...)
	}
	_ = os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"review-mac","uid":501}`), 0o644)
	err := HostRmLocalCmd(context.Background(), e, true, nil)
	if err == nil || !strings.Contains(err.Error(), "1 machine") {
		t.Fatalf("rm --local with a job that stays: %v", err)
	}
}

// On a Mac whose host the account no longer has (removed while offline),
// `repose host rm NAME` takes repose off the Mac: `host add` sends the
// user to it, and it answered "You have no host named review-mac" in a
// loop (review-mac 2026-12-06, ENG-406).
func TestHostRmOnAMacWhoseHostIsGoneRemovesIt(t *testing.T) {
	e, _, m := newD2Mac(t)
	var errOut strings.Builder
	e.ErrOut = &errOut
	if err := os.MkdirAll(m.mapped(macHostPaths.Root), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"review-mac","user":"dev","uid":501}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m.jobs = map[string]bool{"gui/501/" + machost.GuestPrefix + "01a24b74": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"h1","name":"review-mac","state":"retired","projects":0,"mem_bytes":0,"vcpus":0,"cores":0,"last_heartbeat_at":null,"registered_at":null,"created_at":"2026-12-06T00:00:00Z"}]`))
	}))
	defer srv.Close()
	e.Client = newClient(srv.URL+"/v1", staticToken("tok"))
	defer e.Client.HTTP.CloseIdleConnections()
	err := HostRmCmd(context.Background(), e, "review-mac", true, nil)
	t.Logf("host rm: %v; said %q", err, errOut.String())
	if err != nil {
		t.Fatalf("host rm of this Mac's gone host: %v", err)
	}
	if _, err := os.Stat(m.mapped(macHostPaths.Root)); err == nil {
		t.Error("repose is still on the Mac")
	}
	if len(m.jobs) != 0 {
		t.Errorf("machines still loaded: %v", m.jobs)
	}
}

// A Mac re-added after a removal that left machines running (an older
// CLI's `host rm --local`, ENG-407) has no repose on it, so every
// run.repose.guest@ job there is a leftover whose files are gone. hostd's
// Reconcile no longer stops guests on a state that lists none (the day-2
// review of I-2010), so `repose host add` stops them before it installs.
func TestHostAddStopsMachinesARemovalLeftRunning(t *testing.T) {
	e, errOut, m := newD2Mac(t)
	m.jobs = map[string]bool{"gui/" + strconv.Itoa(os.Getuid()) + "/" + machost.GuestPrefix + "01a24b74": true}
	if _, err := addOnD2Mac(t, e); err != nil {
		t.Fatalf("host add: %v\n%s", err, errOut)
	}
	if len(m.jobs) != 0 {
		t.Fatalf("leftover machines still loaded after host add: %v", m.jobs)
	}
}

// I-2773: Mac uninstall reports step-by-step progress (stopping hostd,
// stopping machines, removing machine disks, snapshots, base image, and
// repose files) instead of hanging silently on `rm -rf`.
func TestMacHostRemoveReportsProgress(t *testing.T) {
	e, _, m := newD2Mac(t)
	var errOut strings.Builder
	e.ErrOut = &errOut

	for _, dir := range []string{
		filepath.Join(macHostPaths.Guests(), "g1"),
		filepath.Join(macHostPaths.Guests(), "g2"),
		filepath.Join(macHostPaths.Snapshots(), "s1"),
		filepath.Join(macHostPaths.Snapshots(), "s2"),
		filepath.Join(macHostPaths.Snapshots(), "s3"),
		macHostPaths.Base(),
	} {
		if err := os.MkdirAll(m.mapped(dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(m.mapped(macHostPaths.Record()), []byte(`{"host":"mac-mini","user":"dev","uid":501}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m.jobs = map[string]bool{
		"gui/501/" + machost.GuestPrefix + "g1": true,
		"gui/501/" + machost.GuestPrefix + "g2": true,
	}

	if err := HostRmLocalCmd(context.Background(), e, true, nil); err != nil {
		t.Fatalf("rm --local: %v", err)
	}
	out := errOut.String()
	for _, want := range []string{
		"Stopping hostd",
		"Stopping 2 machines",
		"Removing 2 machine disks",
		"Removing 3 snapshots",
		"Removing Ubuntu base image",
		"Removing repose files",
		"Removed repose from this Mac.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("progress output missing %q:\n%s", want, out)
		}
	}
	for _, removed := range []string{
		"/bin/rm -rf " + filepath.Join(macHostPaths.Guests(), "g1"),
		"/bin/rm -rf " + filepath.Join(macHostPaths.Guests(), "g2"),
		"/bin/rm -rf " + filepath.Join(macHostPaths.Snapshots(), "s1"),
	} {
		if !m.sudoed(removed) {
			t.Errorf("expected per-entry removal %q in sudo calls: %v", removed, m.sudo)
		}
	}
}
