//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// resolveDeps lets tests replace the git and filesystem calls resolution
// makes.
type resolveDeps struct {
	RemoteFor func(cwd string) string // "" means no remote
	RootFor   func(cwd string) string // the repo root, "" outside a repo
}

func defaultResolveDeps() resolveDeps {
	return resolveDeps{RemoteFor: gitRemoteOrigin, RootFor: gitRepoRoot}
}

// ResolveResult is what resolveProject found.
type ResolveResult struct {
	Project *Project // nil if nothing matched
	Remote  string   // normalised remote for cwd, "" if none
	// NoRemote says a project this run creates gets no remote_url even
	// though cwd has one: it is temporary, or a second project for a
	// repository whose remote another project has (DECISIONS I-348).
	NoRemote bool
	// Checkout is the machine's other checkout cwd is, or PROJECT:CHECKOUT
	// named (`repose run --on`, DECISIONS I-480); "" for the checkout
	// itself.
	Checkout string
	// Home says no project was named and the working directory is the
	// home folder, which resolves to nothing (I-601).
	Home bool
	// Unlinked is the machine this checkout's `repose` remote named when
	// resolution removed that remote because no machine has the name
	// now (I-2072); "" otherwise.
	Unlinked string
}

// CreateRemote is the remote_url a project created from this result
// gets.
func (r *ResolveResult) CreateRemote() string {
	if r.NoRemote {
		return ""
	}
	return r.Remote
}

// resolveForRun is resolveProject for `repose run` and `repose sync`,
// which also take --name and --temp (DECISIONS I-348, I-351):
//
//   - --temp resolves nothing: the run always creates a new project, with
//     no remote, cached nowhere.
//   - --name picks the project with that name (or slug) wherever the run
//     is; without one, the run creates it. It never lands on a project of
//     another name. The new project takes the checkout's remote only when
//     no project has it yet (the first project for a repository, named);
//     otherwise it has none and is reached by name.
//   - otherwise the usual order (07-cli.md §5.3).
func resolveForRun(ctx context.Context, e *Env, opts RunOptions, attachOnly bool) (*ResolveResult, error) {
	deps := defaultResolveDeps()
	explicit := e.resolveArg(opts.ProjectArg)
	switch {
	case attachOnly:
		res, err := resolveProject(ctx, e.Client, e.Dir, e.Cwd, explicit, &e.Cache, deps)
		if err == nil {
			e.noteUnlinked(res)
		}
		return res, err
	case opts.Repo != "":
		return resolveRepo(ctx, e, opts)
	case opts.Temp > 0:
		return &ResolveResult{Remote: deps.RemoteFor(e.Cwd), NoRemote: true}, nil
	case opts.On != "":
		if explicit == "" && inHomeFolder(e.Cwd, deps) {
			return nil, exitf(ExitUsage, "Your home folder is not a checkout, so it cannot join %s.", opts.On)
		}
		return resolveOn(ctx, e, opts.On, deps)
	case opts.Name != "":
		remote := deps.RemoteFor(e.Cwd)
		if inHomeFolder(e.Cwd, deps) {
			// A dotfiles repository's remote is not the machine's.
			remote = ""
		}
		p, err := findByName(ctx, e.Client, opts.Name)
		if err != nil {
			return nil, err
		}
		if p != nil {
			if co := e.extraCheckout(); co != nil && co.ProjectID == p.ID {
				// This folder is one of p's other checkouts (I-480).
				return &ResolveResult{Project: p, Remote: remote, Checkout: co.Name}, nil
			}
			if p.RemoteURL != "" && remote != "" && !sameRemote(p.RemoteURL, remote) && !opts.NoSync {
				return nil, exitf(ExitUsage, "%s is the project for %s, not for this checkout (%s). `repose attach %s` gets you onto it; another name makes a new machine here.", p.Slug, p.RemoteURL, remote, p.Slug)
			}
			return &ResolveResult{Project: p, Remote: remote}, nil
		}
		res, err := resolveProject(ctx, e.Client, e.Dir, e.Cwd, "", &e.Cache, deps)
		if err != nil {
			return nil, err
		}
		return &ResolveResult{Remote: res.Remote, NoRemote: res.Project != nil}, nil
	}
	res, err := resolveProject(ctx, e.Client, e.Dir, e.Cwd, explicit, &e.Cache, deps)
	if err != nil {
		return nil, err
	}
	if res.Home {
		return nil, errHomeRun()
	}
	e.noteUnlinked(res)
	if explicit == "" && res.Project == nil {
		p, err := adoptByName(ctx, e, res, opts)
		if err != nil {
			return nil, err
		}
		if p != nil {
			res.Project = p
			return res, nil
		}
	}
	if explicit == "" && res.Project != nil && res.Remote == "" && deps.RootFor(e.Cwd) == "" {
		// A directory that is not a repository (the home directory, say)
		// found its project through by_dir: the last one `run` made
		// here. Say which, and how to get another (I-348, I-358).
		e.warn("Using %s, the machine last made in this folder.", res.Project.Slug)
	}
	return res, nil
}

