//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"github.com/heracraft/repose/internal/agentprompt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/multiplexer"
)

// RunOptions is `repose run`'s flags (07-cli.md §5.1).
type RunOptions struct {
	// Confirm asks the one question `repose sync` puts before it makes a
	// machine for a checkout that has none (DECISIONS I-1532); nil when
	// there is no terminal to ask on, and then sync refuses instead.
	Confirm func(prompt string) (bool, error)
	// Adopt asks whether a machine with no checkout, named as a new one
	// from here would be, is this folder's (adoptByName, I-2072); nil
	// when there is no terminal, and then run and sync refuse instead.
	Adopt  func(prompt string) (bool, error)
	Prompt string
	Agent  string
	// SetAgent is --agent without -p: Agent becomes the project's agent,
	// which `run -p` starts from then on (I-635).
	SetAgent      bool
	Size          string
	Name          string
	StashRemote   bool
	DiscardRemote bool
	NoSync        bool
	NoAttach      bool
	// Sync is `repose sync`: lay the laptop's work over the machine's
	// checkout. Without it, a run syncs only a machine with no checkout
	// yet (DECISIONS I-367).
	Sync        bool
	Worktree    bool     // the agent works in its own git worktree (I-253)
	Bridge      bool     // the laptop's Chrome is bridged in beside the attach (I-296)
	BridgeAllow []string // --bridge-allow: the bridge's allowlist (I-311)
	ProjectArg  string
	// On is --on: this folder joins that machine as another checkout
	// beside its own (DECISIONS I-480).
	On string
	// Temp is --temp's lifetime, 0 without it: a new temporary project
	// (DECISIONS I-347).
	Temp time.Duration
	// NoPersonal keeps the account's machine.nix off this machine, for
	// good (--no-personal, DECISIONS I-490).
	NoPersonal bool
	// Multiplexer is --multiplexer: tmux or herdr for a new project, or a
	// switch from the next start for an existing one (DECISIONS I-502).
	Multiplexer string
	// Window is `attach --window`: the window (or herdr agent) the
	// attach opens on, which must exist (DECISIONS I-606). With a
	// prompt it is `run -w`: the prompt is typed there instead of into
	// a new agent, and the attach opens on it (I-639).
	Window string
	// Host is --host: where a new machine is made, one of the account's
	// hosts by name or `repose` for repose's servers (DECISIONS I-1390).
	// A machine is pinned to its host for life, so on a project that
	// exists it exits 2.
	Host string
	// Session is --session: one Claude Code conversation of this laptop
	// comes to the machine and a claude starts with `--resume` on it
	// (DECISIONS I-1328). sessionLast is this checkout's newest;
	// anything else is a whole conversation id, its start or its end.
	Session string
	// Repo is --repo: the machine for this GitHub repository, owner/repo,
	// made if there is none and cloned on the machine from GitHub, with
	// nothing synced from the laptop (DECISIONS I-1968).
	Repo string
}

// opPollInterval is how often an op (and the project, for the phase
// label) is read while waiting: two cheap GETs (I-154).
const opPollInterval = 500 * time.Millisecond
const opPollTimeout = 20 * time.Minute

// pollDelay is the pause before the next poll of a wait that began at
// started: opPollInterval for the first 30 s, where a create or start
// ends (10-15 s on host-01, so the 1 s step that began at 10 s cost half
// a second of every start, I-223), then 1 s, then 2 s after a minute, so
// a long build does not spend the account's api budget that a dashboard
// tab shares (I-187): two reads per poll is 240 of the 600 a minute.
func pollDelay(started time.Time) time.Duration {
	switch el := time.Since(started); {
	case el < 30*time.Second:
		return opPollInterval
	case el < time.Minute:
		return time.Second
	default:
		return 2 * time.Second
	}
}

// sshWaitTimeout is how long a command that has just started or created
// the machine waits for its first ssh answer; sshWaitShort is the wait of
// one that found it running (ps, exec, cp, ssh, status), where a minute
// of silence reads as a hang (DECISIONS I-634).
var (
	sshWaitTimeout = 60 * time.Second
	sshWaitShort   = 15 * time.Second
)

const sshRetryInterval = time.Second

// errPromptNotSubmitted marks the give-up of I-752's submit loop: the
// agent started and the prompt was typed, only the Enter was never
// taken. A caller that wraps a failed start must not call this "could
// not start the agent" or answer it with a command that starts a second
// one -- the prompt is sitting in the input of the one that is already
// there.
var errPromptNotSubmitted = errors.New("the agent started but did not take the prompt")

