package project

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/checkoutname"
	cn "github.com/heracraft/repose/internal/connectors"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// The clone of a machine made from a GitHub repository (DECISIONS
// I-1968). project.json's `clone` names it (owner/repo); a machine with
// no checkout clones it at its start, over HTTPS with the credential the
// machine has: the App's automatic grant (I-1910), a gh login a laptop
// copied, or none for a public repository. In App mode the grant reaches
// the machine only after the start's op ends, so the first try usually
// meets no credential: the clone runs beside the start and tries again
// as each connector set arrives, and on a timer, for CloneWait. The
// clone lands in CloneTmp and is moved into place whole, so a clone cut
// short is never mistaken for a checkout. ~/.repose/clone.json says what
// became of it; the CLI waits on it. A clone that is done is never made
// again, even when the user removes the checkout.

const (
	// CloneWait is how long the clone keeps trying for a credential or
	// for GitHub to answer, from its first try at this start. In App mode
	// it covers the create op's end, the automatic grant's mint and the
	// connector push to the guest, which are seconds apart in the api's
	// tests; nothing on a host has measured it.
	CloneWait = 3 * time.Minute
	// CloneTimeout bounds one `git clone`: a repository that takes longer
	// on this machine's line is stopped and reported.
	CloneTimeout = time.Hour
	// CloneInline is how long Setup waits for the first try before it
	// starts the session, so a clone that can finish at once is the
	// checkout the session and its agents open in. It bounds that wait
	// alone, not the clone, and comes out of hostd's 3-minute
	// SetupProject deadline (vsockclient.SetupTimeout), whose other
	// steps (the env file, the session unit) take well under a second on
	// an erofs guest. Not measured against real clones: a larger value
	// only delays the start of a machine whose clone is big.
	CloneInline = 15 * time.Second
)

// Clone states and codes in clone.json (docs/interfaces/guest-conventions.md).
const (
	CloneCloning = "cloning"
	CloneDone    = "done"
	CloneFailed  = "failed"

	CloneCodeAuth     = "auth"
	CloneCodeNotFound = "not_found"
	CloneCodeDiskFull = "disk_full"
	CloneCodeNetwork  = "network"
	CloneCodeTimeout  = "timeout"
	CloneCodeExists   = "exists"
	CloneCodeFailed   = "failed"
)

// CloneStatus is clone.json.
type CloneStatus struct {
	Repo     string    `json:"repo"`
	State    string    `json:"state"`
	Code     string    `json:"code,omitempty"`
	Message  string    `json:"message,omitempty"`
	Checkout string    `json:"checkout,omitempty"`
	Attempts int       `json:"attempts"`
	Started  time.Time `json:"started"`
	Ended    time.Time `json:"ended,omitzero"`
}

// SetCloneNotify sets what tells the owner a clone failed for good: the
// agent_message the machine's events and channels carry.
func (h *Handler) SetCloneNotify(f func(summary string)) {
	h.mu.Lock()
	h.cloneNotify = f
	h.mu.Unlock()
}

// NudgeClone makes a clone that waits for a credential try again now: a
// new connector set may carry the grant it waits for.
func (h *Handler) NudgeClone() {
	select {
	case h.nudge <- struct{}{}:
	default:
	}
}

// CloneStatusNow reads clone.json; ok is false when there is none.
func (h *Handler) CloneStatusNow() (CloneStatus, bool) {
	var st CloneStatus
	b, err := os.ReadFile(h.paths.CloneState())
	if err != nil || json.Unmarshal(b, &st) != nil {
		return CloneStatus{}, false
	}
	return st, true
}

// startClone starts the clone of info's repository when the machine has
// no checkout, the clone is not done and none runs. It returns a channel
// closed when the first try ends, or nil when nothing started.
func (h *Handler) startClone(info Info) <-chan struct{} {
	repo := info.Clone
	if repo == "" || !cn.ValidGitHubRepo(repo) {
		return nil
	}
	if st, ok := h.CloneStatusNow(); ok && st.State == CloneDone {
		return nil
	}
	h.mu.Lock()
	if h.cloning {
		h.mu.Unlock()
		return nil
	}
	h.cloning = true
	h.mu.Unlock()
	st := CloneStatus{Repo: repo, State: CloneCloning, Started: time.Now().UTC()}
	h.saveCloneStatus(info, st)
	first := make(chan struct{})
	go h.cloneLoop(info, st, first)
	return first
}