// adoptByName is the machine this checkout gets when nothing links the
// two yet (I-2072): the project a new machine from here would be named
// after (the remote's or the folder's name) when it has no remote, no
// checkout and no folder on this laptop. That is a machine made in the
// dashboard, or by name with nothing synced, and a run or sync here would
// otherwise make NAME-2 beside it. On a terminal it asks, yes by default;
// a yes links the folder: by_dir when it has no remote, else the `repose`
// remote the run adds. Without a terminal it refuses with the command
// that uses it, since a second machine is not what anyone asked for.
func adoptByName(ctx context.Context, e *Env, res *ResolveResult, opts RunOptions) (*Project, error) {
	if e.inHome() {
		return nil, nil
	}
	name, err := newProjectName(e, res.Remote, opts)
	if err != nil || name == "" {
		return nil, nil
	}
	p, err := findByName(ctx, e.Client, name)
	if err != nil || p == nil || !e.unclaimed(p) {
		return nil, err
	}
	command := "run"
	if opts.Sync {
		command = "sync"
	}
	if opts.Adopt == nil {
		return nil, exitf(ExitProjectNotFound, "%s has no checkout yet; `repose %s %s` uses it for this folder.", p.Slug, command, p.Slug)
	}
	ok, err := opts.Adopt(fmt.Sprintf("%s has no checkout yet. Use it for this folder? [Y/n] ", p.Slug))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	deps := defaultResolveDeps()
	if res.Remote == "" {
		rememberProject(&e.Cache, "", dirKey(e.Cwd, deps), *p)
		if err := e.saveCache(); err != nil {
			return nil, err
		}
	}
	e.adopted = p.ID
	return p, nil
}

// unclaimed reports whether p is a machine no checkout has: a normal
// (not temporary) project with no remote, no checkout on the machine, no
// clone, and no folder on this laptop linked to it.
func (e *Env) unclaimed(p *Project) bool {
	if p.ExpiresAt != nil || p.RemoteURL != "" || p.CloneRepository != nil || (p.Checkout != nil && *p.Checkout != "") {
		return false
	}
	if p.State == "destroying" || p.State == "destroyed" {
		return false
	}
	for _, id := range e.Cache.ByDir {
		if id == p.ID {
			return false
		}
	}
	for _, id := range e.Cache.Folders {
		if id == p.ID {
			return false
		}
	}
	for _, co := range e.Cache.Checkouts {
		if co.ProjectID == p.ID {
			return false
		}
	}
	return true
}

// resolveOn is resolveForRun for `repose run --on PROJECT` (I-480): the
// machine must exist, and this folder must not be its checkout or
// another machine's. A folder that joined before gets its checkout back;
// a new one gets Checkout "", and the run claims a name once connected.
func resolveOn(ctx context.Context, e *Env, on string, deps resolveDeps) (*ResolveResult, error) {
	p, err := findByIDOrSlug(ctx, e.Client, on)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, errNoSuchProject(on)
	}
	remote := deps.RemoteFor(e.Cwd)
	key := dirKey(e.Cwd, deps)
	if co := e.extraCheckout(); co != nil {
		if co.ProjectID != p.ID {
			return nil, exitf(ExitUsage, "This folder is already a checkout on another machine. Run `repose run` here to use it there.")
		}
		return &ResolveResult{Project: p, Remote: remote, Checkout: co.Name}, nil
	}
	if (remote != "" && sameRemote(p.RemoteURL, remote)) || (p.RemoteURL == "" && e.Cache.ByDir[key] == p.ID) {
		return nil, exitf(ExitUsage, "This folder is %s's own checkout already. Run `repose run` here without --on.", p.Slug)
	}
	return &ResolveResult{Project: p, Remote: remote}, nil
}