// runRun implements the whole `repose run` sequence, 07-cli.md §5.5.
// attachOnly runs only steps 1 (resolve, no create), 3, 4, 8 — what
// `repose attach` is (§5.5's last paragraph).
func runRun(ctx context.Context, e *Env, opts RunOptions, attachOnly bool) (retErr error) {
	// --repo's machine gets its code from GitHub, never from this folder
	// (DECISIONS I-1968): the run copies logins only, as --no-sync does.
	if opts.Repo != "" {
		if err := checkRepoFlag(&opts); err != nil {
			return err
		}
		opts.NoSync = true
	}
	// `--session` is read from the laptop before anything is connected,
	// so a typed id that names no conversation costs no machine and no
	// api call, and the answer is held for the import (DECISIONS I-1328).
	sessionBare := opts.Session == sessionLast
	if opts.Session != "" {
		s, _, err := e.findSession(opts.Session, "")
		if err != nil {
			return err
		}
		opts.Session = s.ID
	}
	// A project this checkout ran before, with its ssh master still up:
	// attach needs no api call, and run's probe goes out beside the api's
	// answer instead of after it (DECISIONS I-223).
	var early *earlyProbe
	if attachOnly {
		if done, err := attachFast(ctx, e, opts); done {
			return err
		}
	} else {
		if !opts.Sync && (opts.StashRemote || opts.DiscardRemote) {
			flag := "--stash-machine"
			if opts.DiscardRemote {
				flag = "--discard-machine"
			}
			return exitf(ExitUsage, "`repose run` no longer syncs a machine that already has your checkout; `repose sync %s` does.", flag)
		}
		if _, ok := classSpecs[opts.Size]; opts.Size != "" && !ok {
			return exitf(ExitUsage, "--size must be %s, got %q.", classList(), opts.Size)
		}
		if opts.Sync && e.inHome() {
			return errHomeSync()
		}
		if opts.Temp > 0 && opts.ProjectArg != "" {
			return exitf(ExitUsage, "--temp always creates a new machine; drop %s, or drop --temp to use it.", opts.ProjectArg)
		}
		if opts.On != "" && (opts.Temp > 0 || opts.Name != "" || opts.ProjectArg != "" || opts.Size != "") {
			return exitf(ExitUsage, "--on adds this folder to a machine you have; it cannot be used with PROJECT, --temp, --project or --size.")
		}
		if opts.Name != "" && opts.ProjectArg != "" && opts.Name != opts.ProjectArg {
			return exitf(ExitUsage, "%s and --project %s name two projects; pass one.", opts.Name, opts.ProjectArg)
		}
		if opts.Temp == 0 && opts.On == "" && opts.Repo == "" {
			// A guess from the cache: the checkout's project, or the one
			// PROJECT names (I-603). --temp makes another, and the probe
			// (which creates the checkout's directory) must not touch
			// this one.
			early = startEarlyProbe(ctx, e, opts)
		}
		e.early = early
		// The boot probe reads the machine's own checkout, never another
		// one (I-480).
		ownCheckout := opts.On == "" && e.extraCheckout() == nil
		e.guestUp = func(p *Project) {
			startBootProbe(ctx, e, p, ownCheckout && !opts.NoSync && !e.inHome() && gitRepoRoot(e.Cwd) != "")
		}
	}

	// Other projects left running with nobody on them (I-262), read
	// beside the command and printed once connected.
	idleNote := startIdleNote(ctx, e)

	// The account's machine.nix, read beside the resolve; pushed before a
	// create, so the new machine's first revision has it, or once an
	// existing machine runs, so its build never holds up the start
	// (DECISIONS I-490).
	var personal *personalStep
	if !attachOnly {
		personal = e.startPersonal(ctx)
	}

	pr := e.newProgress()
	defer pr.Fail() // clears a spinner line left by an early return

	// Every refusal the sync would make of the checkout alone comes
	// before a machine is created or started for it (I-353); the git
	// reads run beside the api's.
	precheck := make(chan error, 1)
	if !attachOnly && !opts.NoSync && !e.inHome() {
		go func() { precheck <- syncPrecheck(syncRoot(e.Cwd), !opts.Sync) }()
	} else {
		precheck <- nil
	}
	endResolve := timeSpan("phase resolve")
	res, err := resolveForRun(ctx, e, opts, attachOnly)
	if err != nil {
		return err
	}
	skipSync := false
	// Why a run outside a repository synced nothing, when it did not.
	var noRepo gitInitOutcome
	if err := <-precheck; err != nil {
		if gitRepoRoot(e.Cwd) != "" {
			return err
		}
		// From a terminal, the folder can become a repository here
		// (DECISIONS I-1065). Not for --temp: a throwaway machine from a
		// scratch folder is no reason to commit the folder.
		outcome, made, err := gitInitNotAsked, gitInitDone{}, error(nil)
		if opts.Temp == 0 {
			outcome, made, err = offerGitInit(ctx, e.Cwd)
		}
		switch {
		case err != nil:
			return err
		case outcome == gitInitMade:
			for _, l := range made.lines() {
				_, _ = fmt.Fprintln(e.Out, l)
			}
			if err := syncPrecheck(syncRoot(e.Cwd), !opts.Sync); err != nil {
				return err
			}
		case opts.Sync && outcome == gitInitDeclined:
			return exitf(ExitGeneric, "Nothing was synced.")
		case outcome == gitInitDeclined && res.Project == nil:
			// "n" to "Make it one and sync it?" reads as "stop", and a
			// machine made anyway was one the reader did not ask for
			// (review 2026-12-06, I-2040).
			return exitf(ExitGeneric, "Nothing was made. `repose run --no-sync` makes an empty machine from this folder.")
		case opts.Sync && outcome == gitInitTooBig:
			return exitf(ExitUsage, "This folder isn't a git repository, and it holds over 500 MB or 100,000 files, more than one sync sends.")
		case opts.Sync:
			// `repose sync` exists to send a checkout (I-358).
			return exitf(ExitUsage, "This folder is not a git checkout, so there is nothing to sync.")
		case outcome == gitInitNotAsked && !canAskGitInit() && res.Project == nil && opts.Name == "" && opts.ProjectArg == "" && opts.Temp == 0 && !e.inHome():
			// No terminal to ask on, and nothing named the machine: a
			// script in the wrong folder would build one with nothing
			// synced to it (ENG-30, I-1720). Named, an empty machine is
			// what was asked for (I-358).
			return exitf(ExitUsage, "%s isn't a git repository, so a new machine would get nothing from it. Run from your checkout, or name the machine to make an empty one: `repose run NAME`.", filepath.Base(e.Cwd))
		default:
			skipSync = true // outside a repository: an empty machine (I-358)
			noRepo = outcome
		}
	}
	// The home folder is never synced, a dotfiles repository included
	// (I-601); the run carries what --no-sync carries, and says nothing.
	homeRun := !attachOnly && e.inHome()

	endResolve()
	if !attachOnly && res.Project != nil && res.Project.State == "destroying" {
		if err := startOver(ctx, e, res, &opts, pr); err != nil {
			return err
		}
	}
	if !attachOnly && res.Project != nil && opts.Host != "" && !onHostNamed(res.Project, opts.Host) {
		// A machine is pinned to its host for life (DESIGN.md §3): the
		// flag chooses where a new one is made and can do nothing here.
		// A --host that names where it already is agrees, so a script
		// that always passes it runs twice (I-2040).
		return exitf(ExitUsage, "%s runs on %s, and a machine stays on its host for life; --host chooses where a new machine is made.", res.Project.Slug, whereRuns(res.Project))
	}
	if !attachOnly && res.Project != nil && opts.Size != "" && unsized(res.Project) {
		// A machine on a host of the account's own has no size (I-1632):
		// the flag is accepted for one release and changes nothing.
		sizeIgnored(e.ErrOut, res.Project.Slug, res.Project.HostName)
	} else if !attachOnly && res.Project != nil && opts.Size != "" && opts.Size != res.Project.Class {
		if err := waitOutStop(ctx, e, res.Project, pr); err != nil {
			return err
		}
		if err := sizeExisting(ctx, e, res.Project, opts.Size); err != nil {
			return err
		}
	}
	// runningMux is what a machine that was already running runs while
	// this command switches its setting: the old value until its next
	// start (I-502), which the sidebar of a sync goes by.
	runningMux := ""
	if !attachOnly && res.Project != nil && opts.Multiplexer != "" {
		// --multiplexer on a project that exists: the setting changes
		// first, and sticks (I-502).
		before := multiplexer.Normalize(res.Project.Multiplexer)
		if err := switchMultiplexer(ctx, e, res.Project, opts.Multiplexer); err != nil {
			return err
		}
		if res.Project.State == "running" && multiplexer.Normalize(res.Project.Multiplexer) != before {
			runningMux = before
		}
	}
	if !attachOnly && res.Project != nil && opts.SetAgent && res.Project.AgentDefault != opts.Agent {
		// --agent without -p on a project that exists: it sticks.
		got, err := e.Client.PatchProject(ctx, res.Project.ID, PatchProjectRequest{AgentDefault: &opts.Agent})
		if err != nil {
			return err
		}
		res.Project.AgentDefault = opts.Agent
		if got != nil && got.AgentDefault != "" {
			res.Project.AgentDefault = got.AgentDefault
		}
	}
	project := res.Project
	// made is the project this command created, until the sync or carry
	// reaches it. Ctrl-C before then: it is this command's own and nothing
	// has used it, so the directory does not keep it (the next plain run
	// would land on it unasked) and one line says it exists (I-575).
	var made *Project
	created := false // this run made the machine, so its sync copies the checkout
	defer func() {
		if made != nil && retErr != nil && ctx.Err() != nil {
			retErr = interruptedCreate(e, made)
		}
	}()
	if project == nil {
		if attachOnly {
			return errNoProject(res, e.Command)
		}
		if opts.Sync && opts.Temp == 0 {
			// sync sends a checkout to its machine; it never makes one on
			// its own (I-1532). --temp is the explicit request for one.
			if err := confirmSyncCreate(ctx, e, res.CreateRemote(), opts, pr); err != nil {
				return err
			}
		}
		personal.finish(ctx, e)
		project, err = createProjectForRun(ctx, e, res.CreateRemote(), opts, pr)
		if err != nil {
			return err
		}
		made = project
		created = true
	}

	endEnsure := timeSpan("phase ensure-running")
	// resolveProject read the project from the api a moment ago; a
	// second read before acting on its state is a round trip for nothing
	// (DECISIONS I-223). A project just created is read again.
	fresh := res.Project != nil
	wasRunning := fresh && project.State == "running" && !guestdDead(project)
	if attachOnly {
		if !fresh {
			p, err := e.Client.GetProject(ctx, project.ID)
			if err != nil {
				return err
			}
			*project = *p
		}
		if err := startToWork(ctx, e, project, pr); err != nil {
			return err
		}
	} else if err := ensureRunningFrom(ctx, e, project, pr, fresh); err != nil {
		return err
	}
	// The probe that stands in for the sync's own: the early one, or the
	// one started when the guest came up (I-237), which replaced it.
	early = e.early
	early.settle(ctx, e, project, wasRunning)

	endEnsure()
	e.acted = project
	if !attachOnly {
		personal.finish(ctx, e)
		if opts.NoPersonal && !project.PersonalOptOut {
			e.optOutPersonal(ctx, project)
		}
	}
	tz := laptopTZ()
	tzSaved := saveProjectTZ(ctx, e, project, tz)
	// Every way out waits for it (or cancels it), a refusal included.
	defer tzSaved()

	pr.Phase("Connecting to "+project.Slug, "")
	endConnect := timeSpan("phase connect")
	target, err := connect(ctx, e, project)
	if err != nil {
		return err
	}
	endConnect()
	pr.End()
	_, _ = fmt.Fprintf(e.Out, "Connected to %s%s\n", project.Slug, classNote(project))
	made = nil
	idleNote(project.ID)
	// Another checkout of the machine (I-480): the folder's, or the one
	// PROJECT:CHECKOUT names. --on the first time makes it.
	target.Checkout = res.Checkout
	if !attachOnly && opts.On != "" && res.Checkout == "" {
		name, err := e.addCheckout(ctx, target, project)
		if err != nil {
			return err
		}
		target.Checkout = name
	}

	helper := sessionOptions{Slug: project.Slug, Target: target.Args, TZ: tz, HomeDir: e.HomeDir, Forward: os.Getenv(forwardEnvOff) != "1", Bridge: opts.Bridge || len(opts.BridgeAllow) > 0, BridgeAllow: opts.BridgeAllow, Checkout: target.Checkout, OpenURLs: laptopOpensURLs()}
	if skip, _, _ := e.Cfg.loginSkip(project.Slug); skip[mcpLogin] {
		helper.MCPOff = true // I-556: attach honours the off switch too
	}
	helper.MCP = e.Cfg.mcpForward(project.Slug) // I-557
	if helper.Forward {
		helper.Reverse = e.Cfg.forwardReverse(project.Slug) // I-1104
	}
	// This folder's checkout on the machine: the machine's own (the same
	// remote), or another one the folder is (I-480), not one that
	// PROJECT:CHECKOUT named from elsewhere.
	folderIsCheckout := res.Remote != "" && sameRemote(project.RemoteURL, res.Remote)
	if opts.Repo != "" {
		// --repo's remote is the flag's, not this folder's.
		folderIsCheckout = folderIsCheckout && defaultResolveDeps().RemoteFor(e.Cwd) == res.Remote
	}
	if target.Checkout != "" {
		folderIsCheckout = !strings.Contains(e.resolveArg(opts.ProjectArg), ":")
	}
	if root := gitRepoRoot(e.Cwd); root != "" && folderIsCheckout {
		// The git carry needs the project's own checkout: its includeIf
		// rules and identity are what the guest should get, and a run
		// from anywhere else would carry some other repository's.
		helper.RepoDir = root
	}
	// What runs the machine's terminals now (I-509): the guest says, asked
	// once and only by a prompt or an attach, so a sync costs no ssh.
	var muxOnce muxer
	muxNow := func() (muxer, error) {
		if muxOnce == nil {
			m, err := muxFor(ctx, target, project)
			if err != nil {
				return nil, err
			}
			muxOnce = m
		}
		return muxOnce, nil
	}
	attach := func(window string, named bool) error {
		mux, err := muxNow()
		if err != nil {
			return err
		}
		helper.Multiplexer = mux.Name()
		release := e.herdrSyncFor(ctx, project, mux.Name() == multiplexer.Herdr)
		defer release()
		defer e.keepTokenFresh()()
		return mux.Attach(e, attachReq{Ctx: ctx, Target: target, Project: project, Window: window, Named: named, TZ: tz, RepoDir: helper.RepoDir, Renew: renewFor(e, project), Release: release, Helper: helper})
	}
	if attachOnly {
		// The carry runs beside the attach, never before it (I-195).
		helper.Carry = true
		e.addReposeRemote(ctx, project, target, nil) // I-272
		tzSaved()
		if l := tempLine(project, time.Now()); l != "" {
			_, _ = fmt.Fprintln(e.ErrOut, l)
		}
		if opts.Session == "" {
			if err := noTerminalAttach(project, opts.Window); err != nil {
				return err
			}
			return attach(opts.Window, opts.Window != "")
		}
		// `attach --session` is the one thing an attach does before the
		// terminal is handed over: the user asked for a conversation to
		// be here, and a window that opened on nothing would be the
		// wrong answer (DECISIONS I-1328).
		mux, err := muxNow()
		if err != nil {
			return err
		}
		co, err := guestCheckoutName(ctx, target, project.Slug)
		if err != nil {
			return err
		}
		pr.Phase(sessionImportStep, "")
		b, err := e.bringSession(ctx, target, opts.Session, helper.RepoDir, guestHomePath(co))
		if err != nil {
			pr.Fail()
			return err
		}
		pr.End()
		if l := b.line(sessionBare, false); l != "" {
			_, _ = fmt.Fprintln(e.Out, l)
		}
		if b.Window != "" {
			// Already open there: the attach lands on it (I-1328).
			return attach(b.Window, true)
		}
		// The laptop's .mcp.json answers are read with the carry, which
		// on an attach runs beside it; the window still gets the folder
		// trust (I-486).
		w, err := e.startAgentFor(ctx, pr, target, project, opts, mux, &co, mcpApprovals{}, b.ID, b.Dir)
		if err != nil {
			return err
		}
		return attach(w, true)
	}

	// The GitHub choice, once per laptop (DECISIONS I-1338), before any
	// login is copied: the question is about what is about to travel.
	if err := e.askGithubChoice(ctx); err != nil {
		return err
	}

	// The machine's checkout, as its sync or carry found it (I-368).
	var checkout *string
	// The laptop's .mcp.json answers for this repository, which the agent
	// window's trust write copies (I-556); read with the carry.
	var mcpAppr mcpApprovals
	if skipSync {
		switch noRepo {
		case gitInitTooBig:
			_, _ = fmt.Fprintln(e.Out, "Nothing was synced: this folder isn't a git repository, and it holds over 500 MB or 100,000 files, more than one sync sends.")
		case gitInitNotAsked:
			_, _ = fmt.Fprintln(e.Out, "Not a git repository, so nothing was synced.")
		}
		checkout = e.carryWithoutSync(ctx, target, project, helper.RepoDir, tz)
	} else if !opts.NoSync && !homeRun {
		repoRoot := gitRepoRoot(e.Cwd)
		if repoRoot == "" {
			repoRoot = e.Cwd
		}
		// After the first sync `run` only copies logins and the carry
		// (I-367), and a phase called Syncing then was false (I-633).
		if opts.Sync || created {
			pr.Phase("Syncing", "")
		} else {
			pr.Phase("Copying logins", "")
		}
		endSync := timeSpan("phase sync")
		skip, chosen := e.loginSkipFor(ctx, project.Slug)
		// Tool logins, the git identity and the carry run first in the
		// sync's apply ssh, so the checkout lands in a guest whose git
		// already knows the user and how to reach the remote (I-150), and
		// the carry costs no round trip (I-195..I-198, I-224).
		// The laptop's side of the carry (the .env walk, git config, the
		// Claude files) is read while the probe's ssh is in flight, not
		// before it (review of workstream 15, item 7).
		type builtEnv struct {
			envs []envFile
			err  error
		}
		envDone := make(chan builtEnv, 1)
		go func() {
			envs, err := buildEnvCarry(repoRoot)
			envDone <- builtEnv{envs, err}
		}()
		type builtCarry struct {
			gc      *gitCarry
			gcErr   error
			cc      *claudeCarry
			mc      *mcpCarry
			mcNotes []string
		}
		carryDone := make(chan builtCarry, 1)
		go func() {
			var b builtCarry
			b.gc, b.gcErr = buildGitCarry(repoRoot, e.HomeDir)
			b.cc, _ = buildClaudeCarry(e.HomeDir)
			b.mc, b.mcNotes = buildMCPCarry(e.HomeDir, gitRepoRoot(repoRoot), project.Slug, target.Checkout) // I-556
			carryDone <- b
		}()
		waitEnv := func() []envFile {
			b := <-envDone
			if b.err != nil {
				e.warn("Could not list your .env files (%s); none were sent.", oneLine(b.err.Error()))
			}
			return b.envs
		}
		// Another checkout has the folder's own remote, not the machine's
		// (I-480). A temporary machine has no remote_url on the api so later
		// runs never match it by remote (I-351), but still keeps its
		// checkout's origin remote on the guest when known (I-1918).
		remoteURL := syncRemoteURL(project, target.Checkout, res.Remote, repoRoot, defaultResolveDeps().RemoteFor)
		// Carry lines print only when they change (DECISIONS I-618).
		noted := newCarryNoter(e.Dir, project.ID)
		summary, err := syncGuest(ctx, target, repoRoot, project.Slug, SyncOptions{
			StashRemote: opts.StashRemote, DiscardRemote: opts.DiscardRemote, FirstOnly: !opts.Sync,
			Exclude: e.Cfg.SyncExclude, NoRemote: remoteURL == "", RemoteURL: remoteURL,
			EnvLater: waitEnv,
			EnvOff:   skip[envLogin],
			Probe:    early.forProject(),
			Choose:   overlapAsker(e, opts),
			Progress: pr,
			Carry: func(markers map[string]string) (*credCarry, error) {
				b := <-carryDone
				gc, cc := b.gc, b.cc
				if b.mc != nil && !skip[mcpLogin] {
					mcpAppr = b.mc.Approvals
				}
				if b.gcErr != nil {
					e.warn("Could not read your git config (%s); the machine keeps its own.", oneLine(b.gcErr.Error()))
				}
				if gc != nil {
					for _, n := range gc.Notes {
						noted.warn(e, n)
					}
				}
				if cc != nil {
					for _, n := range cc.Notes {
						noted.warn(e, n)
					}
				}
				for _, n := range b.mcNotes {
					noted.warn(e, n)
				}
				return buildCredentialsAndCarry(e.HomeDir, repoRoot, credSyncOptions{
					RemoteURL: remoteURL,
					Skip:      skip,
					Kept: func(label string) {
						noted.warn(e, keptLoginLine(label))
					},
				}, carryOptions{TZ: tz, Git: gc, Claude: cc, MCP: b.mc, NoBuilds: noBuilds(project), Markers: markers})
			},
		})
		if err != nil {
			return err
		}
		endSync()
		pr.End()
		if summary.ShallowGraft != "" || len(summary.PendingShallow) > 0 {
			startHistoryUpload(e, historyUploadReq{
				Target:   target,
				RepoDir:  repoRoot,
				Slug:     project.Slug,
				Checkout: summary.Checkout,
				Head:     summary.Head,
				Branch:   summary.Branch,
				Track:    summary.ShallowTrack,
			})
		}
		checkout = &summary.Checkout
		if !summary.Skipped && target.Checkout == "" {
			e.linkExplicitSync(project, opts)
		}
		// A project named on the command line is named in the line's
		// command too: a bare `repose sync` here may mean another (I-631).
		named := ""
		if opts.Name != "" || opts.ProjectArg != "" {
			named = project.Slug
		}
		if l := syncResultLine(summary, opts.NoAttach, named); l != "" {
			_, _ = fmt.Fprintln(e.Out, l)
			if summary.Skipped && !opts.NoAttach {
				// The attach covers the terminal: the multiplexer shows
				// the line too (DECISIONS I-618).
				helper.Messages = append(helper.Messages, l)
			}
		}
		if summary.Created {
			_, _ = fmt.Fprintf(e.Out, "Checkout: %s on the machine\n", tildePath(summary.Checkout))
		}
		for _, w := range summary.Warnings() {
			_, _ = fmt.Fprintln(e.ErrOut, w)
		}
		noted.print(e, summary.Copied, skip, chosen, summary.Carried)
	} else {
		checkout = e.carryWithoutSync(ctx, target, project, helper.RepoDir, tz)
		if opts.Repo != "" && project.CloneRepository != nil && (checkout == nil || *checkout == "") {
			// The machine clones its repository at its start, with the
			// logins just copied too (I-1968): the agent and the
			// terminal open in the checkout it makes.
			name, err := e.waitClone(ctx, target, project, pr)
			if err != nil {
				return err
			}
			checkout = &name
			_, _ = fmt.Fprintf(e.Out, "Checkout: %s on the machine\n", tildePath(name))
		}
	}
	// The machine has its checkout now: point this checkout's `repose`
	// remote at it (I-272).
	e.addReposeRemote(ctx, project, target, checkout)
	// The machine's own checkout, not one `run --on` added (I-480).
	if checkout != nil && target.Checkout == "" {
		e.noteCheckout(ctx, project, *checkout)
	}
	if !skipSync && !opts.NoSync && !homeRun && target.Checkout == "" && checkout != nil {
		e.addSecondMachineRemote(project, *checkout)
	}
	// The checkout's repose.nix is the machine's configuration (I-489),
	// on a Nix machine only: an erofs one takes no Nix file, so the run
	// and the sync leave it unsent and say nothing (I-1488).
	if !skipSync && !opts.NoSync && !homeRun && !isErofs(project) {
		e.applyRepoConfig(ctx, project, gitRepoRoot(e.Cwd), opts.Temp > 0 || project.ExpiresAt != nil)
	}

	// A GitHub token in its last week, from what the account last said
	// (DECISIONS I-1342). It belongs where the user is, not only in
	// `repose github status`: an agent that meets a 401 overnight is the
	// loss this prevents. From the cache, so it costs no api call.
	if l := e.ghExpiryWarnOnce(time.Now()); l != "" {
		e.warn("%s", l)
	}

	// One Claude Code conversation of this laptop (DECISIONS I-1328),
	// after the sync: the rewrite inside it maps the laptop's checkout
	// onto the machine's, which only the sync or the carry's probe
	// knows.
	resume, resumeDir, reuse := "", "", ""
	if opts.Session != "" {
		co := ""
		if checkout != nil {
			co = *checkout
		} else if n, err := guestCheckoutName(ctx, target, project.Slug); err != nil {
			return err
		} else {
			co = n
		}
		pr.Phase(sessionImportStep, "")
		b, err := e.bringSession(ctx, target, opts.Session, helper.RepoDir, guestHomePath(co))
		if err != nil {
			pr.Fail()
			return err
		}
		pr.End()
		resume, resumeDir = b.ID, b.Dir
		if b.Window != "" {
			// Already open there (I-1328): the prompt goes to that
			// window and no second claude starts on one transcript.
			reuse, opts.Window = b.Window, b.Window
		}
		if l := b.line(sessionBare, opts.Sync); l != "" {
			_, _ = fmt.Fprintln(e.Out, l)
		}
	}

	window := ""
	if opts.Window != "" && opts.Prompt != "" {
		// Typed into an agent already there: an answer to its question,
		// or a follow-up (I-639).
		mux, err := muxNow()
		if err != nil {
			return err
		}
		if _, err := runSSH(ctx, target, mux.TypeScript(project.Slug, opts.Window, opts.Prompt), nil); err != nil {
			var se *sshError
			switch {
			case errors.As(err, &se) && se.ExitCode == typeExitNoWindow:
				return noWindow(project.Slug, opts.Window, mux.Unit())
			case errors.As(err, &se) && se.ExitCode == typeExitNotSubmitted:
				// Typed and not taken (I-752): the prompt is in the
				// input, and saying nothing is the defect.
				if opts.NoAttach {
					return exitCausef(ExitGeneric, errPromptNotSubmitted, "The %s %s did not take your prompt; it is in its input. `repose attach %s -w %s`, then press Enter.", opts.Window, mux.Unit(), project.Slug, opts.Window)
				}
				_, _ = fmt.Fprintf(e.ErrOut, "The %s %s did not take your prompt; it is in its input. Press Enter in the %s that opens.\n", opts.Window, mux.Unit(), mux.Unit())
			default:
				return stepFailed("type into "+opts.Window, err, "")
			}
		}
		window = opts.Window
	} else if opts.Prompt != "" || (resume != "" && reuse == "" && !opts.Sync) {
		mux, err := muxNow()
		if err != nil {
			return err
		}
		w, err := e.startAgentFor(ctx, pr, target, project, opts, mux, checkout, mcpAppr, resume, resumeDir)
		if err != nil {
			return err
		}
		window = w
	}
	if reuse != "" {
		// The conversation's own window, which this run did not open
		// (I-1328): the attach lands there, and a run that does not
		// attach says where it is, as a started agent does.
		if window == "" {
			window = reuse
		}
		if opts.NoAttach && !opts.Sync {
			unit := "window"
			if mux, err := muxNow(); err == nil {
				unit = mux.Unit()
			}
			_, _ = fmt.Fprintf(e.Out, "%s: %s\n", capitalize(unit), reuse)
		}
	}

	if !opts.Sync {
		// `repose sync` ends on its sync line (DECISIONS I-628).
		if l := namesFailedLines(project); l != "" {
			_, _ = fmt.Fprintln(e.ErrOut, l)
		} else {
			_, _ = fmt.Fprintf(e.ErrOut, "Ready in %s.\n", fmtElapsed(pr.Total()))
		}
	}
	if l := sizedDownLine(project); l != "" {
		// Started smaller than it would be on its own (I-1680).
		_, _ = fmt.Fprintf(e.ErrOut, "%s %s\n", project.Slug, l)
	}
	if l := tempLine(project, time.Now()); l != "" {
		_, _ = fmt.Fprintln(e.ErrOut, l)
	}
	tzSaved()
	if opts.NoAttach {
		// A sync ends here. The sidebar takes the project by its stored
		// multiplexer, by the old one when this command switched a
		// running machine, or by the guest's answer when a prompt asked;
		// the adds finish before the command does.
		runsHerdr := multiplexer.Normalize(project.Multiplexer) == multiplexer.Herdr
		if runningMux != "" {
			runsHerdr = runningMux == multiplexer.Herdr
		}
		if muxOnce != nil {
			runsHerdr = muxOnce.Name() == multiplexer.Herdr
		}
		release := e.herdrSyncFor(ctx, project, runsHerdr)
		release()
		waitHerdrAdds(30 * time.Second)
		return nil
	}
	return attach(window, false)
}

