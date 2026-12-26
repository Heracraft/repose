package relay

import (
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

type fakeFileInfo struct {
	name string
	mode fs.FileMode
	uid  uint32
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 1024 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid} }

func TestIsTrustedSystemAndWorkspaceExe(t *testing.T) {
	rootExec := fakeFileInfo{name: "repose-workspace", mode: 0o755, uid: 0}
	devExec := fakeFileInfo{name: "repose-workspace", mode: 0o755, uid: 1000}
	groupWritable := fakeFileInfo{name: "repose-workspace", mode: 0o775, uid: 0}
	worldWritable := fakeFileInfo{name: "repose-workspace", mode: 0o757, uid: 0}
	dirInfo := fakeFileInfo{name: "repose-workspace", mode: fs.ModeDir | 0o755, uid: 0}

	accepted := []string{
		"/usr/local/bin/repose-workspace",
		"/usr/bin/env",
		"/opt/repose/opencode/opencode",
		"/nix/store/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-repose/bin/repose-workspace",
		"/var/lib/repose/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace",
		"/var/lib/repose/services/.layer/versions/base-2026.12.21.1/usr/local/bin/repose-workspace",
		"/var/lib/repose/services/.layer/versions/2026.12.25.2/opt/repose/codex/codex",
		"/run/repose/ro/usr/local/bin/repose-workspace",
		"/run/repose/ro/opt/repose/opencode/opencode",
	}
	for _, p := range accepted {
		if !isTrustedSystemExe(p, rootExec) {
			t.Errorf("isTrustedSystemExe(%q, root 0755) = false, want true", p)
		}
		if !isTrustedWorkspaceExe(p, rootExec) {
			t.Errorf("isTrustedWorkspaceExe(%q, root 0755) = false, want true", p)
		}
	}

	rejectedPaths := []string{
		"",
		"usr/local/bin/repose-workspace",
		"/tmp/repose-workspace",
		"/home/dev/repose-workspace",
		"/var/lib/repose/services/.layer/edits/1766_usr_local_bin_repose-workspace",
		"/var/lib/repose/services/.layer/blobs/deadbeef",
		"/var/lib/repose/services/.layer/boot",
		"/var/lib/repose/services/.layer/current/usr/local/bin/repose-workspace",
		"/var/lib/repose/services/.layer/versions/2026.12.25.2/tmp/repose-workspace",
		"/var/lib/repose/services/.layer/versions/2026.12.25.2/etc/repose-workspace",
		"/var/lib/repose/services/.layer/versions/../edits/usr/local/bin/repose-workspace",
		"/var/lib/repose/services/.layer/versions//usr/local/bin/repose-workspace",
		"/var/lib/repose/services/.layer/versions/./usr/local/bin/repose-workspace",
		"/run/repose/rw/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace",
		"/run/repose/ro/tmp/repose-workspace",
		"/run/repose/ro2/usr/local/bin/repose-workspace",
		"/run/repose/ro/../tmp/repose-workspace",
		"/opt/repose/../tmp/repose-workspace",
	}
	for _, p := range rejectedPaths {
		if isTrustedSystemExe(p, rootExec) {
			t.Errorf("isTrustedSystemExe(%q, root 0755) = true, want false", p)
		}
		if isTrustedWorkspaceExe(p, rootExec) {
			t.Errorf("isTrustedWorkspaceExe(%q, root 0755) = true, want false", p)
		}
	}

	layerPath := "/var/lib/repose/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace"
	for _, tc := range []struct {
		name string
		fi   os.FileInfo
	}{
		{"dev-owned", devExec},
		{"group-writable", groupWritable},
		{"world-writable", worldWritable},
		{"directory", dirInfo},
	} {
		if isTrustedWorkspaceExe(layerPath, tc.fi) {
			t.Errorf("isTrustedWorkspaceExe(%q, %s) = true, want false", layerPath, tc.name)
		}
	}
}