// addCheckout makes this folder another checkout of project's machine
// (`repose run --on`, I-480): it claims a name there and remembers the
// folder in the cache. It returns the name.
func (e *Env) addCheckout(ctx context.Context, t sshTarget, project *Project) (string, error) {
	root := syncRoot(e.Cwd)
	want := checkoutName(root)
	if want == "" {
		want = "checkout"
	}
	name, err := claimCheckout(ctx, t, project.Slug, want)
	if err != nil {
		return "", err
	}
	if e.Cache.Checkouts == nil {
		e.Cache.Checkouts = map[string]CachedCheckout{}
	}
	e.Cache.Checkouts[dirKey(e.Cwd, defaultResolveDeps())] = CachedCheckout{ProjectID: project.ID, Name: name}
	if err := e.saveCache(); err != nil {
		e.warn("Could not save the folder's place in %s (%s); the next run here needs --on again.", projectsPath(e.Dir), oneLine(err.Error()))
	}
	_, _ = fmt.Fprintf(e.Out, "Added %s to %s as %s.\n", filepath.Base(root), project.Slug, tildePath(name))
	return name, nil
}

// extraCheckout is the cache's entry for cwd when `repose run --on`
// added this folder to a machine (I-480), nil otherwise.
func (e *Env) extraCheckout() *CachedCheckout {
	deps := defaultResolveDeps()
	for _, k := range uniqueStrings(dirKey(e.Cwd, deps), e.Cwd) {
		if co, ok := e.Cache.Checkouts[k]; ok {
			return &co
		}
	}
	return nil
}

