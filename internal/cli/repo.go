package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
)

// `repose run --repo OWNER/REPO` (DECISIONS I-1968): the machine for a
// GitHub repository, made from GitHub rather than from a laptop
// checkout. The run finds the account's machine for that repository by
// its remote, as a run in a checkout of it would, or makes one with
// `clone`, and the machine clones the repository at its start. Nothing
// is synced from the laptop; the logins are copied as on any run. Before
// the agent starts or the terminal opens, the run waits for the clone,
// reading ~/.repose/clone.json on the machine.

// cloneStateFile is guestd's record of the clone
// (interfaces/guest-conventions.md).
const cloneStateFile = "~/.repose/clone.json"

// cloneWaitLimit bounds the run's wait for a clone: guestd's own bound
// (an hour for one `git clone`, after up to three minutes of waiting for
// a credential) and a margin.
const cloneWaitLimit = 70 * time.Minute

// checkRepoFlag checks --repo and writes it back as owner/repo, as typed.
func checkRepoFlag(opts *RunOptions) error {
	if opts.Repo == "" {
		return nil
	}
	repo, ok := parseRepoArg(opts.Repo)
	if !ok {
		return cobraUsageError{fmt.Errorf("--repo takes a GitHub repository, OWNER/REPO; got %q", opts.Repo)}
	}
	switch {
	case opts.On != "":
		return cobraUsageError{errors.New("--repo makes a machine for that repository; --on adds this folder to one you have. Pass one")}
	case opts.Session != "":
		return cobraUsageError{errors.New("--session brings a conversation from this checkout; --repo syncs nothing from here. Pass one")}
	}
	opts.Repo = repo
	return nil
}

// parseRepoArg reads OWNER/REPO, or a GitHub URL of one in any form git
// takes (https://github.com/o/r.git, git@github.com:o/r, github.com/o/r),
// keeping its case. ok is false for anything that is not one repository
// on github.com.
func parseRepoArg(s string) (string, bool) {
	r := strings.TrimSpace(s)
	if i := strings.Index(r, "://"); i >= 0 {
		r = r[i+3:]
	}
	r = strings.TrimPrefix(r, "git@")
	r = strings.TrimSuffix(strings.TrimSuffix(r, "/"), ".git")
	if len(r) > len("github.com/") && strings.EqualFold(r[:len("github.com")], "github.com") && (r[len("github.com")] == '/' || r[len("github.com")] == ':') {
		r = r[len("github.com")+1:]
	} else if strings.Count(r, "/") != 1 || strings.Contains(r, ":") {
		return "", false
	}
	if !cn.ValidGitHubRepo(r) {
		return "", false
	}
	return r, true
}

// repoRemote is the remote_url a machine for repo is found by: the
// normalised form a checkout of it gives (cli-config.md).
func repoRemote(repo string) string { return normalizeRemote("github.com/" + repo) }

// resolveRepo is resolveForRun for --repo. A named machine is used when
// it exists and is this repository's or has none; another machine of
// the repository is refused, since a remote has one machine. Without a
// name, the account's machine for the repository, else a new one.
func resolveRepo(ctx context.Context, e *Env, opts RunOptions) (*ResolveResult, error) {
	remote := repoRemote(opts.Repo)
	if opts.Temp > 0 {
		return &ResolveResult{Remote: remote, NoRemote: true}, nil
	}
	projects, err := e.Client.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	var mine *Project
	for i := range projects {
		if sameRemote(projects[i].RemoteURL, remote) {
			mine = &projects[i]
		}
	}
	name := opts.Name
	if name == "" {
		name = e.resolveArg(opts.ProjectArg)
	}
	if name == "" {
		return &ResolveResult{Project: mine, Remote: remote}, nil
	}
	var named *Project
	slug := slugOf(name)
	for i := range projects {
		if p := &projects[i]; p.ID == name || p.Name == name || (slug != "" && p.Slug == slug) {
			named = p
		}
	}
	switch {
	case named != nil && named.RemoteURL != "" && !sameRemote(named.RemoteURL, remote):
		return nil, exitf(ExitUsage, "%s is the machine for %s, not for %s. Drop the name to use or make that repository's machine.", named.Slug, named.RemoteURL, opts.Repo)
	case named != nil:
		return &ResolveResult{Project: named, Remote: remote}, nil
	case mine != nil:
		return nil, exitf(ExitUsage, "%s is the machine for %s already. `repose run --repo %s` uses it.", mine.Slug, opts.Repo, opts.Repo)
	}
	return &ResolveResult{Remote: remote}, nil
}

// cloneStatus is the CLI's read of guestd's clone.json.
type cloneStatus struct {
	Repo     string `json:"repo"`
	State    string `json:"state"`
	Code     string `json:"code"`
	Message  string `json:"message"`
	Checkout string `json:"checkout"`
}

// waitClone waits for the machine's clone of its repository and answers
// the checkout it made. A machine with no clone.json has a guestd from
// before the clone, which never makes one.
func (e *Env) waitClone(ctx context.Context, t sshTarget, project *Project, pr *progress) (string, error) {
	repo := ""
	if project.CloneRepository != nil {
		repo = *project.CloneRepository
	}
	label := "Cloning " + repo
	pr.Phase(label, "Cloned "+repo)
	ctx, cancel := context.WithTimeout(ctx, cloneWaitLimit)
	defer cancel()
	for {
		out, err := runSSH(ctx, t, "cat "+cloneStateFile+" 2>/dev/null || true", nil)
		if err != nil {
			pr.Fail()
			if ctx.Err() == context.DeadlineExceeded {
				return "", exitf(ExitGeneric, "%s is still cloning %s. `repose attach %s` opens it as it is.", project.Slug, repo, project.Slug)
			}
			return "", stepFailed("read the clone's progress", err, "")
		}
		var st cloneStatus
		if strings.TrimSpace(string(out)) == "" || json.Unmarshal(out, &st) != nil {
			pr.Fail()
			return "", exitf(ExitGeneric, "%s runs an older base that cannot clone. Run `repose sync %s` from a checkout of %s.", project.Slug, project.Slug, repo)
		}
		switch st.State {
		case "done":
			pr.End()
			return st.Checkout, nil
		case "failed":
			pr.Fail()
			msg := st.Message
			if msg == "" {
				msg = "The machine could not clone " + repo + ". Restart the machine to try again."
			}
			return "", exitf(ExitGeneric, "%s", msg)
		}
		select {
		case <-ctx.Done():
			pr.Fail()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", exitf(ExitGeneric, "%s is still cloning %s. `repose attach %s` opens it as it is.", project.Slug, repo, project.Slug)
			}
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
