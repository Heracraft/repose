//go:build !desktopd

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// Execute is cmd/repose's entry point. version is the build's -ldflags
// value ("dev" outside a release build). It returns the process exit code
// per docs/interfaces/cli-config.md.
// noticeAfter reports whether the older-CLI notice may print after cmd:
// not after tab completion or a hidden command, whose stderr the shell
// or a script throws away, which would use up the once-per-release
// notice unseen (I-631).
func noticeAfter(cmd *cobra.Command) bool {
	if cmd == nil {
		return true
	}
	// `repose version update` has just said which release this is; the
	// notice after it would name the same one (DECISIONS I-1086).
	if cmd.CommandPath() == "repose version update" {
		return false
	}
	for c := cmd; c != nil; c = c.Parent() {
		if c.Hidden || c.Name() == cobra.ShellCompRequestCmd || c.Name() == cobra.ShellCompNoDescRequestCmd {
			return false
		}
	}
	return true
}

func Execute(version string) int {
	markSSHPrepared() // before any child starts (I-281)
	cliVersion = version
	return execute()
}

// execute runs the command os.Args names and returns its exit code;
// Execute sets the process's globals first, and tests call it as is.
func execute() int {
	version := cliVersion
	// A mistyped command or subcommand is answered before cobra runs, on a
	// throwaway tree (its flag parsing leaves state behind), with the
	// command the user probably meant (DECISIONS I-276).
	if msg := unknownCommand(newRootCmd(version), os.Args[1:], projectWord); msg != "" {
		_, _ = fmt.Fprintln(os.Stderr, msg)
		return ExitUsage
	}
	root := newRootCmd(version)
	root.SilenceErrors = true
	root.SilenceUsage = true
	// Ctrl-C cancels the command's context, so a spinner line is cleared
	// and child ssh processes are ended, instead of the process dying
	// mid-line.
	// The first Ctrl-C is the command's to handle; after it the handler
	// goes, so a second one ends a command whose cleanup is stuck (the
	// forwards' teardown, a slow ssh) the way it ends any program
	// (DECISIONS I-598). Code that must restore the terminal (the input
	// proxy, a hidden prompt, a herdr client) holds its own handler.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	go func() { <-ctx.Done(); stop() }()
	var cmd *cobra.Command
	defer func() {
		if noticeAfter(cmd) {
			noteNewerCLI()
		}
	}()
	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return ExitOK
	}
	// Under --json the failure is one JSON object on stderr, with the
	// same exit code (DECISIONS I-2074).
	if jsonErrorsWanted(cmd, os.Args[1:]) {
		return reportErrorJSON(os.Stderr, err, func(w io.Writer) int { return reportError(w, ctx, root, cmd, err) })
	}
	return reportError(os.Stderr, ctx, root, cmd, err)
}

// reportError prints err's sentence on w and returns its exit code.
func reportError(w io.Writer, ctx context.Context, root, cmd *cobra.Command, err error) int {
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		_, _ = fmt.Fprintln(w, "Interrupted.")
		return ExitInterrupted
	}
	if usageErr, ok := err.(cobraUsageError); ok {
		_, _ = fmt.Fprintln(w, usageErr.Error())
		return ExitUsage
	}
	// cobra's own refusals (an unknown command, a wrong argument count)
	// are usage mistakes too, not command failures.
	// Its help is the command's own, not the root's (DECISIONS I-628).
	if isCobraRefusal(err) {
		help := "repose --help"
		if cmd != nil && cmd != root {
			help = cmd.CommandPath() + " --help"
		}
		_, _ = fmt.Fprintf(w, "%s\n`%s` shows its usage.\n", err, help)
		return ExitUsage
	}
	return exitCodeFor(err, w)
}

// isCobraRefusal reports cobra's own usage errors, which it returns as
// plain errors: an unknown command, and ExactArgs, MaximumNArgs ("accepts
// …") and MinimumNArgs ("requires …").
func isCobraRefusal(err error) bool {
	msg := err.Error()
	return strings.HasPrefix(msg, "unknown command") || strings.HasPrefix(msg, "accepts ") || strings.HasPrefix(msg, "requires ") || strings.HasPrefix(msg, "invalid argument")
}

// cobraUsageError marks an error as a plain usage mistake (bad flags,
// wrong arg count) rather than a command failure.
type cobraUsageError struct{ error }

type globalFlags struct {
	command string // the running command's path, set before RunE, with " --project" when it takes no PROJECT argument
	project string
	apiURL  string
	json    bool
	verbose bool
}

// hintCommand is the command as the not-found hint shows it, PROJECT
// included: its usage with [PROJECT] given and the other optional words
// left out (`repose exec PROJECT COMMAND`), or, when it takes PROJECT
// as --project only, its required words and then --project PROJECT
// (`repose secrets set NAME --project PROJECT`), since a PROJECT
// argument there is refused (DECISIONS I-628).
func hintCommand(cmd *cobra.Command) string {
	// A bare group runs one of its subcommands (I-619); the hint is that
	// subcommand's.
	if sub := cmd.Annotations[bareRunsKey]; sub != "" {
		for _, c := range cmd.Commands() {
			if c.Name() == sub {
				return hintCommand(c)
			}
		}
	}
	words := []string{cmd.CommandPath()}
	positional := strings.Contains(cmd.Use, "PROJECT")
	depth := 0 // inside an optional [...] group
	for _, w := range strings.Fields(cmd.Use)[1:] {
		switch {
		case depth == 0 && (strings.HasPrefix(w, "[PROJECT") || strings.HasPrefix(w, "PROJECT")):
			words = append(words, "PROJECT")
		case depth == 0 && !strings.HasPrefix(w, "["):
			words = append(words, w)
		}
		depth += strings.Count(w, "[") - strings.Count(w, "]")
	}
	if !positional {
		words = append(words, "--project", "PROJECT")
	}
	return strings.Join(words, " ")
}

func newRootCmd(version string) *cobra.Command {
	g := &globalFlags{}
	root := &cobra.Command{
		Use:           "repose",
		Short:         "repose: a dev machine in the cloud for each project, where agents keep working",
		SilenceErrors: true,
		SilenceUsage:  true,
		// Version makes cobra accept `repose --version` (docs/CHECKLIST.md
		// "Release (M5)"); the template keeps it byte-identical to
		// `repose version` (DECISIONS I-1624).
		Version: version,
	}
	root.SetVersionTemplate("repose {{.Version}}\n")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		msg := err.Error()
		if s := flagSuggestion(cmd, err); s != "" {
			msg += ". " + s
		}
		return cobraUsageError{errors.New(msg + "\n`" + cmd.CommandPath() + " --help` shows its usage.")}
	})
	root.PersistentFlags().StringVar(&g.project, "project", "", "act on project `NAME` or id (or $REPOSE_PROJECT)")
	root.PersistentFlags().StringVar(&g.apiURL, "api-url", "", "api base url (or $REPOSE_API_URL)")
	// For a test or self-hosted server; cli.md's "Other servers" has it
	// (review 8.7).
	_ = root.PersistentFlags().MarkHidden("api-url")
	root.PersistentFlags().BoolVarP(&g.verbose, "verbose", "v", false, "log each api request (status, time, request id) and each ssh to stderr")
	root.SetUsageTemplate(usageTemplate)

	env := func() (*Env, error) {
		e, err := newEnv(g.apiURL, g.json, g.verbose)
		if err != nil {
			return nil, err
		}
		e.Client.HTTP = e.httpClient
		e.Client.Warn = func(s string) { e.warn("%s", s) }
		e.Command = g.command
		return e, nil
	}
	root.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		g.command = hintCommand(cmd)
		noteSkewCommand(cmd.Name())
		if g.verbose {
			setVerbose(os.Stderr)
		}
		if onAppleSilicon() {
			sweepMacBase()
		}
		if err := refuseProjectFlag(cmd); err != nil {
			return err
		}
		return refuseWithoutGit(cmd, args)
	}
	envJSON := func(cmd *cobra.Command) (*Env, error) {
		json, _ := cmd.Flags().GetBool("json")
		g.json = json
		return env()
	}
	_ = root.RegisterFlagCompletionFunc("project", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return projectSlugsForCompletion(env), cobra.ShellCompDirectiveNoFileComp
	})

	root.AddCommand(
		newLoginCmd(env),
		newLogoutCmd(env),
		newAccountCmd(env),
		newRunCmd(env, g),
		newAttachCmd(env, g),
		newSyncCmd(env, g),
		newStartCmd(env, g),
		newStopCmd(env, g),
		newFreezeCmd(env, g),
		newRestartCmd(env, g),
		newStatusCmd(envJSON, env, g),
		newOpenCmd(env, g),
		newSecretsCmd(env, g),
		newWebhooksCmd(env, g),
		newTokensCmd(env, g),
		newConnectorsCmd(env, g),
		newTriggersCmd(env, g),
		newGithubCmd(env, g),
		newConfigCmd(env, g),
		newSnapshotsCmd(env, g),
		newRmCmd(env, g),
		newKeepCmd(env, g),
		newRestoreCmd(env, g),
		newForkCmd(),
		newLogsCmd(envJSON, env, g),
		newLsCmd(envJSON),
		newPsCmd(envJSON, env, g),
		newExecCmd(env, g),
		newSSHCmd(env, g),
		newEventsCmd(envJSON, env, g),
		newQuestionsCmd(envJSON, env, g),
		newReplyCmd(envJSON, g),
		newSayCmd(envJSON, env, g),
		newRelayCmd(env, g),
		newNotifyCmd(env, g),
		newResizeCmd(env, g),
		newVersionCmd(version),
		newCompletionCmd(),
		newMCPCmd(env, g),
		newBrowserCmd(env, g),
		newCpCmd(env, g),
		newPasteCmd(env, g),
		newSessionsCmd(env, g),
		newSessionHelperCmd(),
		newBrowserForwardHelperCmd(),
		newSSHPrepareCmd(env),
		newSyncHistoryCmd(),
		newCodeCmd(env, g),
		newHostCmd(env, g),
	)
	groupCommands(root)
	return root
}

// Positional PROJECT (DECISIONS I-155): every command whose object is a
// project takes it as its one argument, docker-style (`repose attach
// izma`), with --project and $REPOSE_PROJECT still working.

// projectArgs is the Args validator for those commands.
func projectArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 1 {
		return cobraUsageError{fmt.Errorf("%s takes at most one PROJECT, got %d arguments: %s", cmd.CommandPath(), len(args), strings.Join(args, " "))}
	}
	return nil
}

// gotArgs says what a usage error received, so a shell glob that expanded
// to many words, or a word that went missing, shows in the message
// (I-346; TestArgErrorsSayWhatTheyGot holds every command to it).
func gotArgs(args []string) string {
	switch len(args) {
	case 0:
		return "no arguments"
	case 1:
		return "1 argument: " + args[0]
	}
	return fmt.Sprintf("%d arguments: %s", len(args), strings.Join(args, " "))
}

// checkSizeFlag refuses a --size that is no size class before anything
// is sent, as a usage error (DECISIONS I-623): the api's refusal came
// back as exit 1 in its own words.
func checkSizeFlag(size string) error {
	if _, ok := classSpecs[size]; size != "" && !ok {
		return cobraUsageError{fmt.Errorf("--size must be %s, got %q", classList(), size)}
	}
	return nil
}

// argsN is an Args validator for between min and max words (max -1: no
// limit). Its refusal says what the command takes and what it got, and,
// on a command that takes PROJECT only as --project, shows the words
// again with the first as the project, the likeliest mistake (DECISIONS
// I-628): `repose secrets set todo-app FOO` is answered with `repose
// secrets set FOO --project todo-app`.
func argsN(min, max int, takes string) cobra.PositionalArgs {
	return argsNOwn(min, max, takes, nil)
}

// argsNOwn is argsN for a command whose own words have a shape: own
// says whether a word is one. The project in the corrected command is
// then the one word that is not, wherever it was typed (`repose open
// 8080 todo-app`), and with no such word, or several, no command is
// shown (I-635).
func argsNOwn(min, max int, takes string, own func(string) bool) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) >= min && (max < 0 || len(args) <= max) {
			return nil
		}
		msg := fmt.Sprintf("%s takes %s, got %s", cmd.CommandPath(), takes, gotArgs(args))
		if max >= 0 && len(args) == max+1 && !strings.Contains(cmd.Use, "PROJECT") && cmd.Flag("project") != nil {
			at := 0
			if own != nil {
				at = -1
				for i, a := range args {
					if !own(a) {
						if at >= 0 {
							at = -1
							break
						}
						at = i
					}
				}
			}
			if at >= 0 {
				rest := append(append([]string{}, args[:at]...), args[at+1:]...)
				msg += fmt.Sprintf(". A project goes in --project: %s", strings.Join(append(append([]string{cmd.CommandPath()}, rest...), "--project", args[at]), " "))
			}
		}
		return cobraUsageError{errors.New(msg)}
	}
}