// linkExplicitSync remembers this directory for project after `repose
// sync PROJECT` (or `--project`, or a run's first sync) laid the
// directory's work into it, when nothing else can find it: the directory
// has no git remote, neither has the project, and the directory has no
// project of its own in the cache. The next plain `repose sync` here then
// lands on the same machine instead of creating one named after the
// directory (DECISIONS I-575, narrowing I-152 for this case).
func (e *Env) linkExplicitSync(project *Project, opts RunOptions) {
	explicit := e.resolveArg(opts.ProjectArg)
	if explicit == "" {
		explicit = opts.Name // `repose sync NAME` (I-603)
	}
	if opts.Temp > 0 || project.ExpiresAt != nil {
		return // a temporary machine is reached by name only (I-351)
	}
	if explicit == "" || strings.Contains(explicit, ":") || project.RemoteURL != "" || e.extraCheckout() != nil {
		return
	}
	deps := defaultResolveDeps()
	if deps.RemoteFor(e.Cwd) != "" {
		return
	}
	key := dirKey(e.Cwd, deps)
	if _, ok := e.Cache.ByDir[key]; ok {
		return
	}
	if e.Cache.ByDir == nil {
		e.Cache.ByDir = map[string]string{}
	}
	e.Cache.ByDir[key] = project.ID
	if err := e.saveCache(); err != nil {
		e.warn("Could not save %s (%s).", projectsPath(e.Dir), oneLine(err.Error()))
	}
}

// interruptedCreate is runRun's error when Ctrl-C came after it created
// p and before anything used it (DECISIONS I-575): the directory's cache
// forgets p, so the next plain run here does not land on it unasked, and
// the line names it. The api has no cancel for a create in flight, so the
// project stays until the user removes it.
func interruptedCreate(e *Env, p *Project) error {
	e.forgetProjectOnDisk(p.ID)
	return interruptedCreated(p.Slug)
}

// forgetProjectOnDisk removes every cache entry for id, in e.Cache and
// in projects.json as it is on disk: a save of e.Cache only removes what
// its load had (mergeInto), and this command's own saves may have added
// entries since.
func (e *Env) forgetProjectOnDisk(id string) {
	forgetProject(&e.Cache, id)
	disk, err := loadProjectsCache(e.Dir)
	if err == nil {
		forgetProject(&disk, id)
		err = saveProjectsCache(e.Dir, disk)
	}
	if err != nil {
		e.warn("Could not save %s (%s).", projectsPath(e.Dir), oneLine(err.Error()))
	}
}

func interruptedCreated(slug string) error {
	return exitf(ExitInterrupted, "Interrupted. %s was created and stays on your account; `repose rm %s` removes it.", slug, slug)
}

// createLookupWait bounds interruptedInFlight's lookup: the user pressed
// Ctrl-C to stop waiting.
var createLookupWait = 2 * time.Second

// interruptedInFlight is createProjectForRun's error when Ctrl-C cut its
// create request short (DECISIONS I-575): one short lookup by name says
// whether the api made the project. Only one made moments ago counts, so
// an older project of the same name (the create would have been refused
// as a conflict) is never named for `repose rm`. A lookup that finds
// nothing cannot rule out a create the api is still finishing.
func interruptedInFlight(e *Env, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), createLookupWait)
	defer cancel()
	if p, err := findByName(ctx, e.Client, name); err == nil && p != nil && justCreated(p) {
		return interruptedCreated(p.Slug)
	}
	return exitf(ExitInterrupted, "Interrupted. %s may have been created; `repose ls` shows it.", name)
}

// justCreated is whether p is a project a create made moments ago: still
// being created or built, or created in the last two minutes.
func justCreated(p *Project) bool {
	switch p.State {
	case "creating", "building":
		return true
	}
	return !p.CreatedAt.IsZero() && time.Since(p.CreatedAt) < 2*time.Minute
}

// syncResultLine is what a run prints about its sync. With nothing new on
// the laptop (the apply skipped, I-224, I-248) a run that attaches says
// nothing (I-303); `repose sync` and --no-attach have nothing else to
// say, so they say that.
func syncResultLine(s *SyncSummary, noAttach bool, named string) string {
	switch {
	case s.Skipped && s.LaptopAhead:
		return laptopAheadLine(s, named)
	case s.Skipped:
		return ""
	case !s.Unchanged && !s.GuestAhead && s.Took > 0:
		// The sync's own time, as a ✓ line ends with its phase's (I-715).
		return s.String() + "  " + fmtElapsed(s.Took)
	case !s.Unchanged:
		return s.String()
	case noAttach:
		return nothingNewLine
	}
	return ""
}

// laptopAheadLine is what a run that left the machine's checkout alone
// says when the laptop has work the machine never took (I-367).
func laptopAheadLine(s *SyncSummary, named string) string {
	var parts []string
	if s.Modified > 0 {
		parts = append(parts, fmt.Sprintf("%d modified", s.Modified))
	}
	if s.Untracked > 0 {
		parts = append(parts, fmt.Sprintf("%d untracked", s.Untracked))
	}
	switch {
	case s.Commits == 1:
		parts = append(parts, "1 commit")
	case s.Commits > 1:
		parts = append(parts, fmt.Sprintf("%d commits", s.Commits))
	}
	cmd := "repose sync"
	if named != "" {
		cmd += " " + named
	}
	return fmt.Sprintf("Not synced: your laptop has work the machine doesn't (%s). `%s` sends it.", strings.Join(parts, ", "), cmd)
}

// saveProjectTZ moves the project's stored zone to the laptop's when they
// differ (I-198), so the next start's SetupProject writes the zone this
// command puts in the running guest. It runs beside the connect; the
// returned wait is called before the attach and gives it at most two
// seconds, since a missed update only means the next start writes the
// old zone until the next run fixes it again.
func saveProjectTZ(ctx context.Context, e *Env, project *Project, tz string) (wait func()) {
	if tz == "" || (project.TZ != nil && *project.TZ == tz) {
		return func() {}
	}
	done := make(chan struct{})
	// Cancelled when the wait gives up, so the request does not outlive
	// the command (the process exit would end it anyway; a test's fake
	// api would otherwise close with it in flight).
	pctx, cancel := context.WithCancel(ctx)
	go func() {
		defer close(done)
		z := tz
		_, _ = e.Client.PatchProject(pctx, project.ID, PatchProjectRequest{TZ: &z})
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				cancel()
				<-done
			}
			cancel()
		})
	}
}

// connect is steps 3 and 4: the certificate and config, then the first
// connection (which, with multiplexing, is the one every later ssh in
// this command rides). It warns when the alias does not work from a
// plain terminal and uses the generated config directly in that case.
func connect(ctx context.Context, e *Env, project *Project) (sshTarget, error) {
	if t, ok := e.early.connected(ctx, e, project); ok {
		return t, nil
	}
	if t, ok, err := connectFast(ctx, e, project); ok {
		return t, err
	}
	endAPI := timeSpan("connect api (me, projects)")
	// The two reads are independent: one round trip, not two (I-223).
	var me *Me
	var meErr error
	meDone := make(chan struct{})
	go func() {
		defer close(meDone)
		me, meErr = e.Client.GetMe(ctx)
	}()
	allProjects, err := e.Client.ListProjects(ctx)
	<-meDone
	if meErr != nil {
		return sshTarget{}, meErr
	}
	if err != nil {
		return sshTarget{}, err
	}
	endAPI()
	e.listed = allProjects
	// The account's GitHub answer, cached for the runs that make no api
	// call of their own (DECISIONS I-1340).
	e.rememberAccount(me)
	params := certParams{Handle: me.Handle, Projects: allProjects, CheckAlias: e.TargetFor == nil}
	endCert := timeSpan("connect cert+ssh files")
	cr, err := ensureCert(ctx, e.Client, params, nil)
	if err != nil {
		return sshTarget{}, err
	}
	endCert()
	target := e.target(project.Slug)
	if cr.AliasProblem != "" {
		e.warn("warning: %s\n(repose itself uses ~/.ssh/repose/config directly until then.)", cr.AliasProblem)
		if e.TargetFor == nil {
			if sd, err := sshDir(); err == nil {
				target = sshTarget{Args: []string{"-F", filepath.Join(sd, "config"), project.Slug + ".repose"}}
			}
		}
	}
	defer timeSpan("connect first ssh")()
	// A frozen machine is woken inside the gateway's dial (I-822), which
	// can take most of the short wait on its own.
	e.waitFrozen(project)
	slow, done := e.connectingPhase(project)
	defer done()
	err = waitForSSH(ctx, target, e.sshWait(), slow, certRefusalHandler(func() error {
		params.Force = true
		_, err := ensureCert(ctx, e.Client, params, nil)
		return err
	}))
	if errors.Is(err, errHostOffline) {
		return sshTarget{}, offlineError(ctx, e, project)
	}
	if err != nil {
		return sshTarget{}, err
	}
	return target, nil
}

// sshWait is how long this command waits for the machine's first ssh
// answer: a minute after it started or created the machine, else
// sshWaitShort (I-634).
//
// A frozen machine counts as the first case. It is `running`, so a
// command that found it running would take the 15 s of sshWaitShort --
// and the gateway spends up to its own wake budget before the dial it
// then has to make, which can be most of that 15 s on one attempt. The
// machine is fine; the user would read "did not answer ssh" about a
// machine whose processes are all still there (DECISIONS I-822).
func (e *Env) sshWait() time.Duration {
	if e.longSSHWait {
		return sshWaitTimeout
	}
	return sshWaitShort
}

// waitFrozen gives a machine the api reports frozen the long first-ssh
// wait, because the gateway wakes it inside the dial.
func (e *Env) waitFrozen(p *Project) {
	if resting(p) {
		e.longSSHWait = true
	}
}

// connectingPhase is the "Connecting to SLUG" phase a slow first ssh
// shows (I-634), "Thawing SLUG" for a frozen machine (I-1818): a spinner on a terminal, a line and the heartbeat off
// one. A command already in a phase (run's own) keeps it. done ends the
// phase, if slow started one.
func (e *Env) connectingPhase(p *Project) (slow func(), done func()) {
	slug := p.Slug
	verb := "Connecting to "
	if frozenTier(p) {
		// A frozen machine's memory is read back from disk before it
		// answers (DECISIONS I-1818).
		verb = thawingWord + " "
	}
	var started *progress
	slow = func() {
		if e.JSON {
			return
		}
		pr := e.active
		if pr == nil {
			pr = e.newProgress()
		}
		if pr.busy() {
			return
		}
		pr.Phase(verb+slug, "")
		started = pr
	}
	return slow, func() { started.End() }
}

// The gateway's refusals that are about the certificate itself
// (docs/interfaces/ssh-gateway.md, internal/gateway/server.go): a fresh
// certificate can fix these. The others (busy, rate limited, the control
// plane, a guest not accepting yet, a stopped or unknown project) cannot,
// and must not spend the one re-issue.
var (
	certRefusals = []string{
		"certificate revoked", "certificate expired", "certificate not yet valid",
		"certificate not signed by the repose ca", "certificate required", "certificate not valid for this project",
	}
	otherRefusals = []string{
		"gateway busy", "too many open connections", "too many authentication attempts", "cannot reach control plane",
		"not accepting connections yet", "is stopped", "no such project", "login name must be",
		// The two route refusals (I-721). Neither is about the
		// certificate, and before this both fell through to the bare
		// "permission denied" below and spent connect's one forced
		// re-issue on a machine whose address the api did not hold.
		"the control plane cannot reach", "repose has no address for it",
	}
)

// isCertRefusal reports whether ssh's failure is the gateway refusing the
// certificate: one of its certificate banners, or a bare `Permission
// denied` with none of its other banners (a gateway too old to say).
func isCertRefusal(se *sshError) bool {
	if se.ExitCode != 255 {
		return false
	}
	s := strings.ToLower(se.Stderr)
	for _, m := range certRefusals {
		if strings.Contains(s, m) {
			return true
		}
	}
	for _, m := range otherRefusals {
		if strings.Contains(s, m) {
			return false
		}
	}
	return strings.Contains(s, "permission denied")
}

// certRefusalHandler is connect's answer to a refused connection
// (DECISIONS I-175): the first certificate refusal (revoked, expired, a
// CA rotation, a project the certificate predates) gets one forced
// re-issue and an immediate retry; a certificate refusal after that ends
// the wait at once with what the gateway said, instead of 60 s of retries
// ending in "SSH did not answer". Any other refusal keeps waiting.
func certRefusalHandler(reissue func() error) func(*sshError) (bool, error) {
	reissued := false
	return func(se *sshError) (bool, error) {
		if !isCertRefusal(se) {
			return false, nil
		}
		if !reissued {
			reissued = true
			if err := reissue(); err != nil {
				return false, err
			}
			return true, nil
		}
		return false, exitf(ExitGeneric, "The gateway refused a certificate issued just now (%s). `repose login` as the account that owns the project, and try again.", sshStderrDetail(se.Stderr))
	}
}

// warn prints one warning to stderr.
func (e *Env) warn(format string, args ...any) {
	if e.active != nil {
		_, _ = fmt.Fprintf(e.active, format+"\n", args...)
		return
	}
	_, _ = fmt.Fprintf(e.ErrOut, format+"\n", args...)
}

// hasOAuthSecret reports whether the machine gets CLAUDE_CODE_OAUTH_TOKEN,
// the project's own or the account's (I-697).
func hasOAuthSecret(ctx context.Context, c *Client, projectID string) (bool, error) {
	secrets, err := c.ListSecrets(ctx, projectID)
	if err != nil {
		return false, err
	}
	account, err := c.ListAccountSecrets(ctx)
	if err != nil {
		// An api from before I-697 has no account secrets.
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 404 {
			return false, err
		}
	}
	for _, s := range append(secrets, account...) {
		if s.Name == "CLAUDE_CODE_OAUTH_TOKEN" {
			return true, nil
		}
	}
	return false, nil
}

