//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

func writeSelfProjectJSON(t *testing.T, home, projectID, slug string) {
	t.Helper()
	dir := filepath.Join(home, ".repose")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := map[string]string{}
	if projectID != "" {
		payload["project_id"] = projectID
	}
	if slug != "" {
		payload["slug"] = slug
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "project.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertSelfRefusal(t *testing.T, err error, action, slug string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected self-target refusal for %s %s, got nil", action, slug)
	}
	var ee *exitError
	if !errors.As(err, &ee) {
		t.Fatalf("expected *exitError, got %T: %v", err, err)
	}
	if ee.code != ExitUsage {
		t.Fatalf("exit code = %d, want %d (%v)", ee.code, ExitUsage, err)
	}
	want := "Cannot " + action + " " + slug + " from inside " + slug + ". Run this from your laptop or the dashboard."
	if ee.Error() != want {
		t.Fatalf("error = %q, want %q", ee.Error(), want)
	}
}

func TestSelfGuestIdentityAndMatching(t *testing.T) {
	if id, slug := selfGuestIdentity(""); id != "" || slug != "" {
		t.Fatalf("empty home: got (%q, %q)", id, slug)
	}
	home := t.TempDir()
	if id, slug := selfGuestIdentity(home); id != "" || slug != "" {
		t.Fatalf("missing file: got (%q, %q)", id, slug)
	}
	if err := os.MkdirAll(filepath.Join(home, ".repose"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".repose", "project.json"), []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if id, slug := selfGuestIdentity(home); id != "" || slug != "" {
		t.Fatalf("invalid json: got (%q, %q)", id, slug)
	}

	writeSelfProjectJSON(t, home, "pid-1", "self-app")
	id, slug := selfGuestIdentity(home)
	if id != "pid-1" || slug != "self-app" {
		t.Fatalf("got (%q, %q), want (pid-1, self-app)", id, slug)
	}
	if !isSelfGuest(id, slug, &Project{ID: "pid-1", Slug: "renamed"}) {
		t.Fatal("expected ID match to succeed even if slug differs")
	}
	if isSelfGuest(id, slug, &Project{ID: "pid-2", Slug: "self-app"}) {
		t.Fatal("expected different ID not to match by slug when selfID is known")
	}
	if isSelfGuest(id, slug, nil) {
		t.Fatal("expected nil project not to match")
	}

	// Fallback to slug when project_id is absent.
	writeSelfProjectJSON(t, home, "", "self-app")
	id, slug = selfGuestIdentity(home)
	if id != "" || slug != "self-app" {
		t.Fatalf("slug-only: got (%q, %q)", id, slug)
	}
	if !isSelfGuest(id, slug, &Project{ID: "pid-any", Slug: "self-app"}) {
		t.Fatal("expected slug fallback match when selfID is empty")
	}
	if isSelfGuest(id, slug, &Project{ID: "pid-any", Slug: "other"}) {
		t.Fatal("expected non-matching slug to return false")
	}
}

func TestSelfTargetRefusedAcrossResolutionModes(t *testing.T) {
	modes := []struct {
		name  string
		setup func(t *testing.T, e *Env, self *Project) string
	}{
		{
			name: "no-arg REPOSE_PROJECT",
			setup: func(t *testing.T, e *Env, self *Project) string {
				t.Setenv(envProject, self.Slug)
				return ""
			},
		},
		{
			name: "cwd resolution",
			setup: func(t *testing.T, e *Env, self *Project) string {
				t.Setenv(envProject, "")
				e.Cache.ByDir[e.Cwd] = self.ID
				return ""
			},
		},
		{
			name: "explicit slug",
			setup: func(t *testing.T, e *Env, self *Project) string {
				t.Setenv(envProject, "")
				return self.Slug
			},
		},
		{
			name: "explicit UUID",
			setup: func(t *testing.T, e *Env, self *Project) string {
				t.Setenv(envProject, "")
				return self.ID
			},
		},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			fake := fakeapi.New(fakeapi.Options{})
			defer fake.Close()
			ctx := context.Background()
			e := newLifecycleEnv(t, fake)
			e.HomeDir = t.TempDir()

			self := runningProject(t, fake, e, "self-box")
			other := runningProject(t, fake, e, "other-box")
			writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)

			if err := SnapshotsCreateCmd(ctx, e, self.ID); err != nil {
				t.Fatalf("create snapshot: %v", err)
			}
			snaps, err := e.Client.ListSnapshots(ctx, self.ID)
			if err != nil || len(snaps) == 0 {
				t.Fatalf("list snapshots: %v %v", snaps, err)
			}

			arg := tc.setup(t, e, self)

			// stop (even with --yes and non-TTY Confirm == nil)
			err = StopProjectsCmd(ctx, e, StopOptions{Projects: []string{arg}, Yes: true, Wait: true, Confirm: nil})
			assertSelfRefusal(t, err, "stop", self.Slug)
			if stateOf(t, e, self.ID) != "running" {
				t.Fatalf("self state after refused stop = %s", stateOf(t, e, self.ID))
			}

			// restart (even with --yes and non-TTY Confirm == nil)
			err = RestartCmd(ctx, e, RestartOptions{Project: arg, Yes: true, Confirm: nil})
			assertSelfRefusal(t, err, "restart", self.Slug)
			if stateOf(t, e, self.ID) != "running" {
				t.Fatalf("self state after refused restart = %s", stateOf(t, e, self.ID))
			}

			// rm (even with --yes and non-TTY Confirm == nil)
			err = DestroyProjectsCmd(ctx, e, []string{arg}, true, true, nil)
			assertSelfRefusal(t, err, "remove", self.Slug)
			if stateOf(t, e, self.ID) != "running" {
				t.Fatalf("self state after refused rm = %s", stateOf(t, e, self.ID))
			}

			// multi-target rm naming both other and self must refuse without destroying other
			if arg != "" {
				err = DestroyProjectsCmd(ctx, e, []string{other.Slug, arg}, true, true, nil)
				assertSelfRefusal(t, err, "remove", self.Slug)
				if stateOf(t, e, other.ID) != "running" {
					t.Fatalf("other state after refused multi-rm = %s", stateOf(t, e, other.ID))
				}
			}

			// resize --size (confirm == nil means --yes)
			origClass := self.Class
			targetClass := "large"
			if origClass == targetClass {
				targetClass = "small"
			}
			err = ResizeClassCmd(ctx, e, arg, targetClass, nil)
			assertSelfRefusal(t, err, "resize", self.Slug)
			got, err := e.Client.GetProject(ctx, self.ID)
			if err != nil || got.State != "running" || got.Class != origClass {
				t.Fatalf("self after refused resize --size: state=%s class=%s want=%s err=%v", got.State, got.Class, origClass, err)
			}

			// snapshots restore in-place (without --as)
			err = SnapshotsRestoreCmd(ctx, e, arg, snaps[0].ID, "", nil)
			assertSelfRefusal(t, err, "restore", self.Slug)

			// Online disk grow on self remains allowed.
			if err := ResizeCmd(ctx, e, arg, 80<<30); err != nil {
				t.Fatalf("online disk resize on self should succeed, got: %v", err)
			}

			// snapshots restore --as NEW into another project remains allowed.
			if err := SnapshotsRestoreCmd(ctx, e, arg, snaps[0].ID, "self-copy-"+strings.ReplaceAll(tc.name, " ", "-"), nil); err != nil {
				t.Fatalf("snapshots restore --as from self should succeed, got: %v", err)
			}
		})
	}
}