// noArgs is cobra.NoArgs as a usage error: v0.1.4 silently ignored a
// stray word (`repose attach projects` attached to the cwd's project).
func noArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return cobraUsageError{fmt.Errorf("%s takes no arguments, got: %s", cmd.CommandPath(), strings.Join(args, " "))}
	}
	return nil
}

// projectFrom picks the project named by the positional argument or
// --project; naming two different ones is a usage error.
func projectFrom(args []string, g *globalFlags) (string, error) {
	if len(args) == 0 {
		return g.project, nil
	}
	if g.project != "" && g.project != args[0] {
		return "", cobraUsageError{fmt.Errorf("%q and --project %q name two projects; pass one", args[0], g.project)}
	}
	return args[0], nil
}

// completeProject completes the one PROJECT argument with the account's
// slugs.
func completeProject(env func() (*Env, error)) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return projectSlugsForCompletion(env), cobra.ShellCompDirectiveNoFileComp
	}
}

// completeHostTarget completes `--host` (DECISIONS I-1390): the account's
// own hosts by name, from the api, and `repose` for repose's servers.
func completeHostTarget(env func() (*Env, error)) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		out := []string{hostRepose}
		if e, err := env(); err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if hosts, err := e.Client.ListHosts(ctx); err == nil {
				for _, h := range hosts {
					if h.State != "retired" && h.State != "lost" {
						out = append(out, h.Name)
					}
				}
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

// projectSlugsForCompletion asks the api (two seconds at most, a shell is
// waiting) and falls back to the slugs in projects.json.
func projectSlugsForCompletion(env func() (*Env, error)) []string {
	e, err := env()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	seen := map[string]bool{}
	if projects, err := e.Client.ListProjects(ctx); err == nil {
		for _, p := range projects {
			seen[p.Slug] = true
		}
	} else {
		for _, c := range e.Cache.ByRemote {
			if c.Slug != "" {
				seen[c.Slug] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func newLoginCmd(env func() (*Env, error)) *cobra.Command {
	var noBrowser, browser, status bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in, or show the account you are logged in as",
		Long: "Log in with a code: print a link with the code in it, and open it in this\n" +
			"computer's browser when it has one. --status prints the account this laptop is\n" +
			"logged in as, its server and its plan, and exits 3 when there is none.",
		SuggestFor: []string{"whoami", "auth", "signin"},
		Args:       noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			if status {
				return loginStatus(cmd.Context(), e)
			}
			return runLogin(cmd.Context(), e.Dir, e.Cfg, e.httpClient, loginOptsFromEnv(browser, noBrowser))
		},
	}
	cmd.Flags().BoolVar(&status, "status", false, "print the account you are logged in as; exit 3 when logged out")
	cmd.Flags().BoolVar(&browser, "browser", false, "log in through a browser on this computer, where the server allows it")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the link and open no browser")
	return cmd
}

// loginOptsFromEnv is the login options the environment and flags give.
func loginOptsFromEnv(browser, noBrowser bool) loginOptions {
	display := os.Getenv(envDisplay)
	if display == "" {
		display = os.Getenv(envWaylandDisplay)
	}
	return loginOptions{
		Browser:   browser,
		NoBrowser: noBrowser || os.Getenv(envNoBrowser) == "1",
		Display:   display,
		GOOS:      goos(),
		GuestEnv:  os.Getenv(envInGuest) == "1",
	}
}

// loginFirst logs in before a `repose run`, or a `repose host add` that
// is not finishing an install with --join, on a computer that has never
// logged in, when a person is at the terminal (DECISIONS I-627, I-1750):
// the command would only refuse with exit 3 and send them to `repose
// login`. Either is how a new user's account is made. It returns true
// when it logged in, so the caller builds its Env again.
func loginFirst(ctx context.Context, e *Env) (bool, error) {
	if _, ok := e.Client.Tokens.(notLoggedInSource); !ok || e.JSON || !loginFirstAtTerminal() {
		return false, nil
	}
	opts := loginOptsFromEnv(false, false)
	opts.Stdout = os.Stderr
	if err := loginFirstLogin(ctx, e.Dir, e.Cfg, e.httpClient, opts); err != nil {
		return false, err
	}
	return true, nil
}

// loginFirstAtTerminal and loginFirstLogin are loginFirst's terminal
// check and login; tests replace them.
var (
	loginFirstAtTerminal = func() bool { return canPrompt(os.Stdin) && isatty(os.Stderr) }
	loginFirstLogin      = runLogin
)

func newLogoutCmd(env func() (*Env, error)) *cobra.Command {
	var purge, allDevices, yes bool
	cmd := &cobra.Command{
		Use:   "logout",
		Short: "Log out on this laptop and revoke its SSH certificate",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			var confirm func(string) (bool, error)
			if allDevices && !yes && canPrompt(os.Stdin) {
				confirm = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, false, "revoking every device's SSH certificates")
				}
			}
			return runLogout(cmd.Context(), e.Dir, e.Cfg, e.httpClient, logoutOptions{
				Purge:      purge,
				AllDevices: allDevices,
				Yes:        yes,
				Confirm:    confirm,
			}, e.Out)
		},
	}
	cmd.Flags().BoolVar(&purge, "purge", false, "remove ~/.ssh/repose, ~/.config/repose and the Include line on this laptop")
	cmd.Flags().BoolVar(&allDevices, "all-devices", false, "revoke your SSH certificates on every device")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "with --all-devices, skip the confirmation")
	return cmd
}

func newRunCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var opts RunOptions
	var tempRaw string
	var sessionRaw string
	cmd := &cobra.Command{
		Use:     "run [PROJECT]",
		Aliases: []string{"new"},
		Short:   "Create or start this checkout's machine and attach",
		Long: "Create or start this checkout's machine and attach. A new machine gets a copy\n" +
			"of the checkout; after that, repose sync sends new work. Your tool logins and\n" +
			"settings are copied each time.\n\n" +
			"PROJECT is the machine of that name, created if there is none: a second\n" +
			"machine for this checkout, one for a folder with no git remote, or, from your\n" +
			"home folder, any machine of yours, with nothing synced.",
		Example: "  repose run\n" +
			"  repose run -p \"fix the flaky login test\"\n" +
			"  repose run -d --worktree --agent codex -p \"try approach B\"\n" +
			"  repose run spike --temp 3h\n" +
			"  repose run --repo heracraft/todo-app",
		SuggestFor:        []string{"up", "create", "init"},
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			temp, args, err := resolveTempFlag(tempRaw, args)
			if err != nil {
				return cobraUsageError{err}
			}
			opts.Temp = temp
			opts.Session, args = sessionArgs(sessionRaw, args, sessionIDsHere)
			if err := runArgs(&opts, args, g.project); err != nil {
				return err
			}
			if err := checkSessionFlags(opts); err != nil {
				return err
			}
			if opts.ProjectArg != "" && g.project != "" && opts.ProjectArg != g.project {
				return cobraUsageError{fmt.Errorf("%s and --project %s name two projects; pass one", opts.ProjectArg, g.project)}
			}
			if opts.ProjectArg == "" {
				opts.ProjectArg = g.project
			}
			if opts.Agent != "" && !isAgent(opts.Agent) {
				return cobraUsageError{errors.New(agentFlagError(opts.Agent))}
			}
			if err := checkSizeFlag(opts.Size); err != nil {
				return err
			}
			if opts.Window != "" && opts.Prompt == "" {
				return cobraUsageError{fmt.Errorf("-w types -p PROMPT into that window and needs -p")}
			}
			if opts.Window != "" && (opts.Worktree || opts.Agent != "") {
				return cobraUsageError{fmt.Errorf("-w types into an agent that is already running; --worktree and --agent start a new one")}
			}
			if opts.Worktree && opts.Prompt == "" {
				return cobraUsageError{fmt.Errorf("--worktree starts an agent in its own worktree and needs -p PROMPT")}
			}
			// --agent without -p makes it the project's agent, as
			// --multiplexer makes its multiplexer (I-635).
			opts.SetAgent = opts.Agent != "" && opts.Prompt == ""
			if _, err := parseBridgeAllow(opts.BridgeAllow); err != nil {
				return cobraUsageError{fmt.Errorf("--bridge-allow %w", err)}
			}
			if err := checkMultiplexerFlag(opts.Multiplexer); err != nil {
				return err
			}
			if err := checkRepoFlag(&opts); err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			if again, err := loginFirst(cmd.Context(), e); err != nil {
				return err
			} else if again {
				if e, err = env(); err != nil {
					return err
				}
			}
			if canPrompt(os.Stdin) {
				opts.Adopt = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, true, "using a machine")
				}
			}
			return runRun(cmd.Context(), e, opts, false)
		},
	}
	cmd.Flags().StringVar(&opts.Agent, "agent", "", "the agent `NAME` -p starts: claude, opencode, codex, gemini, agy or pi (default: the project's agent, set at creation from config.toml's default_agent); without -p, NAME becomes the project's agent")
	cmd.Flags().StringVar(&opts.Size, "size", "", "`SIZE` of a new or stopped machine: "+classList()+" (default: config.toml's default_size, else large)")
	cmd.Flags().StringVar(&opts.Host, "host", "", "where a new machine is made: one of your hosts by `NAME`, or repose for repose's servers (default: your host when you have one, else repose)")
	_ = cmd.RegisterFlagCompletionFunc("host", completeHostTarget(env))
	cmd.Flags().BoolVar(&opts.GPU, "gpu", false, "attach Apple Silicon GPU passthrough (owned macOS 27+ Mac only)")
	cmd.Flags().StringVarP(&opts.Prompt, "prompt", "p", "", "start an agent on this prompt")
	// Before I-603 the name was --name and PROJECT was the prompt; kept
	// hidden for a release.
	cmd.Flags().StringVar(&opts.Name, "name", "", "the project with this name (repose run NAME)")
	_ = cmd.Flags().MarkHidden("name")
	cmd.Flags().StringVar(&opts.On, "on", "", "add this folder to PROJECT's machine as another checkout, beside its own")
	_ = cmd.RegisterFlagCompletionFunc("on", completeProject(env))
	addTempFlag(cmd, &tempRaw)
	// Moved to `repose sync` (I-367); kept hidden for a release so a
	// script that passes them hears where they went.
	// --stash-remote and --discard-remote are their names before I-633.
	for _, name := range []string{"stash-machine", "stash-remote"} {
		cmd.Flags().BoolVar(&opts.StashRemote, name, false, "moved to repose sync")
		_ = cmd.Flags().MarkHidden(name)
	}
	for _, name := range []string{"discard-machine", "discard-remote"} {
		cmd.Flags().BoolVar(&opts.DiscardRemote, name, false, "moved to repose sync")
		_ = cmd.Flags().MarkHidden(name)
	}
	cmd.Flags().BoolVar(&opts.NoSync, "no-sync", false, "do not sync the checkout, even into a new machine")
	cmd.Flags().BoolVarP(&opts.NoAttach, "no-attach", "d", false, "do not attach; with -p, print the window the agent is in")
	cmd.Flags().BoolVar(&opts.NoPersonal, "no-personal", false, "on a NixOS machine, keep your machine.nix off it from now on")
	_ = cmd.Flags().MarkHidden("no-personal")
	addMultiplexerFlag(cmd, &opts.Multiplexer)
	cmd.Flags().BoolVar(&opts.Worktree, "worktree", false, "start the agent in its own git worktree, on branch worktree-N")
	cmd.Flags().StringVarP(&opts.Window, "window", "w", "", "type -p's text and Enter into this agent `WINDOW` (a name or number from repose ps) instead of starting an agent")
	cmd.Flags().BoolVar(&opts.Bridge, "bridge", false, "bridge this laptop's Chrome to the machine while attached")
	cmd.Flags().StringArrayVar(&opts.BridgeAllow, "bridge-allow", nil, "bridge, and let the agents open only this host (repeatable)")
	addSessionFlag(cmd, &sessionRaw, env)
	cmd.Flags().StringVar(&opts.Repo, "repo", "", "the machine for this GitHub repository, `OWNER/REPO`: made if there is none, and the machine clones it from GitHub; nothing is synced from here")
	_ = cmd.RegisterFlagCompletionFunc("agent", cobra.FixedCompletions(agentNames, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("size", cobra.FixedCompletions(classOrder, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func newAttachCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var bridge bool
	var bridgeAllow []string
	var window string
	var sessionRaw string
	cmd := &cobra.Command{
		Use:   "attach [PROJECT[:CHECKOUT]] [WINDOW]",
		Short: "Attach to a project's session, or to one of its windows",
		Long: "Attach to PROJECT's session (this checkout's, by default) on its current window,\n" +
			"without syncing. With WINDOW (or -w), open on that window: a tmux window's name\n" +
			"or number as repose ps shows it, or on herdr an agent's name. A machine that is\n" +
			"not running comes up first, as with run: a stopped one starts, one in error\n" +
			"restarts, one starting is waited for, and one stopping or being restored is\n" +
			"waited for and then started. On a restarting server it waits for the server.\n" +
			"One word that names no project is WINDOW of this checkout's.",
		Example: "  repose attach\n  repose attach todo-app claude-2\n  repose attach -w 2",
		// `connect` is the word the dashboard's Connect card and other CLIs
		// use for reaching a machine (DECISIONS I-1350).
		SuggestFor: []string{"connect"},
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 2 {
				return cobraUsageError{fmt.Errorf("%s takes PROJECT and WINDOW, got %s", cmd.CommandPath(), gotArgs(args))}
			}
			return nil
		},
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			var err error
			session, args := sessionArgs(sessionRaw, args, sessionIDsHere)
			if args, window, err = windowArgs(args, window, g.project); err != nil {
				return err
			}
			if session != "" && window != "" {
				return cobraUsageError{fmt.Errorf("--session opens the conversation in a new %s; -w opens one that is already there", "window")}
			}
			if _, err := projectFrom(args, g); err != nil {
				return err
			}
			if _, err := parseBridgeAllow(bridgeAllow); err != nil {
				return cobraUsageError{fmt.Errorf("--bridge-allow %w", err)}
			}
			e, err := env()
			if err != nil {
				return err
			}
			return orWindow(cmd.Context(), e, args, window, g.project, func(project, window string) error {
				return runRun(cmd.Context(), e, RunOptions{ProjectArg: project, Window: window, Bridge: bridge, BridgeAllow: bridgeAllow, Session: session}, true)
			})
		},
	}
	cmd.Flags().StringVarP(&window, "window", "w", "", "open on window `NAME` (a name or number, or a herdr agent)")
	cmd.Flags().BoolVar(&bridge, "bridge", false, "bridge this laptop's Chrome to the machine while attached")
	cmd.Flags().StringArrayVar(&bridgeAllow, "bridge-allow", nil, "bridge, and let the agents open only this host (repeatable)")
	addSessionFlag(cmd, &sessionRaw, env)
	return cmd
}

// newSyncCmd is `repose sync` (DECISIONS I-302): `repose run --no-attach`
// under its own name, for putting the checkout on the machine without
// attaching.
func newSyncCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var opts RunOptions
	var tempRaw, sessionRaw string
	cmd := &cobra.Command{
		Use:   "sync [PROJECT]",
		Short: "Send this checkout's changes to its machine",
		Long: "Copy your uncommitted changes and unpushed commits over the machine's checkout,\n" +
			"creating or starting the machine if needed, without attaching. When the machine\n" +
			"changed the same files, name them and ask which copy to keep, or exit 6 with no\n" +
			"terminal to ask on; --stash-machine decides it in advance. Nothing comes back:\n" +
			"git fetch repose does that.\n\n" +
			"sync.exclude in config.toml leaves out files that .gitignore does not.",
		Example:           "  repose sync\n  repose sync --stash-machine",
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			temp, args, err := resolveTempFlag(tempRaw, args)
			if err != nil {
				return cobraUsageError{err}
			}
			opts.Temp = temp
			opts.Session, args = sessionArgs(sessionRaw, args, sessionIDsHere)
			// Checked after --temp took its duration (`sync --temp 2h
			// spike`).
			if err := projectArgs(cmd, args); err != nil {
				return err
			}
			if err := checkSizeFlag(opts.Size); err != nil {
				return err
			}
			if len(args) == 1 {
				if err := positionalProject(&opts, args[0]); err != nil {
					return err
				}
			}
			if err := checkMultiplexerFlag(opts.Multiplexer); err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			if opts.ProjectArg != "" && g.project != "" && opts.ProjectArg != g.project {
				return cobraUsageError{fmt.Errorf("%s and --project %s name two projects; pass one", opts.ProjectArg, g.project)}
			}
			if opts.ProjectArg == "" {
				opts.ProjectArg = g.project
			}
			opts.NoAttach, opts.Sync = true, true
			if canPrompt(os.Stdin) {
				opts.Confirm = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, false, "making a machine")
				}
				opts.Adopt = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, true, "using a machine")
				}
			}
			return withProjectJSON(cmd.Context(), e, opts.ProjectArg, func() error { return runRun(cmd.Context(), e, opts, false) }, func() *Project { return e.acted })
		},
	}
	addProjectJSONFlag(cmd, g)
	cmd.Flags().StringVar(&opts.Size, "size", "", "`SIZE` of a new or stopped machine: "+classList()+" (default: config.toml's default_size, else large)")
	// Before I-603 PROJECT had to exist and --name created; kept hidden
	// for a release.
	cmd.Flags().StringVar(&opts.Name, "name", "", "the project with this name (repose sync NAME)")
	_ = cmd.Flags().MarkHidden("name")
	addTempFlag(cmd, &tempRaw)
	cmd.Flags().BoolVar(&opts.StashRemote, "stash-machine", false, "stash the machine's uncommitted changes there before syncing")
	cmd.Flags().BoolVar(&opts.DiscardRemote, "discard-machine", false, "as --stash-machine, and also end a merge or rebase in progress there")
	// Their names before I-633: "remote" read as a git remote. Hidden
	// for a release.
	cmd.Flags().BoolVar(&opts.StashRemote, "stash-remote", false, "old name of --stash-machine")
	cmd.Flags().BoolVar(&opts.DiscardRemote, "discard-remote", false, "old name of --discard-machine")
	_ = cmd.Flags().MarkHidden("stash-remote")
	_ = cmd.Flags().MarkHidden("discard-remote")
	addMultiplexerFlag(cmd, &opts.Multiplexer)
	addSessionFlag(cmd, &sessionRaw, env)
	_ = cmd.RegisterFlagCompletionFunc("size", cobra.FixedCompletions(classOrder, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func newStartCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "start [PROJECT]",
		Short: "Start a project, or restart one in error",
		Long: "Start a stopped machine, or restart one in error. Nothing is synced. One\n" +
			"starting is waited for, and one stopping or being restored is waited for and\n" +
			"then started. On a restarting server it waits for the server.",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return withProjectJSON(cmd.Context(), e, project, func() error { return StartCmd(cmd.Context(), e, project) }, nil)
		},
	}
	addProjectJSONFlag(cmd, g)
	return cmd
}

func newFreezeCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var wait bool
	cmd := &cobra.Command{
		Use:   "freeze [PROJECT...]",
		Short: "Freeze running machines to free plan memory",
		Long: "Save each PROJECT's memory to encrypted disk and release its plan memory\n" +
			"without stopping tmux, dev servers, or running processes. Returns while the\n" +
			"disk save finishes in the background so you can open another machine right\n" +
			"away; a freeze that fails notifies you. --wait waits for the freeze to finish.",
		Example:           "  repose freeze\n  repose freeze api web\n  repose freeze --wait api",
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeProjects(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			projects, err := projectsFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return freezeWithJSON(cmd.Context(), e, FreezeOptions{Projects: projects, Wait: wait})
		},
	}
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the encrypted memory save to finish, say how long it took, and exit 1 if freezing failed")
	cmd.Flags().BoolVar(&g.json, "json", false, "print the project as JSON as the command leaves it: freezing, or frozen with --wait (an array for several)")
	return cmd
}

func newStopCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var noSnapshot, idle, yes, wait bool
	var window string
	cmd := &cobra.Command{
		Use:   "stop [PROJECT...]",
		Short: "Snapshot and stop projects",
		Long: "Snapshot and stop each PROJECT's machine (this checkout's, by default),\n" +
			"several at once. Every process on it ends. It asks first when an agent is\n" +
			"mid-turn or waiting for an answer; -y skips the question and is required\n" +
			"without a terminal. Nothing is fetched first: the line counts what the\n" +
			"machine keeps that this laptop's checkouts lack, commits not fetched and\n" +
			"files not committed, and the snapshot keeps them. Then it returns while the\n" +
			"snapshot and the shutdown go on; a stop that fails shows in repose ls and\n" +
			"notifies you. --wait waits for the stop instead.\n\n" +
			"With -w it closes that one agent window and the machine keeps running. The\n" +
			"window's worktree is removed too when it has no uncommitted file, no other\n" +
			"window works in it, and this laptop has its branch tip.",
		Example:           "  repose stop\n  repose stop api web\n  repose stop --unused\n  repose stop --wait\n  repose stop -w claude-2",
		SuggestFor:        []string{"down", "halt"},
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeProjects(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			if idle && (len(args) > 0 || g.project != "") {
				return cobraUsageError{fmt.Errorf("--unused stops every unused machine; it takes no PROJECT")}
			}
			if window != "" {
				if idle || len(args) > 1 {
					return cobraUsageError{fmt.Errorf("-w closes a window on one machine; pass one PROJECT")}
				}
				if noSnapshot || wait {
					return cobraUsageError{fmt.Errorf("-w closes a window and the machine keeps running; --no-snapshot and --wait are for a stop")}
				}
				project, err := projectFrom(args, g)
				if err != nil {
					return err
				}
				e, err := env()
				if err != nil {
					return err
				}
				o := StopWindowOptions{Project: project, Window: window, Yes: yes}
				if !yes && canPrompt(os.Stdin) {
					o.Confirm = func(prompt string) (bool, error) { return askYesNo(cmd.Context(), prompt, false, "closing it") }
				}
				return StopWindowCmd(cmd.Context(), e, o)
			}
			var projects []string
			if !idle {
				var err error
				if projects, err = projectsFrom(args, g); err != nil {
					return err
				}
			}
			e, err := env()
			if err != nil {
				return err
			}
			o := StopOptions{Projects: projects, Idle: idle, Snapshot: !noSnapshot, Yes: yes, Wait: wait}
			if !yes && canPrompt(os.Stdin) {
				o.Confirm = func(prompt string) (bool, error) { return askYesNo(cmd.Context(), prompt, false, "stopping") }
			}
			return stopWithJSON(cmd.Context(), e, o)
		},
	}
	cmd.Flags().BoolVar(&noSnapshot, "no-snapshot", false, "stop without taking a snapshot")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the snapshot and the shutdown, say how long they took, and exit 1 when the stop failed")
	cmd.Flags().BoolVar(&idle, "unused", false, "stop every machine running a day with nobody on it and no agent working")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "stop without asking when an agent is working or waiting for an answer")
	cmd.Flags().StringVarP(&window, "window", "w", "", "close this agent `WINDOW` (a name or number from repose ps), and its worktree when nothing in it is lost; the machine keeps running")
	cmd.Flags().BoolVar(&g.json, "json", false, "print the project as JSON as the command leaves it: stopping, or stopped with --wait (an array for several)")
	return cmd
}

func newRestartCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var snapshot, yes bool
	cmd := &cobra.Command{
		Use:   "restart [PROJECT]",
		Short: "Stop and start a project",
		Long: "Stop a running machine and start it again, booting any pending base update.\n" +
			"Files in your home directory and Docker data stay; running processes end.\n" +
			"It skips the snapshot unless --snapshot is set, and asks first when an agent\n" +
			"is mid-turn or waiting for an answer; -y skips the question and is required\n" +
			"without a terminal.",
		Example:           "  repose restart\n  repose restart todo-app\n  repose restart --snapshot todo-app",
		SuggestFor:        []string{"reboot", "reload"},
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			o := RestartOptions{Project: project, Snapshot: snapshot, Yes: yes}
			if !yes && canPrompt(os.Stdin) {
				o.Confirm = func(prompt string) (bool, error) { return askYesNo(cmd.Context(), prompt, false, "restarting") }
			}
			return withProjectJSON(cmd.Context(), e, project, func() error { return RestartCmd(cmd.Context(), e, o) }, nil)
		},
	}
	cmd.Flags().BoolVar(&snapshot, "snapshot", false, "take a snapshot before stopping")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "restart without asking when an agent is working or waiting for an answer")
	addProjectJSONFlag(cmd, g)
	return cmd
}