// attachTmux is step 8 on tmux: ssh -t <slug>.repose tmux attach [-t
// <slug>:<window>]. On macOS and Linux ssh runs under the input proxy
// (I-280), which gets dropped files and Ctrl+V images to the session;
// repoDir is the laptop checkout that is ~/<slug> on the machine, "" when
// the attach is not from the project's own checkout. With
// REPOSE_INPUT_PROXY=0, on Windows, or without a terminal, the CLI process
// is replaced by ssh as before.
//
// tz, when known, travels as the session's TZ (sshd's AcceptEnv and the
// gateway pass it), so a base whose tmux takes TZ from the attaching
// client (update-environment) gets the laptop's zone rather than none.
//
// On the input-proxy path a dropped connection attaches again once the machine
// answers (I-469); renew, when not nil, is how a certificate that ended
// the connection by expiring (I-436) is replaced.
func attachTmux(t sshTarget, slug, window, tz, repoDir string, renew func(context.Context) error) error {
	colour := attachColour(os.Getenv("COLORTERM"), os.Getenv("TERM"))
	return attachSSH(t, slug, colour+attachCommand(slug, t.Checkout, window), colour+attachCommand(slug, t.Checkout, ""), tz, repoDir, renew)
}

// attachSSH is `ssh -t <target> <remote>` under the input proxy and the
// reattacher, whose attaches after a dropped connection run reremote, or
// ssh exec'd in place of the CLI where the proxy cannot run. tmux and
// herdr's third attach path (I-509) share it.
func attachSSH(t sshTarget, slug, remote, reremote, tz, repoDir string, renew func(context.Context) error) error {
	extra := []string{"-t"}
	if tz != "" {
		if err := os.Setenv("TZ", tz); err == nil {
			extra = append(extra, "-o", "SendEnv=TZ")
		}
	}
	if inputProxyEnabled() {
		args := append(append(append([]string{}, extra...), t.Args...), remote)
		re := newReattacher(t, slug, renew)
		re.args = append(append(append([]string{}, extra...), t.Args...), reremote)
		if handled, err := runInputProxy(args, newDropHandler(t, slug, repoDir), re); handled {
			return err
		}
	}
	return execReplaceSSH(t, extra, remote)
}

// attachColour is what goes before the guest-side attach command, given
// the laptop's COLORTERM and TERM. tmux gives a client 24-bit colour when
// the client's own COLORTERM says truecolor or 24bit, or when its TERM is
// one /etc/tmux.conf lists, and otherwise turns a pane's 24-bit colours
// into the nearest of 256. The guest's PAM environment sets
// COLORTERM=truecolor on every ssh session and overrides one sent with
// SendEnv, so the attach unsets it when the laptop's terminal did not say
// so: Apple's Terminal before macOS 26 then gets 256 colours instead of
// garbled ones (DECISIONS I-515). Known RGB TERMs keep COLORTERM=truecolor
// even when COLORTERM was stripped on the laptop, so a terminfo fallback
// to xterm-256color on an older guest still gets 24-bit colour (I-2102).
func attachColour(colorterm, termName string) string {
	switch strings.ToLower(colorterm) {
	case "truecolor", "24bit":
		return ""
	}
	if truecolourTerm(termName) {
		return ""
	}
	return "unset COLORTERM; "
}

// truecolourTerm reports whether termName is one of the 24-bit terminals
// /etc/tmux.conf declares RGB for (I-515, I-2102).
func truecolourTerm(termName string) bool {
	switch termName {
	case "xterm-ghostty", "ghostty", "xterm-kitty", "alacritty", "wezterm":
		return true
	}
	return strings.HasPrefix(termName, "foot") || strings.HasSuffix(termName, "-direct")
}

// attachCommand is the guest-side command of the attach. With a window
// (the agent `repose run -p PROMPT` just started), an agent that exited in
// the moment between its prompt and the attach has taken its window with
// it, and `tmux attach -t <slug>:<window>` failed with "can't find window"
// (I-304). The window is checked on the guest, in the same ssh, and when
// it is gone the attach goes to the session with one line saying why: on
// the terminal (seen after a detach) and in tmux's status line.
//
// Every attach sets the session's working directory to the checkout
// (`-c`), so a window opened with Ctrl-b c starts there even when the
// session began in the home directory before the first sync (I-368).
//
// In another checkout (extra, I-480) an attach with no window opens the
// checkout's own: the one of its windows ("<checkout>" or
// "<checkout>/...") used last, else a new shell window "<checkout>"
// there. A checkout the machine does not have is refused, exit 2.
func attachCommand(slug, extra, window string) string {
	co := checkoutVar(slug, extra) + attachTTYGuard + attachTermFallback
	if window == "" && extra != "" {
		missing := noCheckoutMsg(slug, extra)
		return co + fmt.Sprintf(`[ -d "$repose_co" ] || { printf '%%s\n' %[3]s >&2; exit 2; }
repose_w=$(tmux list-windows -t %[1]s -F '#{window_activity} #{window_name}' 2>/dev/null | while read -r a n; do case $n in %[2]s|%[2]s/*) printf '%%s %%s\n' "$a" "$n" ;; esac; done | sort -n | tail -n 1 | cut -d' ' -f2-)
if [ -z "$repose_w" ]; then repose_w=%[2]s; tmux new-window -d -t %[1]s -n "$repose_w" -c "$repose_co"; fi
`, shQuote(slug), shQuote(windowPrefix(extra)), shQuote(missing)) + tmuxAttachSession(slug, `="$repose_w"`, "")
	}
	if window == "" {
		return co + tmuxAttachSession(slug, "", "")
	}
	target := shQuote(tmuxWindowTarget(slug, window))
	msg := shQuote(fmt.Sprintf("The %s window closed before the attach: the agent in it exited. Attached to the session instead; start the agent again there.", window))
	return co + fmt.Sprintf("if tmux has-session -t %s 2>/dev/null; then\n%s\nfi\nprintf '%%s\\n' %s >&2\n", target, tmuxAttachSession(slug, tmuxWindowSuffix(window), ""), msg) +
		tmuxAttachSession(slug, "", msg)
}

// tmuxAttachSession is the guest-side attach of this terminal to the
// project's session, on window (a tmux window target after the colon,
// already quoted for the shell) or, with window "", on the window last
// used; msg, when not "", is a quoted line tmux shows for ten seconds.
// Each attach is a session of its own grouped with the project's
// (DECISIONS I-1067): the windows are shared, but each laptop picks its
// own current window, and with `aggressive-resize` a window is sized for
// the terminals looking at it rather than for every one attached. Two
// laptops on one machine had fought over one session's window and size.
// The grouped session goes when its terminal detaches, and a hook moves
// the project's session to the window it shows, so the next attach opens
// the window last used, as one session did. A session that is missing is
// attached to as before, so tmux's own refusal says so.
//
// A tmux before 3.5 (Ubuntu's 3.4, on an erofs base before 2026-11-30)
// crashes when a grouped session is destroyed on detach, and takes every
// window, agents included, with it (DECISIONS I-1166, I-1794). There the
// terminal attaches to the project's session itself, as before I-1067:
// one guest-side `tmux -V` in the same ssh decides, so no detach of an
// attach the CLI makes can crash that server.
func tmuxAttachSession(slug, window, msg string) string {
	sel, oldSel := "", ""
	if window != "" {
		sel = ` \; select-window -t "=$repose_s:"` + window
		oldSel = ` \; select-window -t ` + shQuote("="+slug+":") + window
	}
	if msg != "" {
		sel += ` \; display-message -d 10000 ` + msg
		oldSel += ` \; display-message -d 10000 ` + msg
	}
	recreatedMsg := shQuote("Previous tmux session ended (restarted or killed). Opened a fresh shell window.")
	return fmt.Sprintf(`if ! tmux has-session -t %[1]s 2>/dev/null; then
  tmux new-session -d -s %[2]s -n shell -c "$repose_co" || exec "${SHELL:-/bin/bash}" -l
  repose_recreated=1
fi
case $(tmux -V) in "tmux "[0-2].*|"tmux 3."[0-4]|"tmux 3."[0-4][a-z]) exec tmux attach -t %[1]s -c "$repose_co"%[5]s ;; esac
repose_s=%[2]s~$$
if [ "${repose_recreated:-}" = 1 ]; then
  exec tmux new-session -t %[1]s -s "$repose_s" -c "$repose_co" \; set-option destroy-unattached on \; set-hook session-window-changed %[3]s \; display-message -d 10000 %[6]s
fi
exec tmux new-session -t %[1]s -s "$repose_s" -c "$repose_co" \; set-option destroy-unattached on \; set-hook session-window-changed %[3]s%[4]s`,
		shQuote("="+slug), shQuote(slug), shQuote(`run-shell -b "tmux select-window -t '=`+slug+`:#{window_id}'"`), sel, oldSel, recreatedMsg)
}

// tmuxWindowSuffix is a window target's part after the colon, quoted for
// the shell: a number by index, a name exactly (tmuxWindowTarget).
func tmuxWindowSuffix(window string) string {
	if allDigits(window) {
		return shQuote(window)
	}
	return shQuote("=" + window)
}

// attachNamedCommand is the guest-side command of `attach --window`
// (I-606): the window the user named, by exact name or number, or exit
// 2 with noWindow's line when the session has no such window.
func attachNamedCommand(slug, extra, window string) string {
	target := shQuote(tmuxWindowTarget(slug, window))
	missing := fmt.Sprintf("%s has no window %s. `repose ps %s` lists them.", slug, window, slug)
	return checkoutVar(slug, extra) + fmt.Sprintf(`tmux has-session -t %[1]s 2>/dev/null || { printf '%%s\n' %[2]s >&2; exit 2; }
`, target, shQuote(missing)) + attachTTYGuard + attachTermFallback + tmuxAttachSession(slug, tmuxWindowSuffix(window), "")
}

// attachTTYGuard ends an attach that has no terminal before tmux sees
// it: `tmux attach -t session:window` makes the window the session's
// current one before it finds there is no terminal, so `attach -w
// claude-2 </dev/null` failed and still moved the next plain attach
// onto claude-2 (I-633).
const attachTTYGuard = `[ -t 0 ] || { echo 'Attaching needs a terminal, and this command has none.' >&2; exit 1; }
`

// attachTermFallback keeps the laptop's TERM when the guest knows it
// (so Ghostty, kitty and the rest keep native terminfo features on bases
// that ship them, I-512), and falls back to xterm-256color when the guest
// lacks an entry for it (existing Ubuntu bases before I-2102, or any
// laptop terminal whose terminfo is not on the guest yet). TERM=dumb, an
// unset TERM, and a guest without infocmp are left alone.
const attachTermFallback = `if [ -n "${TERM:-}" ] && [ "$TERM" != dumb ] && command -v infocmp >/dev/null 2>&1 && ! infocmp "$TERM" >/dev/null 2>&1; then export TERM=xterm-256color; fi
`

// The gateway's banners the CLI acts on (internal/gateway/server.go).
const (
	gatewayResting = " is frozen and wakes once you "
	// gatewayRestingOld is the same banner from an api before I-1820,
	// accepted for one release.
	gatewayRestingOld = " is resting and wakes once you "
	gatewayOffline    = " is on a host the control plane cannot reach right now"
	gatewayNotReady   = " is not accepting connections yet"
)

// errHostOffline is an ssh the gateway refused because the machine's host
// does not answer; the caller says which host (offlineError).
var errHostOffline = errors.New("host offline")

// gatewayFinal is the gateway's banner line in ssh's stderr that holds
// marker, "" when there is none.
func gatewayFinal(stderr, marker string) string {
	for _, l := range strings.Split(stderr, "\n") {
		if l = strings.TrimSpace(l); strings.Contains(l, marker) {
			return strings.TrimSuffix(l, ".")
		}
	}
	return ""
}

// offlineError is what a user reads when the machine's host is offline
// (review pass 2, P1-2): the host by name and the one thing to do.
func offlineError(ctx context.Context, e *Env, p *Project) error {
	who := "Its host"
	if p.HostName != "" {
		who = "Your host " + p.HostName
		if hs, err := e.Client.ListHosts(ctx); err == nil {
			for _, h := range hs {
				if h.Name == p.HostName && (h.Arch == "aarch64" || h.Arch == "arm64") {
					who = "Your Mac " + p.HostName
				}
			}
		}
	}
	return exitf(ExitGeneric, "%s is offline.\nWake it or turn it on; %s answers again once it is back.", who, p.Slug)
}

// waitForSSH is step 4: `ssh <target> true` until it answers, for up to
// sshWaitTimeout. onRefused is offered each ssh failure and returns true
// when it changed something worth an immediate retry (a re-issued
// certificate). A failure on the laptop's side, which waiting does not
// clear, ends the wait at once (DECISIONS I-625).
//
// slow, when set, is called once after the first failure, so the command
// can show that it is waiting (I-634).
func waitForSSH(ctx context.Context, t sshTarget, wait time.Duration, slow func(), onRefused func(*sshError) (bool, error)) error {
	deadline := time.Now().Add(wait)
	for first := true; ; first = false {
		err := runSSHOK(ctx, t, "true")
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			// Ctrl-C killed this ssh: not a missing ssh client.
			return ctx.Err()
		}
		if first && slow != nil {
			slow()
		}
		var se *sshError
		if errors.As(err, &se) && se.ExitCode == -1 {
			return exitf(ExitGeneric, "Could not run ssh: %v. repose needs the OpenSSH client (`ssh`) on your PATH.", se.Err)
		}
		if se != nil {
			if fix, ok := laptopSSHFault(se); ok {
				return exitf(ExitGeneric, "%s", strings.TrimSpace(fmt.Sprintf("ssh on this laptop failed before it reached %s: %s. %s", targetName(t), sshStderrDetail(se.Stderr), fix)))
			}
		}
		if se != nil {
			// The gateway's answer for a machine that waits for its Mac
			// to be unlocked, or for an offline host, is final: waiting
			// out the minute changed nothing and then said "did not
			// answer ssh", which was false (review pass 2, P1-2).
			if line := gatewayFinal(se.Stderr, gatewayResting); line != "" {
				return exitf(ExitGeneric, "%s.", line)
			}
			if line := gatewayFinal(se.Stderr, gatewayRestingOld); line != "" {
				return exitf(ExitGeneric, "%s.", line)
			}
			if gatewayFinal(se.Stderr, gatewayOffline) != "" {
				return errHostOffline
			}
		}
		if se != nil && onRefused != nil {
			retry, err := onRefused(se)
			if err != nil {
				return err
			}
			if retry {
				continue
			}
		}
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("%s did not answer in %d s.", targetName(t), int(wait.Seconds()))
			if se != nil {
				// The gateway's "not accepting connections yet" names an
				// internal noun and adds nothing to the line above.
				if detail := sshStderrDetail(se.Stderr); detail != "" && !strings.Contains(detail, gatewayNotReady) {
					msg += " ssh said: " + detail
				}
			}
			return exitf(ExitGeneric, "%s", msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sshRetryInterval):
		}
	}
}

// targetName is the machine an ssh target reaches, for a message.
func targetName(t sshTarget) string {
	if n := len(t.Args); n > 0 && strings.HasSuffix(t.Args[n-1], ".repose") {
		return strings.TrimSuffix(t.Args[n-1], ".repose")
	}
	return "The machine"
}

// laptopSSHFaults are ssh failures of the laptop's own: its config, its
// name lookup, its known_hosts. Each is the same a minute later, and the
// sentence names what fixes it. The first that matches ssh's stderr,
// lowercased, wins.
var laptopSSHFaults = []struct {
	match []string // all of these
	fix   string
}{
	{[]string{"too long for unix domain socket"}, controlPathFix},
	{[]string{"controlpath too long"}, controlPathFix},
	{[]string{"bad configuration option"}, "Fix the line ssh names in that file."},
	{[]string{"garbage at end of line"}, "Fix the line ssh names in that file."},
	{[]string{"bad owner or permissions on"}, "ssh refuses a config file that others can write; `chmod 600` the file it names."},
	// NAME.repose is a name only repose's ssh config gives; an ssh that
	// has not read it looks the name up in DNS.
	{[]string{"could not resolve hostname", ".repose:"}, "Your ~/.ssh/config does not include ~/.ssh/repose/config, which defines that name; add `Include ~/.ssh/repose/config` at its top."},
	// ssh's own line names the host that did not resolve (I-631).
	{[]string{"could not resolve hostname"}, ""},
	{[]string{"host key verification failed"}, "~/.ssh/repose/known_hosts does not match the gateway; delete it, and the next repose command writes it again."},
}