// slugOf is the api's slug for a project name (internal/api/http Slug):
// lowercase, [a-z0-9-], runs of anything else one dash, at most 40.
func slugOf(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

// findByName is the live project called name: by its name, or by the
// slug that name would get.
func findByName(ctx context.Context, client *Client, name string) (*Project, error) {
	projects, err := client.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	slug := slugOf(name)
	for _, p := range projects {
		if p.Name == name || (slug != "" && p.Slug == slug) {
			return &p, nil
		}
	}
	return nil, nil
}

// dirKey is the by_dir key for cwd: the repository root when cwd is inside
// one, so `repose run` from a subdirectory finds the same project, else
// cwd itself.
func dirKey(cwd string, deps resolveDeps) string {
	if deps.RootFor != nil {
		if root := deps.RootFor(cwd); root != "" {
			return root
		}
	}
	return cwd
}

// resolveProject implements docs/workstreams/07-cli.md §5.3's order. It
// mutates and saves cache in place when a lookup fills in something the
// cache did not have. explicit is the positional PROJECT, --project or
// $REPOSE_PROJECT; empty when none was given.
//
// Two rules keep the directory cache honest (DECISIONS I-152): an
// explicit project is never written to by_dir (naming a project is not a
// statement about the directory you happen to be in), and a by_dir entry
// is only believed when that project's remote is the directory's remote
// (or neither has one), so a stale or poisoned entry can never send
// `repose run` in one repository to another repository's guest.
func resolveProject(ctx context.Context, client *Client, dir, cwd, explicit string, cache *ProjectsCache, deps resolveDeps) (*ResolveResult, error) {
	if explicit != "" {
		explicit, checkout, hasCheckout := strings.Cut(explicit, ":")
		if hasCheckout && (checkout == "" || dirProjectName(checkout) != checkout) {
			return nil, exitf(ExitUsage, "%s:%s does not name a checkout. PROJECT:CHECKOUT takes the checkout's folder name on the machine, as `repose ps` shows it before the /.", explicit, checkout)
		}
		p, err := findByIDOrSlug(ctx, client, explicit)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, errNoSuchProject(explicit)
		}
		return &ResolveResult{Project: p, Checkout: checkout}, nil
	}

	key := dirKey(cwd, deps)
	if inHomeFolder(cwd, deps) {
		// The home folder is no project's (I-601). An older CLI may have
		// linked it to the first machine made there: forget that.
		forget := func(c *ProjectsCache) bool {
			forgot := false
			for _, k := range uniqueStrings(key, cwd) {
				if _, ok := c.ByDir[k]; ok {
					delete(c.ByDir, k)
					forgot = true
				}
				if _, ok := c.Checkouts[k]; ok {
					delete(c.Checkouts, k)
					forgot = true
				}
			}
			return forgot
		}
		forget(cache)
		// From the file as it is, as forgetProjectOnDisk does.
		if disk, err := loadProjectsCache(dir); err == nil && forget(&disk) {
			_ = saveProjectsCache(dir, disk)
		}
		return &ResolveResult{Home: true}, nil
	}
	remote := deps.RemoteFor(cwd)
	// A folder added to another machine with `repose run --on` (I-480).
	// It has a remote of its own, which is not the project's, so the
	// by_dir rule below would refuse it.
	for _, k := range uniqueStrings(key, cwd) {
		co, ok := cache.Checkouts[k]
		if !ok {
			continue
		}
		p, err := client.GetProject(ctx, co.ProjectID)
		if err == nil {
			return &ResolveResult{Project: p, Remote: remote, Checkout: co.Name}, nil
		}
		if !isNotFound(err) {
			return nil, err
		}
		delete(cache.Checkouts, k)
		_ = saveProjectsCache(dir, *cache)
	}
	for _, k := range uniqueStrings(key, cwd) {
		id, ok := cache.ByDir[k]
		if !ok {
			continue
		}
		p, err := client.GetProject(ctx, id)
		if err == nil && sameRemote(p.RemoteURL, remote) {
			return &ResolveResult{Project: p, Remote: remote}, nil
		}
		if err != nil && !isNotFound(err) {
			return nil, err
		}
		// Destroyed, moved, or a different repository's project (the
		// v0.1.4 cache wrote by_dir for every --project): forget it.
		delete(cache.ByDir, k)
		_ = saveProjectsCache(dir, *cache)
	}

	// The checkout's `repose` remote names the machine it was linked to
	// (I-272): a project with no remote_url that this folder adopted
	// (I-2072) is found by it, and a machine destroyed from another
	// folder leaves it behind.
	root := ""
	if deps.RootFor != nil {
		root = deps.RootFor(cwd)
	}
	linked := ""
	if root != "" {
		linked = reposeRemoteHost(remoteURLOf(root, reposeRemoteName))
	}
	if remote == "" && linked == "" {
		return &ResolveResult{}, nil
	}
	if cached, ok := cache.ByRemote[remote]; ok && remote != "" {
		p, err := client.GetProject(ctx, cached.ProjectID)
		if err == nil && sameRemote(p.RemoteURL, remote) {
			return &ResolveResult{Project: p, Remote: remote}, nil
		}
		if err != nil && !isNotFound(err) {
			return nil, err
		}
		delete(cache.ByRemote, remote)
		_ = saveProjectsCache(dir, *cache)
	}
	projects, err := client.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	if remote != "" {
		var found []Project
		for _, p := range projects {
			if sameRemote(p.RemoteURL, remote) {
				found = append(found, p)
			}
		}
		switch len(found) {
		case 0:
		case 1:
			p := found[0]
			rememberProject(cache, remote, "", p)
			_ = saveProjectsCache(dir, *cache)
			return &ResolveResult{Project: &p, Remote: remote}, nil
		default:
			// The same repository spelt twice: the dashboard kept the
			// path's case before I-2072, so two rows can both be it.
			slugs := make([]string, 0, len(found))
			for _, p := range found {
				slugs = append(slugs, p.Slug)
			}
			return nil, exitf(ExitUsage, "%s has %d machines: %s. Name the one you mean after the command.", remote, len(found), strings.Join(slugs, ", "))
		}
	}
	if linked != "" {
		for _, p := range projects {
			if p.Slug != linked {
				continue
			}
			if p.RemoteURL == "" || sameRemote(p.RemoteURL, remote) {
				if remote == "" {
					rememberProject(cache, "", key, p)
					_ = saveProjectsCache(dir, *cache)
				}
				return &ResolveResult{Project: &p, Remote: remote}, nil
			}
			return &ResolveResult{Remote: remote}, nil
		}
		// No machine has that name now: it was destroyed from another
		// folder, where `repose rm` could not reach this checkout's
		// remote (I-2072).
		res := &ResolveResult{Remote: remote}
		if forgetReposeRemote(root, linked) {
			res.Unlinked = linked
		}
		return res, nil
	}
	return &ResolveResult{Remote: remote}, nil
}