func newStatusCmd(envJSON func(*cobra.Command) (*Env, error), env func() (*Env, error), g *globalFlags) *cobra.Command {
	var watch bool
	var wait string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:               "status [PROJECT]",
		Short:             "Show a project's machine, agents and git state",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			if watch && wait != "" {
				return cobraUsageError{fmt.Errorf("--follow and --wait are two different waits; pass one")}
			}
			if cmd.Flags().Changed("timeout") && wait == "" {
				return cobraUsageError{fmt.Errorf("--timeout goes with --wait")}
			}
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			switch {
			case watch:
				// Under --json each refresh is one line (NDJSON, I-609).
				e.jsonLines = e.JSON
				return StatusWatch(cmd.Context(), e, project, !e.JSON && e.Out == os.Stdout && canDrawSpinner(os.Stdout))
			case wait != "":
				return StatusWait(cmd.Context(), e, project, wait, timeout)
			}
			return StatusCmd(cmd.Context(), e, project)
		},
	}
	cmd.Flags().Bool("json", false, "print the project, with its checkout's git state, as JSON")
	cmd.Flags().BoolVarP(&watch, "follow", "f", false, "refresh every 5 seconds until Ctrl-C")
	// --watch was the name until I-609; -f is what logs and events take.
	cmd.Flags().BoolVar(&watch, "watch", false, "refresh every 5 seconds until Ctrl-C")
	_ = cmd.Flags().MarkHidden("watch")
	cmd.Flags().StringVar(&wait, "wait", "", "wait until the machine is in `STATE` (running, stopped, ...), then print the status")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long --wait waits before exiting 1, a `DURATION` such as 5m")
	_ = cmd.RegisterFlagCompletionFunc("wait", cobra.FixedCompletions(projectStates, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

// newLsCmd is `repose ls`, which lists projects. It was `repose
// projects` until DECISIONS I-273; that name stays an alias so scripts
// keep working, and no text tells a user to type it.
func newLsCmd(envJSON func(*cobra.Command) (*Env, error)) *cobra.Command {
	var destroyed, all, quiet bool
	cmd := &cobra.Command{
		Use:        "ls",
		Aliases:    []string{"projects"},
		SuggestFor: []string{"list", "project"},
		Short:      "List your projects",
		Args:       noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			if all && !destroyed {
				return cobraUsageError{fmt.Errorf("--all goes with --destroyed")}
			}
			if quiet && e.JSON {
				return cobraUsageError{fmt.Errorf("-q and --json are two different outputs; pass one")}
			}
			e.Quiet = quiet
			if destroyed {
				return DestroyedCmd(cmd.Context(), e, all)
			}
			return ProjectsCmd(cmd.Context(), e)
		},
	}
	cmd.Flags().Bool("json", false, "print as JSON")
	cmd.Flags().BoolVar(&destroyed, "destroyed", false, "list destroyed projects that can still be restored, and until when, and for a week those that went with a removed host")
	cmd.Flags().BoolVar(&all, "all", false, "with --destroyed: every one, not only the newest per name")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only the project names, one per line")
	return cmd
}

func newOpenCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var desktop, stop, noBrowser bool
	var localPort int
	cmd := &cobra.Command{
		Use:   "open [LOCAL:]PORT",
		Short: "Forward a port on the machine to the laptop",
		Long: "Forward PORT on the machine to the same port on the laptop, or to LOCAL, and\n" +
			"open it in the browser, until Ctrl-C. Database ports (5432, 3306, 6379, 27017)\n" +
			"open no browser. The project is the folder's, or --project's.",
		Example:    "  repose open 3000\n  repose open 8080:3000\n  repose open 5432 --project todo-app",
		SuggestFor: []string{"port", "forward", "tunnel", "expose"},
		Args: argsNOwn(0, 1, "at most one [LOCAL:]PORT", func(a string) bool {
			_, _, err := parseOpenPorts(a)
			return err == nil
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			if stop && !desktop {
				return cobraUsageError{fmt.Errorf("--stop goes with --desktop: repose open --desktop --stop (or repose browser stop)")}
			}
			e, err := env()
			if err != nil {
				return err
			}
			if desktop {
				// The old name of `repose browser` (I-292): same
				// behaviour, one line saying where it went.
				_, _ = fmt.Fprintln(e.ErrOut, "repose open --desktop is now repose browser; this still works.")
				return BrowserCmd(cmd.Context(), e, g.project, BrowserOptions{Stop: stop, NoOpen: noBrowser})
			}
			if len(args) != 1 {
				return cobraUsageError{fmt.Errorf("repose open [LOCAL:]PORT (the machine's desktop is repose browser)")}
			}
			local, port, err := parseOpenPorts(args[0])
			if err != nil {
				return cobraUsageError{err}
			}
			if local != 0 && localPort != 0 && local != localPort {
				return cobraUsageError{fmt.Errorf("%s and --local-port %d name two laptop ports; pass one", args[0], localPort)}
			}
			if local == 0 {
				local = localPort
			}
			return OpenPortCmd(cmd.Context(), e, g.project, port, local, noBrowser)
		},
	}
	cmd.Flags().BoolVar(&desktop, "desktop", false, "the old name of repose browser")
	cmd.Flags().BoolVar(&stop, "stop", false, "with --desktop: the old name of repose browser stop")
	_ = cmd.Flags().MarkHidden("desktop")
	_ = cmd.Flags().MarkHidden("stop")
	// LOCAL:PORT replaced it (I-619); hidden for a release.
	cmd.Flags().IntVar(&localPort, "local-port", 0, "local port to bind (repose open LOCAL:PORT)")
	_ = cmd.Flags().MarkHidden("local-port")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the URL instead of opening a browser")
	return cmd
}

// parseOpenPorts reads `repose open`'s argument: PORT, or LOCAL:PORT as
// ssh -L and docker -p write it. local is 0 when not given.
func parseOpenPorts(arg string) (local, port int, err error) {
	num := func(s string) (int, bool) {
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= 1 && n <= 65535
	}
	if l, r, ok := strings.Cut(arg, ":"); ok {
		ln, lok := num(l)
		rn, rok := num(r)
		if !lok || !rok {
			return 0, 0, fmt.Errorf("LOCAL:PORT takes two port numbers (1-65535), got %q", arg)
		}
		return ln, rn, nil
	}
	n, ok := num(arg)
	if !ok {
		return 0, 0, fmt.Errorf("PORT must be a port number (1-65535), got %q; the project is --project NAME", arg)
	}
	return 0, n, nil
}

// newBrowserCmd is `repose browser [PROJECT]` (DECISIONS I-292): watch the
// agent's browser and take it over, in one command; `repose browser
// bridge` (I-296) is the other direction, the laptop's Chrome for the
// agents.
func newBrowserCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var stop, noOpen bool
	root := &cobra.Command{
		Use:   "browser [PROJECT]",
		Short: "Watch and drive the agents' browser on the machine",
		Long: `Start the machine's desktop viewer if needed, forward it to the laptop in the
background (port 6080, or the next free one) and open the viewer page. The page
shows the browser the agent drives, sized to your tab; click and type in it to
log in, solve a captcha or approve a passkey. The password is in the link after
the #. The view sleeps after 30 idle minutes; opening the page wakes it. The
forward closes 10 minutes after the last tab on it closes.

repose browser bridge goes the other way: the agents use your Chrome.`,
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return BrowserCmd(cmd.Context(), e, project, BrowserOptions{Stop: stop, NoOpen: noOpen})
		},
	}
	root.Flags().BoolVar(&noOpen, "no-browser", false, "print the link instead of opening a browser")
	// The old spellings (I-619): `repose browser stop` and --no-browser,
	// as on open and login. Hidden for a release.
	root.Flags().BoolVar(&stop, "stop", false, "the old name of repose browser stop")
	root.Flags().BoolVar(&noOpen, "no-open", false, "the old name of --no-browser")
	_ = root.Flags().MarkHidden("stop")
	_ = root.Flags().MarkHidden("no-open")
	root.AddCommand(&cobra.Command{
		Use:               "stop [PROJECT]",
		Short:             "Stop the browser view and its forward to this laptop",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return BrowserCmd(cmd.Context(), e, project, BrowserOptions{Stop: true})
		},
	})
	// `repose browser bridge` (DECISIONS I-296): the agents on the machine
	// browse in this laptop's Chrome for as long as the command runs.
	var opts BridgeOptions
	bridge := &cobra.Command{
		Use:   "bridge [PROJECT]",
		Short: "Let the machine's agents browse in this laptop's Chrome",
		Long: "Let the agents on a machine browse in this laptop's Chrome, with your logins\n" +
			"and extensions, until Ctrl-C.\n\n" +
			"Needs Chrome 144 or newer with remote debugging turned on at\n" +
			"chrome://inspect/#remote-debugging; when it is off, the command opens that page\n" +
			"and waits. Chrome asks you to allow each connection. Nothing on the machine\n" +
			"changes: its browser tools reach your Chrome through the SSH connection for as\n" +
			"long as this runs. Needs the machine running. --allow HOST keeps the agents to\n" +
			"those hosts; each page they open is listed here.",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			if opts.CDP != "" && opts.UserDataDir != "" {
				return cobraUsageError{fmt.Errorf("--cdp names the browser; --user-data-dir is not needed with it")}
			}
			if _, err := parseBridgeAllow(opts.Allow); err != nil {
				return cobraUsageError{fmt.Errorf("--allow %w", err)}
			}
			e, err := env()
			if err != nil {
				return err
			}
			return BrowserBridgeCmd(cmd.Context(), e, project, opts)
		},
	}
	bridge.Flags().StringVar(&opts.CDP, "cdp", "", "bridge this DevTools server instead, such as http://127.0.0.1:9222")
	bridge.Flags().StringVar(&opts.UserDataDir, "user-data-dir", "", "the profile directory of a Chrome that is not Google Chrome's default one")
	bridge.Flags().BoolVar(&opts.NoBrowser, "no-inspect", false, "don't open chrome://inspect when remote debugging is off")
	// --no-browser said "print the link" on open and browser and
	// something else here (I-619); hidden for a release.
	bridge.Flags().BoolVar(&opts.NoBrowser, "no-browser", false, "the old name of --no-inspect")
	_ = bridge.Flags().MarkHidden("no-browser")
	bridge.Flags().StringArrayVar(&opts.Allow, "allow", nil, "let the agents open only this host (repeatable; *.example.com for subdomains)")
	root.AddCommand(bridge)
	return root
}

func newSecretsCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{Use: "secrets", Short: "Set, list or remove a project's or your account's secrets",
		Long: "Set, list or remove a project's secrets. Agents on the machine see each one\n" +
			"as an environment variable and as a file under /run/repose/secrets. Alone,\n" +
			"list them.\n\n" +
			"With --global, set, list, rm and import act on your account's secrets instead,\n" +
			"which every project gets. A project's own secret of the same name wins.",
		Example:    "  repose secrets set STRIPE_KEY\n  repose secrets set --global COOLIFY_BASE_URL",
		SuggestFor: []string{"env", "secret"}}
	// globalFlag is --global on one subcommand: the account's secrets,
	// for every project (I-697), as config --global is machine.nix.
	globalFlag := func(c *cobra.Command, global *bool) {
		c.Flags().BoolVar(global, "global", false, "act on your account's secrets, which every project gets")
	}
	var fromFile string
	var fromEnv, setGlobal bool
	set := &cobra.Command{
		Use:   "set NAME",
		Short: "Set a secret from a prompt, a pipe, a file or a variable",
		Long: "Set NAME on the project, the folder's or --project's, or with --global on your\n" +
			"account, for every project. The value is asked for, or read from a pipe (one\n" +
			"trailing newline dropped), --from-file or --from-env; it is never an argument,\n" +
			"so it stays out of your shell history. A running machine has it within\n" +
			"seconds.",
		Example: "  repose secrets set STRIPE_KEY\n" +
			"  op read op://dev/stripe/key | repose secrets set STRIPE_KEY\n" +
			"  repose secrets set DATABASE_URL --from-env --project todo-app\n" +
			"  repose secrets set --global COOLIFY_BASE_URL",
		Args: argsN(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			// The name is checked before any value is asked for.
			if err := checkSecretName(args[0]); err != nil {
				return err
			}
			if setGlobal {
				if err := globalProjectConflict(g.project); err != nil {
					return err
				}
			}
			e, err := env()
			if err != nil {
				return err
			}
			value, err := readSecretValue(args[0], fromFile, fromEnv)
			if err != nil {
				return err
			}
			if setGlobal {
				return SecretsSetGlobalCmd(cmd.Context(), e, args[0], value)
			}
			return SecretsSetCmd(cmd.Context(), e, g.project, args[0], value)
		},
	}
	set.Flags().StringVar(&fromFile, "from-file", "", "read the value from the file at `PATH`")
	set.Flags().BoolVar(&fromEnv, "from-env", false, "read the value from $NAME")
	globalFlag(set, &setGlobal)

	var listGlobal bool
	list := &cobra.Command{
		Use:               "list [PROJECT]",
		Aliases:           []string{"ls"},
		Short:             "List a project's or your account's secret names",
		Long:              "List the project's secret names and dates, never values. On a terminal the\naccount's secrets, which the project gets too, follow. With --global, list the\naccount's alone.",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			if listGlobal {
				if err := globalProjectConflict(project); err != nil {
					return err
				}
			}
			e, err := env()
			if err != nil {
				return err
			}
			if listGlobal {
				return SecretsListGlobalCmd(cmd.Context(), e)
			}
			return SecretsListCmd(cmd.Context(), e, project)
		},
	}
	list.Flags().BoolVar(&g.json, "json", false, "print the names and dates as JSON")
	globalFlag(list, &listGlobal)
	var rmGlobal bool
	rm := &cobra.Command{
		Use:        "rm NAME...",
		Aliases:    []string{"remove"},
		SuggestFor: []string{"delete", "unset"},
		Short:      "Remove secrets from a project or your account",
		Long:       "Remove each NAME from the project, or with --global from your account. A\nrunning machine loses them within seconds.",
		Args:       argsN(1, -1, "one or more NAMEs"),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if rmGlobal {
				return accountSecretNamesForCompletion(env), cobra.ShellCompDirectiveNoFileComp
			}
			return secretNamesForCompletion(env, g.project), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if rmGlobal {
				if err := globalProjectConflict(g.project); err != nil {
					return err
				}
			}
			// Several names, as every other rm takes (review 2026-12-06,
			// I-2040); every name is checked before any is removed, so
			// a project slug typed after them removes nothing.
			for _, name := range args {
				if !secretNameRe.MatchString(name) {
					return exitf(ExitUsage, "NAME must match [A-Z][A-Z0-9_]{0,63}, got %q", name)
				}
			}
			e, err := env()
			if err != nil {
				return err
			}
			for _, name := range args {
				if rmGlobal {
					err = SecretsRmGlobalCmd(cmd.Context(), e, name)
				} else {
					err = SecretsRmCmd(cmd.Context(), e, g.project, name)
				}
				if err != nil {
					return err
				}
			}
			return nil
		},
	}
	globalFlag(rm, &rmGlobal)
	var chooseOn, chooseOff, chooseReset bool
	choose := &cobra.Command{
		Use:   "choose [NAME...]",
		Short: "Choose which laptop logins and files repose run copies",
		Long: "Choose which of your laptop's logins and files repose run copies to the\n" +
			"machine: " + strings.Join(loginNames(), ", ") + ".\n\n" +
			"With no flags, show a list to toggle in a terminal, or print it otherwise.\n" +
			"--off NAME... leaves them on your laptop, --on NAME... copies them again, and\n" +
			"--reset drops the list. Without --project the list is for every project; with\n" +
			"--project NAME it is that project's own.",
		ValidArgs: loginNames(),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return SecretsChooseCmd(cmd.Context(), e, g.project, chooseOn, chooseOff, chooseReset, args)
		},
	}
	choose.Flags().BoolVar(&chooseOn, "on", false, "copy the NAMEs at each repose run")
	choose.Flags().BoolVar(&chooseOff, "off", false, "leave the NAMEs on your laptop, and remove the machine's copies")
	choose.Flags().BoolVar(&chooseReset, "reset", false, "drop the list (a project's: it follows the shared one)")
	root.AddCommand(set, list, rm, newSecretsImportCmd(env, g), choose)
	bareRuns(root, list)
	return root
}