func TestTargetingOtherMachineFromInsideGuestSucceeds(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := newLifecycleEnv(t, fake)
	e.HomeDir = t.TempDir()

	self := runningProject(t, fake, e, "self-box")
	other := runningProject(t, fake, e, "other-box")
	writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)

	// resize --size on other succeeds
	if err := ResizeClassCmd(ctx, e, other.Slug, "small", nil); err != nil {
		t.Fatalf("ResizeClassCmd on other: %v", err)
	}
	got, err := e.Client.GetProject(ctx, other.ID)
	if err != nil || got.Class != "small" || got.State != "running" {
		t.Fatalf("other after resize: class=%s state=%s err=%v", got.Class, got.State, err)
	}

	// restart on other succeeds
	if err := RestartCmd(ctx, e, RestartOptions{Project: other.Slug, Yes: true}); err != nil {
		t.Fatalf("RestartCmd on other: %v", err)
	}
	if stateOf(t, e, other.ID) != "running" {
		t.Fatalf("other state after restart = %s", stateOf(t, e, other.ID))
	}

	// stop on other succeeds
	if err := StopProjectsCmd(ctx, e, StopOptions{Projects: []string{other.Slug}, Yes: true, Wait: true}); err != nil {
		t.Fatalf("StopProjectsCmd on other: %v", err)
	}
	if stateOf(t, e, other.ID) != "stopped" {
		t.Fatalf("other state after stop = %s", stateOf(t, e, other.ID))
	}

	// rm on other succeeds
	if err := DestroyProjectsCmd(ctx, e, []string{other.Slug}, true, true, nil); err != nil {
		t.Fatalf("DestroyProjectsCmd on other: %v", err)
	}
	if _, err := e.Client.GetProject(ctx, other.ID); err == nil {
		t.Fatal("expected other to be destroyed")
	}

	// self remained untouched throughout
	if stateOf(t, e, self.ID) != "running" {
		t.Fatalf("self state = %s, want running", stateOf(t, e, self.ID))
	}
}