// cloneLoop tries the clone until it is done, it fails in a way a retry
// cannot mend, or CloneWait has passed.
func (h *Handler) cloneLoop(info Info, st CloneStatus, first chan struct{}) {
	defer func() {
		h.mu.Lock()
		h.cloning = false
		h.mu.Unlock()
	}()
	firstDone := false
	signalFirst := func() {
		if !firstDone {
			firstDone = true
			close(first)
		}
	}
	defer signalFirst()
	deadline := time.Now().Add(CloneWait)
	wait := 5 * time.Second
	for {
		st.Attempts++
		code := h.cloneOnce(info)
		if code == "" {
			st.State, st.Code, st.Message, st.Ended = CloneDone, "", "", time.Now().UTC()
			st.Checkout = h.recordedCheckout()
			h.saveCloneStatus(info, st)
			h.log.Info("repository cloned", "event", "clone", "project_id", info.ProjectID, "attempts", st.Attempts,
				"duration_ms", time.Since(st.Started).Milliseconds())
			return
		}
		retry := code != CloneCodeDiskFull && code != CloneCodeTimeout && code != CloneCodeExists && time.Now().Before(deadline)
		st.Code, st.Message = code, cloneMessage(code, st.Repo, checkoutname.ForRepository(st.Repo))
		if !retry {
			st.State, st.Ended = CloneFailed, time.Now().UTC()
			h.saveCloneStatus(info, st)
			h.log.Warn("repository not cloned", "event", "clone", "project_id", info.ProjectID, "code", code, "attempts", st.Attempts,
				"duration_ms", time.Since(st.Started).Milliseconds())
			h.mu.RLock()
			notify := h.cloneNotify
			h.mu.RUnlock()
			if notify != nil {
				notify(st.Message)
			}
			return
		}
		// Still cloning: the code says what the last try met, so the
		// CLI can say what it waits for.
		h.saveCloneStatus(info, st)
		signalFirst()
		t := time.NewTimer(min(wait, time.Until(deadline)))
		select {
		case <-h.nudge:
		case <-t.C:
		}
		t.Stop()
		wait = min(wait*2, 30*time.Second)
	}
}

// cloneOnce runs one `git clone` into CloneTmp and moves it into place.
// It returns "" on success, else the code of what went wrong. git's own
// words name the repository, so they are read for the code and never
// logged.
func (h *Handler) cloneOnce(info Info) string {
	tmp := h.paths.CloneTmp()
	if err := os.RemoveAll(tmp); err != nil {
		return CloneCodeFailed
	}
	if err := os.MkdirAll(filepath.Dir(tmp), 0o755); err != nil {
		return CloneCodeFailed
	}
	_ = os.Chown(filepath.Dir(tmp), h.uid, h.gid)
	ctx, cancel := context.WithTimeout(context.Background(), CloneTimeout)
	defer cancel()
	env := append(sysdep.DevEnv(h.paths, "dev"), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	res, err := h.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"git", "clone", "--quiet", "--", "https://github.com/" + info.Clone + ".git", tmp},
		User:      "dev",
		Dir:       h.paths.Home(),
		Env:       env,
		MaxOutput: 16 << 10,
	})
	if ctx.Err() != nil {
		_ = os.RemoveAll(tmp)
		return CloneCodeTimeout
	}
	if err != nil {
		_ = os.RemoveAll(tmp)
		return CloneCodeFailed
	}
	if res.ExitCode != 0 {
		_ = os.RemoveAll(tmp)
		return cloneCode(string(res.Stderr))
	}
	if fi, err := os.Stat(filepath.Join(tmp, ".git")); err != nil || !fi.IsDir() {
		_ = os.RemoveAll(tmp)
		return CloneCodeFailed
	}
	name, ok := h.cloneTarget(info)
	if !ok {
		_ = os.RemoveAll(tmp)
		return CloneCodeExists
	}
	dir := h.paths.ProjectDir(name)
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.RemoveAll(tmp)
		return CloneCodeFailed
	}
	if err := sysdep.WriteFileAtomic(h.paths.CheckoutFile(), []byte(name+"\n"), 0o644, h.uid, h.gid); err != nil {
		return CloneCodeFailed
	}
	// The remote `repose run` in a checkout gives the machine: origin
	// in HTTPS form (ensureOrigin, I-1982), and git told to reach
	// github.com over HTTPS for any SSH remote the user adds, which is
	// where the machine's credential is (the CLI's
	// carry writes the same, I-247, I-1064). A temporary machine has no
	// remote_url and keeps the HTTPS origin the clone made.
	// Either failing leaves a checkout that pulls and pushes only once
	// the next `repose run` carries the rewrite: logged, not a failure.
	if err := h.ensureOrigin(ctx, dir, info.RemoteURL); err != nil {
		h.log.Warn("origin not set on the clone", "event", "clone", "project_id", info.ProjectID)
	}
	for _, from := range []string{"git@github.com:", "ssh://git@github.com/"} {
		res, err := h.run.Run(ctx, sysdep.RunSpec{
			Argv:      []string{"git", "config", "--global", "--replace-all", "url.https://github.com/.insteadOf", from, "^" + strings.ReplaceAll(from, ".", `\.`) + "$"},
			User:      "dev",
			Dir:       h.paths.Home(),
			Env:       sysdep.DevEnv(h.paths, "dev"),
			MaxOutput: 4 << 10,
		})
		if err != nil || res.ExitCode != 0 {
			h.log.Warn("https rewrite not set for the clone", "event", "clone", "project_id", info.ProjectID)
		}
	}
	return ""
}

