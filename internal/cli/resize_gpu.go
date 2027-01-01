//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

// resolveGPU resolves whether a new machine for slug opts into GPU passthrough
// with explicit precedence: CLI --gpu > [projects.NAME] gpu > repo-local
// repose.toml gpu > default_gpu (DECISIONS I-2808).
func (c Config) resolveGPU(slug string, flagGPU bool, cwd string) bool {
	if flagGPU {
		return true
	}
	if p, ok := c.Projects[slug]; ok && p.GPU != nil {
		return *p.GPU
	}
	if repoConfigGPU(cwd) {
		return true
	}
	return c.DefaultGPU
}

// repoConfigGPU reads optional gpu = true from a repo-local repose.toml in dir
// or its enclosing git root (DECISIONS I-2808). Absent or unreadable returns false.
func repoConfigGPU(dir string) bool {
	if dir == "" {
		return false
	}
	if root := gitRepoRoot(dir); root != "" {
		dir = root
	}
	b, err := os.ReadFile(filepath.Join(dir, "repose.toml"))
	if err != nil {
		return false
	}
	var rc struct {
		GPU bool `toml:"gpu"`
	}
	if _, err := toml.Decode(string(b), &rc); err != nil {
		return false
	}
	return rc.GPU
}

func gpuChangePrompt(slug string, enable bool) string {
	action := "Disabling GPU on"
	if enable {
		action = "Enabling GPU on"
	}
	return fmt.Sprintf("%s is running. %s %s stops it, which ends every process on it, agents included, then starts it again. Go ahead? [y/N] ", slug, action, slug)
}

// ResizeGPUCmd implements `repose resize --gpu` and `repose resize --no-gpu`
// (DECISIONS I-2808). The api changes a project's GPU flag only while it is
// stopped, so a running project is stopped without a snapshot, updated, and
// started again after a confirmation (confirm nil means --yes).
func ResizeGPUCmd(ctx context.Context, e *Env, projectArg string, enable bool, confirm func(prompt string) (bool, error)) error {
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	if err := refuseSelfTarget(e, []*Project{project}, "resize"); err != nil {
		return err
	}
	s := project.Slug
	if project.GPU == enable {
		if enable {
			_, _ = fmt.Fprintf(e.Out, "%s has GPU on.\n", s)
		} else {
			_, _ = fmt.Fprintf(e.Out, "%s has GPU off.\n", s)
		}
		return nil
	}
	if project.State == "stopping" {
		pr := e.newProgress()
		err := waitOutStop(ctx, e, project, pr)
		pr.Fail()
		if err != nil {
			return err
		}
	}
	switch project.State {
	case "stopped":
		if _, err := e.Client.PatchProject(ctx, project.ID, PatchProjectRequest{GPU: &enable}); err != nil {
			return err
		}
		if enable {
			_, _ = fmt.Fprintf(e.Out, "Turned GPU on for %s.\n", s)
		} else {
			_, _ = fmt.Fprintf(e.Out, "Turned GPU off for %s.\n", s)
		}
		return nil
	case "running":
	default:
		return exitf(ExitGuestNotRunning, "%s is %s; GPU changes require a running or stopped machine. `repose status %s` shows its state.", s, project.State, s)
	}
	if confirm != nil {
		kept := "off"
		if project.GPU {
			kept = "on"
		}
		if err := confirmOr(confirm, gpuChangePrompt(s, enable), fmt.Sprintf("Not changed. GPU on %s stays %s.", s, kept)); err != nil {
			return err
		}
	}
	pr := e.newProgress()
	defer pr.Fail()
	var opID string
	err = retryOnOpConflict(ctx, func() error {
		var err error
		opID, err = e.Client.StopProject(ctx, project.ID, false)
		return err
	})
	if err != nil {
		return err
	}
	closeMaster(ctx, e, s)
	pr.Phase("Stopping "+s, "")
	op, err := waitOpPhased(ctx, e, project, opID, pr, false)
	if err != nil {
		if interrupted(ctx, err) {
			return exitf(ExitInterrupted, "Interrupted. The stop of %s goes on, and GPU was not changed.", s)
		}
		return err
	}
	if op.State == "error" {
		pr.Fail()
		return e.opFailed("stop", s, op.Error, fmt.Sprintf("GPU was not changed. `repose status %s` shows its state.", s))
	}
	if _, perr := e.Client.PatchProject(ctx, project.ID, PatchProjectRequest{GPU: &enable}); perr != nil {
		// Refused (for example, not an owned macOS 27+ Apple Silicon host):
		// start the machine back up as it was rather than leave it stopped.
		pr.Phase("Starting "+s+" again", "")
		if err := ensureRunningFrom(ctx, e, project, pr, false); err != nil {
			pr.Fail()
			return fmt.Errorf("%w (and starting it again failed: %v; `repose start %s`)", perr, err, s)
		}
		pr.Fail()
		return perr
	}
	if err := ensureRunningFrom(ctx, e, project, pr, false); err != nil {
		if interrupted(ctx, err) {
			return exitf(ExitInterrupted, "Interrupted. GPU setting saved on %s; `repose start %s` starts it if it is stopped.", s, s)
		}
		return err
	}
	pr.Fail()
	if enable {
		_, _ = fmt.Fprintf(e.Out, "Turned GPU on for %s. Running again in %s.\n", s, fmtElapsed(pr.Total()))
	} else {
		_, _ = fmt.Fprintf(e.Out, "Turned GPU off for %s. Running again in %s.\n", s, fmtElapsed(pr.Total()))
	}
	return nil
}

