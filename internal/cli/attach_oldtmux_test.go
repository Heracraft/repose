//go:build !windows && !desktopd

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// tmux before 3.5 crashes when a grouped session is destroyed on detach,
// which is what every attach made (I-1067, I-1166): on an Ubuntu base
// with tmux 3.4 one detach could end every agent. The guest-side attach
// asks the guest's tmux its version and, before 3.5, attaches to the
// project's session itself (I-1794). A fake tmux prints its arguments,
// so the test sees which attach each version gets.
func TestAttachAvoidsTheDestroyedGroupBeforeTmux35(t *testing.T) {
	bin := t.TempDir()
	fake := "#!/bin/sh\ncase \"$1\" in -V) echo \"tmux $FAKE_TMUX_VERSION\" ;; has-session) exit 0 ;; *) echo \"$*\" ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version string
		group   bool
	}{
		{"3.4", false}, {"3.4a", false}, {"3.3a", false}, {"3.0", false}, {"2.9", false},
		{"3.5", true}, {"3.5a", true}, {"3.7c", true}, {"3.10", true}, {"next-3.6", true}, {"master", true},
	} {
		for _, window := range []string{"", "editor"} {
			script := "exec 0</dev/null; " + strings.Replace(attachCommand("p", "", window), "[ -t 0 ] ||", "true ||", 1)
			cmd := exec.Command("bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "FAKE_TMUX_VERSION="+tc.version, "HOME="+t.TempDir())
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("tmux %s window %q: %v\n%s", tc.version, window, err, out)
			}
			last := strings.TrimSpace(string(out))
			if i := strings.LastIndex(last, "\n"); i >= 0 {
				last = last[i+1:]
			}
			grouped := strings.HasPrefix(last, "new-session -t =p ") && strings.Contains(last, "destroy-unattached on")
			plain := strings.HasPrefix(last, "attach -t =p -c ") && !strings.Contains(last, "destroy-unattached")
			if tc.group && !grouped || !tc.group && !plain {
				t.Errorf("tmux %s window %q: ran %q, want grouped=%v", tc.version, window, last, tc.group)
			}
			if window != "" && !strings.Contains(last, "select-window -t =") {
				t.Errorf("tmux %s window %q: %q does not select the window", tc.version, window, last)
			}
		}
	}
}