func readSecretValue(name, fromFile string, fromEnv bool) ([]byte, error) {
	switch {
	case fromFile != "":
		b, err := os.ReadFile(fromFile)
		if err != nil {
			return nil, exitf(ExitUsage, "Could not read %s: %v", fromFile, err)
		}
		return b, nil
	case fromEnv:
		v, ok := os.LookupEnv(name)
		if !ok {
			return nil, cobraUsageError{fmt.Errorf("$%s is not set", name)}
		}
		return []byte(v), nil
	case !term.IsTerminal(int(os.Stdin.Fd())):
		// `op read ... | repose secrets set NAME` (I-620): the value is
		// the input, less the one newline an echo or a password manager
		// ends it with. A terminal, even with TERM=dumb, gets the hidden
		// prompt: its typing must not echo.
		return readPipedSecret(os.Stdin, name)
	default:
		_, _ = fmt.Fprintf(os.Stderr, "Value for %s: ", name)
		v, err := readHiddenLine()
		if err != nil {
			return nil, err
		}
		return v, nil
	}
}

func newConfigCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{Use: "config", Hidden: true, Short: "Show the machine's configuration and its revisions",
		Long: `Show the machine's configuration and its revisions. Alone, print it: the
project's repose.nix on a Nix machine, what an older menu holds on an Ubuntu
one. On an Ubuntu machine, install software with apt-get on the machine.

With --global, each command acts on your machine.nix instead (Nix machines):
a home-manager module every Nix machine of your account gets, kept at
~/.config/repose/machine.nix and on your account. repose run pushes that file
when it changed; repose config off PROJECT keeps it off one machine.

The CLI's own settings are keys in ~/.config/repose/config.toml.`,
		Example: "  repose config revisions\n  repose config apply --revision 3f2a9c1e\n  repose config --global edit"}
	var global bool
	root.PersistentFlags().BoolVar(&global, "global", false, "act on your machine.nix, which every NixOS machine of your account gets")
	// globalEnv is env() with --global's refusal of a project argument.
	globalEnv := func() (*Env, error) {
		if global && g.project != "" {
			return nil, cobraUsageError{fmt.Errorf("--global takes no --project (%s): machine.nix applies to every NixOS machine of your account", g.project)}
		}
		return env()
	}
	// projectEnv is globalEnv for show and edit, which take [PROJECT]
	// (I-566).
	projectEnv := func(args []string) (*Env, string, error) {
		project, err := projectFrom(args, g)
		if err != nil {
			return nil, "", err
		}
		if global && project != "" {
			return nil, "", cobraUsageError{fmt.Errorf("--global takes no project (%s): machine.nix applies to every NixOS machine of your account", project)}
		}
		e, err := env()
		return e, project, err
	}
	var showRevisions bool
	show := &cobra.Command{
		Use:               "show [PROJECT]",
		Short:             "Print the project's repose.nix, or its menu on an Ubuntu machine",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, project, err := projectEnv(args)
			if err != nil {
				return err
			}
			if global {
				return GlobalShowCmd(cmd.Context(), e, showRevisions)
			}
			return ConfigShowCmd(cmd.Context(), e, project, showRevisions)
		},
	}
	// `repose config revisions` replaced it (I-622); hidden for a release.
	show.Flags().BoolVar(&showRevisions, "revisions", false, "the old name of repose config revisions")
	_ = show.Flags().MarkHidden("revisions")

	var revQuiet bool
	revisions := &cobra.Command{
		Use:               "revisions [PROJECT]",
		Short:             "List the configuration's revisions, newest first",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			if revQuiet && g.json {
				return cobraUsageError{fmt.Errorf("-q and --json are two different outputs; pass one")}
			}
			e, project, err := projectEnv(args)
			if err != nil {
				return err
			}
			e.Quiet = revQuiet
			if global {
				return GlobalShowCmd(cmd.Context(), e, true)
			}
			return ConfigRevisionsCmd(cmd.Context(), e, project)
		},
	}
	revisions.Flags().BoolVar(&g.json, "json", false, "print as JSON")
	revisions.Flags().BoolVarP(&revQuiet, "quiet", "q", false, "print only the revision ids, one per line")

	edit := &cobra.Command{
		Use:               "edit [PROJECT]",
		Short:             "Edit the project's repose.nix in $EDITOR and apply it (Nix machines)",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, project, err := projectEnv(args)
			if err != nil {
				return err
			}
			if global {
				return GlobalEditCmd(cmd.Context(), e, openInEditor)
			}
			return ConfigEditCmd(cmd.Context(), e, project, openInEditor)
		},
	}
	var revision string
	apply := &cobra.Command{
		Use:   "apply [PATH]",
		Short: "Apply a repose.nix file or an earlier revision",
		Long: "Apply PATH (default ./repose.nix, Nix machines) to the machine, or with\n" +
			"neither, the current configuration again. --revision ID switches the running\n" +
			"machine back to an earlier revision. With --global, push PATH (default\n" +
			"~/.config/repose/machine.nix) to your account.",
		Example: "  repose config apply\n  repose config apply --revision 3f2a9c1e\n  repose config --global apply",
		Args:    argsN(0, 1, "at most one PATH"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if revision != "" && (len(args) > 0 || global) {
				return cobraUsageError{fmt.Errorf("--revision applies one of the project's revisions; it takes no PATH and no --global")}
			}
			e, err := globalEnv()
			if err != nil {
				return err
			}
			if revision != "" {
				return ConfigApplyRevisionCmd(cmd.Context(), e, g.project, revision)
			}
			path := ""
			if len(args) == 1 {
				path = args[0]
			}
			if global {
				return GlobalApplyCmd(cmd.Context(), e, path)
			}
			return ConfigApplyCmd(cmd.Context(), e, g.project, path)
		},
	}
	apply.Flags().StringVar(&revision, "revision", "", "switch the machine to this earlier revision (an `ID` that revisions shows)")
	_ = apply.RegisterFlagCompletionFunc("revision", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return revisionIDsForCompletion(env, g.project), cobra.ShellCompDirectiveNoFileComp
	})
	// add and remove are hidden since DECISIONS I-1698: refused on an
	// Ubuntu machine (remove takes an older menu's item off it for one
	// release), kept on a Nix one and with --global for the rest of the
	// Nix runtime's life.
	add := &cobra.Command{
		Use:    "add [PACKAGE...]",
		Hidden: true,
		Short:  "Add menu entries or package names to the machine",
		Long: `Add packages and services to the machine.

A name the dashboard's menu has (bun, postgresql, portless, ...) adds that
menu entry, services included. Any other name is a package: on an Ubuntu
machine an apt package (ffmpeg, libpq-dev, python3.12-venv), on a Nix machine
a nixpkgs attribute (gcc, nodejs_22, python312Packages.black; find names at
https://search.nixos.org/packages).

With no names, it lists the menu's entries by group.

A Nix project whose repose.nix was edited by hand has no menu; add packages
there with repose config edit.

With --global, the names go into the home.packages list of your
machine.nix, every NixOS machine of your account gets them, and the menu's
services are not available.`,
		Example: "  repose config add postgresql bun\n  repose config add ffmpeg libpq-dev\n  repose config --global add ripgrep",
		Args:    cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := globalEnv()
			if err != nil {
				return err
			}
			if global {
				return GlobalPackagesCmd(cmd.Context(), e, args, true)
			}
			return ConfigAddCmd(cmd.Context(), e, g.project, args)
		},
	}
	remove := &cobra.Command{
		Use:        "remove PACKAGE...",
		Hidden:     true,
		Aliases:    []string{"rm"},
		SuggestFor: []string{"delete"},
		Short:      "Remove packages added with config add",
		Example:    "  repose config remove air\n  repose config --global remove ripgrep",
		Args:       argsN(1, -1, "one or more package names"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := globalEnv()
			if err != nil {
				return err
			}
			if global {
				return GlobalPackagesCmd(cmd.Context(), e, args, false)
			}
			return ConfigRemoveCmd(cmd.Context(), e, g.project, args)
		},
	}
	// `repose config --global on|off [PROJECT]` (I-622): machine.nix on or
	// off for one machine; `repose run --no-personal` is off's shortcut.
	switchCmd := func(on bool) *cobra.Command {
		use, short := "off [PROJECT]", "Keep your machine.nix off the project's machine (Nix machines)"
		if on {
			use, short = "on [PROJECT]", "Give the project's machine your machine.nix again (Nix machines)"
		}
		return &cobra.Command{
			Use:               use,
			Short:             short,
			Args:              projectArgs,
			ValidArgsFunction: completeProject(env),
			RunE: func(cmd *cobra.Command, args []string) error {
				project, err := projectFrom(args, g)
				if err != nil {
					return err
				}
				e, err := env()
				if err != nil {
					return err
				}
				return PersonalSwitchCmd(cmd.Context(), e, project, on)
			},
		}
	}
	// `config set` and `config get` are what a user of git or npm types for
	// the CLI's own settings, which are config.toml keys (DECISIONS
	// I-622); hidden, they say where those are.
	settings := func(verb string) *cobra.Command {
		return &cobra.Command{
			Use:                verb,
			Hidden:             true,
			DisableFlagParsing: true,
			RunE: func(cmd *cobra.Command, args []string) error {
				return cobraUsageError{fmt.Errorf("repose config changes the machine's Nix packages; the CLI's settings (default_agent, default_size, editor, ...) are keys in %s", displayConfigTOML())}
			},
		}
	}
	root.AddCommand(show, revisions, edit, apply, add, remove, switchCmd(true), switchCmd(false), settings("set"), settings("get"))
	// Out of help and the docs with the machines it was for (I-2629).
	for _, c := range root.Commands() {
		c.Hidden = true
	}
	bareRuns(root, show)
	return root
}