// controlPathFix: the socket path comes from repose's own ssh config
// (~/.ssh/repose/cm-%C, too long under a long home folder) or the user's.
const controlPathFix = "The ControlPath ssh uses is longer than a socket path may be; set a shorter one for Host *.repose in ~/.ssh/config, above its Include line."

// laptopSSHFault reports whether ssh failed on the laptop's side, and
// the fix.
func laptopSSHFault(se *sshError) (string, bool) {
	if se.ExitCode != 255 {
		return "", false
	}
	s := strings.ToLower(se.Stderr)
	for _, f := range laptopSSHFaults {
		all := true
		for _, m := range f.match {
			all = all && strings.Contains(s, m)
		}
		if all {
			return f.fix, true
		}
	}
	return "", false
}

// keepTokenFresh keeps the access token fresh while an attach runs
// (I-491) and returns the function that stops it. A token source that
// cannot refresh (tests, not logged in) makes it a no-op.
func (e *Env) keepTokenFresh() func() {
	if e.Client == nil {
		return func() {}
	}
	kf, ok := e.Client.Tokens.(interface{ KeepFresh(context.Context) })
	if !ok {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go kf.KeepFresh(ctx)
	return cancel
}

// renewFor is a dropped attach's certificate renewal (I-469): connect's
// slow path, which issues a certificate when the one on disk no longer
// covers the project and checks the machine answers.
func renewFor(e *Env, project *Project) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := connect(ctx, e, project)
		return err
	}
}

// startToWork is what attach, ssh and code do with a project that is not
// running: whatever run would do to bring it up, without a sync (I-631,
// review G7; ssh and code since I-641). A stopped machine starts, one in
// error restarts, a start, stop or restore in progress is waited for and
// then started, and a machine whose server is restarting is waited for
// (I-709). A machine stopped for abuse, or being destroyed, cannot.
func startToWork(ctx context.Context, e *Env, project *Project, pr *progress) error {
	if project.State == "running" && !project.HostUnreachable && !frozenTier(project) {
		return nil
	}
	switch project.State {
	case "running", "stopped", "error", "creating", "building", "starting", "stopping", "restoring":
		if abuseStopReason(project) != "" {
			return notRunningError(project)
		}
		return ensureRunningFrom(ctx, e, project, pr, true)
	}
	return notRunningError(project)
}

// hostWaitTimeout is how long a command waits for a machine's server
// to answer again: the api's own wait for a silent host
// (ops.HostUnreachableGrace), well past a restart with its machines
// frozen and restored. The server answers for the whole freeze (hostd
// stops after it), so what this has to cover is the power-off, the boot
// and the restore: about a minute plus the images' read, bounded by the
// thaw's window, which is under 6 minutes on host-01 (I-652, I-796).
var hostWaitTimeout = 10 * time.Minute

// waitHost waits while the api marks project's server unreachable
// (I-709). A server restarting freezes its running machines and brings
// them back as they were (I-652), and a stopped machine's disk is on
// that server, so nothing is started or restarted meanwhile: the start
// would be refused (lifecycle.UnreachableMessage), and the frozen machine
// needs none. It returns once the server answers; the caller then goes
// on from the state the machine is in by then.
func waitHost(ctx context.Context, e *Env, project *Project, pr *progress) error {
	started := time.Now()
	// Whose machine the user is waiting for: their own host by name,
	// because they are the one who turns it back on (DECISIONS I-1370).
	what := project.Slug + "'s server"
	if h, ok := hostsOffline(ctx, e.Client)[project.HostID]; ok {
		what = "your host " + h.Name
	}
	pr.Phase("Waiting for "+what+" to come back", "")
	for project.HostUnreachable {
		if time.Since(started) > hostWaitTimeout {
			pr.Fail()
			return exitf(ExitGuestNotRunning, "%s has not answered for %s. `repose status %s` shows when it is back.", what, fmtWait(hostWaitTimeout), project.Slug)
		}
		if err := sleepOrDone(ctx, 2*opPollInterval); err != nil {
			return err
		}
		p, err := e.Client.GetProject(ctx, project.ID)
		if err != nil {
			return err
		}
		*project = *p
	}
	// The machine's first ssh after a restore or a cold start may take
	// the whole minute.
	e.longSSHWait = true
	pr.End()
	return nil
}

// fmtWait is a whole wait as people say it: "10m", "1s".
func fmtWait(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}
	return fmt.Sprintf("%ds", int(d.Round(time.Second)/time.Second))
}

// ensureRunningFrom is step 2: wait out a create or start in flight,
// start a stopped (or errored) guest, and wait for the op, streaming the
// build log when the op carries one. Every phase shows on pr. fresh says
// *project was read from the api by this command a moment ago, and is
// acted on without reading it again.
func ensureRunningFrom(ctx context.Context, e *Env, project *Project, pr *progress, fresh bool) error {
	var err error
	var p *Project
	if !fresh {
		created := project.OpID
		if p, err = e.Client.GetProject(ctx, project.ID); err != nil {
			return err
		}
		*project = *p
		// A create that failed at once (no host with capacity) has
		// already left the project in error with no op in flight by the
		// time it is read back; starting it then fails with "project has
		// no guest", which hid the capacity error (dogfood, I-356). Say
		// what the create said.
		// A project read names only the op in flight (I-722), so once
		// the create has settled there is none: keep the create's own
		// id, so the wait follows that op and its build log (the
		// build's steps, then "Booting", I-708) instead of the states
		// alone.
		if project.OpID == "" && created != "" {
			switch project.State {
			case "creating", "building", "starting":
				project.OpID = created
			}
		}
		// Whatever else is open, a create of ours that ended in error is
		// what the user must be told about, and this run must not start
		// the machine behind it (DECISIONS I-728). The condition used to
		// be `project.OpID == ""`, which a personal build queued behind
		// the create is enough to make false (I-490), and then nothing
		// stopped the fall-through to StartProject.
		if project.State == "error" && created != "" {
			if op, err := e.Client.GetOp(ctx, project.ID, created); err == nil && op.State == "error" {
				pr.Fail()
				return e.opFailed("create", project.Slug, op.Error, nextAfterFailedStart(project.Slug, op.Error.Code))
			}
		}
	}
	switch project.State {
	case "running", "stopped", "error":
		if project.HostUnreachable {
			if err := waitHost(ctx, e, project, pr); err != nil {
				return err
			}
		}
	}
	if err := parkedWaitErr(project); err != nil {
		pr.Fail()
		return err
	}
	if project.State == "running" && !guestdDead(project) {
		if !frozenTier(project) && !project.Freezing {
			return nil
		}
		// A frozen machine holds no plan memory (I-1934): thaw via the API
		// here so plan_limit offers Freeze-on-Swap (I-2581) and host_busy
		// reports cleanly instead of hanging in SSH connect retries.
		pr.Phase("Thawing "+project.Slug, "Thawed "+project.Slug)
		err := e.Client.WakeProject(ctx, project.ID)
		if err != nil {
			res, serr := swapOrStopToFit(ctx, e, err, project.Slug, project.Class, pr)
			if serr != nil {
				return serr
			}
			switch {
			case len(res.SwapFreezeIDs) > 0:
				pr.Phase(fmt.Sprintf("Freezing %s & opening %s", joinNames(res.SwapFreezeSlugs), project.Slug), "Opened "+project.Slug)
				err = e.Client.WakeProjectWithSwap(ctx, project.ID, res.SwapFreezeIDs)
			case res.Stopped:
				pr.Phase("Thawing "+project.Slug, "Thawed "+project.Slug)
				err = e.Client.WakeProject(ctx, project.ID)
			}
		}
		if err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Code == "payment_required" {
				return exitf(ExitPaymentRequired, "%s", paymentRequiredMessage(apiErr))
			}
			if errors.As(err, &apiErr) && (apiErr.Code == "host_busy" || apiErr.Code == "capacity") {
				return exitf(ExitCapacity, "%s", apiErr.Message)
			}
			return err
		}
		project.Resting = nil
		return nil
	}
	// Whatever follows boots the machine, or waits for a boot: its first
	// ssh may take the whole minute (I-634).
	e.longSSHWait = true
	// A project just created (or being started by someone else) has an op
	// in flight; starting it again is the conflict the first real run hit
	// ("recruiting is already starting", DECISIONS I-106). Wait on that op
	// when the api named it, otherwise on the state, then re-read.
	// "building" is the create op's first phase (05 §5.3): the project is
	// in it a moment after POST /projects answers "creating", which is what
	// the first M3 run hit (DECISIONS I-114).
	switch project.State {
	case "creating", "building", "starting", "stopping", "restoring":
		probed := false
		// A stop under way (in the background since I-710) that fails
		// is the stop's failure: it is said once below and the machine,
		// in error, is started as any machine in error is (I-157).
		stopping := project.State == "stopping"
		if project.OpID != "" {
			op, err := waitOpPhased(ctx, e, project, project.OpID, pr, true)
			if err != nil {
				return err
			}
			if op.State == "error" && !stopping {
				if gone := notCreated(ctx, e, project); gone != nil {
					pr.Fail()
					return gone
				}
				return failedStart(e, project, op, pr)
			}
			if w := opWarning(op); w != "" {
				pr.Fail()
				e.warn("%s: %s.", project.Slug, strings.TrimSuffix(w, "."))
			}
			// A create or start ends running: the probe goes out beside
			// the read below (I-237).
			if e.guestUp != nil && project.State != "stopping" && project.State != "restoring" {
				e.guestUp(project)
				probed = true
			}
		} else if err := waitState(ctx, e, project, pr); err != nil {
			return err
		}
		p, err = e.Client.GetProject(ctx, project.ID)
		if err != nil {
			return err
		}
		*project = *p
		if stopping && project.State == "error" {
			pr.Fail()
			reason := "the api did not say why"
			if project.LastError != nil && *project.LastError != "" {
				// The api's reason, `stopping job failed: WHY. `repose
				// stop job` tries again`, without what this command is
				// doing instead.
				_, msg := splitLastError(*project.LastError)
				msg = strings.TrimPrefix(msg, "stopping "+project.Slug+" failed: ")
				if i := strings.Index(msg, ". `repose stop "); i >= 0 {
					msg = msg[:i]
				}
				if msg = humaneMessage(msg); msg != "" {
					reason = msg
				}
			}
			e.warn("Stopping %s failed: %s.", project.Slug, strings.TrimSuffix(reason, "."))
		}
		if project.State == "running" {
			// A restore that booted the machine, or a start with no op
			// named, gets the probe once it is known to be running.
			if e.guestUp != nil && !probed {
				e.guestUp(project)
			}
			return nil
		}
	case "destroying", "destroyed":
		return notRunningError(project)
	}

	var sr *StartResult
	if project.State == "running" {
		// guestd stopped answering: the api restarts it (I-157), or, if its
		// newer sample says guestd is back, answers "already running".
		sr, err = e.Client.StartProject(ctx, project.ID)
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "conflict" {
			return nil
		}
	} else {
		err = retryOnOpConflict(ctx, func() error {
			var err error
			sr, err = e.Client.StartProject(ctx, project.ID)
			return err
		})
		if noPlanYet(err) {
			// A stopped machine on an account whose plan ended (I-634).
			if ok, werr := waitForPlan(ctx, e, pr); werr != nil {
				return werr
			} else if ok {
				err = retryOnOpConflict(ctx, func() error {
					var err error
					sr, err = e.Client.StartProject(ctx, project.ID)
					return err
				})
			}
		}
		// The plan's memory is in use: freeze or stop what is in the way, on a
		// yes (I-637, I-2581).
		if res, serr := swapOrStopToFit(ctx, e, err, project.Slug, project.Class, pr); serr != nil {
			return serr
		} else if len(res.SwapFreezeIDs) > 0 {
			pr.Phase(fmt.Sprintf("Freezing %s & opening %s", joinNames(res.SwapFreezeSlugs), project.Slug), "Started "+project.Slug)
			err = retryOnOpConflict(ctx, func() error {
				var err error
				sr, err = e.Client.StartProjectWithSwap(ctx, project.ID, res.SwapFreezeIDs)
				return err
			})
		} else if res.Stopped {
			err = retryOnOpConflict(ctx, func() error {
				var err error
				sr, err = e.Client.StartProject(ctx, project.ID)
				return err
			})
		}
	}
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "payment_required" {
			return exitf(ExitPaymentRequired, "%s", paymentRequiredMessage(apiErr))
		}
		if errors.As(err, &apiErr) && apiErr.Code == "capacity" {
			return exitf(ExitCapacity, "%s", capacityRefusal(apiErr))
		}
		return err
	}
	// The first phase of a start names the request, and the project's
	// states name the rest; its ✓ would print as the boot begins, so it
	// has none (a resize printed "✓ Started kanali" and then that the
	// start failed, 2026-10-07). A restart says why when the reason is
	// its agent; a project in error is restarted because of its error.
	byState := true
	switch {
	case sr.Create:
		pr.Phase("Creating "+project.Slug, "Created "+project.Slug)
	case sr.Restart && project.State == "running" && guestdDead(project):
		pr.Phase(fmt.Sprintf("Restarting %s (its agent stopped answering)", project.Slug), "Restarted "+project.Slug)
		byState = false
	case sr.Restart:
		pr.Phase("Restarting "+project.Slug, "Restarted "+project.Slug)
		byState = false
	default:
		pr.Phase("Starting "+project.Slug, "")
	}
	op, err := waitOpPhased(ctx, e, project, sr.OpID, pr, byState)
	if err != nil {
		return err
	}
	if op.State == "error" {
		return failedStart(e, project, op, pr)
	}
	if w := opWarning(op); w != "" {
		// Running, but not as asked (DECISIONS I-590): no ✓ for the
		// phase that did not do what it says.
		pr.Fail()
		e.warn("%s: %s.", project.Slug, strings.TrimSuffix(w, "."))
	} else {
		pr.End()
	}
	if e.guestUp != nil {
		// The first connection goes out now, beside the read below
		// (I-237).
		e.guestUp(project)
	}
	p, err = e.Client.GetProject(ctx, project.ID)
	if err != nil {
		return err
	}
	*project = *p
	return nil
}

// failedStart reports a create or start op that ended in error: a build's
// own failure is the Nix block and exit 10 (07-cli.md §5.8); anything else
// is one sentence and the next step.
func failedStart(e *Env, project *Project, op *Op, pr *progress) error {
	pr.Fail()
	switch op.Error.Code {
	case "build_failed", "eval_failed", "closure_too_large", "build_timeout":
		RenderBuildError(e.ErrOut, op.Error.Code, op.Error.Message, "repose.nix", nil)
		_, _ = fmt.Fprintf(e.ErrOut, "Fix it with `repose config edit %s`.\n", project.Slug)
		return silent(ExitBuildFailed)
	}
	return e.opFailed("start", project.Slug, op.Error, nextAfterFailedStart(project.Slug, op.Error.Code))
}

// opFailed is humanize.go's opFailed plus the host's own wording under -v.
func (e *Env) opFailed(verb, slug string, oe OpError, next string) error {
	err := opFailed(verb, slug, oe, next)
	if e.Verbose && oe.Detail != nil {
		if ee, ok := err.(*exitError); ok {
			ee.msg += fmt.Sprintf("\n(detail: %v)", oe.Detail)
		}
	}
	return err
}