func TestCleanWorkspaceExe(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"/usr/local/bin/repose-workspace", "/usr/local/bin/repose-workspace"},
		{"/usr/local/bin/repose-workspace (deleted)", "/usr/local/bin/repose-workspace"},
		{"/var/lib/repose/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace", "/var/lib/repose/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace"},
		{"/var/lib/repose/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace (deleted)", "/var/lib/repose/services/.layer/versions/2026.12.25.2/usr/local/bin/repose-workspace"},
		{"/usr/local/bin/repose-workspace (deleted) (deleted)", ""},
		{"/usr/bin/bash", ""},
		{"/usr/bin/bash (deleted)", ""},
		{"/usr/local/bin/repose-workspace-fake", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := cleanWorkspaceExe(tc.raw); got != tc.want {
			t.Errorf("cleanWorkspaceExe(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestVerifyWorkspaceCallerReasons(t *testing.T) {
	procDir := procTree(t, map[int]proc{
		300: {comm: "repose-workspace", ppid: 1},
		301: {comm: "bash", ppid: 1},
		302: {comm: "repose-workspace", ppid: 1},
		303: {comm: "repose-workspace", ppid: 1},
	})
	fakeWS := makeFakeBin(t, "repose-workspace")
	fakeBash := makeFakeBin(t, "bash")
	linkExe(t, procDir, 301, fakeBash)
	linkExe(t, procDir, 302, fakeWS) // dev-owned in /tmp -> untrusted_exe

	tmp := t.TempDir()
	cg := filepath.Join(tmp, "cgroup.procs")
	if err := os.WriteFile(cg, []byte("300\n301\n302\n303\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := New(Config{
		Source:               &fakeSource{},
		ProcRoot:             procDir,
		WorkspaceCgroupProcs: cg,
	})

	for _, tc := range []struct {
		name       string
		pid        int
		wantOK     bool
		wantReason string
	}{
		{"invalid pid", 1, false, "invalid_pid"},
		{"missing exe link", 300, false, "missing_exe"},
		{"wrong basename", 301, false, "wrong_basename"},
		{"dev-owned untrusted binary", 302, false, "untrusted_exe"},
	} {
		ok, reason := r.verifyWorkspaceCallerReason(tc.pid)
		if ok != tc.wantOK || reason != tc.wantReason {
			t.Errorf("%s: got (%v, %q), want (%v, %q)", tc.name, ok, reason, tc.wantOK, tc.wantReason)
		}
	}

	// If a real root-owned installed repose-workspace exists on this machine
	// (including via the core layer symlink), verify the full end-to-end path
	// including symlink resolution and cgroup check.
	if resolved, err := filepath.EvalSymlinks("/usr/local/bin/repose-workspace"); err == nil {
		if fi, statErr := os.Stat(resolved); statErr == nil && isTrustedWorkspaceExe(resolved, fi) {
			linkExe(t, procDir, 303, resolved)
			if ok, reason := r.verifyWorkspaceCallerReason(303); !ok {
				t.Fatalf("expected real installed binary %q to verify, got reason=%q", resolved, reason)
			}
			// Removing PID 303 from cgroup.procs must fail with cgroup_mismatch.
			if err := os.WriteFile(cg, []byte("999\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if ok, reason := r.verifyWorkspaceCallerReason(303); ok || reason != "cgroup_mismatch" {
				t.Fatalf("expected cgroup_mismatch for PID not in cgroup, got (%v, %q)", ok, reason)
			}
			// Missing cgroup file must fail with cgroup_missing.
			_ = os.Remove(cg)
			if ok, reason := r.verifyWorkspaceCallerReason(303); ok || reason != "cgroup_missing" {
				t.Fatalf("expected cgroup_missing, got (%v, %q)", ok, reason)
			}
			// Verify stat_failed when exe link points to nonexistent target.
			_ = os.Remove(filepath.Join(procDir, strconv.Itoa(303), "exe"))
			linkExe(t, procDir, 303, "/usr/local/bin/repose-workspace-does-not-exist")
			if ok, reason := r.verifyWorkspaceCallerReason(303); ok || reason != "wrong_basename" {
				t.Fatalf("expected wrong_basename, got (%v, %q)", ok, reason)
			}
		}
	}
}
