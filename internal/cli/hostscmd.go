//go:build !desktopd

package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

// newHostCmd is `repose host` (DECISIONS I-1370): the hardware of the
// user's own that their projects run on. `host`, singular, because the
// plan sells one and every line reads about one machine.
func newHostCmd(env func() (*Env, error), g *globalFlags) *cobra.Command {
	root := &cobra.Command{
		Use:   "host",
		Short: "Add hardware of your own, list it or take it off",
		Long: "A Linux x86 machine or a Mac mini of yours joins your account as a host, and\n" +
			"from then on your projects run on it instead of repose's servers. Alone,\n" +
			"list them.\n\n" +
			"Snapshots of the machines on it stay on its disk, so a dead disk loses them.",
		Example: "  repose host add\n" +
			"  repose host ls\n" +
			"  repose host rm home-server",
		SuggestFor: []string{"hosts", "hardware", "machine"},
	}

	var join, joinFile string
	add := &cobra.Command{
		Use:   "add [NAME]",
		Short: "Add a machine of your own",
		Long: "Add a machine of yours. On a Linux x86 machine it prints, on stdout alone so\n" +
			"it pipes, the installer to run there as root; the token it needs, which\n" +
			"works once, goes in a file only you can read. On a Mac with Apple silicon\n" +
			"it installs repose here and waits for the Mac to join your account: hostd,\n" +
			"which starts when the Mac boots and runs each machine as a virtual machine\n" +
			"of its own once you log in. You enter your Mac password once, to install\n" +
			"it. Anywhere else it prints the one step to run on the machine\n" +
			"being added. Without NAME, repose names it.\n\n" +
			"https://repose.run/docs/own-hardware has what the machine needs first.",
		Example: "  repose host add                          # on the machine being added\n" +
			"  repose host add home-server\n" +
			"  repose host add --join-file ~/join.txt   # on a Mac, step made elsewhere\n" +
			"  pbpaste | repose host add --join -       # the same, from the clipboard",
		Args: argsN(0, 1, "at most one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			if join != "" || joinFile != "" {
				if name != "" {
					return cobraUsageError{errors.New("--join takes the argument `repose host add` printed, and no NAME")}
				}
				argument, err := readJoinArgument(join, joinFile, cmd.InOrStdin())
				if err != nil {
					return err
				}
				return macHostInstall(cmd.Context(), e, argument, nil, joinFile)
			}
			if name != "" {
				if err := checkHostName(name); err != nil {
					return err
				}
			}
			// A Mac that cannot be a host says so before a login makes
			// an account for it (I-1750).
			if onAppleSilicon() {
				if err := macHostCanInstall(); err != nil {
					return err
				}
				// Before the login, which can take a minute.
				e.startMacBase(cmd.Context())
			}
			// A new user's first command may be this one, on the box
			// that becomes the host (I-1750).
			if again, err := loginFirst(cmd.Context(), e); err != nil {
				return err
			} else if again {
				early := e.macBase
				if e, err = env(); err != nil {
					return err
				}
				e.macBase = early
			}
			return HostAddCmd(cmd.Context(), e, name)
		},
	}
	add.Flags().BoolVar(&g.json, "json", false, "print the host as JSON; the join argument goes to a file, never to the output")
	add.Flags().StringVar(&join, "join", "", "install on this Mac with the `argument` that repose host add printed elsewhere; `-` reads it from standard input")
	add.Flags().StringVar(&joinFile, "join-file", "", "install on this Mac with the argument in `PATH`, which keeps it off the command line")

	// `host run` was what design 1's launchd job ran (I-1376). A lab Mac
	// that still has that job runs this binary at every login; it says
	// once, in the job's log, that the appliance no longer runs and how to
	// take it off, and waits for launchd's SIGTERM rather than exit and be
	// started again every ten seconds (its plist has KeepAlive). Kept one
	// release after the rest of design 1 went (I-1776).
	run := &cobra.Command{
		Use:    "run",
		Short:  "What the Mac appliance an earlier repose installed ran; it no longer runs anything",
		Hidden: true,
		Args:   cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), d1LeftLine)
			// Only launchd's job on a Mac needs the wait; anywhere else
			// nothing will send the signal (rv-cli P3-8).
			if onAppleSilicon() {
				<-cmd.Context().Done()
			}
			return nil
		},
	}

	var listQuiet bool
	list := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List your own hardware",
		Long: "List the hardware you have added: its state, memory, how many of your\n" +
			"machines run on it and when it last spoke to repose.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if listQuiet && g.json {
				return cobraUsageError{errQuietAndJSON}
			}
			e, err := env()
			if err != nil {
				return err
			}
			e.Quiet = listQuiet
			return HostLsCmd(cmd.Context(), e)
		},
	}
	list.Flags().BoolVar(&g.json, "json", false, "print every field of every host as JSON")
	list.Flags().BoolVarP(&listQuiet, "quiet", "q", false, "print the hosts' names alone")

	var yes, local, force bool
	rm := &cobra.Command{
		Use:        "rm [NAME]",
		Aliases:    []string{"remove"},
		SuggestFor: []string{"delete", "retire"},
		Short:      "Take your hardware off your account",
		Long: "Take NAME off your account, after one question, which says how many\n" +
			"snapshots are kept on it: removing the host deletes them, and repose has\n" +
			"no copy. A host that is answering and still holds machines asks to destroy\n" +
			"them with the host (pass --force with --yes to skip the question). One that\n" +
			"has stopped answering is removed with its machines. For a Linux machine it\n" +
			"prints the line that takes repose off it; on the Mac that is NAME, repose\n" +
			"is removed from it too. --local touches nothing on your account: it prints\n" +
			"that line on a Linux machine and removes repose from this Mac.",
		Args: argsN(0, 1, "one NAME, or --local"),
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
				// A bad name is refused before the question (review-cli).
				if err := checkHostName(name); err != nil {
					return err
				}
			}
			if name == "" && !local {
				return cobraUsageError{errors.New("rm takes one NAME, or --local")}
			}
			if name == "" && !onAppleSilicon() {
				// Nothing is removed off a Mac, so nothing is asked.
				return HostRmLocalCmd(cmd.Context(), e, true, nil)
			}
			var confirm func(string) (bool, error)
			if !yes {
				if !canPrompt(os.Stdin) {
					// Refused before the connect, as `repose rm` does.
					what := name
					if what == "" {
						what = "repose on this Mac"
					}
					return exitf(ExitUsage, "Removing %s needs a confirmation; pass --yes to skip it.", what)
				}
				confirm = func(prompt string) (bool, error) { return askYesNo(cmd.Context(), prompt, false, "removing") }
			}
			if name == "" {
				return HostRmLocalCmd(cmd.Context(), e, yes, confirm)
			}
			return HostRmCmdForce(cmd.Context(), e, name, yes, force, confirm)
		},
	}
	rm.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation")
	rm.Flags().BoolVar(&force, "force", false, "remove the host and destroy any machines on it, even while it answers")
	rm.Flags().BoolVar(&local, "local", false, "nothing on your account: on a Linux host, print the installer's uninstall line; on a Mac, remove repose from it, every machine's disk included")

	var restartYes, restartForce bool
	restart := &cobra.Command{
		Use:   "restart",
		Short: "Restart this Mac, keeping every machine's memory",
		Long: "Park every machine on this Mac, each one's memory saved to a file, then\n" +
			"restart the Mac; when you log in again the machines come back where they\n" +
			"were. A machine that cannot be parked stops the restart, and the parked\n" +
			"ones run again; --force restarts anyway, and those machines start fresh.\n" +
			"If you aren't logged in at the Mac's screen, no machine can be parked:\n" +
			"it asks whether to restart anyway, and the machines start fresh.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			// Off a Mac it says so before it asks anything (review-cli).
			if !onMac() {
				return exitf(ExitUsage, "repose host restart runs on the Mac it restarts.")
			}
			if !restartYes {
				if !canPrompt(os.Stdin) {
					return exitf(ExitUsage, "Restarting this Mac needs a confirmation; pass --yes to skip it.")
				}
				q := "Restart this Mac? Its machines keep their memory; save your work in its own apps first, since it may restart without waiting for them. [y/N] "
				noLogin := macNobodyLoggedIn(cmd.Context())
				if noLogin {
					// No save is possible with nobody logged in (I-2000):
					// the question says what a yes costs, and a yes is
					// the restart without memory.
					q = "You aren't logged in at this Mac's screen, so you can't keep its machines' memory: they start fresh after the restart. Restart this Mac? [y/N] "
				}
				ok, err := askYesNo(cmd.Context(), q, false, "restarting")
				if err != nil {
					return err
				}
				if !ok {
					return exitf(ExitGeneric, "Nothing restarted.")
				}
				if noLogin {
					restartForce = true
				}
			}
			return HostRestartCmd(cmd.Context(), e, restartForce)
		},
	}
	restart.Flags().BoolVar(&g.json, "json", false, "print each machine's park as JSON before the restart; the line goes to stderr")
	restart.Flags().BoolVarP(&restartYes, "yes", "y", false, "skip the confirmation")
	restart.Flags().BoolVar(&restartForce, "force", false, "restart even if a machine could not be parked; it starts fresh")

	var holdHours int
	var holdClear bool
	hold := &cobra.Command{
		Use:   "hold NAME",
		Short: "Hold updates on a host for up to a week",
		Long: "repose updates hostd on your hosts while machines run. hold keeps new\n" +
			"releases off NAME for --hours (at most 168), except security releases.\n" +
			"--clear ends the hold.",
		Example: "  repose host hold box --hours 48\n" +
			"  repose host hold box --clear",
		Args: argsN(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if holdClear && cmd.Flags().Changed("hours") {
				return exitf(ExitUsage, "Pass either --hours or --clear, not both.")
			}
			e, err := env()
			if err != nil {
				return err
			}
			return HostHoldCmd(cmd.Context(), e, args[0], holdHours, holdClear)
		},
	}
	hold.Flags().IntVar(&holdHours, "hours", 24, "how long the hold lasts, 1 to 168")
	hold.Flags().BoolVar(&holdClear, "clear", false, "end the hold")
	hold.Flags().BoolVar(&g.json, "json", false, "print the hold as JSON")

	var setFreeze, setVoice string
	var setYes bool
	set := &cobra.Command{
		Use:   "set NAME",
		Short: "Change a host's settings",
		Long: "--freeze says whether a Linux host saves idle machines' memory to its disk,\n" +
			"encrypted. A host with a TPM chip does so by itself. One without asks you\n" +
			"first, because anyone with its disk could then read that memory.\n\n" +
			"--voice turns on opt-in GPU speech-to-text on an Apple Silicon Mac host\n" +
			"using a pinned headless Hex sidecar (about 830 MB on disk) so Workspace\n" +
			"dictation works across all your machines. Turning it off deletes the files.",
		Example: "  repose host set box --freeze on\n" +
			"  repose host set box --freeze off\n" +
			"  repose host set mac-mini --voice on\n" +
			"  repose host set mac-mini --voice off",
		Args: argsN(1, 1, "one NAME"),
		RunE: func(cmd *cobra.Command, args []string) error {
			hasFreeze := cmd.Flags().Changed("freeze")
			hasVoice := cmd.Flags().Changed("voice")
			if hasFreeze == hasVoice {
				return exitf(ExitUsage, "Pass either --freeze on|off or --voice on|off.")
			}
			e, err := env()
			if err != nil {
				return err
			}
			if hasVoice {
				return HostSetVoiceCmd(cmd.Context(), e, args[0], setVoice, setYes)
			}
			return HostSetCmd(cmd.Context(), e, args[0], setFreeze, setYes)
		},
	}
	set.Flags().StringVar(&setFreeze, "freeze", "", "freeze idle machines on this host: on or off")
	set.Flags().StringVar(&setVoice, "voice", "", "serve Workspace voice dictation on this Mac host: on or off")
	set.Flags().BoolVarP(&setYes, "yes", "y", false, "skip the confirmation")
	set.Flags().BoolVar(&g.json, "json", false, "print the setting as JSON")

	storage := &cobra.Command{
		Use:   "storage",
		Short: "Configure an S3-compatible bucket for owned-host snapshots",
		Long: "Store snapshots from your own hosts in an S3-compatible bucket (AWS S3,\n" +
			"Cloudflare R2, Backblaze B2, or MinIO) so snapshots survive a dead host.\n" +
			"Alone, show the current configuration.",
		Example: "  repose host storage\n" +
			"  repose host storage set --bucket my-snaps --region us-east-1\n" +
			"  repose host storage test\n" +
			"  repose host storage rm",
	}
	storage.PersistentFlags().BoolVar(&g.json, "json", false, "print the answer as JSON")

	storageShow := &cobra.Command{
		Use:   "show",
		Short: "Show off-host snapshot storage",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return HostStorageShowCmd(cmd.Context(), e)
		},
	}

	var storageBucket, storageRegion, storageEndpoint, storagePrefix string
	var storageNoSSE bool
	storageSet := &cobra.Command{
		Use:   "set",
		Short: "Set an S3-compatible bucket for owned-host snapshots",
		Long: "Configure your S3-compatible bucket for owned-host snapshots.\n" +
			"Uses AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY when set, or\n" +
			"prompts with hidden secret input.",
		Example: "  repose host storage set --bucket snaps --region us-east-1\n" +
			"  repose host storage set --bucket snaps --region auto \\\n" +
			"    --endpoint https://acct.r2.cloudflarestorage.com --no-sse",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return HostStorageSetCmd(cmd.Context(), e, HostStorageSetOptions{
				Bucket:     storageBucket,
				Region:     storageRegion,
				Endpoint:   storageEndpoint,
				Prefix:     storagePrefix,
				DisableSSE: storageNoSSE,
				Stdin:      cmd.InOrStdin(),
			})
		},
	}
	storageSet.Flags().StringVar(&storageBucket, "bucket", "", "S3 bucket name")
	storageSet.Flags().StringVar(&storageRegion, "region", "", "bucket region (for example us-east-1 or auto)")
	storageSet.Flags().StringVar(&storageEndpoint, "endpoint", "", "custom S3-compatible endpoint URL (optional, for R2, B2 or MinIO)")
	storageSet.Flags().StringVar(&storagePrefix, "prefix", "", "key prefix inside the bucket (optional)")
	storageSet.Flags().BoolVar(&storageNoSSE, "no-sse", false, "skip the server-side encryption header (for R2 or MinIO)")

	storageTest := &cobra.Command{
		Use:   "test",
		Short: "Test the configured off-host snapshot bucket",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return HostStorageTestCmd(cmd.Context(), e)
		},
	}

	var storageRmYes bool
	storageRm := &cobra.Command{
		Use:        "rm",
		Aliases:    []string{"remove"},
		SuggestFor: []string{"delete"},
		Short:      "Remove off-host snapshot storage",
		Long: "Remove your off-host snapshot bucket configuration. Existing snapshots in\n" +
			"your bucket stay there; new snapshots on your hosts stay on their disks.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			var confirm func(string) (bool, error)
			if !storageRmYes {
				if !canPrompt(os.Stdin) {
					return exitf(ExitUsage, "Removing off-host snapshot storage needs a confirmation; pass --yes to skip it.")
				}
				confirm = func(prompt string) (bool, error) {
					return askYesNo(cmd.Context(), prompt, false, "removing off-host snapshot storage")
				}
			}
			return HostStorageRmCmd(cmd.Context(), e, storageRmYes, confirm)
		},
	}
	storageRm.Flags().BoolVarP(&storageRmYes, "yes", "y", false, "skip the confirmation")

	storage.AddCommand(storageShow, storageSet, storageTest, storageRm)
	bareRuns(storage, storageShow)

	root.AddCommand(add, run, list, rm, restart, hold, set, storage)
	bareRuns(root, list)
	return root
}

// d1LeftLine is what design 1's leftover launchd job prints (I-1776):
// the appliance does not run, and the CLI no longer removes it.
const d1LeftLine = "The appliance an earlier repose installed on this Mac no longer runs. To remove it, with its machines and snapshots, run:\n" +
	"  launchctl bootout gui/$(id -u)/run.repose.appliance; sudo launchctl bootout system/run.repose.appliance; pkill -x vfkit\n" +
	"  sudo rm -f /Library/LaunchDaemons/run.repose.appliance.plist; rm -f ~/Library/LaunchAgents/run.repose.appliance.plist\n" +
	"  rm -rf ~/Library/Application\\ Support/repose ~/Library/Logs/repose"