// sameRemote reports whether a project's remote_url is remote, the
// checkout's origin as gitRemoteOrigin normalises it. The project's value
// is normalised the same way first: the dashboard sent the path in its
// own case before I-2072, and a bare OWNER/REPO, which it also took, is
// GitHub's. Two empty values are the same (neither has a remote).
func sameRemote(projectRemote, remote string) bool {
	if projectRemote == remote {
		return true
	}
	if projectRemote == "" || remote == "" {
		return false
	}
	n := normalizeRemote(projectRemote)
	if n == remote {
		return true
	}
	owner, _, ok := strings.Cut(n, "/")
	return ok && strings.Count(n, "/") == 1 && !strings.ContainsAny(owner, ".:") && "github.com/"+n == remote
}

// noteUnlinked says that resolution removed this checkout's `repose`
// remote because its machine no longer exists (I-2072).
func (e *Env) noteUnlinked(res *ResolveResult) {
	if res != nil && res.Unlinked != "" {
		e.warn("Removed the git remote repose: %s was destroyed.", res.Unlinked)
	}
}

func uniqueStrings(a, b string) []string {
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

func isNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Code == "not_found" || apiErr.Status == 404)
}

func findByIDOrSlug(ctx context.Context, client *Client, idOrSlug string) (*Project, error) {
	if looksLikeUUID(idOrSlug) {
		if p, err := client.GetProject(ctx, idOrSlug); err == nil {
			return p, nil
		} else if !isNotFound(err) && !isInvalid(err) {
			return nil, err
		}
	}
	projects, err := client.ListProjects(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p.Slug == idOrSlug || p.ID == idOrSlug {
			return &p, nil
		}
	}
	return nil, nil
}

func isInvalid(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.Code == "invalid" || apiErr.Status == 400)
}

// rememberProject caches a project under its remote and, when dir is not
// "", under that directory (only `run` creating a project writes a
// directory: a project named on run, with no remote, has nothing else to be found
// by).
func rememberProject(cache *ProjectsCache, remote, dir string, p Project) {
	if remote != "" {
		cache.ByRemote[remote] = CachedProject{ProjectID: p.ID, Slug: p.Slug, Name: p.Name}
	}
	if dir != "" {
		cache.ByDir[dir] = p.ID
	}
}

// errNoProject is what a command that needs a project reports when res
// found none.
func errNoProject(res *ResolveResult, command string) error {
	if res.Home {
		return errHomeNoProject("`" + projectUsage(command) + "`")
	}
	return errNoProjectFoundFor(res.Remote, command)
}

// errNoProjectFound is what non-run commands report when resolution finds
// nothing (07-cli.md §5.3 step 4).
func errNoProjectFound(remote string) error { return errNoProjectFoundFor(remote, "") }

// projectUsage is command with PROJECT in it: hintCommand's form as it
// is, a bare path ("repose rm") with PROJECT after it.
func projectUsage(command string) string {
	switch {
	case command == "":
		return "repose <command> PROJECT"
	case strings.Contains(command, "PROJECT"):
		return command
	}
	return command + " PROJECT"
}

// errNoProjectFoundFor names the command the user typed ("repose attach")
// in the hint when it is known.
func errNoProjectFoundFor(remote, command string) error {
	usage := "`" + projectUsage(command) + "`"
	if remote == "" {
		return exitf(ExitProjectNotFound, "No repose project here, and this directory has no git remote. Name one: %s (`repose ls` lists them).", usage)
	}
	return exitf(ExitProjectNotFound, "No repose project for %s. Run `repose run` here to create one, or name one: %s.", remote, usage)
}
