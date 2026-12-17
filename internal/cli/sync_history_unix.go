//go:build !windows && !desktopd

package cli

import (
	"os"
	"os/exec"
	"syscall"
)

// spawnHistoryUpload launches a detached `repose sync-history` child that
// survives execReplaceSSH and uploads the rest of a shallow checkout's
// history quietly in the background (DECISIONS I-2084).
func spawnHistoryUpload(e *Env, req historyUploadReq) {
	if e != nil && e.TargetFor != nil {
		return // test harness: never re-exec the test binary
	}
	if len(req.Target.Args) == 0 || req.RepoDir == "" || req.Checkout == "" || req.Head == "" {
		return
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	args := []string{"sync-history", "--repo", req.RepoDir, "--slug", req.Slug, "--checkout", req.Checkout, "--head", req.Head}
	if req.Branch != "" {
		args = append(args, "--branch", req.Branch)
	}
	if req.Track != "" {
		args = append(args, "--track", req.Track)
	}
	for _, a := range req.Target.Args {
		args = append(args, "--ssh-arg", a)
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err == nil && cmd.Process != nil {
		_ = cmd.Process.Release()
	}
}