// waitState polls the project until it leaves a transitional state,
// showing each state as a phase.
func waitState(ctx context.Context, e *Env, project *Project, pr *progress) error {
	started := time.Now()
	deadline := started.Add(opPollTimeout)
	last := ""
	for {
		p, err := e.Client.GetProject(ctx, project.ID)
		if err != nil {
			return err
		}
		*project = *p
		switch p.State {
		case "creating", "building", "starting", "stopping", "restoring":
		default:
			return nil
		}
		if p.State != last {
			last = p.State
			if label, done := phaseForState(p.Slug, p.State); label != "" {
				pr.Phase(label, done)
			}
		}
		if time.Now().After(deadline) {
			return exitf(ExitGeneric, "%s has been %s for %s; `repose status %s` shows where it is.", p.Slug, p.State, opPollTimeout, p.Slug)
		}
		if err := sleepOrDone(ctx, pollDelay(started)); err != nil {
			return err
		}
	}
}

// waitOpPhased waits on an op like waitOp, streaming any build log
// through pr, and (when byState) relabels the phase from the project's
// state on every poll: "Building the environment", then "Booting".
//
// A create's log stays open until the whole op ends, boot included, so
// with byState its build is shown as the configuration ops show theirs
// (the build's steps from its log lines), and its "built" line starts
// "Booting": the state's one label covered build and boot before
// (DECISIONS I-708).
func waitOpPhased(ctx context.Context, e *Env, project *Project, opID string, pr *progress, byState bool) (*Op, error) {
	label := ""
	base := func(percent int) {
		if label == "" {
			// A new project had no host yet when it was read.
			if project.HostName == "" {
				if p, err := e.Client.GetProject(ctx, project.ID); err == nil {
					project.HostName = p.HostName
				}
			}
			label = "Downloading Ubuntu"
			if project.HostName != "" {
				label += " to " + project.HostName
			}
		}
		pr.Download(label, percent)
	}
	w := &opWatch{base: base}
	if byState {
		last := ""
		v := &buildView{pr: pr, base: base}
		switch {
		case pr == nil:
			v.raw = e.ErrOut
		case e.Verbose:
			v.raw = pr
		}
		v.built = func() { pr.Phase("Booting "+project.Slug, "Booted "+project.Slug) }
		w = &opWatch{
			base: base,
			line: v.Line,
			show: func(state string) {
				if state == "" || state == last {
					return
				}
				last = state
				// The build's own lines label it.
				if state == "building" {
					return
				}
				if label, done := phaseForState(project.Slug, state); label != "" {
					pr.Phase(label, done)
				}
			},
			// A start's switch of the running machine to a new
			// revision is its own step, not more booting (I-590).
			phase: func(phase string) {
				if phase == "apply_config" && last == "running" {
					pr.Phase("Switching "+project.Slug+" to its new system", "Switched "+project.Slug+" to its new system")
				}
			},
			read: func() string {
				p, err := e.Client.GetProject(ctx, project.ID)
				if err != nil {
					return ""
				}
				return p.State
			},
		}
	}
	var out io.Writer = pr
	if pr == nil {
		out = e.ErrOut
	}
	return waitOpWith(ctx, e.Client, project.ID, opID, out, w)
}

// opWarning is the sentence a finished op left in result.warning: the
// machine runs, but not as asked (its switch failed, or its new system
// did not boot and it runs its previous one, DECISIONS I-590); "" when
// there is none.
func opWarning(op *Op) string {
	w, ok := op.Result["warning"].(map[string]any)
	if !ok {
		return ""
	}
	m, _ := w["message"].(string)
	return strings.TrimSpace(m)
}

// waitOp polls an op to completion, streaming its build log to out if one
// appears (07-cli.md §5.5 step 2, §5.8).
func waitOp(ctx context.Context, c *Client, projectID, opID string, out io.Writer) (*Op, error) {
	return waitOpWith(ctx, c, projectID, opID, out, nil)
}

// opWatch relabels a wait's progress from the project's state: show gets
// each state learned, read fetches it (GET /projects/:id) when the op
// read does not carry it (an api without I-236).
type opWatch struct {
	show func(state string)
	read func() string
	// line, when set, gets each build log line instead of out's
	// "nix › " print, and phase each read's op phase (a config op's
	// steps, I-320).
	line  func(line string)
	phase func(phase string)
	// base gets each read's percentage of the Ubuntu a start waits for, and
	// 100 once it no longer does (I-2677).
	base func(percent int)
}

// opWaitHold is how long one op read asks the api to hold (I-236; the api
// caps it at 20 s, under every proxy's idle timeout).
const opWaitHold = 20 * time.Second

// opTransientBudget is how long a wait rides out the api being away (a
// Coolify rolling redeploy answers 502 or 504, or drops the connection,
// for a few seconds) before the failure reaches the user.
var opTransientBudget = 30 * time.Second

// opTransientPause is the pause between reads while the api is away.
var opTransientPause = 500 * time.Millisecond

// transientAPIError is a failure a moment later may not have: the api
// unreachable, or the proxy in front of it answering 502/503/504 with
// its own page instead of the api's envelope.
func transientAPIError(err error) bool {
	var ue *unreachableError
	if errors.As(err, &ue) {
		return true
	}
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == "internal" {
		switch ae.Status {
		case 502, 503, 504:
			return true
		}
	}
	return false
}

// readOp is one read of the op in a wait. With an api that long-polls
// (the previous read carried a version), it is held until something
// changes; otherwise it is a plain read, beside a read of the project's
// state when w wants one, so an older api's two reads cost one round
// trip, not two (I-236).
func readOp(ctx context.Context, c *Client, projectID, opID string, prev *Op, w *opWatch) (op *Op, held bool, err error) {
	if prev != nil && prev.Version != "" {
		return c.GetOpWait(ctx, projectID, opID, opWaitHold, prev.Version)
	}
	if w == nil || w.read == nil {
		op, err = c.GetOp(ctx, projectID, opID)
		return op, false, err
	}
	state := make(chan string, 1)
	go func() { state <- w.read() }()
	op, err = c.GetOp(ctx, projectID, opID)
	st := <-state
	if err == nil && op.ProjectState == "" {
		op.ProjectState = st
	}
	return op, false, err
}

func waitOpWith(ctx context.Context, c *Client, projectID, opID string, out io.Writer, w *opWatch) (*Op, error) {
	seq := 0
	streamDone := false
	streamTries := 0
	started := time.Now()
	deadline := started.Add(opPollTimeout)
	var prev *Op
	var failingSince time.Time
	for {
		asked := time.Now()
		op, held, err := readOp(ctx, c, projectID, opID, prev, w)
		if err != nil {
			if transientAPIError(err) && ctx.Err() == nil {
				if failingSince.IsZero() {
					failingSince = time.Now()
				}
				if time.Since(failingSince) < opTransientBudget {
					timingf("op wait: api away, retrying")
					if err := sleepOrDone(ctx, opTransientPause); err != nil {
						return nil, err
					}
					continue
				}
			}
			return nil, err
		}
		failingSince = time.Time{}
		if w != nil && w.show != nil {
			w.show(op.ProjectState)
		}
		if w != nil && w.base != nil {
			if op.BaseDownload != nil {
				w.base(op.BaseDownload.Percent)
			} else if prev != nil && prev.BaseDownload != nil {
				w.base(100)
			}
		}
		if w != nil && w.phase != nil && op.State != "done" && op.State != "error" {
			w.phase(op.Phase)
		}
		if op.LogURL != "" && !streamDone && streamTries < 5 && op.State != "done" && op.State != "error" {
			streamTries++
			var state string
			var lastSeq int
			if w != nil && w.line != nil {
				state, lastSeq, err = streamBuildLines(ctx, c, projectID, opID, seq, w.line)
			} else {
				state, lastSeq, err = StreamBuildLog(ctx, c, projectID, opID, out, seq)
			}
			seq = lastSeq
			if err == nil && (state == "done" || state == "error") {
				streamDone = true
				// The op read before the stream has no result yet; the
				// error (code, message, fragment line) is on the op the
				// api wrote when the stream ended, so read it again
				// rather than returning the stale one with its state
				// flipped, which rendered every build failure as
				// "error:" and nothing (I-127).
				if fresh, err := c.GetOp(ctx, projectID, opID); err == nil {
					op = fresh
				}
				if state == "error" && op.State != "error" {
					op.State = "error"
				}
			}
			// A stream cut short (a proxy's idle timeout, a network blip)
			// resumes from the last line it printed on the next poll.
		}
		if op.State == "done" || op.State == "error" {
			return op, nil
		}
		if time.Now().After(deadline) {
			return nil, exitf(ExitGeneric, "The operation is still running after %s; `repose status` shows where it is.", opPollTimeout)
		}
		// An api that held the read (or would have: the op had already
		// changed) is asked again at once; one that did not (older, or
		// its bound on held reads reached) is polled as before. A held
		// read that came back at once with nothing new is not trusted
		// to hold the next one either.
		again := op.Version != "" && (prev == nil || prev.Version == "")
		if held && (op.Version != prev.Version || time.Since(asked) >= opWaitHold/2) {
			again = true
		}
		prev = op
		if again {
			continue
		}
		// The poll interval runs from one read's start to the next, as
		// I-187's budget counted it: at a laptop's 200 ms the reads
		// themselves no longer stretch it from 0.5 s to 0.9 s.
		if err := sleepOrDone(ctx, pollDelay(started)-time.Since(asked)); err != nil {
			return nil, err
		}
	}
}

// newProjectName is the name a run gives the machine it makes: --name,
// a temporary one's own, else the remote's or the folder's (I-358).
func newProjectName(e *Env, remote string, opts RunOptions) (string, error) {
	name := opts.Name
	if name == "" && opts.Temp > 0 {
		name = tempName()
	}
	if name == "" {
		// No remote: the directory's name (the repository root's in a
		// repository), remembered in by_dir below (I-358).
		name = basenameFromRemote(remote, syncRoot(e.Cwd))
		if remote == "" {
			name = dirProjectName(name)
			if name == "" {
				return "", exitf(ExitUsage, "This folder's name cannot be a project name. Name one: `repose run NAME`.")
			}
		}
	}
	return name, nil
}

// newProjectClass is the size a run gives the machine it makes.
func newProjectClass(e *Env, opts RunOptions) string {
	if opts.Size != "" {
		return opts.Size
	}
	return e.Cfg.DefaultClass
}

// confirmSyncCreate is sync's question before it makes a machine
// (DECISIONS I-1532): on a terminal one [y/N] naming the machine and its
// size, no by default; without one, a refusal naming `repose run`.
func confirmSyncCreate(ctx context.Context, e *Env, remote string, opts RunOptions, pr *progress) error {
	if opts.Confirm == nil {
		return exitf(ExitProjectNotFound, "No repose machine for this checkout; `repose run` creates one.")
	}
	name, err := newProjectName(e, remote, opts)
	if err != nil {
		return err
	}
	if host, own := newOnOwnHost(ctx, e, opts.Host); own {
		// No size on a host of the account's own (I-1632): the
		// question names where it goes instead.
		where := "on one of your hosts"
		if host != "" {
			where = "on " + host
		}
		pr.Fail()
		return confirmOr(opts.Confirm, fmt.Sprintf("No machine for this checkout. Create %s %s and sync to it? [y/N] ", name, where), "Not created.")
	}
	size := newProjectClass(e, opts)
	if size == "" {
		size = "large" // the api's default
	}
	what := size
	if c, ok := classSpecs[size]; ok {
		cores := fmt.Sprintf("%g cores", float64(c.MilliVCPUs)/1000)
		if c.MilliVCPUs == 1000 {
			cores = "1 core"
		}
		what = fmt.Sprintf("%s: %s, %d GB", size, cores, c.MemGB)
	}
	pr.Fail() // the question stands alone, not under a spinner
	return confirmOr(opts.Confirm, fmt.Sprintf("No machine for this checkout. Create %s (%s) and sync to it? [y/N] ", name, what), "Not created.")
}

// syncRemoteURL picks the remote URL passed to syncGuest for a checkout:
// another checkout (`--on`) keeps the folder's own remote (I-480); a regular
// project uses project.RemoteURL; a temporary machine (project.RemoteURL == "")
// falls back to project.CheckoutRemote, else resRemote, else remoteFor(repoRoot)
// so the guest checkout keeps its origin remote while project.RemoteURL stays
// empty on the api (I-351, I-1918).
func syncRemoteURL(project *Project, targetCheckout, resRemote, repoRoot string, remoteFor func(string) string) string {
	if targetCheckout != "" {
		return resRemote
	}
	if project == nil {
		return ""
	}
	if project.RemoteURL != "" {
		return project.RemoteURL
	}
	if project.CheckoutRemote != "" {
		return project.CheckoutRemote
	}
	// A temporary project, or a second project for a repository another
	// project has (I-348), has no remote_url, and its checkout still
	// keeps its origin, so the agent there can push (ENG-412, DECISIONS
	// I-1986).
	if resRemote != "" {
		return resRemote
	}
	if remoteFor != nil && repoRoot != "" {
		return remoteFor(repoRoot)
	}
	return ""
}

