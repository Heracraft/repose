// Package selftest is `hostd selftest`: what a hostd binary needs from the
// machine it is about to run on, checked by the updater before the binary
// replaces the running one (DECISIONS I-2063). A release that starts to
// need a program or a device adds it here, so a host without it refuses
// the update instead of losing its hostd.
package selftest

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
)

// Check is one requirement and what was found.
type Check struct {
	Name string
	Err  error
}

// Env is where the checks look; nil fields are the real ones.
type Env struct {
	GOOS     string
	ExeDir   string // the directory of the hostd being checked
	LookPath func(string) (string, error)
	Stat     func(string) (fs.FileInfo, error)
}

// linuxPrograms are what hostd runs on a Linux host, found on PATH.
var linuxPrograms = []string{
	"cloud-hypervisor", "virtiofsd", "systemctl", "systemd-run",
	"lvcreate", "lvs", "lvremove", "mkfs.ext4", "e2fsck", "dumpe2fs",
	"nft", "ip", "wg", "zstd",
}

// macBundle are what hostd runs on a Mac, beside it in the bundle's bin/.
var macBundle = []string{"repose-vm", "mke2fs", "e2fsck", "dumpe2fs", "debugfs", "zstd"}

// Run checks every requirement for e.GOOS.
func Run(e Env) []Check {
	look, stat := e.LookPath, e.Stat
	if look == nil {
		look = exec.LookPath
	}
	if stat == nil {
		stat = os.Stat
	}
	var out []Check
	switch e.GOOS {
	case "linux":
		st, err := stat("/dev/kvm")
		if err == nil && st.Mode()&fs.ModeCharDevice == 0 {
			err = fmt.Errorf("/dev/kvm is not a character device")
		}
		out = append(out, Check{Name: "/dev/kvm", Err: err})
		for _, p := range linuxPrograms {
			_, err := look(p)
			out = append(out, Check{Name: p, Err: err})
		}
	case "darwin":
		for _, p := range macBundle {
			st, err := stat(filepath.Join(e.ExeDir, p))
			if err == nil && (st.IsDir() || st.Mode().Perm()&0o111 == 0) {
				err = fmt.Errorf("%s is not an executable file", p)
			}
			out = append(out, Check{Name: p, Err: err})
		}
	default:
		out = append(out, Check{Name: "os", Err: fmt.Errorf("hostd does not run on %s", e.GOOS)})
	}
	return out
}

// Failed is the checks that did not pass.
func Failed(cs []Check) []Check {
	var f []Check
	for _, c := range cs {
		if c.Err != nil {
			f = append(f, c)
		}
	}
	return f
}