func TestStopUnusedSkipsSelf(t *testing.T) {
	t.Run("stops other unused machines and skips self silently", func(t *testing.T) {
		fake := fakeapi.New(fakeapi.Options{})
		defer fake.Close()
		ctx := context.Background()
		e := newLifecycleEnv(t, fake)
		e.HomeDir = t.TempDir()
		var out, errBuf bytes.Buffer
		e.Out, e.ErrOut = &out, &errBuf

		self := runningProject(t, fake, e, "self-box")
		other := runningProject(t, fake, e, "other-box")
		writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)

		since := time.Now().Add(-30 * time.Hour)
		fake.SetIdle(self.ID, &since, 28)
		fake.SetIdle(other.ID, &since, 28)
		out.Reset()
		errBuf.Reset()

		if err := StopProjectsCmd(ctx, e, StopOptions{Idle: true, Snapshot: true, Yes: true, Wait: true}); err != nil {
			t.Fatalf("StopProjectsCmd --unused: %v", err)
		}
		if stateOf(t, e, self.ID) != "running" {
			t.Fatalf("self should remain running, got %s", stateOf(t, e, self.ID))
		}
		if stateOf(t, e, other.ID) != "stopped" {
			t.Fatalf("other should be stopped, got %s", stateOf(t, e, other.ID))
		}
		if strings.Contains(errBuf.String(), "Skipped") {
			t.Fatalf("expected no self-skip note when another unused machine was stopped, got %q", errBuf.String())
		}
	})

	t.Run("prints brief stderr note when self is the only unused machine", func(t *testing.T) {
		fake := fakeapi.New(fakeapi.Options{})
		defer fake.Close()
		ctx := context.Background()
		e := newLifecycleEnv(t, fake)
		e.HomeDir = t.TempDir()
		var out, errBuf bytes.Buffer
		e.Out, e.ErrOut = &out, &errBuf

		self := runningProject(t, fake, e, "self-box")
		writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)

		since := time.Now().Add(-30 * time.Hour)
		fake.SetIdle(self.ID, &since, 28)
		out.Reset()
		errBuf.Reset()

		if err := StopProjectsCmd(ctx, e, StopOptions{Idle: true, Snapshot: true, Yes: true, Wait: true}); err != nil {
			t.Fatalf("StopProjectsCmd --unused: %v", err)
		}
		if stateOf(t, e, self.ID) != "running" {
			t.Fatalf("self should remain running, got %s", stateOf(t, e, self.ID))
		}
		if out.String() != "No machine is unused.\n" {
			t.Fatalf("stdout = %q, want %q", out.String(), "No machine is unused.\n")
		}
		if !strings.Contains(errBuf.String(), "Skipped self-box") {
			t.Fatalf("stderr = %q, want note about skipping self-box", errBuf.String())
		}
	})
}

