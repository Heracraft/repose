package launchd

import (
	"os"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// Root's own job is a system one that comes back when it fails, is left
// alone while it runs, and goes with its plist.
func TestDaemonJob(t *testing.T) {
	r := &shell.Fake{Scripts: []shell.Script{{Prefix: []string{"launchctl", "print"}, Err: &shell.ExitError{Argv: []string{"launchctl"}, Result: shell.Result{ExitCode: 113}}}}}
	d := &Daemon{R: r, Dir: t.TempDir()}
	const unit = "repose-base-1-aarch64.service"
	if err := d.Run(t.Context(), unit, []string{"Restart=on-failure"}, []string{"/x/server", "base-disk", "/x"}); err != nil {
		t.Fatal(err)
	}
	if c := r.CallsWithPrefix("launchctl", "bootstrap", "system"); len(c) != 1 {
		t.Fatalf("%v", r.Calls)
	}
	p, err := os.ReadFile(d.l().PlistPath(unit))
	if err != nil || !strings.Contains(string(p), "<key>SuccessfulExit</key><false/>") || strings.Contains(string(p), "UserName") {
		t.Fatalf("%v\n%s", err, p)
	}
	if err := d.Stop(t.Context(), unit); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.l().PlistPath(unit)); err == nil {
		t.Error("the plist is left")
	}
	d.R = &shell.Fake{Scripts: []shell.Script{{Prefix: []string{"launchctl", "print"}, Result: shell.Result{Stdout: []byte(printRunning)}}}}
	if on, err := d.IsActive(t.Context(), unit); err != nil || !on {
		t.Errorf("%v %v", on, err)
	}
	if err := d.Run(t.Context(), unit, nil, []string{"/x/server"}); err != nil || len(d.R.(*shell.Fake).CallsWithPrefix("launchctl", "bootstrap")) != 0 {
		t.Error("a running job was started again")
	}

	// Non-root lab mode runs in gui/<uid> when Domain is set.
	r2 := &shell.Fake{Scripts: []shell.Script{{Prefix: []string{"launchctl", "print"}, Err: &shell.ExitError{Argv: []string{"launchctl"}, Result: shell.Result{ExitCode: 113}}}}}
	d2 := &Daemon{R: r2, Dir: t.TempDir(), Domain: "gui/501"}
	if err := d2.Run(t.Context(), unit, nil, []string{"/x/server", "base-disk", "/x"}); err != nil {
		t.Fatal(err)
	}
	if c := r2.CallsWithPrefix("launchctl", "bootstrap", "gui/501"); len(c) != 1 {
		t.Fatalf("gui domain bootstrap: %v", r2.Calls)
	}
	if err := d2.Stop(t.Context(), unit); err != nil {
		t.Fatal(err)
	}
	if c := r2.CallsWithPrefix("launchctl", "bootout", "gui/501/"+Label(unit)); len(c) != 1 {
		t.Fatalf("gui domain bootout: %v", r2.Calls)
	}
}