func openInEditor(path string) error {
	editor := os.Getenv(envVisual)
	if editor == "" {
		editor = os.Getenv(envEditor)
	}
	if editor == "" {
		editor = "vi"
	}
	// $EDITOR is often "code --wait" or "emacsclient -t": a command line,
	// not a path.
	fields := strings.Fields(editor)
	cmd := exec.Command(fields[0], append(fields[1:], path)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func newSnapshotsCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{Use: "snapshots", Short: "List, take or restore snapshots",
		Long: "List, take or restore snapshots. Alone, list them: this checkout's\nproject, or every project from a folder that belongs to none."}
	var as string
	var yes bool
	var quiet bool
	list := &cobra.Command{
		Use:               "list [PROJECT]",
		Aliases:           []string{"ls"},
		Short:             "List snapshots, of PROJECT or of every project",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			if quiet && g.json {
				return cobraUsageError{fmt.Errorf("-q and --json are two different outputs; pass one")}
			}
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			e.Quiet = quiet
			return SnapshotsListCmd(cmd.Context(), e, project)
		},
	}
	list.Flags().BoolVar(&g.json, "json", false, "print as JSON")
	list.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only the snapshot ids, one per line")
	create := &cobra.Command{
		Use:               "create [PROJECT]",
		Short:             "Take a snapshot now",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return SnapshotsCreateCmd(cmd.Context(), e, project)
		},
	}
	create.Flags().BoolVar(&g.json, "json", false, "print the snapshot as JSON when done")
	restore := &cobra.Command{
		Use:   "restore [PROJECT] SNAPSHOT_ID",
		Short: "Restore a snapshot over a stopped project, or into a new one",
		Long: "Replace a stopped project's disk with one of its snapshots, after a question.\n" +
			"With --as NAME, restore the snapshot into a new project called NAME, which\n" +
			"starts. SNAPSHOT_ID is the 8 characters repose snapshots list shows, 4 or more\n" +
			"of their start, or the whole id (snapshots list -q).",
		Example:           "  repose snapshots restore todo-app 9c1e04ab\n  repose snapshots restore todo-app 9c1e04ab --as todo-app-old",
		Args:              snapshotRestoreArgs,
		ValidArgsFunction: completeSnapshotRestore(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args[:len(args)-1], g)
			if err != nil {
				return err
			}
			if project == "" {
				// The no-project hint keeps the id the user typed.
				g.command = "repose snapshots restore PROJECT " + args[len(args)-1]
			}
			e, err := env()
			if err != nil {
				return err
			}
			id, err := resolveSnapshotID(cmd.Context(), e, project, args[len(args)-1])
			if err != nil {
				return err
			}
			var confirm func(string) (bool, error)
			if !yes {
				confirm = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, false, "restoring in place")
				}
			}
			return SnapshotsRestoreCmd(cmd.Context(), e, project, id, as, confirm)
		},
	}
	restore.Flags().StringVar(&as, "as", "", "restore into a new project with this name instead of replacing this one")
	// --as-new was this flag's name; `repose restore` says --as (I-619).
	// Hidden for a release.
	restore.Flags().StringVar(&as, "as-new", "", "the old name of --as")
	_ = restore.Flags().MarkHidden("as-new")
	restore.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation")
	root.AddCommand(list, create, restore)
	bareRuns(root, list)
	return root
}

// snapshotRestoreArgs is `restore [PROJECT] SNAPSHOT_ID` (I-566):
// the api finds a snapshot under its project, so the project
// comes first when named, as on every command whose object is one.
func snapshotRestoreArgs(cmd *cobra.Command, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return cobraUsageError{fmt.Errorf("%s takes [PROJECT] SNAPSHOT_ID, got %s", cmd.CommandPath(), gotArgs(args))}
	}
	return nil
}

// addTempFlag is run's and sync's --temp [DURATION] (DECISIONS I-351).
// Bare, it is 24h; `--temp 3h` takes the argument after it when that
// reads as a duration, `--temp=3h` always does.
func addTempFlag(cmd *cobra.Command, raw *string) {
	cmd.Flags().StringVar(raw, "temp", "", "a new machine, destroyed with no snapshot after DURATION (10m to 24h, default 24h)")
	cmd.Flags().Lookup("temp").NoOptDefVal = tempBare
	_ = cmd.RegisterFlagCompletionFunc("temp", cobra.FixedCompletions(tempDurations, cobra.ShellCompDirectiveNoFileComp))
}

// newKeepCmd is `repose keep`: a temporary machine becomes a normal one
// (DECISIONS I-347), or, with a duration, goes that long from now (I-612).
func newKeepCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "keep [PROJECT] [DURATION]",
		Short: "Keep a temporary machine for good, or for DURATION from now",
		Long: "Make a temporary machine a normal one, which is no longer destroyed. With\n" +
			"DURATION (10m to 24h), keep it temporary and destroy it that long from now\n" +
			"instead. One argument that is a number and a unit (s, m, h, d or w) is\n" +
			"DURATION.",
		Example:           "  repose keep\n  repose keep tmp-k3f9 3h",
		Args:              keepArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			var d time.Duration
			if n := len(args); n > 0 && (n == 2 || looksLikeDuration(args[0])) {
				var err error
				if d, err = parseKeepDuration(args[n-1]); err != nil {
					return cobraUsageError{err}
				}
				args = args[:n-1]
			}
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return KeepCmd(cmd.Context(), e, project, d)
		},
	}
}

// keepArgs allows `keep [PROJECT] [DURATION]`.
func keepArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 2 {
		return cobraUsageError{fmt.Errorf("%s takes at most PROJECT and DURATION, got %d arguments: %s", cmd.CommandPath(), len(args), strings.Join(args, " "))}
	}
	return nil
}

// newRmCmd is `repose rm`, which destroys projects. It was `repose
// destroy` until DECISIONS I-273; that name stays an alias.
func newRmCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var yes, wait bool
	cmd := &cobra.Command{
		Use:        "rm [PROJECT...]",
		Aliases:    []string{"destroy"},
		SuggestFor: []string{"delete", "remove"},
		Short:      "Destroy projects, keeping a final snapshot for 30 days",
		Long: "Destroy each PROJECT (this checkout's, by default), after one question. A final\n" +
			"snapshot of each is kept for 30 days, and repose restore brings it back; a\n" +
			"temporary project gets none.\n\n" +
			"With PROJECT:CHECKOUT, remove only that checkout, one repose run --on added,\n" +
			"with its worktrees, from the running machine. The machine and its own checkout\n" +
			"stay.",
		Example:           "  repose rm todo-app-2 todo-app-3\n  repose rm -y tmp-k3f9\n  repose rm todo-app:api",
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeProjects(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			projects, err := projectsFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			var confirm func(string) (bool, error)
			if !yes {
				confirm = func(prompt string) (bool, error) { return askYesNo(cmd.Context(), prompt, false, "destroying") }
			}
			if len(projects) == 1 && strings.Contains(e.resolveArg(projects[0]), ":") && !yes && !canPrompt(os.Stdin) {
				// Refused before the connect (I-618).
				confirm = nil
			}
			return DestroyProjectsCmd(cmd.Context(), e, projects, yes, wait, confirm)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait until the destroy is done and report how it ended (for scripts)")
	return cmd
}

// projectsFrom is projectFrom for commands that take several PROJECTs:
// --project is one more, unless it repeats one of them.
func projectsFrom(args []string, g *globalFlags) ([]string, error) {
	if len(args) <= 1 {
		p, err := projectFrom(args, g)
		return []string{p}, err
	}
	if g.project != "" && !slices.Contains(args, g.project) {
		return nil, cobraUsageError{fmt.Errorf("--project %q and %s name different projects; pass them all as arguments", g.project, strings.Join(args, " "))}
	}
	return args, nil
}

// completeProjects completes any number of PROJECTs, leaving out the ones
// already given.
func completeProjects(env func() (*Env, error)) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		var out []string
		for _, s := range projectSlugsForCompletion(env) {
			if !slices.Contains(args, s) {
				out = append(out, s)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func newRestoreCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var as, snapshot string
	cmd := &cobra.Command{
		Use:   "restore [NAME]",
		Short: "Bring back a destroyed project from a snapshot",
		Long: "Restore NAME, a project destroyed in the last 30 days (or one that still\n" +
			"exists), from its newest snapshot into a new project called NAME, or --as\n" +
			"NEW-NAME when that name is in use. Without NAME, inside a checkout, restore the\n" +
			"destroyed project with this checkout's remote. repose ls --destroyed lists what\n" +
			"can be restored; repose snapshots restore restores over a project in place.",
		Example:    "  repose restore todo-app\n  repose restore todo-app --as todo-app-2\n  repose ls --destroyed",
		SuggestFor: []string{"undo", "undelete", "recover"},
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return cobraUsageError{fmt.Errorf("%s takes one NAME, got %d arguments: %s", cmd.CommandPath(), len(args), strings.Join(args, " "))}
			}
			return nil
		},
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return destroyedSlugsForCompletion(env), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			// --project NAME is NAME, as on every command whose object
			// is a project (I-619); it was ignored here.
			name, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			var ask func(string) (string, error)
			if canPrompt(os.Stdin) {
				ask = func(prompt string) (string, error) { return askLine(cmd.Context(), prompt) }
			}
			return RestoreCmd(cmd.Context(), e, name, as, snapshot, ask)
		},
	}
	cmd.Flags().StringVar(&as, "as", "", "name the restored project `NEW-NAME` (default: its old name)")
	cmd.Flags().StringVar(&snapshot, "snapshot", "", "`ID` of the snapshot to restore (default: the newest)")
	_ = cmd.RegisterFlagCompletionFunc("snapshot", func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) == 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return snapshotIDsForCompletion(env, args[0]), cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

func newForkCmd() *cobra.Command {
	// Hidden for one release: an old script or a user's muscle memory
	// reaches the line that says where to go instead of "unknown command"
	// (I-1082). DisableFlagParsing lets any old flag through to it.
	return &cobra.Command{
		Use:                "fork",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return ForkCmd()
		},
	}
}

func newResizeCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var size string
	var gpu, noGPU bool
	var yes bool
	cmd := &cobra.Command{
		Use:   "resize [PROJECT] [DISK]",
		Short: "Grow a project's disk, change its size, or toggle GPU",
		Long: "With DISK (80G, 1T), grow the project's disk; disks can't shrink. With --size,\n" +
			"change the project's size: " + classList() + ".\n" +
			"With --gpu or --no-gpu, turn Apple Silicon GPU passthrough on or off for a\n" +
			"machine on your own macOS 27+ Mac. A stopped project starts with the new\n" +
			"setting; a running one is stopped, changed and started again, which ends\n" +
			"every process on it, after a question that -y skips. PROJECT defaults to\n" +
			"this checkout's project; one argument that reads as a size is DISK.",
		Example:           "  repose resize 80G\n  repose resize todo-app --size xl\n  repose resize todo-app --gpu -y\n  repose resize todo-app 160G --size xl -y",
		Args:              resizeArgs,
		ValidArgsFunction: completeResize(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, bytes, err := parseResizeArgs(args, g)
			if err != nil {
				return err
			}
			if gpu && noGPU {
				return cobraUsageError{errors.New("pass either --gpu or --no-gpu, not both")}
			}
			if bytes == 0 && size == "" && !gpu && !noGPU {
				return cobraUsageError{fmt.Errorf("resize needs a disk size (e.g. 80G), --size %s, --gpu, or --no-gpu", strings.Join(classOrder, "|"))}
			}
			if size != "" {
				if _, ok := classSpecs[size]; !ok {
					return cobraUsageError{fmt.Errorf("--size must be %s, got %q", classList(), size)}
				}
			}
			e, err := env()
			if err != nil {
				return err
			}
			return withProjectJSON(cmd.Context(), e, project, func() error {
				if bytes > 0 && (size != "" || gpu || noGPU) {
					if selfID, selfSlug := e.selfGuestIdentity(); selfID != "" || selfSlug != "" {
						p, err := requireProject(cmd.Context(), e, project)
						if err != nil {
							return err
						}
						if err := refuseSelfTarget(e, []*Project{p}, "resize"); err != nil {
							return err
						}
					}
				}
				if bytes > 0 {
					if err := ResizeCmd(cmd.Context(), e, project, bytes); err != nil {
						return err
					}
				}
				var confirm func(string) (bool, error)
				if !yes {
					confirm = func(prompt string) (bool, error) {
						return askYesNo(cmd.Context(), prompt, false, "restarting the machine")
					}
				}
				if size != "" && (gpu || noGPU) {
					return ResizeClassAndGPUCmd(cmd.Context(), e, project, size, gpu, confirm)
				}
				if size != "" {
					if err := ResizeClassCmd(cmd.Context(), e, project, size, confirm); err != nil {
						return err
					}
				}
				if gpu || noGPU {
					return ResizeGPUCmd(cmd.Context(), e, project, gpu, confirm)
				}
				return nil
			}, nil)
		},
	}
	addProjectJSONFlag(cmd, g)
	cmd.Flags().StringVar(&size, "size", "", "change the project's `SIZE`: "+classList())
	cmd.Flags().BoolVar(&gpu, "gpu", false, "enable Apple Silicon GPU passthrough (owned macOS 27+ Mac only)")
	cmd.Flags().BoolVar(&noGPU, "no-gpu", false, "disable Apple Silicon GPU passthrough")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "with --size, --gpu or --no-gpu on a running project, restart it without asking")
	_ = cmd.RegisterFlagCompletionFunc("size", cobra.FixedCompletions(classOrder, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

// resizeArgs allows `resize [PROJECT] [DISK]`: the project is positional
// like every other command's (I-155), and a disk size can follow it.
func resizeArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 2 {
		return cobraUsageError{fmt.Errorf("%s takes at most PROJECT and DISK, got %d arguments: %s", cmd.CommandPath(), len(args), strings.Join(args, " "))}
	}
	return nil
}

// parseResizeArgs reads `[PROJECT] [DISK]`. With two arguments the first is
// the project and the second must be a size. One argument is DISK when it
// reads as a size (`repose resize 80G` keeps working) and PROJECT otherwise
// (`repose resize izma --size xl`); a project whose name reads as a size is
// named with --project.
func parseResizeArgs(args []string, g *globalFlags) (string, int64, error) {
	var projectArgs []string
	var disk string
	switch len(args) {
	case 2:
		projectArgs, disk = args[:1], args[1]
	case 1:
		// A bare number is a disk size missing its unit, not a project.
		var unitErr *sizeUnitError
		if _, err := parseSize(args[0]); err == nil || errors.As(err, &unitErr) {
			disk = args[0]
		} else {
			projectArgs = args
		}
	}
	project, err := projectFrom(projectArgs, g)
	if err != nil {
		return "", 0, err
	}
	var bytes int64
	if disk != "" {
		if bytes, err = parseSize(disk); err != nil {
			return "", 0, cobraUsageError{err}
		}
	}
	return project, bytes, nil
}

// completeResize offers the account's slugs for the first argument only.
func completeResize(env func() (*Env, error)) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return projectSlugsForCompletion(env), cobra.ShellCompDirectiveNoFileComp
	}
}