func TestPlanStopSkipsSelf(t *testing.T) {
	plan := "plus"
	me := &Me{}
	me.Billing.Plan = &plan
	me.Limits.MemoryGB = 16
	ps := []Project{
		{ID: "self-id", Slug: "self-box", State: "running", Class: "large"}, // 8 GB
		{ID: "other-id", Slug: "other-box", State: "running", Class: "small"}, // 4 GB
	}

	// Starting a large (8 GB): used=12 GB. Stopping other-box frees 4 GB -> 8+8<=16 fits without stopping self.
	got := slugsOf(machinesToStop(me, ps, "new", "large", "self-id", "self-box"))
	if strings.Join(got, " ") != "other-box" {
		t.Fatalf("machinesToStop(large) = %v, want [other-box]", got)
	}

	// Starting an xl (16 GB): even stopping other-box leaves self-box (8 GB) -> 8+16>16 -> nil (must NOT propose self).
	if got := machinesToStop(me, ps, "new", "xl", "self-id", "self-box"); got != nil {
		t.Fatalf("machinesToStop(xl) = %v, want nil when self cannot be stopped", slugsOf(got))
	}

	// End-to-end stopToFit on Solo (8 GB): self is running (8 GB), starting new (8 GB) must NOT prompt to stop self.
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	fake.SetBilling(fakeapi.BillingActive)
	fake.SetPlan("solo")
	ctx := context.Background()
	e := newLifecycleEnv(t, fake)
	e.HomeDir = t.TempDir()

	self := runningProject(t, fake, e, "self-box")
	writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)

	var prompts []string
	origW, origAsk := planWaitable, planStopAsk
	planWaitable = func(*Env) bool { return true }
	planStopAsk = func(_ context.Context, _ *Env, prompt string) (bool, bool, error) {
		prompts = append(prompts, prompt)
		return true, true, nil
	}
	t.Cleanup(func() { planWaitable, planStopAsk = origW, origAsk })

	limitErr := &APIError{
		Code:    "payment_required",
		Message: "Your Solo plan runs 8 GB at once and self-box is using it.",
		Detail:  map[string]any{"reason": "plan_limit", "projects": []any{"self-box"}},
	}
	res, err := swapOrStopToFit(ctx, e, limitErr, "other-box", "large", nil)
	if res.Stopped || len(res.SwapFreezeIDs) > 0 || err != nil {
		t.Fatalf("swapOrStopToFit = (%+v, %v), want empty/nil", res, err)
	}
	if len(prompts) != 0 {
		t.Fatalf("swapOrStopToFit prompted to stop self: %v", prompts)
	}
	if stateOf(t, e, self.ID) != "running" {
		t.Fatalf("self state = %s, want running", stateOf(t, e, self.ID))
	}

	// On Plus (16 GB): self (large, 8 GB) + other (large, 8 GB) running; starting new (large, 8 GB)
	// must propose stopping ONLY other (never self).
	fake.SetPlan("plus")
	other := runningProject(t, fake, e, "other-box")
	limitErrPlus := &APIError{
		Code:    "payment_required",
		Message: "Your Plus plan runs 16 GB at once and self-box and other-box are using it.",
		Detail:  map[string]any{"reason": "plan_limit", "projects": []any{"self-box", "other-box"}},
	}
	res, err = swapOrStopToFit(ctx, e, limitErrPlus, "third-box", "large", nil)
	if !res.Stopped || err != nil {
		t.Fatalf("swapOrStopToFit (plus) = (%+v, %v), want Stopped=true, nil", res, err)
	}
	if len(prompts) != 1 || prompts[0] != "Stop other-box to start third-box? [y/N] " {
		t.Fatalf("prompts = %q, want only other-box", prompts)
	}
	if stateOf(t, e, self.ID) != "running" || stateOf(t, e, other.ID) != "stopped" {
		t.Fatalf("states: self=%s other=%s", stateOf(t, e, self.ID), stateOf(t, e, other.ID))
	}
}

