//go:build !windows && !desktopd

package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// compileGuestGhosttyTerminfo compiles the checked-in Ubuntu guest terminfo
// source (images/guest/terminfo/ghostty.terminfo) into a temporary terminfo
// directory with tic -x, proving the file builds cleanly and works with
// ncurses tools and tmux (DECISIONS I-2102).
func compileGuestGhosttyTerminfo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("tic"); err != nil {
		t.Skip("tic not installed")
	}
	if _, err := exec.LookPath("infocmp"); err != nil {
		t.Skip("infocmp not installed")
	}
	src := filepath.Join("..", "..", "images", "guest", "terminfo", "ghostty.terminfo")
	outDir := t.TempDir()
	cmd := exec.Command("tic", "-x", "-o", outDir, src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tic -x %s: %v\n%s", src, err, out)
	} else if strings.TrimSpace(string(out)) != "" {
		t.Errorf("tic -x printed unexpected warning:\n%s", out)
	}
	return outDir
}

func TestGhosttyTerminfoCompilesAndWorks(t *testing.T) {
	tiDir := compileGuestGhosttyTerminfo(t)

	for _, name := range []string{"xterm-ghostty", "ghostty"} {
		cmd := exec.Command("infocmp", name)
		cmd.Env = append(os.Environ(), "TERMINFO="+tiDir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("infocmp %s: %v\n%s", name, err, out)
		}
		if !strings.Contains(string(out), "xterm-ghostty|ghostty|") {
			t.Errorf("infocmp %s missing alias header:\n%s", name, out)
		}
	}

	if _, err := exec.LookPath("tput"); err == nil {
		cmd := exec.Command("tput", "colors")
		cmd.Env = append(os.Environ(), "TERM=xterm-ghostty", "TERMINFO="+tiDir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tput colors: %v\n%s", err, out)
		}
		if strings.TrimSpace(string(out)) != "256" {
			t.Errorf("tput colors = %q, want 256", strings.TrimSpace(string(out)))
		}
	}

	if _, err := exec.LookPath("clear"); err == nil {
		cmd := exec.Command("clear")
		cmd.Env = append(os.Environ(), "TERM=xterm-ghostty", "TERMINFO="+tiDir)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("clear: %v\n%s", err, out)
		}
	}
}