func newLogsCmd(envJSON func(*cobra.Command) (*Env, error), env func() (*Env, error), g *globalFlags) *cobra.Command {
	var kind, since string
	var follow bool
	var tail int
	cmd := &cobra.Command{
		Use:   "logs [PROJECT]",
		Short: "Show a machine's console, build or operation log",
		Long: "Show one of the machine's logs (--kind):\n" +
			"  console  what it printed during a boot that failed; a clean boot leaves none\n" +
			"  build    the last configuration build's log\n" +
			"  ops      one line per operation: kind, how it ended, how long it took\n\n" +
			"repose events shows what the agents did.",
		Example:           "  repose logs --kind ops --since 2d\n  repose logs --kind build -f",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			switch kind {
			case "", "console", "build", "ops":
			default:
				return cobraUsageError{fmt.Errorf("--kind must be console, build or ops, got %q", kind)}
			}
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			return LogsCmd(cmd.Context(), e, project, kind, since, tail, follow, nil)
		},
	}
	cmd.Flags().Bool("json", false, "print each line as JSON, one per line")
	cmd.Flags().StringVar(&kind, "kind", "console", "console|build|ops")
	cmd.Flags().StringVar(&since, "since", "", "only lines after this: 90m, 2d, 1w, 2026-10-01 or an RFC 3339 time")
	cmd.Flags().IntVarP(&tail, "tail", "n", 0, "only the last N lines (then new ones with -f)")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "poll for new lines every 2s")
	_ = cmd.RegisterFlagCompletionFunc("kind", cobra.FixedCompletions([]string{"console", "build", "ops"}, cobra.ShellCompDirectiveNoFileComp))
	return cmd
}

func newEventsCmd(envJSON func(*cobra.Command) (*Env, error), env func() (*Env, error), g *globalFlags) *cobra.Command {
	var since string
	var follow bool
	cmd := &cobra.Command{
		Use:   "events [PROJECT]",
		Short: "Show what agents and repose did on a project",
		Long: "Show a project's events, oldest first: what its agents finished, asked, said or\n" +
			"hit, and what happened to its machine. Outside a checkout, with no PROJECT, show\n" +
			"every project's.",
		Example:           "  repose events\n  repose events todo-app --since 3d\n  repose events -f",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			if since == "" {
				since = "24h"
			}
			return EventsCmd(cmd.Context(), e, project, since, follow, nil)
		},
	}
	cmd.Flags().Bool("json", false, "print each event as JSON, one per line")
	cmd.Flags().StringVar(&since, "since", "24h", "only events after this: 90m, 2d, 1w, 2026-10-01 or an RFC 3339 time")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "poll for new events every 10s")
	return cmd
}

func newQuestionsCmd(envJSON func(*cobra.Command) (*Env, error), env func() (*Env, error), g *globalFlags) *cobra.Command {
	var quiet bool
	cmd := &cobra.Command{
		Use:   "questions [PROJECT]",
		Short: "List the questions agents on any project are waiting on you to answer",
		Long: "List the questions agents on any of your projects, or on PROJECT, are waiting on\n" +
			"you to answer with repose reply, then the agents waiting at a prompt in their\n" +
			"terminal, which `repose run -w WINDOW -p TEXT` answers.",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			if quiet && e.JSON {
				return cobraUsageError{fmt.Errorf("-q and --json are two different outputs; pass one")}
			}
			e.Quiet = quiet
			return QuestionsCmd(cmd.Context(), e, project)
		},
	}
	cmd.Flags().Bool("json", false, "print the questions as JSON")
	cmd.Flags().BoolVarP(&quiet, "quiet", "q", false, "print only the question ids, one per line")
	return cmd
}

func newReplyCmd(envJSON func(*cobra.Command) (*Env, error), g *globalFlags) *cobra.Command {
	var question string
	var dismiss bool
	cmd := &cobra.Command{
		Use:   "reply [PROJECT] [--] [ANSWER...]",
		Short: "Answer a question an agent asked with repose-ask",
		Long: "Answer a waiting question. A first word that names one of your projects is\n" +
			"PROJECT; otherwise every word is the answer, which works while one question is\n" +
			"waiting. Put -- before an answer that starts with a project's name. With no\n" +
			"answer, ask for one. When the question has options, the answer is one of them.\n" +
			"A question that asks for a secret takes its value at a prompt that shows a *\n" +
			"for each character, or from standard input, and stores it as the project's\n" +
			"secret. A value of several lines has to come from standard input.\n" +
			"--dismiss [PROJECT] cancels the question without an answer.",
		Example: "  repose reply yes\n  repose reply todo-app \"use the staging database\"\n  repose reply --question 7f3a -- todo-app is fine\n  op read op://dev/stripe/key | repose reply todo-app\n  repose reply --dismiss todo-app",
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			// `--` ends the project: before it at most one word, the
			// project; after it every word is the answer (I-608).
			project, mayName := g.project, true
			switch dash := cmd.ArgsLenAtDash(); {
			case dash == 0:
				mayName = false
			case dash == 1:
				if project != "" && project != args[0] {
					return cobraUsageError{fmt.Errorf("%q and --project %q name two projects; pass one", args[0], project)}
				}
				project, args, mayName = args[0], args[1:], false
			case dash > 1:
				return cobraUsageError{fmt.Errorf("only PROJECT goes before --: repose reply [PROJECT] -- ANSWER")}
			}
			if dismiss {
				return DismissCmd(cmd.Context(), e, args, project, question)
			}
			return replyCmd(cmd.Context(), e, args, project, question, os.Stdin, canPrompt(os.Stdin), mayName)
		},
	}
	cmd.Flags().Bool("json", false, "print the answered question as JSON")
	cmd.Flags().BoolVar(&dismiss, "dismiss", false, "cancel the question without an answer; its repose-ask exits 5")
	cmd.Flags().StringVar(&question, "question", "", "the question's `ID`, or its last characters, as questions shows it")
	_ = cmd.RegisterFlagCompletionFunc("question", completeQuestionID(func() (*Env, error) { return envJSON(cmd) }))
	return cmd
}

// newGithubCmd is `repose github`, whose one command stores the GitHub
// token the machines use in place of the laptop's gh login (I-1064).
func newSayCmd(envJSON func(*cobra.Command) (*Env, error), env func() (*Env, error), g *globalFlags) *cobra.Command {
	var agent string
	cmd := &cobra.Command{
		Use:   "say [PROJECT] MESSAGE",
		Short: "Send a message to the agent on a machine",
		Long: "Send a message to the agent working on PROJECT. The machine types it into\n" +
			"the agent's own terminal, so the agent reads it as if you had typed it there.\n" +
			"An agent at its prompt gets it at once; one in the middle of a turn gets it\n" +
			"when the turn ends, and a second message replaces the one still waiting.\n" +
			"A Claude Code with no terminal, such as Claude Desktop's, gets it at once\n" +
			"through its own inbox. The message is one quoted argument. --agent WINDOW\n" +
			"picks one agent when the machine runs more than one; a Claude Code with no\n" +
			"terminal is named by the AGENT_ID repose ps --json shows.",
		Example: "  repose say \"run the tests before you commit\"\n  repose say todo-app \"use the staging database\"\n  repose say --agent codex-2 \"leave the migration alone\"",
		Args: func(cmd *cobra.Command, args []string) error {
			switch len(args) {
			case 1, 2:
				return nil
			case 0:
				return cobraUsageError{fmt.Errorf("%s takes a message and got no arguments: repose say [PROJECT] \"<message>\"", cmd.CommandPath())}
			default:
				return cobraUsageError{fmt.Errorf("%s takes one PROJECT and one message, quoted, got %s", cmd.CommandPath(), gotArgs(args))}
			}
		},
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := envJSON(cmd)
			if err != nil {
				return err
			}
			project, text := g.project, args[0]
			if len(args) == 2 {
				if project != "" && project != args[0] {
					return cobraUsageError{fmt.Errorf("%q and --project %q name two projects; pass one", args[0], project)}
				}
				project, text = args[0], args[1]
			}
			return SayCmd(cmd.Context(), e, project, agent, text)
		},
	}
	cmd.Flags().Bool("json", false, "print the message as JSON")
	cmd.Flags().StringVar(&agent, "agent", "", "the agent `WINDOW` to speak to, as repose ps names it, or the agent_id of a Claude Code with no terminal")
	return cmd
}

func newGithubCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{
		Use:   "github",
		Short: "Show what your machines reach GitHub with",
	}
	var owner string
	// Hidden since I-1872: the GitHub App replaces the token, and setup
	// is kept working for one release so a token someone stored can be
	// renewed. It is not offered anywhere.
	setup := &cobra.Command{
		Use:    "setup",
		Hidden: true,
		Short:  "Store a GitHub token for the machines, and stop copying your gh login",
		Long: "Open GitHub's fine-grained token form, prefilled with everything but the\n" +
			"repository list, and store what you paste as the GH_TOKEN secret of your\n" +
			"account, or with --project of one project. git and gh on the machine then\n" +
			"use that token. Your gh login stays on your laptop from then on, and the\n" +
			"next repose run removes the copy an earlier one left while it still matches\n" +
			"your laptop's.\n\n" +
			"To widen or renew it, run this again and paste a new token; an agent that is\n" +
			"refused a repository can ask you for one itself. Piped input is taken as the\n" +
			"token and opens nothing.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			o := githubSetupOpts{Project: g.project, Owner: owner}
			if !term.IsTerminal(int(os.Stdin.Fd())) {
				if o.Token, err = readPipedSecret(os.Stdin, githubTokenSecret); err != nil {
					return err
				}
			}
			return GithubSetupCmd(cmd.Context(), e, o)
		},
	}
	setup.Flags().StringVar(&owner, "owner", "", "the account or organisation that owns the repositories (`NAME`); the checkout's, else yours")
	status := &cobra.Command{
		Use:   "status",
		Short: "Show what your machines reach GitHub with",
		Long: "Show your account's GitHub mode (login, app or none) and what the machines\n" +
			"use for GitHub: the gh login this laptop copies, repose's GitHub app, or\n" +
			"nothing. One row for your account and one for each project whose answer\n" +
			"differs.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return GithubStatusCmd(cmd.Context(), e)
		},
	}
	status.Flags().BoolVar(&g.json, "json", false, "print as JSON")
	root.AddCommand(setup, status)
	bareRuns(root, status)
	return root
}

func newNotifyCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	var showJSON bool
	root := &cobra.Command{
		Use:   "notify",
		Short: "Show or change where agent notifications go",
		Long: "Show where notifications go: email, ntfy, Google Chat and Slack. Agents on\n" +
			"a machine send their own with repose-notify and repose-ask.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			g.json = showJSON
			e, err := env()
			if err != nil {
				return err
			}
			return NotifyShowCmd(cmd.Context(), e)
		},
	}
	root.Flags().BoolVar(&showJSON, "json", false, "print the settings as JSON")
	var emailFlag, ntfyFlag, gchatFlag, slackFlag string
	set := &cobra.Command{
		Use:   "set",
		Short: "Change where notifications go",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if emailFlag != "" && emailFlag != "on" && emailFlag != "off" {
				return cobraUsageError{fmt.Errorf("--email is on or off, got %q", emailFlag)}
			}
			e, err := env()
			if err != nil {
				return err
			}
			var email *bool
			if emailFlag != "" {
				b := emailFlag == "on"
				email = &b
			}
			var ntfy, gchat, slack *string
			if slackFlag != "" {
				slack = &slackFlag
			}
			if ntfyFlag != "" {
				ntfy = &ntfyFlag
			}
			if gchatFlag != "" {
				gchat = &gchatFlag
			}
			return NotifySetCmd(cmd.Context(), e, email, ntfy, gchat, slack)
		},
	}
	set.Flags().StringVar(&emailFlag, "email", "", "`on|off`: notify by email, to your account's address")
	set.Flags().StringVar(&ntfyFlag, "ntfy", "", "`URL|off`: notify on this ntfy topic")
	set.Flags().StringVar(&gchatFlag, "gchat", "", "`URL|off`: notify in the Google Chat space of this webhook")
	set.Flags().StringVar(&slackFlag, "slack", "", "`on|off|dm|CHANNEL`: on adds Slack in the browser; dm or a channel picks where messages go")
	_ = set.RegisterFlagCompletionFunc("email", cobra.FixedCompletions([]string{"on", "off"}, cobra.ShellCompDirectiveNoFileComp))
	test := &cobra.Command{
		Use:   "test",
		Short: "Send a test notification on every channel that is on",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return NotifyTestCmd(cmd.Context(), e)
		},
	}
	root.AddCommand(set, test)
	return root
}