// ResizeClassAndGPUCmd handles `repose resize --size SIZE --gpu|--no-gpu` in a
// single confirmation prompt and a single stop/patch/start cycle so a running
// machine is not restarted twice (DECISIONS I-2808).
func ResizeClassAndGPUCmd(ctx context.Context, e *Env, projectArg, class string, enableGPU bool, confirm func(prompt string) (bool, error)) error {
	if _, ok := classSpecs[class]; !ok {
		return exitf(ExitUsage, "--size must be %s, got %q.", classList(), class)
	}
	project, err := requireProject(ctx, e, projectArg)
	if err != nil {
		return err
	}
	if err := refuseSelfTarget(e, []*Project{project}, "resize"); err != nil {
		return err
	}
	if unsized(project) {
		sizeIgnored(e.ErrOut, project.Slug, project.HostName)
		return ResizeGPUCmd(ctx, e, projectArg, enableGPU, confirm)
	}
	wantClass := project.Class != class
	wantGPU := project.GPU != enableGPU
	if !wantClass && !wantGPU {
		gpuWord := "off"
		if enableGPU {
			gpuWord = "on"
		}
		_, _ = fmt.Fprintf(e.Out, "%s is already %s (%s) with GPU %s.\n", project.Slug, class, classSummary(class), gpuWord)
		return nil
	}
	if !wantClass {
		return ResizeGPUCmd(ctx, e, projectArg, enableGPU, confirm)
	}
	if !wantGPU {
		return ResizeClassCmd(ctx, e, projectArg, class, confirm)
	}
	s, from := project.Slug, project.Class
	if project.State == "stopping" {
		pr := e.newProgress()
		err := waitOutStop(ctx, e, project, pr)
		pr.Fail()
		if err != nil {
			return err
		}
	}
	patch := PatchProjectRequest{Class: &class, GPU: &enableGPU}
	gpuWord := "off"
	if enableGPU {
		gpuWord = "on"
	}
	switch project.State {
	case "stopped":
		if _, err := e.Client.PatchProject(ctx, project.ID, patch); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(e.Out, "Changed %s from %s to %s and turned GPU %s.\n", s, from, class, gpuWord)
		return nil
	case "running":
	default:
		return exitf(ExitGuestNotRunning, "%s is %s; size and GPU changes require a running or stopped machine. `repose status %s` shows its state.", s, project.State, s)
	}
	if classSpecs[class].MemGB > classSpecs[from].MemGB {
		if msg := planMemoryRefusal(ctx, e, planAsk{Class: class, Except: project.ID}); msg != "" {
			return exitf(ExitPaymentRequired, "%s", msg)
		}
	}
	if confirm != nil {
		prompt := fmt.Sprintf("%s is running. Changing it from %s to %s and turning GPU %s stops it, which ends every process on it, agents included, then starts it again. Go ahead? [y/N] ", s, from, class, gpuWord)
		if err := confirmOr(confirm, prompt, fmt.Sprintf("Not changed. %s stays %s.", s, from)); err != nil {
			return err
		}
	}
	pr := e.newProgress()
	defer pr.Fail()
	var opID string
	err = retryOnOpConflict(ctx, func() error {
		var err error
		opID, err = e.Client.StopProject(ctx, project.ID, false)
		return err
	})
	if err != nil {
		return err
	}
	closeMaster(ctx, e, s)
	pr.Phase("Stopping "+s, "")
	op, err := waitOpPhased(ctx, e, project, opID, pr, false)
	if err != nil {
		if interrupted(ctx, err) {
			return exitf(ExitInterrupted, "Interrupted. The stop of %s goes on, and nothing was changed.", s)
		}
		return err
	}
	if op.State == "error" {
		pr.Fail()
		return e.opFailed("stop", s, op.Error, fmt.Sprintf("Nothing was changed. `repose status %s` shows its state.", s))
	}
	if _, perr := e.Client.PatchProject(ctx, project.ID, patch); perr != nil {
		pr.Phase("Starting "+s+" again at "+from, "")
		if err := ensureRunningFrom(ctx, e, project, pr, false); err != nil {
			pr.Fail()
			return fmt.Errorf("%w (and starting it again failed: %v; `repose start %s`)", perr, err, s)
		}
		pr.Fail()
		return perr
	}
	if err := ensureRunningFrom(ctx, e, project, pr, false); err != nil {
		if interrupted(ctx, err) {
			return exitf(ExitInterrupted, "Interrupted. Changes saved on %s; `repose start %s` starts it if it is stopped.", s, s)
		}
		return err
	}
	pr.Fail()
	_, _ = fmt.Fprintf(e.Out, "Changed %s from %s to %s and turned GPU %s. Running again in %s.\n", s, from, class, gpuWord, fmtElapsed(pr.Total()))
	return nil
}