// cloneTarget is the checkout's name: the repository's folder name
// (checkoutname.ForRepository), else the slug, whichever is free (missing,
// or an empty directory, which is removed). ok is false when both hold
// something already.
func (h *Handler) cloneTarget(info Info) (string, bool) {
	for _, name := range []string{checkoutname.ForRepository(info.Clone), info.Slug} {
		if name == "" || !checkoutname.Valid(name) || strings.HasPrefix(name, ".") {
			continue
		}
		dir := h.paths.ProjectDir(name)
		fi, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return name, true
		}
		if err != nil || !fi.IsDir() {
			continue
		}
		if entries, err := os.ReadDir(dir); err == nil && len(entries) == 0 && os.Remove(dir) == nil {
			return name, true
		}
	}
	return "", false
}

// cloneCode reads git's failure for the code clone.json carries.
func cloneCode(stderr string) string {
	s := strings.ToLower(stderr)
	switch {
	case strings.Contains(s, "no space left on device"):
		return CloneCodeDiskFull
	case strings.Contains(s, "could not read username"), strings.Contains(s, "terminal prompts disabled"),
		strings.Contains(s, "authentication failed"), strings.Contains(s, "invalid username or password"),
		strings.Contains(s, "403"):
		return CloneCodeAuth
	case strings.Contains(s, "not found"):
		return CloneCodeNotFound
	case strings.Contains(s, "could not resolve host"), strings.Contains(s, "failed to connect"),
		strings.Contains(s, "timed out"), strings.Contains(s, "connection reset"), strings.Contains(s, "early eof"),
		strings.Contains(s, "rpc failed"), strings.Contains(s, "unable to access"):
		return CloneCodeNetwork
	}
	return CloneCodeFailed
}

// cloneMessage is the sentence clone.json and the owner's notification
// carry for code: what happened, and the one thing to do.
func cloneMessage(code, repo, name string) string {
	switch code {
	case CloneCodeAuth:
		return "GitHub would not let this machine clone " + repo + ". If it is private, connect the GitHub app under Connectors, then restart the machine."
	case CloneCodeNotFound:
		return "GitHub has no " + repo + " this machine can reach. Check the name, then restart the machine."
	case CloneCodeDiskFull:
		return repo + " filled the machine's disk before the clone finished. Grow the disk with repose resize, then restart the machine."
	case CloneCodeNetwork:
		return "This machine could not reach GitHub to clone " + repo + ". Restart the machine to try again."
	case CloneCodeTimeout:
		return "Cloning " + repo + " ran past an hour, so repose stopped it. Restart the machine to try again."
	case CloneCodeExists:
		return "You have files in ~/" + name + " already, so repose did not clone " + repo + " there. Move them, then restart the machine."
	}
	return "git could not clone " + repo + ". Restart the machine to try again."
}

// saveCloneStatus writes clone.json; a write that fails is logged, and
// the CLI then waits until its own bound.
func (h *Handler) saveCloneStatus(info Info, st CloneStatus) {
	if err := h.writeCloneStatus(st); err != nil {
		h.log.Warn("clone state not written", "event", "clone", "project_id", info.ProjectID, "state", st.State)
	}
}

func (h *Handler) writeCloneStatus(st CloneStatus) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(h.paths.CloneState()), 0o755); err != nil {
		return err
	}
	return sysdep.WriteFileAtomic(h.paths.CloneState(), append(b, '\n'), 0o644, h.uid, h.gid)
}
