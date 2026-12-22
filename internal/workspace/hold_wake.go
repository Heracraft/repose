package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// A thread that waits for a usage limit can outlive this process: the hosted
// daemon exits after 30 idle minutes, and the host pauses an idle machine.
// Both come back for a systemd user timer. The host reads the next one before
// it pauses a machine and wakes it a minute ahead (internal/hostd/guest,
// nextUserTimer), and the timer's request to the daemon's socket starts the
// daemon, which continues what is due. Persistent=true runs a time that passed
// while the machine was stopped at its next start.

const (
	holdWakeUnit  = "repose-workspace-continue"
	holdWakeRetry = 5 * time.Minute
)

// holdWaker keeps one systemd user timer at the time the next held thread
// goes on. The zero time means no timer.
type holdWaker struct {
	socket  string
	unitDir string
	run     func(ctx context.Context, args ...string) error // systemctl --user

	set   time.Time
	known bool      // the timer on disk is the one set says
	retry time.Time // after a failure, not before this
}

// newHoldWaker returns nil where there is no socket a timer can wake.
func newHoldWaker(home, socket string) *holdWaker {
	if home == "" || !filepath.IsAbs(socket) || strings.ContainsAny(socket, " %\"'\n") {
		return nil
	}
	return &holdWaker{
		socket:  socket,
		unitDir: filepath.Join(home, ".config", "systemd", "user"),
		run:     userSystemctl,
	}
}

func userSystemctl(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user", "--quiet"}, args...)...)
	cmd.Env = os.Environ()
	if os.Getenv("XDG_RUNTIME_DIR") == "" { // the daemon is a system unit
		cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR=/run/user/"+strconv.Itoa(os.Getuid()))
	}
	return cmd.Run()
}

// wakeAt sets the timer, or removes it for the zero time. Asking for the time
// it already has does nothing.
func (w *holdWaker) wakeAt(ctx context.Context, at time.Time) error {
	if w == nil || (w.known && w.set.Equal(at)) || time.Now().Before(w.retry) {
		return nil
	}
	w.known = false
	if err := w.write(ctx, at); err != nil {
		w.retry = time.Now().Add(holdWakeRetry)
		return err
	}
	w.set, w.known = at, true
	return nil
}

func (w *holdWaker) write(ctx context.Context, at time.Time) error {
	timer := filepath.Join(w.unitDir, holdWakeUnit+".timer")
	service := filepath.Join(w.unitDir, holdWakeUnit+".service")
	if at.IsZero() {
		if _, err := os.Lstat(timer); err == nil {
			_ = w.run(ctx, "disable", "--now", holdWakeUnit+".timer")
			if err := os.Remove(timer); err != nil {
				return err
			}
			_ = os.Remove(service)
			_ = w.run(ctx, "daemon-reload")
		}
		return nil
	}
	if err := os.MkdirAll(w.unitDir, 0o755); err != nil {
		return err
	}
	units := map[string]string{
		service: "[Unit]\nDescription=repose: continue threads that waited for a usage limit\n\n" +
			"[Service]\nType=oneshot\n" +
			"ExecStart=/usr/bin/curl -fsS -o /dev/null --retry 5 --retry-connrefused -m 60 --unix-socket " + w.socket + " http://localhost/api/v1/health\n",
		timer: "[Unit]\nDescription=repose: continue threads that waited for a usage limit\n\n" +
			"[Timer]\nOnCalendar=" + at.UTC().Format("2006-01-02 15:04:05") + " UTC\nAccuracySec=1s\nPersistent=true\n\n" +
			"[Install]\nWantedBy=timers.target\n",
	}
	for path, body := range units {
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
			return err
		}
		if err := os.Rename(tmp, path); err != nil {
			return err
		}
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", holdWakeUnit + ".timer"}, {"restart", holdWakeUnit + ".timer"}} {
		if err := w.run(ctx, args...); err != nil {
			return fmt.Errorf("systemctl %s: %w", args[0], err)
		}
	}
	return nil
}