func createProjectForRun(ctx context.Context, e *Env, remote string, opts RunOptions, pr *progress) (*Project, error) {
	name, err := newProjectName(e, remote, opts)
	if err != nil {
		return nil, err
	}
	class := newProjectClass(e, opts)
	req := CreateProjectRequest{Name: name, RemoteURL: remote, Class: class, TZ: localTZ(), PersonalOptOut: opts.NoPersonal, Clone: opts.Repo != ""}
	if opts.Temp > 0 {
		// Found by nothing and cached nowhere (I-351): its name is how
		// every later command reaches it. The checkout's remote goes as
		// checkout_remote, for GitHub reach only (I-1918); a home folder's
		// (dotfiles) is not the machine's. --repo's repository is the
		// one it clones (I-1968).
		deps := defaultResolveDeps()
		checkout := ""
		if opts.Repo != "" {
			checkout = repoRemote(opts.Repo)
		} else if !inHomeFolder(e.Cwd, deps) {
			checkout = deps.RemoteFor(e.Cwd)
		}
		req.RemoteURL, req.ExpiresIn, req.CheckoutRemote = "", int64(opts.Temp/time.Second), checkout
	}
	// config.toml's default_agent becomes the new project's own default,
	// which is what `run -p PROMPT` without --agent reads; an existing
	// project keeps the one it was created with (I-241).
	if isAgent(e.Cfg.DefaultAgent) {
		req.AgentDefault = e.Cfg.DefaultAgent
	}
	if opts.SetAgent {
		req.AgentDefault = opts.Agent
	}
	// The multiplexer (I-502): the flag, config.toml, a laptop herdr
	// pane, else tmux, which is the api's default and is not sent.
	mux, auto := pickMultiplexer(opts.Multiplexer, e.Cfg.DefaultMultiplexer)
	if mux != multiplexer.Tmux {
		req.Multiplexer = mux
	}
	if opts.Host != "" {
		placement, err := placementFor(ctx, e, opts.Host)
		if err != nil {
			return nil, err
		}
		req.Placement = placement
		if placement == "own" {
			// The name itself, so the api puts it on that host or
			// refuses as that host (I-1584); `own` alone let it pick
			// any of the account's hosts.
			req.Host = opts.Host
		}
	}

	waited := map[string]bool{}
	waitedPlan, stoppedForPlan, offeredHosted := false, false, false
	for attempt := 1; attempt <= 10; attempt++ {
		p, err := e.Client.CreateProject(ctx, req)
		if err != nil && ctx.Err() != nil {
			// Ctrl-C with the create in flight: the api may have made it
			// (I-575). Nothing is cached either way.
			return nil, interruptedInFlight(e, req.Name)
		}
		var ae *APIError
		if errors.As(err, &ae) && !opts.SetAgent && req.AgentDefault == "agy" {
			if reason, _ := ae.Detail["reason"].(string); reason == "agent_not_on_base" {
				// config.toml's default_agent, not this command's
				// --agent: the machine is made with the api's default,
				// and the line says why (review pass 1).
				_, _ = fmt.Fprintln(e.ErrOut, `default_agent = "agy" in config.toml is not used here: new machines run the older NixOS base, which has no Antigravity CLI.`)
				req.AgentDefault = ""
				attempt--
				continue
			}
		}
		if ae, ok := baseGateRefusal(err); ok && req.Multiplexer != "" {
			if !auto {
				return nil, exitf(ExitGeneric, "%s", ae.Message)
			}
			// Picked only because this is a herdr pane: tmux, silently.
			req.Multiplexer = ""
			attempt--
			continue
		}
		if err == nil {
			// The phase starts once the api has answered, so it names the
			// slug every later line and command uses, not the name as
			// typed ("teksafari.org" is created as teksafari-org); the
			// POST itself takes well under a second (I-191).
			if l := waitingLine(p); l != "" {
				// The host is still installing (I-1700): said once, and
				// the wait below lasts until it registers.
				pr.Fail()
				if !offeredHosted && opts.Host == "" && p.WaitingForHost.HostedAllowed && e.canOfferHosted() {
					// Or repose's servers now (I-1740): a yes takes the
					// waiting create back and makes it there instead.
					offeredHosted = true
					ok, aerr := askHosted(ctx, l+"\n"+hostedQuestion)
					if aerr != nil {
						return nil, aerr
					}
					if ok {
						if _, err := e.Client.DestroyProject(ctx, p.ID); err != nil {
							return nil, err
						}
						req.Placement, req.Host = "hosted", ""
						attempt--
						continue
					}
				} else {
					_, _ = fmt.Fprintln(e.ErrOut, l)
				}
			}
			pr.Phase("Creating "+p.Slug, createdLabel(p, class))
			if opts.Size != "" && unsized(p) {
				sizeIgnored(e.ErrOut, p.Slug, p.HostName)
			}
			if opts.Temp > 0 {
				if p.CheckoutRemote == "" && req.CheckoutRemote != "" {
					p.CheckoutRemote = req.CheckoutRemote
				}
				return p, nil
			}
			deps := defaultResolveDeps()
			dir := ""
			if remote == "" && deps.RemoteFor(e.Cwd) == "" && !e.inHome() {
				// A project named on run with no remote has nothing else to be
				// found by; one with a remote is found by it (I-152). A
				// second project for a checkout that has a remote (I-348)
				// is reached by name: by_dir would not be believed there.
				dir = dirKey(e.Cwd, deps)
			}
			rememberProject(&e.Cache, remote, dir, *p)
			if err := e.saveCache(); err != nil {
				return nil, err
			}
			return p, nil
		}
		if noPlanYet(err) && !waitedPlan {
			waitedPlan = true
			// No plan and no host yet: ask where it runs (I-1750), unless
			// --host said.
			if opts.Host == "" {
				if ok, ferr := firstRunPlace(ctx, e, req.Name, pr); ferr != nil {
					return nil, ferr
				} else if ok {
					attempt--
					continue
				}
			}
			// No plan yet (I-634): wait for the checkout, then create.
			if ok, werr := waitForPlan(ctx, e, pr); werr != nil {
				return nil, werr
			} else if ok {
				attempt--
				continue
			}
		}
		if !stoppedForPlan && len(planLimitSlugs(err)) > 0 {
			// The plan's memory is in use (I-637, I-2581).
			stoppedForPlan = true
			res, serr := swapOrStopToFit(ctx, e, err, req.Name, class, pr)
			if serr != nil {
				return nil, serr
			}
			if len(res.SwapFreezeIDs) > 0 {
				pr.Phase(fmt.Sprintf("Freezing %s & opening %s", joinNames(res.SwapFreezeSlugs), req.Name), "Created "+req.Name)
				req.SwapFreezeProjectIDs = res.SwapFreezeIDs
				attempt--
				continue
			}
			if res.Stopped {
				attempt--
				continue
			}
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "payment_required" {
			return nil, exitf(ExitPaymentRequired, "%s", paymentRequiredMessage(apiErr))
		}
		if errors.As(err, &apiErr) && apiErr.Code == "capacity" {
			ownTried := req.Placement != "hosted" && ownRefused(ctx, e, apiErr, opts.Host)
			if !offeredHosted && offersHosted(apiErr, opts.Host, ownTried) && e.canOfferHosted() {
				// The account's own host cannot take it now (I-1740): said
				// in one line, and repose's servers offered instead of a
				// refusal.
				offeredHosted = true
				pr.Fail()
				if ok, aerr := askHosted(ctx, refusalLine(apiErr)+"\n"+hostedQuestion); aerr != nil {
					return nil, aerr
				} else if ok {
					req.Placement, req.Host = "hosted", ""
					attempt--
					continue
				}
				// A no is exit 1, as every question's no (I-614).
				return nil, exitf(ExitGeneric, "Not created.")
			}
			return nil, exitf(ExitCapacity, "%s", createRefusal(apiErr, opts.Host, ownTried))
		}
		if errors.As(err, &apiErr) && apiErr.Code == "conflict" {
			// A name held by a project still being destroyed (`repose rm`
			// a moment ago, from another checkout or with no remote, so
			// resolve did not find it) is free in seconds: wait for it,
			// as startOver does, instead of making NAME-2 (I-407).
			if held, ferr := findByName(ctx, e.Client, req.Name); ferr == nil && held != nil && held.State == "destroying" && !waited[held.ID] {
				waited[held.ID] = true
				if err := waitDestroyed(ctx, e, held, pr); err != nil {
					return nil, err
				}
				forgetProject(&e.Cache, held.ID)
				attempt--
				continue
			}
			req.Name = fmt.Sprintf("%s-%d", name, attempt+1)
			pr.Fail()
			_, _ = fmt.Fprintf(e.ErrOut, "%q is taken; trying %q\n", name, req.Name)
			continue
		}
		return nil, err
	}
	return nil, exitf(ExitGeneric, "Could not find a free project name after 10 attempts. Name one: `repose run NAME`.")
}

// placementFor is what --host asks the api for (DECISIONS I-1390):
// `repose` is repose's servers (`hosted`), anything else is one of the
// account's own hosts by name (`own`, with the name sent as `host`,
// I-1584). A name the account has no host under exits 2, before
// anything is created.
func placementFor(ctx context.Context, e *Env, host string) (string, error) {
	if host == hostRepose {
		return "hosted", nil
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return "", err
	}
	for _, h := range hosts {
		if h.Name == host && h.State != "retired" && h.State != "lost" {
			return "own", nil
		}
	}
	return "", exitf(ExitUsage, "You have no host called %s. `repose host ls` lists yours; `--host repose` is repose's servers.", host)
}

// newOnOwnHost is whether a machine this command creates goes to a host
// of the account's own, and which when that is one host: the host --host
// named, or, with no --host, the account's one live host ("" when it has
// several). `own` placement goes to the account's hosts whenever it has
// one that is not retired or lost (ownedSQL, I-1366). An api that does
// not answer is read as no host, and the caller says what it always did.
func newOnOwnHost(ctx context.Context, e *Env, host string) (string, bool) {
	if host == hostRepose {
		return "", false
	}
	if host != "" {
		return host, true
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return "", false
	}
	var live []string
	for _, h := range hosts {
		if h.State != "retired" && h.State != "lost" {
			live = append(live, h.Name)
		}
	}
	switch len(live) {
	case 0:
		return "", false
	case 1:
		return live[0], true
	}
	return "", true
}

// onHostNamed is whether p is on the host --host names: `repose` for
// repose's servers, where the api gives no host_name (I-1392), or the
// name of one of the account's own hosts.
func onHostNamed(p *Project, host string) bool {
	if host == hostRepose {
		return p.HostName == ""
	}
	return p.HostName == host
}

// whereRuns is where p runs, in --host's words.
func whereRuns(p *Project) string {
	if p.HostName == "" {
		return hostRepose
	}
	return p.HostName
}

// hostRepose is --host's name for repose's own servers.
const hostRepose = "repose"

// createRefusal is the sentence for a create the api refused with
// `capacity` (DECISIONS I-1390). The api's own words name the cause: a
// host of the user's that has not registered or answered, or a fleet
// with no room. When it is the user's host and their plan sells memory
// on repose's servers, the way out is named in one line, the same line
// for every refusal that can be offered (hostedHint), unless --host
// already chose; a fleet with no room keeps I-724's sentence, the one
// lever that works for it. ownTried is whether a host of the user's own
// is what refused (ownRefused): when repose's servers refused, they are
// not a way out.
func createRefusal(apiErr *APIError, host string, ownTried bool) string {
	reason, _ := apiErr.Detail["reason"].(string)
	if reason == "no_runtime_host" {
		// No host runs this kind of machine (I-1464): stopping one frees
		// nothing, so the room sentence would be false (I-1538). Repose's
		// servers are named when the plan runs machines there and they did
		// not refuse it already, --host naming a host of the user's
		// included; otherwise the one thing left is to tell us.
		if allowed, _ := apiErr.Detail["hosted_allowed"].(bool); allowed && ownTried {
			return plainLines(noRuntimeHost, hostedHint)
		}
		return noRuntimeHost + "\n" + noRuntimeHostAction
	}
	if reason != "no_own_host" {
		return capacityRefusal(apiErr)
	}
	alt := ""
	if offersHosted(apiErr, host, true) {
		alt = hostedHint
	} else if offlineAlone(apiErr) {
		// With no other way out, the host's state and its one action
		// (I-1740): the api's sentence says only how long it has been
		// quiet.
		alt = offlineAction
	}
	return plainLines(apiErr.Message, alt)
}

// hostedHint is the offer of repose's servers off a terminal, where
// hostedQuestion cannot be asked: one line, the same for every refusal
// that can be offered.
const hostedHint = "run it on repose's servers: repose run --host " + hostRepose

// noRuntimeHostAction is what is left when no host the account may use
// runs its kind of machine: hosts run the kinds they were set up for, so
// it is ours to fix (troubleshooting.md).
const noRuntimeHostAction = "Tell us on the feedback board: https://repose.fider.io"

// refusalLine is a refusal the offer follows, as the line before the
// question.
func refusalLine(apiErr *APIError) string {
	if reason, _ := apiErr.Detail["reason"].(string); reason == "no_runtime_host" {
		return noRuntimeHost
	}
	return plainLines(apiErr.Message, "")
}

// ownRefused is whether a host of the account's own is what refused a
// create: always for no_own_host, and for no_runtime_host when the
// create went to the account's hosts (newOnOwnHost), not to repose's
// servers. The api's no_runtime_host does not say which refused.
func ownRefused(ctx context.Context, e *Env, apiErr *APIError, host string) bool {
	switch reason, _ := apiErr.Detail["reason"].(string); reason {
	case "no_own_host":
		return true
	case "no_runtime_host":
		_, own := newOnOwnHost(ctx, e, host)
		return own
	}
	return false
}

// offlineAction is the one thing to do about a host of your own that
// has stopped answering (I-1742).
const offlineAction = "switch it on, or wake it from sleep"

// offlineAlone is whether the refusal is about one host, and that host
// is offline: the api's host_count says host_state is the whole story
// (I-1742). An api older than that sends no host_count, and nothing is
// added.
func offlineAlone(apiErr *APIError) bool {
	n, _ := apiErr.Detail["host_count"].(float64)
	state, _ := apiErr.Detail["host_state"].(string)
	return n == 1 && state == "unreachable"
}

// offersHosted is whether a create refused by the account's own host
// may be made on repose's servers instead (I-1740): the host refused
// it (full, offline, never installed, or it does not run the account's
// kind of machine, ownTried), the plan runs machines there, and --host
// did not name a place.
func offersHosted(apiErr *APIError, host string, ownTried bool) bool {
	reason, _ := apiErr.Detail["reason"].(string)
	allowed, _ := apiErr.Detail["hosted_allowed"].(bool)
	return (reason == "no_own_host" || reason == "no_runtime_host") && ownTried && allowed && host == ""
}

// hostedQuestion is that offer.
const hostedQuestion = "Run it on repose's servers instead? [y/N] "

// askHosted asks the offer and reads the answer; tests replace it.
var askHosted = func(ctx context.Context, prompt string) (bool, error) {
	return askYesNoFrom(ctx, os.Stdin, os.Stderr, prompt, false)
}

// canAskHosted is whether there is somebody at a terminal to ask;
// tests replace it.
var canAskHosted = func() bool { return canPrompt(os.Stdin) && isatty(os.Stderr) }

// canOfferHosted is whether this command may ask: a terminal, and not
// --json, whose caller reads the refusal instead.
func (e *Env) canOfferHosted() bool { return !e.JSON && canAskHosted() }

// capacityRefusal is the sentence for a `capacity` refusal with no next
// step to add: the api's own words when the user's own host refused
// (they name the host and the figure, I-1586), and I-724's sentence
// about repose's servers otherwise.
func capacityRefusal(apiErr *APIError) string {
	if reason, _ := apiErr.Detail["reason"].(string); reason == "no_own_host" && strings.TrimSpace(apiErr.Message) != "" {
		return plainLines(apiErr.Message, "")
	}
	return "Repose has no room for this machine right now.\nStop one of your running machines to make room."
}

// noRuntimeHost is the sentence for a 503 capacity whose reason is
// no_runtime_host (DECISIONS I-1538): no host runs the kind of machine
// the account makes, Ubuntu or NixOS. The api names neither the kind nor
// the hosts' kinds, so the sentence names the cause and not those.
const noRuntimeHost = "No host can run the kind of machine your account makes (Ubuntu or NixOS), so stopping machines frees nothing for it."

// runDestroyWait bounds how long `repose run` waits for the destroy of
// the project it resolved to before it creates a fresh one (I-301).
var runDestroyWait = 10 * time.Minute

// sizeExisting is --size on a project that exists (I-611): a stopped one
// takes the size before this command starts it, as `repose resize --size`
// would change it, and nothing runs on it to lose. A running one is
// refused: changing it stops every agent on it, which `repose resize`
// asks about first.
func sizeExisting(ctx context.Context, e *Env, p *Project, size string) error {
	if p.State != "stopped" {
		return exitf(ExitUsage, "%s is %s and %s; --size sizes a machine this command creates or starts. `repose resize %s --size %s` changes it, which restarts it.", p.Slug, p.Class, stateWords(p.State), p.Slug, size)
	}
	np, err := e.Client.PatchProject(ctx, p.ID, PatchProjectRequest{Class: &size})
	if err != nil {
		return err
	}
	p.Class = size
	if np != nil && np.Class != "" {
		p.Class = np.Class
	}
	return nil
}

// startOver is `repose run` on a project being destroyed (DECISIONS I-301):
// wait for the destroy to end, forget the old project, and leave res and
// opts so the run creates a fresh project under the same name, which is
// what `repose rm` then `repose run` is for. The name and remote stay
// taken until the destroy ends, so the create cannot go first.
func startOver(ctx context.Context, e *Env, res *ResolveResult, opts *RunOptions, pr *progress) error {
	old := *res.Project
	remote := res.Remote
	if remote == "" && old.RemoteURL != "" {
		// Named as PROJECT: only its own checkout can start it over,
		// since the fresh project takes this directory's remote.
		if remote = defaultResolveDeps().RemoteFor(e.Cwd); remote != old.RemoteURL {
			return exitf(ExitUsage, "%s is being destroyed. `repose run` in its checkout waits for that and creates a fresh %s; `repose restore %s` brings the old one back once it is gone.", old.Slug, old.Slug, old.Slug)
		}
	}
	if err := waitDestroyed(ctx, e, &old, pr); err != nil {
		return err
	}
	forgetProject(&e.Cache, old.ID)
	if err := e.saveCache(); err != nil {
		return err
	}
	if opts.Name == "" {
		opts.Name = old.Name
	}
	res.Project, res.Remote = nil, remote
	// The fresh project has a remote only when the old one did: a second
	// project for a checkout (I-348) stays reached by name.
	res.NoRemote = old.RemoteURL == ""
	return nil
}

// waitDestroyed waits, as a phase on pr, for old's destroy to end, up to
// runDestroyWait.
func waitDestroyed(ctx context.Context, e *Env, old *Project, pr *progress) error {
	pr.Phase(fmt.Sprintf("Waiting for the old %s to finish destroying", old.Slug), "Destroyed the old "+old.Slug)
	started := time.Now()
	for {
		p, err := e.Client.GetProject(ctx, old.ID)
		if isNotFound(err) || (err == nil && p.State == "destroyed") {
			break
		}
		if err != nil {
			return err
		}
		if p.State != "destroying" {
			// A failed destroy (error) or a project brought back: say
			// what it is instead of creating a second one beside it.
			pr.Fail()
			return notRunningError(p)
		}
		if time.Since(started) > runDestroyWait {
			pr.Fail()
			return exitf(ExitGeneric, "%s is still being destroyed after %s. `repose status %s` shows it; `repose run` again once it is gone.", old.Slug, fmtElapsed(runDestroyWait), old.Slug)
		}
		if err := sleepOrDone(ctx, pollDelay(started)); err != nil {
			return err
		}
	}
	pr.End()
	return nil
}

// forgetProject drops every cache entry that names the project id.
func forgetProject(cache *ProjectsCache, id string) {
	for k, c := range cache.ByRemote {
		if c.ProjectID == id {
			delete(cache.ByRemote, k)
		}
	}
	for k, v := range cache.ByDir {
		if v == id {
			delete(cache.ByDir, k)
		}
	}
	for k, c := range cache.Checkouts {
		if c.ProjectID == id {
			delete(cache.Checkouts, k)
		}
	}
	for k, v := range cache.Folders {
		if v == id {
			delete(cache.Folders, k)
		}
	}
}

// dirProjectName makes a directory's name a valid project name
// ([A-Za-z0-9._-]{1,64}): "job search" becomes "job-search" (I-358).
func dirProjectName(base string) string {
	var b strings.Builder
	dash := false
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			dash = false
			continue
		}
		if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	s := strings.Trim(b.String(), "-.")
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "-.")
	}
	return s
}