func TestPathsGuardPanicsOutsideTempDir(t *testing.T) {
	// A prefix sibling of a temp root, which a string-prefix check would
	// take for inside it. The guard counts everything under /tmp as temp
	// (isUnderTempDir), so when TMPDIR is itself under /tmp, as the full
	// suite sets it, TMPDIR's own sibling is inside and /tmp's is the one
	// outside.
	outside := filepath.Clean(os.TempDir()) + "2"
	if strings.HasPrefix(outside, "/tmp/") {
		outside = "/tmp2"
	}

	expectPanic := func(t *testing.T, name string, fn func()) {
		t.Helper()
		defer func() {
			r := recover()
			if r == nil {
				t.Fatalf("%s did not panic outside os.TempDir()", name)
			}
			msg, ok := r.(string)
			if !ok {
				t.Fatalf("%s panicked with non-string %T: %v", name, r, r)
			}
			for _, want := range []string{"HOME", "XDG_CONFIG_HOME", "t.TempDir()"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("%s panic message %q missing %q", name, msg, want)
				}
			}
		}()
		fn()
	}

	t.Run("configDir outside temp via XDG_CONFIG_HOME prefix sibling", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", outside)
		expectPanic(t, "configDir", func() { _, _ = configDir() })
	})

	t.Run("configDir outside temp via HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("HOME", outside)
		expectPanic(t, "configDir", func() { _, _ = configDir() })
	})

	t.Run("sshDir outside temp via HOME", func(t *testing.T) {
		t.Setenv("HOME", outside)
		expectPanic(t, "sshDir", func() { _, _ = sshDir() })
	})

	t.Run("userSSHConfig outside temp via HOME", func(t *testing.T) {
		t.Setenv("HOME", outside)
		expectPanic(t, "userSSHConfig", func() { _, _ = userSSHConfig() })
	})

	t.Run("paths inside t.TempDir succeed", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
		if _, err := configDir(); err != nil {
			t.Fatalf("configDir inside temp: %v", err)
		}
		if _, err := sshDir(); err != nil {
			t.Fatalf("sshDir inside temp: %v", err)
		}
		if _, err := userSSHConfig(); err != nil {
			t.Fatalf("userSSHConfig inside temp: %v", err)
		}
		if _, err := clipboardDir(); err != nil {
			t.Fatalf("clipboardDir inside temp: %v", err)
		}
		if _, err := uploadStageDir(); err != nil {
			t.Fatalf("uploadStageDir inside temp: %v", err)
		}
	})

	t.Run("clipboardDir and uploadStageDir panic outside temp via XDG_CACHE_HOME", func(t *testing.T) {
		t.Setenv("XDG_CACHE_HOME", outside)
		expectPanic(t, "clipboardDir", func() { _, _ = clipboardDir() })
		expectPanic(t, "uploadStageDir", func() { _, _ = uploadStageDir() })
	})

	t.Run("TMPDIR=/var/tmp with HOME under /tmp passes guardTestPath", func(t *testing.T) {
		tmpHome, err := os.MkdirTemp("/tmp", "repose-guard-tmp-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(tmpHome) })
		t.Setenv("TMPDIR", "/var/tmp")
		t.Setenv("HOME", tmpHome)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpHome, ".config"))
		t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpHome, ".cache"))
		if _, err := configDir(); err != nil {
			t.Fatalf("configDir under /tmp with TMPDIR=/var/tmp: %v", err)
		}
		if _, err := sshDir(); err != nil {
			t.Fatalf("sshDir under /tmp with TMPDIR=/var/tmp: %v", err)
		}
		if _, err := userSSHConfig(); err != nil {
			t.Fatalf("userSSHConfig under /tmp with TMPDIR=/var/tmp: %v", err)
		}
	})

	t.Run("symlinked temp ancestor passes guardTestPath", func(t *testing.T) {
		realBase := t.TempDir()
		linkParent := t.TempDir()
		link := filepath.Join(linkParent, "sym-home")
		if err := os.Symlink(realBase, link); err != nil {
			t.Fatal(err)
		}
		if !isUnderTempDir(filepath.Join(link, ".config", "repose")) {
			t.Fatalf("expected symlinked temp path %s to pass isUnderTempDir", link)
		}
	})
}

