package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

// Where ssh keeps each project's multiplexing socket (I-149, I-2042).
// `~/.ssh/repose/cm-%C` is 73 characters past the home folder once ssh
// adds the ".XXXXXXXXXXXXXXXX" it binds first, and a socket path holds
// 103 characters on macOS and 107 on Linux: a home folder over 30
// characters on a Mac, or 34 on Linux, made the first `repose run`
// create the machine and then fail to connect (review 2026-12-06). The
// plan keeps cm-%C where it fits, a 15-character name in its place
// where that fits, the same name in a short private directory of the
// user's own past that, and no multiplexing when nothing fits: slower,
// never broken.
type controlPlan struct {
	// dir is the socket directory, absolute; "" is ~/.ssh/repose as
	// the config spells the home folder.
	dir string
	// short names each socket cm- and 12 hex of the project's id in
	// place of ssh's 40-hex %C.
	short bool
	// off is no ControlMaster lines at all.
	off bool
}

const (
	// controlTempSuffix is the ".XXXXXXXXXXXXXXXX" ssh binds before it
	// renames the socket into place.
	controlTempSuffix = 17
	controlLongName   = len("cm-") + 40
	controlShortName  = len("cm-") + 12
)

// sunPathMax is the longest socket path the system binds, its NUL left
// out: 104 bytes on macOS and the BSDs, 108 on Linux.
func sunPathMax() int {
	switch goos() {
	case "linux":
		return 107
	}
	return 103
}

// planControlPath is the plan for a home folder at home.
func planControlPath(home string) controlPlan {
	fits := func(dir string, name int) bool { return len(dir)+1+name+controlTempSuffix <= sunPathMax() }
	sd := filepath.Join(home, ".ssh", "repose")
	switch {
	case home == "" || fits(sd, controlLongName):
		return controlPlan{}
	case fits(sd, controlShortName):
		return controlPlan{short: true}
	}
	if d := shortSocketDir(); d != "" && fits(d, controlShortName) {
		return controlPlan{dir: d, short: true}
	}
	return controlPlan{off: true}
}

// shortSocketDir is a directory only this user can write, shorter than
// most home folders: $XDG_RUNTIME_DIR on Linux (/run/user/UID), and the
// per-user $TMPDIR on macOS (/var/folders/../T). "" when there is none
// such: a socket in a directory another user can write lets them stand
// in for the master.
func shortSocketDir() string {
	v := os.Getenv("XDG_RUNTIME_DIR")
	if goos() == "darwin" {
		v = os.Getenv("TMPDIR")
	}
	v = strings.TrimRight(v, "/")
	if v == "" || !filepath.IsAbs(v) || strings.ContainsAny(v, " \t\"") || !privateDir(v) {
		return ""
	}
	return v
}

// controlPathLine is the ControlPath value for p under prefix, the
// config's spelling of the home folder.
func (c controlPlan) controlPathLine(prefix string, p Project) string {
	name := "cm-%C"
	if c.short {
		name = shortControlName(p)
	}
	if c.dir == "" {
		return sshPath(prefix, ".ssh/repose/"+name)
	}
	return c.dir + "/" + name
}

// shortControlName is cm- and 12 hex of a hash of the project's id: a
// project restored under the same slug has a new id, so it never meets
// the old guest's master (I-188).
func shortControlName(p Project) string {
	key := p.ID
	if key == "" {
		key = p.Slug
	}
	sum := sha256.Sum256([]byte(key))
	return "cm-" + hex.EncodeToString(sum[:6])
}

// controlDirs are the directories a socket of this plan can be in, for
// stopMasters' look for one.
func controlDirs(sd string) []string {
	home, _ := os.UserHomeDir()
	if c := planControlPath(home); c.dir != "" {
		return []string{sd, c.dir}
	}
	return []string{sd}
}
