//go:build !desktopd

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

// refuseWithoutGit stops a command that reads the checkout it runs in
// when git is not installed (DECISIONS I-2074). Without it, every git
// call failed and the command said the checkout "isn't a git repository"
// or "has no git remote", which sent the user to the wrong fix. It acts
// only inside a checkout (a .git in the folder or above it) on a command
// that finds its project there: one whose PROJECT was left out, or run,
// sync and exec, which read the checkout whatever they are given.
func refuseWithoutGit(cmd *cobra.Command, args []string) error {
	if !strings.Contains(cmd.Use, "PROJECT") {
		return nil
	}
	switch cmd.CommandPath() {
	case "repose run", "repose sync", "repose exec":
	default:
		if len(args) > 0 {
			return nil
		}
	}
	if f := cmd.Flags().Lookup("project"); f != nil && f.Changed {
		return nil
	}
	if os.Getenv(envProject) != "" {
		return nil
	}
	if _, err := exec.LookPath("git"); err == nil {
		return nil
	}
	cwd, err := os.Getwd()
	if err != nil || !insideCheckout(cwd) {
		return nil
	}
	return exitf(ExitGeneric, "Git isn't installed, and repose reads this checkout with it. Install git, then run this again.")
}

// insideCheckout reports whether dir or a folder above it holds .git,
// read without git.
func insideCheckout(dir string) bool {
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return false
		}
		dir = up
	}
}
