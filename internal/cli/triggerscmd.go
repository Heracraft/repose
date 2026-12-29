//go:build !desktopd

package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

// newTriggersCmd builds `repose triggers` (DECISIONS I-1248..I-1262): a
// webhook delivery or a time starts an agent session on the machine. The
// noun is plural, as `webhooks`, `secrets` and `snapshots` are.
func newTriggersCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{
		Use:   "triggers",
		Short: "Start an agent when a webhook arrives or at a time you choose",
		Long: "A trigger binds an event to an agent session: the event is a delivery to one\n" +
			"of the project's webhook routes or a time, and the session is one agent in its\n" +
			"own window, started with a prompt you wrote and given the event as a file.\n" +
			"Alone, list them.\n\n" +
			"The prompt is a file in the machine and the payload is a file in the machine.\n" +
			"repose stores neither; the row holds a path.",
		Example: "  repose triggers add apply --route recruiting -p 'Apply if the role fits'\n" +
			"  repose triggers add triage --every 'weekdays 07:00' --prompt-file triage.md\n" +
			"  repose triggers runs",
		SuggestFor: []string{"trigger", "schedule", "cron"},
	}

	var (
		addYes                   bool
		addRoute, addEvery       string
		addPrompt, addPromptFile string
		addWorkdir, addAgent     string
		addGate, addDedupe       string
		addTimeout               time.Duration
		addConcurrency           int
		addNoNotify              bool
		addStart, addNoStart        bool
		addStopAfter, addCatchUp    bool
		addHeadless, addInteractive bool
	)
	add := &cobra.Command{
		Use:   "add NAME",
		Short: "Add a trigger, or change one that exists",
		Long: "Add a trigger called NAME. --route NAME fires it on a delivery to that webhook\n" +
			"route, which is created and pointed at the machine if it does not exist;\n" +
			"--every SPEC fires it on a schedule: every 15m (or 15m), daily 03:00,\n" +
			"weekdays 07:00, weekends 10:00, mon,thu 18:30 or monthly 1 09:00, with an\n" +
			"optional zone (daily 03:00 UTC).\n\n" +
			"With --route it prints the URL and nothing else, so it pipes. With --every it\n" +
			"prints the spec, the zone it stored and the next fire.\n\n" +
			"Adding a name that exists changes the flags you pass and leaves the rest, and\n" +
			"keeps the route's token, so a URL already in a provider's dashboard goes on\n" +
			"working.",
		Example: "  repose triggers add apply --route recruiting --prompt-file apply.md\n" +
			"  repose triggers add apply --gate verify.sh --dedupe header:X-GitHub-Delivery\n" +
			"  repose triggers add triage --every 'weekdays 07:00' -p 'triage new issues'\n" +
			"  repose triggers add sweep --every 'daily 03:00' --start --stop-after",
		Args:              argsNOwn(1, 1, "one NAME", nil),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			if addStart && addNoStart {
				return cobraUsageError{errStartBoth}
			}
			o := TriggerAddOptions{Route: addRoute, Every: addEvery,
				Prompt: addPrompt, PromptFile: addPromptFile, Yes: addYes}
			// `--route` on a route that answers with something else asks
			// first (ENG-32); off a terminal askYesNo names --yes.
			if !addYes {
				o.Confirm = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, false, "taking the route over")
				}
			}
			if cmd.Flags().Changed("workdir") {
				o.Workdir = &addWorkdir
			}
			if cmd.Flags().Changed("agent") {
				o.Agent = &addAgent
			}
			if cmd.Flags().Changed("gate") {
				o.Gate = &addGate
			}
			if cmd.Flags().Changed("dedupe") {
				o.Dedupe = &addDedupe
			}
			if cmd.Flags().Changed("timeout") {
				o.Timeout = &addTimeout
			}
			if cmd.Flags().Changed("concurrency") {
				o.Concurrency = &addConcurrency
			}
			if cmd.Flags().Changed("no-notify") {
				o.NoNotify = &addNoNotify
			}
			if addStart || addNoStart {
				v := addStart
				o.Start = &v
			}
			if cmd.Flags().Changed("stop-after") {
				o.StopAfter = &addStopAfter
			}
			if cmd.Flags().Changed("catch-up") {
				o.CatchUp = &addCatchUp
			}
			if cmd.Flags().Changed("headless") && cmd.Flags().Changed("interactive") {
				return cobraUsageError{fmt.Errorf("--headless and --interactive are mutually exclusive; pass one")}
			}
			if cmd.Flags().Changed("headless") {
				o.Headless = &addHeadless
			}
			if cmd.Flags().Changed("interactive") {
				v := !addInteractive
				o.Headless = &v
			}
			e, err := env()
			if err != nil {
				return err
			}
			return TriggersAddCmd(cmd.Context(), e, g.project, args[0], o)
		},
	}
	add.Flags().StringVar(&addRoute, "route", "", "fire on a delivery to this webhook `ROUTE`, which is made if it is not there")
	add.Flags().BoolVarP(&addYes, "yes", "y", false, "do not ask before a --route that answers with something else starts this trigger instead")
	add.Flags().StringVar(&addEvery, "every", "", "fire on a `SPEC` schedule: every 15m (or 15m), daily 03:00, weekdays 07:00, weekends 10:00, mon,thu 18:30, monthly 1 09:00, with an optional zone (daily 03:00 UTC)")
	add.Flags().StringVarP(&addPrompt, "prompt", "p", "", "the prompt as `TEXT`, written into the machine as .repose/triggers/NAME.md")
	add.Flags().StringVar(&addPromptFile, "prompt-file", "", "the prompt as a `PATH` in the machine (default .repose/triggers/NAME.md)")
	add.Flags().StringVar(&addWorkdir, "workdir", "", "the session's `DIR`: checkout, worktree-N, ~/PATH or /PATH")
	add.Flags().StringVar(&addAgent, "agent", "", "the `AGENT` to start: claude, codex, opencode, gemini, agy or pi")
	add.Flags().DurationVar(&addTimeout, "timeout", time.Hour, "kill the window when the run has worked this long, at most 24h")
	add.Flags().IntVar(&addConcurrency, "concurrency", 1, "how many runs of this trigger may work at once (1 to 3)")
	add.Flags().StringVar(&addGate, "gate", "", "run `CMD` with the payload on stdin; a non-zero exit skips the run")
	add.Flags().StringVar(&addDedupe, "dedupe", "", "skip an event whose `KEY` was seen in 24 hours: header:NAME or json:FIELD")
	add.Flags().BoolVar(&addNoNotify, "no-notify", false, "do not notify when a run fails")
	add.Flags().BoolVar(&addStart, "start", false, "let a fire start the machine when it is stopped, at most once every 10 minutes")
	add.Flags().BoolVar(&addNoStart, "no-start", false, "skip the run while the machine is stopped (the default)")
	add.Flags().BoolVar(&addStopAfter, "stop-after", false, "stop the machine when the run ends, if this trigger started it")
	add.Flags().BoolVar(&addCatchUp, "catch-up", false, "run one missed fire when the machine comes back")
	add.Flags().BoolVar(&addHeadless, "headless", false, "run the agent's one-shot form in the background (default); the run ends when it exits")
	add.Flags().BoolVar(&addInteractive, "interactive", false, "open an interactive Workspace thread for each run")
	add.Flags().BoolVar(&g.json, "json", false, "print every field of the trigger as JSON")

	var listQuiet bool
	list := &cobra.Command{
		Use:               "list [PROJECT]",
		Aliases:           []string{"ls"},
		Short:             "List a project's triggers",
		Args:              projectArgs,
		ValidArgsFunction: completeProject(env),
		RunE: func(cmd *cobra.Command, args []string) error {
			if listQuiet && g.json {
				return cobraUsageError{errQuietAndJSON}
			}
			project, err := projectFrom(args, g)
			if err != nil {
				return err
			}
			e, err := env()
			if err != nil {
				return err
			}
			e.Quiet = listQuiet
			return TriggersListCmd(cmd.Context(), e, project, listQuiet)
		},
	}
	list.Flags().BoolVar(&g.json, "json", false, "print every field of every trigger as JSON")
	list.Flags().BoolVarP(&listQuiet, "quiet", "q", false, "print the names alone")

	var (
		runsLimit int
		runsQuiet bool
		runsAll   bool
	)
	runs := &cobra.Command{
		Use:   "runs [NAME]",
		Short: "List what the triggers did, newest first",
		Long: "Every run and how it ended: done with the agent's own summary, failed, timeout,\n" +
			"or skipped with the reason. NAME keeps one trigger's runs, and --all is every\n" +
			"project's runs in one listing.\n\n" +
			"For a duplicate, you see the first run with its event; for a replay, the run\n" +
			"whose event it replays.\n\n" +
			"A machine that was stopped for a week shows one row an hour with the number of\n" +
			"events it turned away, not a row for each.",
		Args:              argsN(0, 1, "no more than one NAME"),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			if runsQuiet && g.json {
				return cobraUsageError{errQuietAndJSON}
			}
			var name string
			if len(args) == 1 {
				name = args[0]
			}
			e, err := env()
			if err != nil {
				return err
			}
			e.Quiet = runsQuiet
			return TriggersRunsCmd(cmd.Context(), e, g.project, name, runsLimit, runsQuiet, runsAll)
		},
	}
	runs.Flags().IntVarP(&runsLimit, "tail", "n", 0, "how many runs to print (1 to 200, default 20)")
	runs.Flags().BoolVar(&runsAll, "all", false, "every project's runs, with the machine each ran on")
	runs.Flags().BoolVar(&g.json, "json", false, "print every field of every run as JSON")
	runs.Flags().BoolVarP(&runsQuiet, "quiet", "q", false, "print the run ids alone")

	var (
		firePayload string
		fireRun     string
		fireWait    bool
		fireWaitFor time.Duration
		fireDryRun  bool
	)
	fire := &cobra.Command{
		Use:   "fire NAME",
		Short: "Run a trigger now",
		Long: "Start NAME's session, as a delivery or its schedule would. You can fire a\n" +
			"paused trigger.\n\n" +
			"--run replays an earlier run's event, and dedupe lets a replay through. Given a\n" +
			"duplicate, it replays the first run with that event.\n\n" +
			"--dry-run takes the admission decision and runs the gate and starts no agent,\n" +
			"which is how a gate gets written.",
		Example: "  repose triggers fire apply\n" +
			"  repose triggers fire apply --payload ./event.json --wait\n" +
			"  repose triggers fire apply --run 4f2a9c10 --dry-run",
		Args:              argsN(1, 1, "one NAME"),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return TriggersFireCmd(cmd.Context(), e, g.project, args[0], TriggerFireOptions{
				Payload: firePayload, Run: fireRun, Wait: fireWait,
				WaitFor: fireWaitFor, DryRun: fireDryRun,
			})
		},
	}
	fire.Flags().StringVar(&firePayload, "payload", "", "hand the session this `FILE` as the event (- for stdin)")
	fire.Flags().StringVar(&fireRun, "run", "", "replay the event of an earlier `RUN`")
	fire.Flags().BoolVar(&fireWait, "wait", false, "wait for the run to end and print the outcome")
	fire.Flags().DurationVar(&fireWaitFor, "wait-for", 5*time.Minute, "how long --wait follows the run")
	fire.Flags().BoolVar(&fireDryRun, "dry-run", false, "run the gate alone and start no agent")
	fire.Flags().BoolVar(&g.json, "json", false, "print every field of the run as JSON")

	// A trigger is active or paused, the dashboard's words (the owner,
	// 2026-12-02: "Paused everywhere"), so the verbs are pause and resume.
	pause := &cobra.Command{
		Use:   "pause NAME",
		Short: "Keep a trigger from firing until you resume it",
		Long: "Pause NAME. You get a skipped run for each delivery to a paused webhook\n" +
			"trigger, and the provider does not retry. You get no runs from a paused\n" +
			"schedule. You keep the route, its URL and the prompt file, and you can run it\n" +
			"with `repose triggers fire`.",
		SuggestFor:        []string{"disable"},
		Args:              argsN(1, 1, "one NAME"),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return TriggersPauseCmd(cmd.Context(), e, g.project, args[0], true)
		},
	}
	resume := &cobra.Command{
		Use:   "resume NAME",
		Short: "Let a paused trigger fire",
		Long: "Resume NAME. You get its schedule's next run, and none for the times it\n" +
			"missed.",
		SuggestFor:        []string{"enable"},
		Args:              argsN(1, 1, "one NAME"),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return TriggersPauseCmd(cmd.Context(), e, g.project, args[0], false)
		},
	}
	pause.Flags().BoolVar(&g.json, "json", false, "print every field of the trigger as JSON")
	resume.Flags().BoolVar(&g.json, "json", false, "print every field of the trigger as JSON")

	// `on` and `off` were the names until the rename to paused: hidden for
	// one release, they do what resume and pause do, and say the new name
	// on stderr, as `repose open --desktop` does for `repose browser`.
	oldName := func(old, now string, toPause bool) *cobra.Command {
		c := &cobra.Command{
			Use:    old + " NAME",
			Hidden: true,
			Args:   argsN(1, 1, "one NAME"),
			RunE: func(cmd *cobra.Command, args []string) error {
				e, err := env()
				if err != nil {
					return err
				}
				_, _ = fmt.Fprintf(e.ErrOut, "repose triggers %s: use repose triggers %s.\n", old, now)
				return TriggersPauseCmd(cmd.Context(), e, g.project, args[0], toPause)
			},
		}
		c.Flags().BoolVar(&g.json, "json", false, "print every field of the trigger as JSON")
		return c
	}

	url := &cobra.Command{
		Use:   "url NAME",
		Short: "Print a route trigger's URL",
		Long: "The URL a provider posts to, and nothing else, so it pipes. A schedule has no\n" +
			"URL. The token in it is the route's whole credential, so treat it as one.",
		Args:              argsN(1, 1, "one NAME"),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return TriggersURLCmd(cmd.Context(), e, g.project, args[0])
		},
	}

	rm := &cobra.Command{
		Use:        "rm NAME...",
		Aliases:    []string{"remove"},
		SuggestFor: []string{"delete"},
		Short:      "Remove triggers",
		Long: "Remove each NAME. A route the trigger made goes with it, unless you made that\n" +
			"route yourself or another trigger uses it, and its URL then answers 410 for 30\n" +
			"days, so a provider's own log says the door is gone. The prompt file stays in\n" +
			"the machine and the runs stay until they age out.",
		Args:              argsN(1, -1, "one or more NAMEs"),
		ValidArgsFunction: completeTriggerName(env, g),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return TriggersRmCmd(cmd.Context(), e, g.project, args)
		},
	}
	// rm never asks, so -y changes nothing; it is taken because every
	// other rm takes it, and a script that passes it to each one was
	// refused here and left the trigger (ENG-440, I-2020).
	rm.Flags().BoolP("yes", "y", false, "remove without asking (rm never asks)")

	root.AddCommand(add, list, runs, fire, pause, resume, rm, url, oldName("on", "resume", false), oldName("off", "pause", true))
	// The bare noun lists, through the same helper every other group
	// uses: hand-rolling it made `repose triggers lsit` exit 4 "No
	// repose project is called lsit" where every other group answers
	// with a usage error and the subcommand it meant.
	bareRuns(root, list)
	return root
}

// completeTriggerName completes a trigger's name from the project's own.
func completeTriggerName(env func() (*Env, error), g *globalFlags) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		e, err := env()
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		project, err := requireProject(cmd.Context(), e, g.project)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		ts, err := e.Client.ListTriggers(cmd.Context(), project.ID)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		names := make([]string, 0, len(ts))
		for _, t := range ts {
			names = append(names, t.Name)
		}
		return names, cobra.ShellCompDirectiveNoFileComp
	}
}
