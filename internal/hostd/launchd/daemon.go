package launchd

import (
	"bytes"
	"context"
	"os"

	"github.com/heracraft/repose/internal/hostd/shell"
)

// Daemon runs hostd's own helper jobs beside it: started again when they fail,
// done when they end well, and not touched by a restart of hostd
// (basedisk's server, DECISIONS I-2678). The jobs of machines are Launchd's.
type Daemon struct {
	R shell.Runner
	// Dir holds the plists and the logs, under hostd's own 0700 directory.
	Dir string
	// Domain is the launchd domain (SystemDomain when empty; a non-root lab
	// hostd sets gui/<uid>).
	Domain string
}

func (d *Daemon) l() *Launchd { return &Launchd{R: d.R, Dir: d.Dir} }

func (d *Daemon) domain() string {
	if d.Domain != "" {
		return d.Domain
	}
	return SystemDomain
}

func (d *Daemon) target(unit string) string { return d.domain() + "/" + Label(unit) }

// Run implements basedisk.Units; the properties are systemd's and say what
// this does anyway.
func (d *Daemon) Run(ctx context.Context, unit string, _ []string, argv []string) error {
	target := d.target(unit)
	j, err := d.l().printTarget(ctx, target)
	if err != nil || j.running {
		return err
	}
	if j.loaded {
		if _, err := d.R.Run(ctx, "launchctl", "bootout", target); err != nil && !notFound(err) {
			return err
		}
	}
	if err := os.MkdirAll(d.Dir, 0o700); err != nil {
		return err
	}
	p := bytes.Replace(Plist(Label(unit), "", argv, d.l().LogPath(unit), 10),
		[]byte("<key>KeepAlive</key><false/>"), []byte("<key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>\n<key>ThrottleInterval</key><integer>1</integer>"), 1)
	if err := os.WriteFile(d.l().PlistPath(unit), p, 0o600); err != nil {
		return err
	}
	_, err = d.R.Run(ctx, "launchctl", "bootstrap", d.domain(), d.l().PlistPath(unit))
	return err
}

// IsActive implements basedisk.Units.
func (d *Daemon) IsActive(ctx context.Context, unit string) (bool, error) {
	j, err := d.l().printTarget(ctx, d.target(unit))
	return j.running, err
}

// Stop implements basedisk.Units.
func (d *Daemon) Stop(ctx context.Context, unit string) error {
	_, err := d.R.Run(ctx, "launchctl", "bootout", d.target(unit))
	if err != nil && !notFound(err) {
		return err
	}
	_ = os.Remove(d.l().PlistPath(unit)) // written anew by the next Run
	return nil
}

// Kill implements basedisk.Units; launchd starts the job again.
func (d *Daemon) Kill(ctx context.Context, unit string) error {
	if _, err := d.R.Run(ctx, "launchctl", "kill", "SIGKILL", d.target(unit)); err != nil && !notFound(err) {
		return err
	}
	return nil
}