func TestEmptyHomeDirFallsBackToUserHomeDir(t *testing.T) {
	guestHome := t.TempDir()
	writeSelfProjectJSON(t, guestHome, "pid-self", "self-box")
	t.Setenv("HOME", guestHome)

	e := &Env{} // HomeDir intentionally empty
	err := refuseSelfTarget(e, []*Project{{ID: "pid-self", Slug: "self-box"}}, "stop")
	assertSelfRefusal(t, err, "stop", "self-box")

	// Different machine still allowed.
	if err := refuseSelfTarget(e, []*Project{{ID: "pid-other", Slug: "other-box"}}, "stop"); err != nil {
		t.Fatalf("expected other machine to pass with empty HomeDir fallback, got: %v", err)
	}
}

func TestNewResizeCmdCombinedDiskAndSizeRefusesSelfWithoutMutatingDisk(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := newLifecycleEnv(t, fake)
	e.HomeDir = t.TempDir()

	self := runningProject(t, fake, e, "self-box")
	writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)

	before, err := e.Client.GetProject(ctx, self.ID)
	if err != nil {
		t.Fatal(err)
	}

	g := &globalFlags{}
	cmd := newResizeCmd(func() (*Env, error) { return e, nil }, g)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{self.Slug, "80G", "--size", "xl", "-y"})
	err = cmd.ExecuteContext(ctx)
	assertSelfRefusal(t, err, "resize", self.Slug)

	after, err := e.Client.GetProject(ctx, self.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.VolumeBytes != before.VolumeBytes {
		t.Fatalf("VolumeBytes mutated from %d to %d despite self-target refusal", before.VolumeBytes, after.VolumeBytes)
	}
	if after.Class != before.Class || after.State != "running" {
		t.Fatalf("self mutated: class=%s (want %s) state=%s", after.Class, before.Class, after.State)
	}
}

func TestStartCmdSelfGuard(t *testing.T) {
	fake := fakeapi.New(fakeapi.Options{})
	defer fake.Close()
	ctx := context.Background()
	e := newLifecycleEnv(t, fake)
	e.HomeDir = t.TempDir()
	var out bytes.Buffer
	e.Out = &out

	self := runningProject(t, fake, e, "self-box")
	writeSelfProjectJSON(t, e.HomeDir, self.ID, self.Slug)
	out.Reset()

	// Healthy running self stays a harmless no-op.
	if err := StartCmd(ctx, e, self.Slug); err != nil {
		t.Fatalf("healthy StartCmd on self: %v", err)
	}
	if out.String() != "self-box is already running.\n" {
		t.Fatalf("healthy StartCmd output = %q, want already-running line", out.String())
	}

	// Transiently dead guestd_ok would hard-restart self -> must refuse with ExitUsage.
	since := time.Now().Add(-2 * time.Minute)
	fake.SetNotAnswering(self.ID, &since)
	err := StartCmd(ctx, e, self.Slug)
	assertSelfRefusal(t, err, "restart", self.Slug)
}