// newVersionCmd prints "repose <version>" (DECISIONS I-1624, which
// dropped the "(herakraft)" suffix I-15 had added; install.sh and
// `repose version update` name another repose first on PATH).
func newVersionCmd(version string) *cobra.Command {
	root := &cobra.Command{
		Use:   "version",
		Short: "Print the CLI's version",
		Args:  noArgs,
		// `repose update` and `repose upgrade` land here, which is where
		// the command that updates the CLI lives (DECISIONS I-1086).
		SuggestFor: []string{"update", "upgrade", "self-update"},
		RunE: func(cmd *cobra.Command, args []string) error {
			fmt.Printf("repose %s\n", version)
			return nil
		},
	}
	update := &cobra.Command{
		Use:   "update [VERSION]",
		Short: "Replace this binary with the latest release",
		Long: `Replace this binary with the latest release of the CLI.

VERSION is a release tag, such as v0.1.40, to go back to that one. Only
releases from v0.1.28 on are accepted, the ones whose checksums are signed.
The download is checked against the release signing key before anything is
written, and a binary a package manager owns is never touched.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var target string
			if len(args) == 1 {
				target = args[0]
			}
			return VersionUpdateCmd(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), target)
		},
	}
	root.AddCommand(update)
	return root
}

// newMCPCmd is `repose mcp`: the MCP servers of the agents on a machine.
func newMCPCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{Use: "mcp", Short: "List, forward or remove the agents' MCP servers",
		Long: "List, forward or remove the MCP servers of the agents on a machine. Alone, list\n" +
			"them."}
	// `repose mcp forward` (DECISIONS I-557). Names only: the project comes
	// from the folder or --project, since names and a PROJECT cannot share
	// positions without a guess (an exception to I-155).
	var remove bool
	forward := &cobra.Command{
		Use:   "forward NAME... [-- COMMAND [ARG...]]",
		Short: "Let the machine's agents use MCP servers on this laptop",
		Long: `Let the agents on a machine use MCP servers that run on this laptop, until
Ctrl-C.

NAME is a server in your Claude Code, Claude Desktop, Codex or Gemini CLI config
on this laptop, or the command after --. It runs here, with your apps, files and
tokens; each agent session on the machine gets its own copy over SSH. Agents
started after the first forward list NAME; while nothing forwards it, its tools
answer that your laptop isn't connected. To forward whenever you're attached,
add NAME to [mcp] forward in config.toml. The project is the folder's, or
--project's. Needs the machine running.`,
		Example: "  repose mcp forward apple-notes\n" +
			"  repose mcp forward notes -- node ~/mcp/notes.js\n" +
			"  repose mcp forward figma --project todo-app",
		Args: func(cmd *cobra.Command, args []string) error {
			names := args
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				names = args[:dash]
				if dash < len(args) && len(names) != 1 {
					return cobraUsageError{fmt.Errorf("a command after -- goes with one NAME, got %s", gotArgs(names))}
				}
			}
			if len(names) == 0 {
				return cobraUsageError{fmt.Errorf("%s needs a server NAME, got %s", cmd.CommandPath(), gotArgs(args))}
			}
			for _, n := range names {
				if err := mcpForwardName(n); err != nil {
					return cobraUsageError{fmt.Errorf("%w; got %s", err, gotArgs(args))}
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			opts := MCPForwardOptions{Names: args, Remove: remove}
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				opts.Names, opts.Inline = args[:dash], args[dash:]
			}
			if remove && len(opts.Inline) > 0 {
				return cobraUsageError{fmt.Errorf("repose mcp rm takes names only, not a command after --")}
			}
			e, err := env()
			if err != nil {
				return err
			}
			return MCPForwardCmd(cmd.Context(), e, g.project, opts)
		},
	}
	// `repose mcp rm` replaced it (I-619); hidden for a release.
	forward.Flags().BoolVar(&remove, "remove", false, "the old name of repose mcp rm")
	_ = forward.Flags().MarkHidden("remove")
	rm := &cobra.Command{
		Use:        "rm NAME...",
		Aliases:    []string{"remove"},
		SuggestFor: []string{"delete"},
		Short:      "Take forwarded MCP servers off the machine's agents",
		Long: `Take forwarded MCP servers off the machine's agents; they drop them at their
next start. The project is the folder's, or --project's. Needs the machine
running.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cobraUsageError{fmt.Errorf("%s needs a server NAME, got %s", cmd.CommandPath(), gotArgs(args))}
			}
			for _, n := range args {
				if err := mcpForwardName(n); err != nil {
					return cobraUsageError{fmt.Errorf("%w; got %s", err, gotArgs(args))}
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return MCPForwardCmd(cmd.Context(), e, g.project, MCPForwardOptions{Names: args, Remove: true})
		},
	}
	// `repose mcp list` (DECISIONS I-558): what each agent on the machine
	// has, read from its configs over SSH; starts no server.
	list := &cobra.Command{
		Use:     "list [PROJECT]",
		Aliases: []string{"ls"},
		Short:   "List the machine's MCP servers, and those your laptop kept",
		Long: `List the MCP servers the agents on a machine have, and those your laptop kept.

FROM is repose (the browser tools), laptop (copied from your laptop's Claude
Code, or kept there, with the reason in STATE), forward (repose mcp forward),
project (a checkout's .mcp.json) or machine (added on the machine). STATE
starts with the checkout for a server from one, and is otherwise empty when
the server needs nothing. Piped, it prints one tab-separated line per server
with no header. Needs the machine running.`,
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			return MCPListCmd(cmd.Context(), e, project)
		},
	}
	list.Flags().BoolVar(&g.json, "json", false, "print JSON")
	root.AddCommand(list, forward, rm)
	bareRuns(root, list)
	return root
}

// Interactive helpers. Kept small and separate from the pure command
// functions above so those stay unit-testable without a terminal.

func goos() string {
	if v := os.Getenv("REPOSE_TEST_GOOS"); v != "" {
		return v
	}
	return runtime.GOOS
}

// askYesNo asks prompt on stderr and reads the answer from stdin; an
// empty answer is defaultYes, as the [Y/n] or [y/N] in the prompt says.
// v0.1.4's helper treated an empty answer as yes even for [y/N]. Without
// a terminal on stdin there is nobody to ask, which is a usage error
// naming --yes rather than a silent default. EOF is no; Ctrl-C (ctx
// done) ends the question at once with errPromptInterrupted, where it
// used to wait for a second Ctrl-C (DECISIONS I-614).
func askYesNo(ctx context.Context, prompt string, defaultYes bool, what string) (bool, error) {
	if !canPrompt(os.Stdin) {
		return false, exitf(ExitUsage, "No terminal to confirm %s on; pass --yes.", what)
	}
	return askYesNoFrom(ctx, os.Stdin, os.Stderr, prompt, defaultYes)
}

func askYesNoFrom(ctx context.Context, in io.Reader, w io.Writer, prompt string, defaultYes bool) (bool, error) {
	line, eof, err := readAnswer(ctx, in, w, prompt)
	if err != nil || eof {
		// EOF is nobody answering, never the default yes.
		return false, err
	}
	switch strings.TrimSpace(strings.ToLower(line)) {
	case "":
		return defaultYes, nil
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// askLine asks prompt on stderr and reads one line from stdin. EOF is an
// empty answer; Ctrl-C is errPromptInterrupted.
func askLine(ctx context.Context, prompt string) (string, error) {
	return askLineFrom(ctx, os.Stdin, os.Stderr, prompt)
}

func askLineFrom(ctx context.Context, in io.Reader, w io.Writer, prompt string) (string, error) {
	line, _, err := readAnswer(ctx, in, w, prompt)
	return line, err
}

// readAnswer prints prompt and reads one line; eof is true when the input
// ended before any answer.
func readAnswer(ctx context.Context, in io.Reader, w io.Writer, prompt string) (line string, eof bool, err error) {
	_, _ = fmt.Fprint(w, prompt)
	type answer struct {
		line string
		err  error
	}
	got := make(chan answer, 1)
	go func() {
		// Left blocked on stdin after a Ctrl-C; the process ends next.
		line, err := bufio.NewReader(in).ReadString('\n')
		got <- answer{strings.TrimRight(line, "\r\n"), err}
	}()
	select {
	case <-ctx.Done():
		_, _ = fmt.Fprintln(w)
		return "", false, errPromptInterrupted
	case a := <-got:
		if a.err != nil && a.line == "" {
			_, _ = fmt.Fprintln(w)
			return "", true, nil
		}
		return a.line, false, nil
	}
}

// errPromptInterrupted is Ctrl-C at a question: exit 130. A command
// that has a line for "nothing happened" says it instead of
// "Interrupted." (confirmOr).
var errPromptInterrupted = &exitError{code: ExitInterrupted, msg: "Interrupted."}

// confirmOr asks confirm(prompt) and returns nil on a yes. Anything else
// ends the command with no on stderr: exit 1 for a no, an empty answer
// or EOF, so `repose rm x && next` stops at a no; 130 for Ctrl-C
// (DECISIONS I-614). An error from confirm (no terminal) is returned as
// it is.
func confirmOr(confirm func(string) (bool, error), prompt, no string) error {
	ok, err := confirm(prompt)
	switch {
	case errors.Is(err, errPromptInterrupted):
		return exitf(ExitInterrupted, "%s", no)
	case err != nil:
		return err
	case !ok:
		return exitf(ExitGeneric, "%s", no)
	}
	return nil
}

func readLine() (string, error) {
	r := bufio.NewReader(os.Stdin)
	line, err := r.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

// readEchoOffLine reads a line with the terminal's echo off (stty, which
// every macOS and Linux laptop has): readHiddenLine's fallback when the
// terminal cannot go into raw mode. Echo comes back on however the read
// ends, Ctrl-C included.
func readEchoOffLine() ([]byte, error) {
	if runtime.GOOS != "windows" && stty("-echo") == nil {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt)
		done := make(chan struct{})
		go func() {
			select {
			case <-sig:
				_ = stty("echo")
				_, _ = fmt.Fprintln(os.Stderr)
				os.Exit(ExitInterrupted)
			case <-done:
			}
		}()
		defer func() {
			close(done)
			signal.Stop(sig)
			_ = stty("echo")
			_, _ = fmt.Fprintln(os.Stderr)
		}()
	}
	line, err := readLine()
	if err != nil && line == "" {
		return nil, exitf(ExitUsage, "No value given.")
	}
	return []byte(line), nil
}

func stty(arg string) error {
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

// sizeUnitError is a disk size typed without a unit: `repose resize izma
// 100` once grew nothing, reading 100 bytes (I-613).
type sizeUnitError struct{ in, n string }

func (e *sizeUnitError) Error() string { return fmt.Sprintf("%q needs a unit, like %sG", e.in, e.n) }

// parseSize reads a disk size as typed: a whole number and M, G or T, with
// an optional B or iB (80G, 80GB, 80GiB, 1T), all binary units. A number
// without a unit is a *sizeUnitError; errors quote the input as typed.
func parseSize(in string) (int64, error) {
	s := strings.ToUpper(strings.TrimSpace(in))
	s = strings.TrimSuffix(s, "B")
	s = strings.TrimSuffix(s, "I")
	var mult int64
	for _, u := range []struct {
		suffix string
		mult   int64
	}{{"T", 1 << 40}, {"G", 1 << 30}, {"M", 1 << 20}} {
		if strings.HasSuffix(s, u.suffix) {
			mult, s = u.mult, strings.TrimSuffix(s, u.suffix)
			break
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if mult == 0 && err == nil && n > 0 {
		return 0, &sizeUnitError{in: strings.TrimSpace(in), n: s}
	}
	if mult == 0 || err != nil || n <= 0 || n > math.MaxInt64/mult {
		return 0, fmt.Errorf("%q is not a size like 80G", strings.TrimSpace(in))
	}
	return n * mult, nil
}

// diskSize prints a disk size the way it is typed: 80G, 1T, or 1.5 GB
// for one that is not a whole number of gigabytes.
func diskSize(n int64) string {
	switch {
	case n > 0 && n%(1<<40) == 0:
		return fmt.Sprintf("%dT", n>>40)
	case n > 0 && n%(1<<30) == 0:
		return fmt.Sprintf("%dG", n>>30)
	}
	return humanBytes(n)
}