// TestAttachTermFallbackAndPreservation verifies that every interactive
// guest-side CLI script falls back to xterm-256color when the guest lacks
// terminfo for $TERM (existing Ubuntu bases before I-2102), keeps native
// $TERM when the guest has it (new Ubuntu base and NixOS), keeps
// COLORTERM=truecolor for RGB terminals, and leaves TERM=dumb, unset TERM,
// and non-TTY `repose exec` untouched.
func TestAttachTermFallbackAndPreservation(t *testing.T) {
	if _, err := exec.LookPath("infocmp"); err != nil {
		t.Skip("infocmp not installed")
	}
	tiDir := compileGuestGhosttyTerminfo(t)
	emptyTI := t.TempDir()

	// Stub binaries that print TERM and COLORTERM so we observe the exact
	// environment reaching tmux, herdr, login shells, and exec -t commands.
	bin := t.TempDir()
	printEnv := "#!/bin/sh\necho \"TERM=${TERM-} COLORTERM=${COLORTERM-}\"\n"
	fakeTmux := "#!/bin/sh\ncase \"$1\" in -V) echo 'tmux 3.7c' ;; has-session) exit 0 ;; *) echo \"TERM=${TERM-} COLORTERM=${COLORTERM-}\" ;; esac\n"
	for name, body := range map[string]string{
		"tmux":        fakeTmux,
		"herdr":       printEnv,
		"fake-shell":  printEnv,
		"fake-target": printEnv,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Build a PATH with our stubs plus a stub infocmp that fails for
	// xterm-ghostty and xterm-kitty (simulating an old guest regardless of
	// what the test host's /usr/share/terminfo happens to ship).
	oldGuestBin := t.TempDir()
	for _, name := range []string{"tmux", "herdr", "fake-shell", "fake-target"} {
		if err := os.Symlink(filepath.Join(bin, name), filepath.Join(oldGuestBin, name)); err != nil {
			t.Fatal(err)
		}
	}
	fakeInfocmp := "#!/bin/sh\ncase \"$1\" in xterm-ghostty|ghostty|xterm-kitty|xterm-unknown-test) exit 1 ;; *) exit 0 ;; esac\n"
	if err := os.WriteFile(filepath.Join(oldGuestBin, "infocmp"), []byte(fakeInfocmp), 0o755); err != nil {
		t.Fatal(err)
	}

	// Also build an infocmp-less PATH to ensure missing infocmp does not
	// clobber TERM.
	noInfocmpBin := t.TempDir()
	for _, name := range []string{"tmux", "herdr", "fake-shell", "fake-target"} {
		if err := os.Symlink(filepath.Join(bin, name), filepath.Join(noInfocmpBin, name)); err != nil {
			t.Fatal(err)
		}
	}

	home := t.TempDir()
	targetPath := filepath.Join(bin, "fake-target")
	scripts := []struct {
		name   string
		script string
	}{
		{"attachCommand", "exec 0</dev/null; " + strings.Replace(attachCommand("p", "", ""), "[ -t 0 ] ||", "true ||", 1)},
		{"attachNamedCommand", "exec 0</dev/null; " + strings.Replace(attachNamedCommand("p", "", "agent"), "[ -t 0 ] ||", "true ||", 1)},
		{"herdrAttachCommand", herdrAttachCommand},
		{"sshShellScript", sshShellScript("p", "")},
		{"execRemoteScript-tty", execRemoteScript("p", "", "", []string{targetPath}, true)},
	}

	run := func(t *testing.T, script, termVal, colorterm, terminfo, pathVal string) string {
		t.Helper()
		colour := ""
		if strings.Contains(script, "tmux") {
			colour = attachColour(colorterm, termVal)
		}
		cmd := exec.Command("bash", "-c", colour+script)
		env := []string{
			"PATH=" + pathVal,
			"HOME=" + home,
			"REPOSE=1", // prevent /etc/profile.d/repose.sh from replacing test PATH
			"SHELL=" + filepath.Join(bin, "fake-shell"),
			"COLORTERM=truecolor", // matches guest PAM /etc/environment
		}
		if termVal != "<unset>" {
			env = append(env, "TERM="+termVal)
		}
		if terminfo != "" {
			env = append(env, "TERMINFO="+terminfo)
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("bash failed: %v\n%s", err, out)
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		return lines[len(lines)-1]
	}

	fullPath := bin + ":" + os.Getenv("PATH")
	oldPath := oldGuestBin + ":" + os.Getenv("PATH")

	for _, sc := range scripts {
		t.Run(sc.name, func(t *testing.T) {
			// Old guest lacks xterm-ghostty: falls back to xterm-256color, keeps truecolor.
			got := run(t, sc.script, "xterm-ghostty", "truecolor", emptyTI, oldPath)
			if got != "TERM=xterm-256color COLORTERM=truecolor" {
				t.Errorf("missing terminfo (ghostty + truecolor): got %q, want xterm-256color + truecolor", got)
			}

			// Old guest lacks xterm-ghostty AND laptop stripped COLORTERM: still keeps truecolor.
			got = run(t, sc.script, "xterm-ghostty", "", emptyTI, oldPath)
			if got != "TERM=xterm-256color COLORTERM=truecolor" {
				t.Errorf("missing terminfo (ghostty, no COLORTERM): got %q, want xterm-256color + truecolor", got)
			}

			// Old guest lacks xterm-kitty: falls back cleanly too.
			got = run(t, sc.script, "xterm-kitty", "truecolor", emptyTI, oldPath)
			if got != "TERM=xterm-256color COLORTERM=truecolor" {
				t.Errorf("missing terminfo (kitty): got %q, want xterm-256color + truecolor", got)
			}

			// Unknown future terminal falls back cleanly even against real infocmp.
			got = run(t, sc.script, "xterm-unknown-test", "truecolor", emptyTI, fullPath)
			if got != "TERM=xterm-256color COLORTERM=truecolor" {
				t.Errorf("unknown terminal (real infocmp): got %q, want xterm-256color + truecolor", got)
			}

			// New guest HAS compiled ghostty terminfo: preserves native xterm-ghostty untouched!
			got = run(t, sc.script, "xterm-ghostty", "truecolor", tiDir, fullPath)
			if got != "TERM=xterm-ghostty COLORTERM=truecolor" {
				t.Errorf("present terminfo (ghostty): got %q, want native xterm-ghostty + truecolor", got)
			}

			// TERM=dumb stays dumb even when infocmp would miss.
			got = run(t, sc.script, "dumb", "", emptyTI, oldPath)
			if !strings.HasPrefix(got, "TERM=dumb ") {
				t.Errorf("TERM=dumb changed: got %q", got)
			}

			// Unset TERM stays unset.
			got = run(t, sc.script, "<unset>", "", emptyTI, oldPath)
			if !strings.HasPrefix(got, "TERM= ") {
				t.Errorf("unset TERM changed: got %q", got)
			}

			// Missing infocmp leaves TERM untouched rather than guessing.
			got = run(t, sc.script, "xterm-ghostty", "truecolor", emptyTI, noInfocmpBin)
			if got != "TERM=xterm-ghostty COLORTERM=truecolor" {
				t.Errorf("no infocmp: got %q, want untouched xterm-ghostty", got)
			}
		})
	}

	// Non-TTY `repose exec` must not pay an infocmp fork.
	if s := execRemoteScript("p", "", "", []string{"ls"}, false); strings.Contains(s, "infocmp") {
		t.Errorf("non-TTY execRemoteScript unexpectedly contains infocmp:\n%s", s)
	}
}

// TestAttachGhosttyRealTmux exercises the real attachCommand against a real
// tmux 3.5+ server inside a PTY (`script -qfc`), both when the guest lacks
// xterm-ghostty terminfo (fallback to xterm-256color succeeds instead of
// failing with "missing or unsuitable terminal: xterm-ghostty") and when
// the guest has the compiled ghostty.terminfo (preserves native
// xterm-ghostty with RGB).
func TestAttachGhosttyRealTmux(t *testing.T) {
	requireAttachTmux(t)
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("script not installed")
	}
	tiDir := compileGuestGhosttyTerminfo(t)

	for _, tc := range []struct {
		name         string
		hasGhosttyTI bool
		wantTerm     string
	}{
		{"old guest without ghostty terminfo falls back", false, "xterm-256color"},
		{"new guest with ghostty terminfo stays native", true, "xterm-ghostty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "tmux.sock")
			conf := filepath.Join("..", "..", "images", "guest", "rootfs", "etc", "tmux.conf")
			home := t.TempDir()
			if err := os.MkdirAll(filepath.Join(home, "p"), 0o755); err != nil {
				t.Fatal(err)
			}

			start := exec.Command("tmux", "-S", sock, "-f", conf, "new-session", "-d", "-s", "p", "-n", "shell")
			start.Env = append(os.Environ(), "HOME="+home, "TERM=xterm-256color", "COLORTERM=truecolor")
			if out, err := start.CombinedOutput(); err != nil {
				t.Fatalf("start tmux: %v\n%s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command("tmux", "-S", sock, "kill-server").Run() })

			wrapBin := t.TempDir()
			tmuxBin := mustLookPath(t, "tmux")
			wrapper := "#!/bin/sh\nexec " + shQuote(tmuxBin) + " -S " + shQuote(sock) + " \"$@\"\n"
			if err := os.WriteFile(filepath.Join(wrapBin, "tmux"), []byte(wrapper), 0o755); err != nil {
				t.Fatal(err)
			}

			// In the "old guest" case, block xterm-ghostty lookup in infocmp so
			// the test works deterministically even on a host that installs
			// xterm-ghostty in /usr/share/terminfo later.
			if !tc.hasGhosttyTI {
				infocmpBin := mustLookPath(t, "infocmp")
				icWrap := "#!/bin/sh\ncase \"$1\" in xterm-ghostty|ghostty) exit 1 ;; *) exec " + shQuote(infocmpBin) + " \"$@\" ;; esac\n"
				if err := os.WriteFile(filepath.Join(wrapBin, "infocmp"), []byte(icWrap), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			attach := attachColour("truecolor", "xterm-ghostty") + attachCommand("p", "", "")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "script", "-qefc", attach, "/dev/null")
			env := []string{
				"PATH=" + wrapBin + ":" + os.Getenv("PATH"),
				"HOME=" + home,
				"TERM=xterm-ghostty",
				"COLORTERM=truecolor",
			}
			if tc.hasGhosttyTI {
				env = append(env, "TERMINFO="+tiDir)
			}
			cmd.Env = env

			// Observe the attached client from outside and detach it once seen.
			gotCh := make(chan string, 1)
			go func() {
				deadline := time.Now().Add(8 * time.Second)
				for time.Now().Before(deadline) {
					out, err := exec.Command("tmux", "-S", sock, "list-clients", "-F", "#{client_name}\t#{client_termname} #{client_termfeatures}").Output()
					if err == nil && strings.TrimSpace(string(out)) != "" {
						line := strings.TrimSpace(string(out))
						cname, info, _ := strings.Cut(line, "\t")
						gotCh <- info
						_ = exec.Command("tmux", "-S", sock, "detach-client", "-t", cname).Run()
						return
					}
					time.Sleep(50 * time.Millisecond)
				}
				gotCh <- ""
			}()

			out, err := cmd.CombinedOutput()
			got := <-gotCh
			if err != nil {
				t.Fatalf("script attach failed: %v\nclient=%q\n%s", err, got, out)
			}
			if strings.Contains(string(out), "missing or unsuitable terminal") {
				t.Fatalf("tmux refused terminal:\n%s", out)
			}
			if !strings.HasPrefix(got, tc.wantTerm+" ") {
				t.Errorf("client term = %q, want prefix %q", got, tc.wantTerm+" ")
			}
			if !strings.Contains(got, "RGB") {
				t.Errorf("client features missing RGB: %q", got)
			}
		})
	}
}

func mustLookPath(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("lookpath %s: %v", name, err)
	}
	return p
}

// TestReattachExtendedKeyCtrlCAndCtrlDStops verifies that CSI u and
// modifyOtherKeys Ctrl-C / Ctrl-D (sent by Ghostty/kitty when a dropped SSH
// session leaves extended-keys active) stop reconnection cleanly.
func TestReattachExtendedKeyCtrlCAndCtrlDStops(t *testing.T) {
	for _, seq := range []string{
		"\x03",
		"\x04",
		"\x1b[99;5u",
		"\x1b[99;5:1u",
		"\x1b[27;5;99~",
		"\x1b[100;5u",
		"\x1b[100;5:1u",
		"\x1b[27;5;100~",
	} {
		t.Run("stops", func(t *testing.T) {
			p := &fakeProbe{}
			for i := 0; i < 1000; i++ {
				p.errs = append(p.errs, dropped("connection refused"))
			}
			in := make(chan []byte, 2)
			in <- []byte("\x1b[97;5u") // unrelated Ctrl-A CSI u must not stop
			in <- []byte(seq)
			out := &syncBuffer{}
			if testReattacher(p, nil).again(context.Background(), out, in, time.Hour, false) {
				t.Fatalf("reattached after %q", seq)
			}
			if !strings.Contains(out.String(), "stopped reconnecting") {
				t.Errorf("seq %q: said %q, want stopped reconnecting", seq, out.String())
			}
		})
	}
}