func basenameFromRemote(remote, cwd string) string {
	if remote != "" {
		return filepath.Base(remote)
	}
	return filepath.Base(cwd)
}

// localTZ returns the laptop's IANA zone name, or "" when it cannot be
// known, in which case the request omits tz and the api applies its
// default. Go names time.Local "Local" unless TZ is set, and the previous
// fallback sent the abbreviation ("EAT"), which the api rightly refuses as
// not an IANA name (M2 gate, DECISIONS I-104).
func localTZ() string {
	if z := os.Getenv("TZ"); z != "" && z != "Local" {
		if _, err := time.LoadLocation(strings.TrimPrefix(z, ":")); err == nil {
			return strings.TrimPrefix(z, ":")
		}
	}
	if z := time.Local.String(); z != "" && z != "Local" {
		if _, err := time.LoadLocation(z); err == nil {
			return z
		}
	}
	if z := tzFromLocaltime("/etc/localtime"); z != "" {
		return z
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		if z := strings.TrimSpace(string(b)); z != "" {
			if _, err := time.LoadLocation(z); err == nil {
				return z
			}
		}
	}
	return ""
}

// tzFromLocaltime resolves a /etc/localtime symlink to the zone name after
// the zoneinfo directory ("/usr/share/zoneinfo/Europe/Paris" and macOS's
// "/var/db/timezone/zoneinfo/Europe/Paris" both give Europe/Paris).
func tzFromLocaltime(path string) string {
	target, err := os.Readlink(path)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	target = filepath.Clean(target)
	const marker = "/zoneinfo/"
	i := strings.LastIndex(target, marker)
	if i < 0 {
		return ""
	}
	z := target[i+len(marker):]
	if _, err := time.LoadLocation(z); err != nil {
		return ""
	}
	return z
}

// carryWithoutSync sends what the sync's apply would have carried, the
// tool logins, the git identity, the Claude files, the tools list and the
// zone, when a run leaves the checkout alone (`--no-sync`, a directory
// that is not a repository). Two ssh commands: the guest's markers, then
// only what changed. A failure is a warning; the run goes on (DECISIONS
// I-366).
//
// It returns the machine's checkout name, which the markers' ssh reads
// on the way (I-368), or nil when that ssh failed.
func (e *Env) carryWithoutSync(ctx context.Context, t sshTarget, project *Project, repoDir, tz string) *string {
	out, err := runSSH(ctx, t, checkoutVar(project.Slug, t.Checkout)+checkoutReport+markerScript()+credsMissingScript(), nil)
	if err != nil {
		e.warn("Could not copy your tool logins to the machine (%s).", oneLine(err.Error()))
		return nil
	}
	var checkout *string
	if name, ok := parseCheckout(string(out)); ok {
		checkout = &name
	}
	markers := parseMarkers(string(out))
	if strings.Contains(string(out), "#credsmissing") {
		delete(markers, credsMarker)
	}
	noted := newCarryNoter(e.Dir, project.ID) // DECISIONS I-618
	co := carryOptions{TZ: tz, Markers: markers, NoBuilds: noBuilds(project)}
	if repoDir != "" {
		gc, err := buildGitCarry(repoDir, e.HomeDir)
		if err != nil {
			e.warn("Could not read your git config (%s); the machine keeps its own.", oneLine(err.Error()))
		}
		if gc != nil {
			for _, n := range gc.Notes {
				noted.warn(e, n)
			}
		}
		co.Git = gc
	}
	if cc, _ := buildClaudeCarry(e.HomeDir); cc != nil {
		for _, n := range cc.Notes {
			noted.warn(e, n)
		}
		co.Claude = cc
	}
	mc, notes := buildMCPCarry(e.HomeDir, repoDir, project.Slug, t.Checkout) // I-556
	for _, n := range notes {
		noted.warn(e, n)
	}
	co.MCP = mc
	skip, chosen := e.loginSkipFor(ctx, project.Slug)
	copied, carried, err := syncCredentialsAndCarry(ctx, t, e.HomeDir, repoDir, credSyncOptions{
		RemoteURL: project.RemoteURL,
		Skip:      skip,
		Kept: func(label string) {
			noted.warn(e, keptLoginLine(label))
		},
	}, co)
	if err != nil {
		e.warn("%s", oneLine(err.Error()))
		return checkout
	}
	noted.print(e, copied, skip, chosen, carried)
	return checkout
}

// runArgs reads `repose run`'s words (DECISIONS I-603): one word is the
// project, as for attach and sync. Before I-603 the words were the
// prompt, and for one release several words, one with a space in it, or
// a word beside --project or --name that is not the project they name
// (`repose run --project X fix`), still were, with a line saying where
// the prompt went. I-603 promised that form would stop working in the
// next release; it kept working for eight (I-888), and what it did
// instead of refusing was build a machine nobody asked for: `repose run
// traffic --temp 3hr` made a 24h tmp-jaxr with the prompt "traffic 3hr".
func runArgs(opts *RunOptions, args []string, project string) error {
	switch {
	case len(args) == 0:
		return nil
	case len(args) == 1 && !strings.ContainsAny(strings.TrimSpace(args[0]), " \t\n"):
		w := args[0]
		if (project == "" || project == w) && (opts.Name == "" || opts.Name == w) {
			return positionalProject(opts, w)
		}
	}
	return cobraUsageError{fmt.Errorf("run takes one PROJECT; put the prompt after -p, quoted")}
}

// positionalProject is the PROJECT of run and sync (I-603): the machine
// of that name, created if there is none, as --name was. An id, or
// PROJECT:CHECKOUT (I-480), names a project that exists, as --project
// does.
func positionalProject(opts *RunOptions, arg string) error {
	if looksLikeUUID(arg) || strings.Contains(arg, ":") {
		opts.ProjectArg = arg
		return nil
	}
	if opts.Name != "" && opts.Name != arg {
		return cobraUsageError{fmt.Errorf("%s and --name %s name two projects; pass one", arg, opts.Name)}
	}
	opts.Name = arg
	return nil
}

// capitalize is s with its first letter upper case (ASCII).
func capitalize(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}

// startAgentFor is `repose run`'s agent: the window (or herdr tab) it
// opens, the agent it starts there and the prompt it gives it. It returns
// the name the attach opens on. resume is `--session`'s conversation,
// which only claude takes (DECISIONS I-1328).
func (e *Env) startAgentFor(ctx context.Context, pr *progress, target sshTarget, project *Project, opts RunOptions, mux muxer, checkout *string, mcpAppr mcpApprovals, resume, resumeDir string) (string, error) {
	agent := opts.Agent
	if agent == "" {
		agent = project.AgentDefault
	}
	if agent == "" {
		agent = e.Cfg.DefaultAgent
	}
	if resume != "" {
		// A Claude Code conversation resumes in Claude Code.
		agent = "claude"
	}
	if msg := agentNotOnBase(agent, project); msg != "" {
		return "", exitf(ExitGeneric, "%s", msg)
	}
	pr.Phase("Starting "+agent, "")
	name, dir := "", ""
	if checkout != nil {
		dir = tildePath(*checkout)
	}
	if resumeDir != "" {
		// The conversation's own folder, which is the checkout or a
		// folder under it (DECISIONS I-1328).
		dir = resumeDir
	}
	if opts.Worktree {
		wt, err := prepareWorktreeWith(ctx, target, project.Slug, agent, mux)
		if err != nil {
			return "", err
		}
		name, dir = wt.Window, wt.Dir
		pr.End()
		_, _ = fmt.Fprintf(e.Out, "Worktree: %s on branch %s\n", wt.Dir, wt.Branch)
		if wt.Env > 0 {
			_, _ = fmt.Fprintf(e.Out, "Copied %d .env %s from %s\n", wt.Env, plural(wt.Env, "file", "files"), tildePath(wt.Checkout))
		}
		if wt.Dirty {
			_, _ = fmt.Fprintf(e.ErrOut, "The worktree starts at the last commit; the uncommitted changes in %s are not in it.\n", tildePath(wt.Checkout))
		}
		pr.Resume("Starting "+agent, "")
	} else {
		n, othersOpen, err := mux.PickName(ctx, target, project.Slug, agent)
		if err != nil {
			return "", stepFailed("list the machine's "+mux.Name()+" "+mux.Unit()+"s", err, "")
		}
		name = n
		if othersOpen {
			pr.Fail()
			_, _ = fmt.Fprintf(e.ErrOut, "Another %s %s is open in the same working tree.\n", agent, mux.Unit())
			pr.Resume("Starting "+agent, "")
		}
	}

	attachInstead := false
	if agent == "claude" {
		hasSecret, err := hasOAuthSecret(ctx, e.Client, project.ID)
		if err != nil {
			return "", err
		}
		attachInstead, err = needsClaudeLogin(ctx, target, hasSecret)
		if err != nil {
			return "", err
		}
	}
	loadingDevShell := func() { pr.Phase("Loading the project's dev shell", "Dev shell loaded") }
	prompt := opts.Prompt
	if attachInstead && opts.NoAttach {
		// Nobody logs in now: the prompt is refused below, not
		// left to type itself later (I-607).
		prompt = ""
	}
	err := mux.StartAgent(ctx, target, agentStart{Slug: project.Slug, Agent: agent, Name: name, Dir: dir, Worktree: opts.Worktree, Prompt: prompt, Resume: resume, AttachOnly: attachInstead, OnLoading: loadingDevShell, MCPApprovals: mcpAppr})
	var dialog *agentDialogError
	var unsent *promptNotSubmittedError
	if errors.As(err, &dialog) {
		// The pre-trust did not take (I-486): the window is open
		// on the dialog, and the prompt was not typed.
		pr.Fail()
		if opts.NoAttach {
			return "", exitf(ExitGeneric, "%s, so your prompt was not typed. Answer it in the %s %s with `repose attach %s -w %s`, then type your prompt there.", dialog.Error(), name, mux.Unit(), project.Slug, name)
		}
		_, _ = fmt.Fprintf(e.ErrOut, "%s, so your prompt was not typed. Answer it in the %s that opens, then type your prompt there.\n", dialog.Error(), mux.Unit())
	} else if errors.As(err, &unsent) {
		// The prompt was typed and the agent never took it (I-752):
		// it is in the input, waiting for an Enter.
		pr.Fail()
		if opts.NoAttach {
			return "", exitCausef(ExitGeneric, errPromptNotSubmitted, "%s did not take your prompt; it is in its input in the %s %s. `repose attach %s -w %s`, then press Enter.", agentDisplayName(agent), name, mux.Unit(), project.Slug, name)
		}
		_, _ = fmt.Fprintf(e.ErrOut, "%s did not take your prompt; it is in its input. Press Enter in the %s that opens.\n", agentDisplayName(agent), mux.Unit())
	} else if err == nil && opts.NoAttach && prompt != "" && mux.Name() != multiplexer.Herdr &&
		wantsFirstRunCheck(agent, func() bool { return runSSHOK(ctx, target, codexLoginCheck) == nil }) {
		// Nobody is attached to answer a first-start screen, and the
		// prompt waits behind it: say so instead of Ready (review pass 2).
		if _, ferr := runSSH(ctx, target, firstRunScript(project.Slug, name), nil); ferr != nil {
			var se *sshError
			if errors.As(ferr, &se) && se.ExitCode >= agentprompt.ExitTrustDialog && se.ExitCode <= agentprompt.ExitSetupScreen {
				pr.Fail()
				return "", exitf(ExitGeneric, "%s", (&agentFirstRunError{agent: agent, slug: project.Slug, window: name}).Error())
			}
		}
	} else if missing := (*agentMissingError)(nil); errors.As(err, &missing) {
		pr.Fail()
		return "", exitf(ExitGeneric, "%s.", missing.Error())
	} else if err != nil {
		return "", stepFailed("start "+agent+" on the machine", err, "")
	}
	pr.End()
	if attachInstead {
		// herdr's login tab has no agent name (`herdr pane run`), but it
		// is the focused one.
		at := "repose attach " + project.Slug
		if mux.Name() != multiplexer.Herdr {
			at += " -w " + name
		}
		switch {
		case prompt == "" && resume != "":
			// The login is the user's (I-278), so the window starts the
			// plain binary and the conversation waits on the machine.
			if opts.NoAttach {
				return "", exitf(ExitGeneric, "Claude Code is not logged in on %s, so the conversation did not open. Log in with `%s`, then `claude --resume %s` continues it.", project.Slug, at, resume)
			}
			_, _ = fmt.Fprintf(e.Out, "Claude Code is not logged in on %s. Log in in the %s that opens, then `claude --resume %s` continues the conversation.\n", project.Slug, mux.Unit(), resume)
		case opts.NoAttach:
			return "", exitf(ExitGeneric, "Claude Code is not logged in on %s, so your prompt was not typed. Log in with `%s`, then run your prompt again.", project.Slug, at)
		default:
			_, _ = fmt.Fprintf(e.Out, "Claude Code is not logged in on %s. Log in in the %s that opens; your prompt is typed after the login.\n", project.Slug, mux.Unit())
		}
	} else if opts.NoAttach {
		// Where the prompt went: the name `attach -w` and `ps`
		// take (I-607).
		_, _ = fmt.Fprintf(e.Out, "%s: %s\n", capitalize(mux.Unit()), name)
	}
	return name, nil
}

// noTerminalAttach refuses `attach -w AGENT` for an agent that runs
// outside tmux (DECISIONS I-1676), Claude Desktop's: there is no window
// to open, and a `claude --resume` in a new one would be a second process
// writing the same conversation. nil when a window has that name, or no
// such agent is listed.
func noTerminalAttach(p *Project, window string) error {
	if window == "" || p == nil || p.Signals == nil {
		return nil
	}
	found := false
	for _, a := range p.Signals.Agents {
		if a.Window == window {
			return nil
		}
		found = found || (a.noTerminal() && a.Agent == window)
	}
	if !found {
		return nil
	}
	return exitf(ExitUsage, "%s runs outside tmux on %s; open it where it was started.", window, p.Slug)
}
