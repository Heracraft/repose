//go:build !desktopd

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/term"
)

// Hardware of your own (DECISIONS I-1366, I-1370): `repose host
// add|ls|rm` adds a machine you own to your account, lists what it is
// doing and takes it off again. One host per account, and your projects
// run on it instead of repose's servers.

var hostNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

func checkHostName(name string) error {
	if !hostNameRe.MatchString(name) {
		return exitf(ExitUsage, "NAME must match [a-z0-9][a-z0-9-]{0,31}, got %q", name)
	}
	return nil
}

// hostStateWord is the api's host state in the words a user reads. The
// states are hosts.state in docs/interfaces/db-schema.md.
func hostStateWord(state string) string {
	switch state {
	case "ready":
		return "online"
	case "unreachable":
		return "offline"
	case "registering":
		return "waiting"
	case "draining":
		return "removing"
	case "retired", "lost":
		return "removed"
	}
	return state
}

// hostWord is h's state as `repose host ls` says it: hostStateWord, and
// `expired` for a host that never joined and whose join token has run
// out, so an install that died is not "waiting" for ever (ENG-60).
func hostWord(h Host, now time.Time) string {
	if hostExpired(h, now) {
		return "expired"
	}
	return hostStateWord(h.State)
}

func hostExpired(h Host, now time.Time) bool {
	return h.State == "registering" && h.RegisteredAt == nil && h.JoinTokenExpiresAt != nil && now.After(*h.JoinTokenExpiresAt)
}

// hostExpiredLine is the line under the table for such a host, in the
// words a create refused on it uses.
func hostExpiredLine(name string) string {
	return "never finished installing. Remove it and add it again: repose host rm " + name + ", then repose host add"
}

// HostAddCmd implements `repose host add [NAME]`. On a Mac with Apple
// silicon the mint is followed by the install here (I-1380); elsewhere
// the install step is the whole of stdout, so it pipes, and what to do
// with it is on stderr.
func HostAddCmd(ctx context.Context, e *Env, name string) error {
	if name != "" {
		if err := checkHostName(name); err != nil {
			return err
		}
	}
	// On a Mac, every refusal that does not need a host comes first: a
	// host minted and then refused is a record the retry collides with
	// and a token nobody kept (I-1422).
	if onAppleSilicon() {
		if err := macHostCanInstall(); err != nil {
			return err
		}
		if thisIsLaptop() {
			// A host is a computer left on (I-1750).
			_, _ = fmt.Fprintln(e.ErrOut, "Closing this MacBook's lid puts its machines to sleep.")
		}
	}
	req := CreateHostRequest{Name: name}
	if onAppleSilicon() {
		req.Provider = "mac" // the host is this Mac (I-1700)
	}
	h, err := e.Client.CreateHost(ctx, req)
	if needsHostPlan(err) && planWaitable(e) {
		// No plan yet, at a terminal: the billing page opens and the
		// host is added once a plan is chosen, as `repose run`'s second
		// choice does (I-1750), instead of a refusal after the login
		// that made the account.
		_, _ = fmt.Fprintln(e.ErrOut, hostPlanSentence(err, false))
		ok, werr := waitForPlan(ctx, e, nil)
		if werr != nil {
			return werr
		}
		if ok {
			h, err = e.Client.CreateHost(ctx, req)
		}
	}
	if err != nil {
		return hostErr(err, name)
	}
	if e.JSON {
		return hostAddJSON(ctx, e, h)
	}
	if onAppleSilicon() {
		return hostInstallHere(ctx, e, h)
	}
	// On a Linux x86 machine the step is the installer, which makes this
	// machine, or one the file is copied to, a host (DECISIONS I-1498).
	// The argument goes into a file and the line names the file, so the
	// key in it reaches no terminal, log or agent's transcript (ENG-42,
	// DECISIONS I-1616); the api's line is the Mac's.
	if onLinuxX86() {
		if argument := joinArgument(h); argument != "" {
			path, err := writeJoinFile(h.Name, argument)
			if err != nil {
				return exitf(ExitGeneric, "%s was added, but its join file could not be written: %v", h.Name, err)
			}
			_, _ = fmt.Fprintln(e.Out, hostInstallX86FromFile(path))
			_, _ = fmt.Fprintln(e.ErrOut, hostJoinFileLine(h, path))
			_, _ = fmt.Fprintln(e.ErrOut, newProjectsLine(ctx, e, h.Name, ""))
			return nil
		}
	}
	// stdout is the one thing to carry to the machine, so it pipes: the
	// install step the api composed, or, while no install line is
	// recorded for this kind of machine, the token the install takes.
	installed := h.Install != nil && h.Install.Command != ""
	switch {
	case installed:
		_, _ = fmt.Fprintln(e.Out, h.Install.Command)
	case h.Install != nil && h.Install.Argument != "":
		_, _ = fmt.Fprintln(e.Out, h.Install.Argument)
	case h.JoinToken != "":
		_, _ = fmt.Fprintln(e.Out, h.JoinToken)
	default:
		return exitf(ExitGeneric, "%s was added, but this repose api sent nothing to install it with.", h.Name)
	}
	_, _ = fmt.Fprintln(e.ErrOut, hostAddedLine(h, installed))
	_, _ = fmt.Fprintln(e.ErrOut, newProjectsLine(ctx, e, h.Name, ""))
	return nil
}

// newProjectsLine is the last line of `repose host add` (DECISIONS
// I-1740): from now on a project made without --host goes to this host,
// and the user is told so once instead of asked. orElse names the host
// when the name is not known here (the --join path on a Mac). With
// another live host on the account a new project goes to the one with
// the most room (I-1584), so the line says that instead (I-1742).
func newProjectsLine(ctx context.Context, e *Env, name, orElse string) string {
	if name == "" {
		name = orElse
	}
	if e.Client != nil {
		if hosts, err := e.Client.ListHosts(ctx); err == nil {
			live := 0
			for _, h := range hosts {
				if h.State != "retired" && h.State != "lost" {
					live++
				}
			}
			if live > 1 {
				return newProjectsSeveral
			}
		}
	}
	return "Your new projects run on " + name + "."
}

// newProjectsSeveral is that line for an account with more than one host.
const newProjectsSeveral = "Your new projects run on whichever of your hosts has the most room."

// hostInstallHere installs repose on this Mac for h, the host just
// made. The argument goes into a file first, so a failed install names
// a way on that keeps the key off the command line (ENG-42).
func hostInstallHere(ctx context.Context, e *Env, h *Host) error {
	argument := joinArgument(h)
	if argument == "" {
		return exitf(ExitGeneric, "%s was added, but this repose api sent nothing to install it with.", h.Name)
	}
	path, err := writeJoinFile(h.Name, argument)
	if err != nil {
		return exitf(ExitGeneric, "%s was added, but its join file could not be written: %v", h.Name, err)
	}
	_, _ = fmt.Fprintf(e.ErrOut, "%s: installing repose on this Mac.\n", h.Name)
	return macHostInstall(ctx, e, argument, h, path)
}

// joinArgument is the argument the install takes: the bundle the api
// composed, or, from an api older than I-1380, the token made into one.
func joinArgument(h *Host) string {
	if h.Install != nil && h.Install.Argument != "" {
		return h.Install.Argument
	}
	if h.JoinToken == "" {
		return ""
	}
	return encodeTokenBundle(h.JoinToken)
}

// hostAddJSON is `repose host add --json` (ENG-102, DECISIONS I-1614).
// --json is the flag an agent adds so it can parse the answer, and the
// answer then lands in the agent's transcript, so it never carries the
// join token or the argument, whose bundle holds a WireGuard private
// key. On a Mac the install runs here as it does without --json, its
// progress on stderr, and the host follows on stdout. Anywhere else the
// argument goes into a file only its owner reads, and the output names
// the file instead.
func hostAddJSON(ctx context.Context, e *Env, h *Host) error {
	argument := joinArgument(h)
	out := *h
	out.JoinToken = ""
	out.Install = nil
	if onAppleSilicon() {
		if err := hostInstallHere(ctx, e, h); err != nil {
			return err
		}
		return writeJSONOut(e.Out, out)
	}
	if argument == "" {
		return exitf(ExitGeneric, "%s was added, but this repose api sent nothing to install it with.", h.Name)
	}
	path, err := writeJoinFile(h.Name, argument)
	if err != nil {
		return exitf(ExitGeneric, "%s was added, but its join file could not be written: %v", h.Name, err)
	}
	out.Install = &Install{JoinFile: path}
	if h.Install != nil {
		out.Install.URL = h.Install.URL
	}
	if onLinuxX86() {
		out.Install.Command = hostInstallX86FromFile(path)
	}
	return writeJSONOut(e.Out, out)
}

// writeJoinFile keeps a host's join argument in the config directory,
// 0600, so that it reaches the install without being printed (ENG-102,
// ENG-42). The x86 installer deletes the file once it has read it.
func writeJoinFile(name, argument string) (string, error) {
	dir, err := configDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, "join-"+name)
	// A file left by an earlier add of the same name is replaced, and
	// made again rather than rewritten so that it is 0600 whatever it
	// was before.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(argument + "\n"); err != nil {
		_ = f.Close()
		return "", err
	}
	return path, f.Close()
}

// hostInstallX86FromFile is the x86 install step with the argument in a
// file this machine already has (DECISIONS I-1614).
func hostInstallX86FromFile(path string) string {
	return "curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --join-file " + shQuote(path)
}

// hostJoinFileLine is what `repose host add` says on stderr on a Linux
// x86 machine: where the argument is, how long it lasts, and how to use
// it on another machine (DECISIONS I-1616).
func hostJoinFileLine(h *Host, path string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: run this on the machine you are adding. It reads %s, which works once", h.Name, path)
	if h.JoinTokenExpiresAt != nil {
		fmt.Fprintf(&b, ", before %s", h.JoinTokenExpiresAt.Local().Format("Mon 2 Jan 15:04"))
	}
	b.WriteString("; for another machine, copy that file there first and give its path.")
	return b.String()
}

// hostUninstallX86 takes repose off a Linux x86 machine again (ENG-204,
// DECISIONS I-1590).
const hostUninstallX86 = "curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --uninstall"

// hostUninstallMac takes repose off a Mac whose host was removed from
// somewhere else.
const hostUninstallMac = "repose host rm --local"

// x86HostMarker is a file the x86 installer writes and its --uninstall
// removes; tests replace it.
var x86HostMarker = "/etc/repose/hostd.env"

// x86HostHere is whether this Linux machine was made a host by the x86
// installer.
func x86HostHere() bool {
	if runtime.GOOS != "linux" && !onLinuxX86() {
		return false
	}
	_, err := os.Stat(x86HostMarker)
	return err == nil
}

// onLinuxX86 is where that step is the one to print; tests replace it.
var onLinuxX86 = func() bool { return runtime.GOOS == "linux" && runtime.GOARCH == "amd64" }

// hostAddedLine is what `repose host add` says on stderr: where the
// line on stdout goes, how long it lasts, and, when the api had no
// install step, which page has the rest.
func hostAddedLine(h *Host, installed bool) string {
	var b strings.Builder
	if installed {
		fmt.Fprintf(&b, "%s: run this on the machine you are adding.", h.Name)
	} else {
		fmt.Fprintf(&b, "%s: this is its join token.", h.Name)
	}
	if h.JoinTokenExpiresAt != nil {
		fmt.Fprintf(&b, " It works once, before %s.", h.JoinTokenExpiresAt.Local().Format("Mon 2 Jan 15:04"))
	} else {
		b.WriteString(" It works once.")
	}
	if !installed && h.Install != nil && h.Install.URL != "" {
		fmt.Fprintf(&b, " What to do with it: %s", h.Install.URL)
	}
	return b.String()
}

// HostLsCmd implements `repose host` and `repose host ls`.
func HostLsCmd(ctx context.Context, e *Env) error {
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return hostErr(err, "")
	}
	// A host the customer removed is not hardware they have; the api
	// keeps the row for the history and every output of this command
	// leaves it out. One filter above the three, because `--json` once
	// returned the api's answer unchanged and answered four removed
	// hosts to a script while the table said the customer had none
	// (ENG-37, the customer review).
	hosts = slices.DeleteFunc(hosts, func(h Host) bool {
		return h.State == "retired" || h.State == "lost"
	})
	if e.JSON {
		if hosts == nil {
			hosts = []Host{}
		}
		// The same word the table prints, for the same reason: cli.md
		// names five states and `registering` is not one of them, so a
		// script switching on the api's own enum would switch on a word
		// no customer is ever shown.
		out := make([]Host, len(hosts))
		copy(out, hosts)
		for i := range out {
			out[i].State = hostWord(out[i], time.Now())
		}
		return writeJSONOut(e.Out, out)
	}
	if e.Quiet {
		for _, h := range hosts {
			_, _ = fmt.Fprintln(e.Out, h.Name)
		}
		return nil
	}
	if len(hosts) == 0 {
		_, _ = fmt.Fprintln(e.Out, "You have no hardware of your own.")
		return nil
	}
	sort.SliceStable(hosts, func(i, j int) bool { return hosts[i].CreatedAt.Before(hosts[j].CreatedAt) })
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "HOST\tSTATE\tMEMORY\tDISK\tMACHINES\tRUNNING\tLAST SEEN")
	for _, h := range hosts {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\n",
			h.Name, hostWord(h, time.Now()), orDash(hostMemory(h)), orDash(hostDisk(h)), h.Projects, h.RunningProjects, orDash(hostSeen(h)))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	now := time.Now()
	for _, h := range hosts {
		if hostExpired(h, now) {
			_, _ = fmt.Fprintf(e.Out, "%s: %s\n", h.Name, hostExpiredLine(h.Name))
		}
		if h.Locked {
			_, _ = fmt.Fprintf(e.Out, "%s: %s\n", h.Name, macLockedLine)
		}
		if h.MemoryShort != nil {
			_, _ = fmt.Fprintf(e.Out, "%s: %s\n", h.Name, hostShortLine(h.MemoryShort))
		}
		if h.UpdateHoldUntil != nil && h.UpdateHoldUntil.After(now) {
			_, _ = fmt.Fprintf(e.Out, "%s: updates held until %s\n", h.Name, h.UpdateHoldUntil.Local().Format("Mon 2 Jan 15:04 MST"))
		}
		if h.LastUpdate != nil && h.LastUpdate.Outcome != "" && h.LastUpdate.Outcome != "updated" {
			ver := h.LastUpdate.Version
			if ver == "" {
				ver = "a release"
			}
			switch h.LastUpdate.Outcome {
			case "rolled_back":
				_, _ = fmt.Fprintf(e.Out, "%s: rolled back update %s on %s\n", h.Name, ver, h.LastUpdate.At.Local().Format("Mon 2 Jan 15:04 MST"))
			case "selftest_failed":
				_, _ = fmt.Fprintf(e.Out, "%s: refused update %s (selftest failed) on %s\n", h.Name, ver, h.LastUpdate.At.Local().Format("Mon 2 Jan 15:04 MST"))
			}
		}
	}
	return nil
}

// hostShortLine is `repose host ls`'s line for a Mac that swaps for want
// of memory (DECISIONS I-2698).
func hostShortLine(s *HostMemoryShort) string {
	line := "short of memory, so your machines there run slowly."
	switch {
	case s.OtherProgramsBytes > 0:
		line += fmt.Sprintf(" Its other programs hold the most, %s. Activity Monitor on the Mac shows which.", humanBytes(s.OtherProgramsBytes))
	case s.MostHeldBy != "":
		line += fmt.Sprintf(" %s holds the most, %s. Stop it to free that.", s.MostHeldBy, humanBytes(s.MostHeldBytes))
	}
	return line
}

// hostMemory is the host's memory, "" before it has registered and said
// how much it has. Whole gigabytes, because a machine is sold in them
// and reports a little less: a 24 GB Mac's meminfo is about 23.7 GiB,
// and "23.7 GB" reads as the wrong machine.
func hostMemory(h Host) string {
	if h.MemBytes <= 0 {
		return ""
	}
	total := fmt.Sprintf("%d GB", (h.MemBytes+1<<29)>>30)
	if h.MemBytes < 1<<30 {
		total = humanBytes(h.MemBytes)
	}
	if h.FreeMemBytes != nil {
		// What is left for machines, so a customer with two boxes sees
		// which has room before a create is refused (ENG-217).
		// In the api's own figure, as its refusal says it.
		free := strconv.FormatFloat(float64(max(*h.FreeMemBytes, 0))/(1<<30), 'f', 1, 64)
		return total + ", " + strings.TrimSuffix(free, ".0") + " GB free"
	}
	return total
}

// hostDisk is the disk pool the host's machines share and what of it is
// free (DECISIONS I-1992), "" before the host has said. In the api's
// own GB, binary, as its refusals name them.
func hostDisk(h Host) string {
	if h.DiskBytes == nil || *h.DiskBytes <= 0 {
		return ""
	}
	gib := func(b int64) string { return gbFigure(float64(max(b, 0)) / (1 << 30)) }
	total := gib(*h.DiskBytes)
	if h.DiskFreeBytes == nil {
		return total + " GB"
	}
	return total + " GB, " + gib(*h.DiskFreeBytes) + " GB free"
}

// hostSeen is when the host last spoke to the api, "" for one that
// never has.
func hostSeen(h Host) string {
	if h.LastHeartbeatAt == nil {
		return ""
	}
	return humanAge(*h.LastHeartbeatAt)
}

// HostRmCmd implements `repose host rm NAME`.
func HostRmCmd(ctx context.Context, e *Env, name string, yes bool, confirm func(prompt string) (bool, error)) error {
	return HostRmCmdForce(ctx, e, name, yes, false, confirm)
}

// HostRmCmdForce implements `repose host rm NAME [--force]`.
func HostRmCmdForce(ctx context.Context, e *Env, name string, yes, force bool, confirm func(prompt string) (bool, error)) error {
	if err := checkHostName(name); err != nil {
		return err
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return hostErr(err, name)
	}
	// A host already retired is not one the user has, so a second
	// `host rm` of the same name says so rather than succeeding again.
	var h *Host
	for i := range hosts {
		if hosts[i].State == "retired" {
			continue
		}
		if hosts[i].Name == name || hosts[i].ID == name {
			h = &hosts[i]
		}
	}
	if h == nil {
		// This Mac still runs a host the account no longer has (removed
		// while it was offline): the machines on it run on, and `host
		// add` sends the user here, so this takes repose off the Mac
		// rather than refusing in a loop (review-mac 2026-12-06,
		// ENG-406, DECISIONS I-2010).
		if rec := macRecord(); rec != nil && rec.Host == name && macHostPresent() {
			return hostRmGoneMac(e, name, yes, confirm)
		}
		return exitf(ExitGeneric, "You have no host named %s.", name)
	}
	gone := h.State == "unreachable" || h.State == "lost"
	// An interactive `repose host rm NAME` on an answering host that still
	// holds live machines asks explicitly to destroy them with the host
	// instead of accepting `y` and then failing with host_has_projects
	// (DECISIONS I-2773). If every machine on it is already destroying,
	// wait for those destroys as before. Non-interactive `--yes` without
	// `--force` keeps the refusal so scripts never wipe live machines by
	// accident.
	destroyWith := force
	var onHost []string
	if h.Projects > 0 && !gone {
		names, allGone := hostProjectsOn(ctx, e, h.ID)
		onHost = names
		if !force && !yes && !allGone {
			destroyWith = true
		}
	}
	if !yes {
		if confirm == nil {
			return exitf(ExitUsage, "Removing %s needs a confirmation; pass --yes to skip it.", h.Name)
		}
		if err := confirmOr(confirm, hostRemovePromptWith(h, destroyWith, onHost), "Nothing removed."); err != nil {
			return err
		}
	}
	if err := deleteHostAfterDestroys(ctx, e, h, destroyWith); err != nil {
		return hostErr(err, name)
	}
	// A host that had stopped answering (I-2010) or was forced (I-2773)
	// went with its machines.
	switch {
	case (gone || destroyWith) && h.Projects == 1:
		_, _ = fmt.Fprintf(e.ErrOut, "Removed %s and the machine on it.\n", h.Name)
	case (gone || destroyWith) && h.Projects > 1:
		_, _ = fmt.Fprintf(e.ErrOut, "Removed %s and the %d machines on it.\n", h.Name, h.Projects)
	default:
		_, _ = fmt.Fprintf(e.ErrOut, "Removed %s.\n", h.Name)
	}
	// The Mac this runs on, when it is the one that runs h: repose goes
	// with the host, disk and machines included. A Mac that runs another
	// host keeps it and says which; one added with --join has no recorded
	// name and keeps it too, `--local` being the way to remove that one.
	onThisMac := false
	if rec := macRecord(); rec != nil || macHostPresent() {
		onThisMac = rec == nil || rec.Host == h.Name || rec.Host == ""
		switch {
		case rec == nil || rec.Host == h.Name:
			// An install that never wrote its record has no name to check
			// against h, and only `repose host add` on this Mac makes one:
			// it was for the host that is going (ENG-118).
			if err := macHostRemove(e); err != nil {
				return exitf(ExitGeneric, "%s is off your account, but repose on this Mac could not be removed: %v. `repose host rm --local` tries again.", h.Name, err)
			}
		case rec.Host != "":
			_, _ = fmt.Fprintf(e.ErrOut, "This Mac runs %s, not %s; repose stays on it.\n", rec.Host, h.Name)
		default:
			_, _ = fmt.Fprintln(e.ErrOut, "This Mac's repose was added with --join and stays.")
		}
	}
	// An x86 box keeps hostd, the guest pool and its disk until its
	// installer takes them off; nothing here can reach the box to do it
	// (ENG-204, DECISIONS I-1590).
	switch {
	case h.Arch == "x86_64":
		_, _ = fmt.Fprintf(e.ErrOut, "Repose still runs on %s until this runs there as root:\n  %s\n", h.Name, hostUninstallX86)
	case h.Arch == "aarch64" && !onThisMac:
		_, _ = fmt.Fprintf(e.ErrOut, "Repose still runs on %s until this runs there:\n  %s\n", h.Name, hostUninstallMac)
	}
	return nil
}

// hostRmGoneMac is `repose host rm NAME` on a Mac whose host the account
// no longer has: repose comes off this Mac, its machines with it.
func hostRmGoneMac(e *Env, name string, yes bool, confirm func(prompt string) (bool, error)) error {
	if !yes {
		if confirm == nil {
			return exitf(ExitUsage, "Removing repose on this Mac needs a confirmation; pass --yes to skip it.")
		}
		prompt := fmt.Sprintf("%s is no longer on your account. Remove repose from this Mac, with every machine and snapshot on its disk? [y/N] ", name)
		if err := confirmOr(confirm, prompt, "Nothing removed."); err != nil {
			return err
		}
	}
	if err := macHostRemove(e); err != nil {
		return exitf(ExitGeneric, "%v", err)
	}
	_, _ = fmt.Fprintln(e.ErrOut, "Removed repose from this Mac.")
	return nil
}

// HostRmLocalCmd implements `repose host rm --local`: repose on this
// Mac, and nothing on the account.
func HostRmLocalCmd(ctx context.Context, e *Env, yes bool, confirm func(prompt string) (bool, error)) error {
	// An x86 box made a host by the installer is taken off by the
	// installer, as root, which this command does not do for the user
	// (ENG-204, DECISIONS I-1590).
	if !onAppleSilicon() {
		if x86HostHere() {
			return exitf(ExitGeneric, "Repose comes off this machine with its installer, run here as root:\n  %s", hostUninstallX86)
		}
		if runtime.GOOS != "darwin" {
			return exitf(ExitGeneric, "There is no repose host on this machine.")
		}
	}
	if !macHostPresent() {
		return exitf(ExitGeneric, "There is no repose host on this Mac.")
	}
	name := ""
	if r := macRecord(); r != nil {
		name = r.Host
	}
	h, unread := localHostOnAccount(ctx, e, name)
	if !yes {
		if confirm == nil {
			return exitf(ExitUsage, "Removing repose on this Mac needs a confirmation; pass --yes to skip it.")
		}
		if err := confirmOr(confirm, localRemovePrompt(name, h, unread), "Nothing removed."); err != nil {
			return err
		}
	}
	if err := macHostRemove(e); err != nil {
		return exitf(ExitGeneric, "%v", err)
	}
	_, _ = fmt.Fprintln(e.ErrOut, "Removed repose from this Mac.")
	// Where both of 2026-11-20's wedges happened: repose gone, the
	// host still on the account holding a machine whose destroy needs the
	// host that just went, and the plan's slot still held so no
	// replacement could be added. I-1420 is the way out and this is the
	// only place the user finds out it exists (DECISIONS I-1440).
	if h != nil && h.Projects > 0 {
		// An answering host with machines can be removed immediately with
		// `--force` (I-2773) instead of waiting 90 s for its heartbeat to
		// expire; one already offline goes without `--force` (I-1420).
		flag := " --force"
		if h.State == "unreachable" || h.State == "lost" {
			flag = ""
		}
		_, _ = fmt.Fprintf(e.ErrOut, "%s is still on your account, with %s. Remove it with `repose host rm %s%s`.\n",
			h.Name, machinesWithout(h.Projects), h.Name, flag)
	}
	return nil
}

// localHostOnAccount is what the account says about the host this Mac
// runs, which is where the cost of a `--local` removal actually lands:
// the machines placed here keep their rows and lose the only host that
// can finish a destroy (ENG-141, DECISIONS I-1440).
//
// The answer is advisory, and deliberately so. `--local` is the command
// that works when nothing else does: on 2026-11-20 an expired login
// refused `repose rm` and `repose host rm NAME` while `--local` ran and
// took the host off the Mac, which is correct -- repose is on this Mac
// and removing it needs nobody's permission -- and is also how a user
// with no session reached the wedge. So a login that cannot answer makes
// this say less, never refuse. unread is true when the account could not
// be read at all, which is a different sentence from a host that is not
// there.
func localHostOnAccount(ctx context.Context, e *Env, name string) (h *Host, unread bool) {
	// Added with --join: this Mac has no recorded name, so there is
	// nothing to look up and nothing to apologise for.
	if name == "" || e == nil || e.Client == nil {
		return nil, false
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return nil, true
	}
	for i := range hosts {
		if hosts[i].State == "retired" {
			continue
		}
		if hosts[i].Name == name {
			return &hosts[i], false
		}
	}
	return nil, false
}

// localRemovePrompt is the question `host rm --local` asks. It says how
// many machines go with repose whenever the account can be read,
// because "every machine on its disk" was true and told a customer with
// three machines the same thing it told one with none (ENG-141).
func localRemovePrompt(name string, h *Host, unread bool) string {
	what := "repose from this Mac"
	if name != "" {
		what = name + " from this Mac"
	}
	switch {
	case h != nil && h.Projects > 0:
		disks := "its disk is"
		if h.Projects > 1 {
			disks = "their disks are"
		}
		return fmt.Sprintf("Remove %s? The %s on it cannot be recovered: %s on this Mac and repose has no copy. [y/N] ",
			what, machinesOn(h.Projects), disks)
	case unread:
		return fmt.Sprintf("Remove %s, with every machine and snapshot on its disk? Your account could not be read, so this cannot say how many machines go with it. [y/N] ", what)
	default:
		return fmt.Sprintf("Remove %s, with every machine and snapshot on its disk? [y/N] ", what)
	}
}

// machinesOn and machinesWithout count machines in the two sentences
// above, so neither has to say "1 machines".
func machinesOn(n int) string {
	if n == 1 {
		return "machine"
	}
	return fmt.Sprintf("%d machines", n)
}

func machinesWithout(n int) string {
	if n == 1 {
		return "1 machine that no longer has a host"
	}
	return fmt.Sprintf("%d machines that no longer have a host", n)
}

// hostRemovePrompt says what the removal costs when not forcing an
// answering host's machines.
func hostRemovePrompt(h *Host) string {
	return hostRemovePromptWith(h, false, nil)
}

// hostRemovePromptWith says what removing h costs. When destroyWith is
// true on a host that still holds machines, it names them (or counts them)
// and warns that their disks live on that host with no copy on repose
// (DECISIONS I-2773).
func hostRemovePromptWith(h *Host, destroyWith bool, onHost []string) string {
	if h.Projects > 0 && (h.State == "unreachable" || h.State == "lost") {
		what, disks := "the machine on it", "its disk is"
		if h.Projects > 1 {
			what, disks = fmt.Sprintf("the %d machines on it", h.Projects), "their disks are"
		}
		return fmt.Sprintf("Remove %s? It is not answering, and %s cannot be recovered: %s on that host and repose has no copy.%s [y/N] ",
			h.Name, what, disks, hostSnapshotsSentence(h))
	}
	if h.Projects > 0 && destroyWith {
		what, disks := "the machine on it", "its disk is"
		if len(onHost) == 1 {
			what, disks = onHost[0], "its disk is"
		} else if len(onHost) > 1 {
			what, disks = joinNames(onHost), "their disks are"
		} else if h.Projects > 1 {
			what, disks = fmt.Sprintf("the %d machines on it", h.Projects), "their disks are"
		}
		return fmt.Sprintf("Remove %s and destroy %s? Cannot be undone: %s on that host and repose has no copy.%s [y/N] ",
			h.Name, what, disks, hostSnapshotsSentence(h))
	}
	if h.Snapshots == 0 {
		return fmt.Sprintf("Remove %s? [y/N] ", h.Name)
	}
	return fmt.Sprintf("Remove %s?%s [y/N] ", h.Name, hostSnapshotsSentence(h))
}

// hostProjectsOn lists the names of live machines placed on hostID and
// reports whether every one of them is already being destroyed.
func hostProjectsOn(ctx context.Context, e *Env, hostID string) (names []string, allGone bool) {
	ps, err := e.Client.ListProjects(ctx)
	if err != nil {
		return nil, false
	}
	allGone = true
	for _, p := range ps {
		if p.HostID != hostID {
			continue
		}
		n := p.Slug
		if n == "" {
			n = p.Name
		}
		if n != "" {
			names = append(names, n)
		}
		if p.State != "destroying" {
			allGone = false
		}
	}
	if len(names) == 0 {
		return nil, false
	}
	return names, allGone
}

// hostSnapshotsSentence says what removing the host deletes besides its
// machines (DECISIONS I-1544): the snapshots kept on its disk, counted,
// of which repose has no copy. "" when it keeps none.
func hostSnapshotsSentence(h *Host) string {
	switch h.Snapshots {
	case 0:
		return ""
	case 1:
		return " This deletes the 1 snapshot kept on it; repose has no copy."
	}
	return fmt.Sprintf(" This deletes the %d snapshots kept on it; repose has no copy.", h.Snapshots)
}

// hostDestroyWait is how long `repose host rm` waits for machines that
// are being destroyed to go; a var so a test can shorten it.
var hostDestroyWait = 3 * time.Minute

// deleteHostAfterDestroys removes h, waiting for any machine the api
// names as still on it while every one of them is being destroyed: a
// `repose rm` returns as soon as the destroy is accepted, and the api
// refuses the host until it has finished, about 8 s on a Mac (d2-lab,
// 2026-11-27). When force is true, the api retires the host and destroys
// its machines in one call (I-2773).
func deleteHostAfterDestroys(ctx context.Context, e *Env, h *Host, force bool) error {
	if force {
		return e.Client.DeleteHostForce(ctx, h.ID, true)
	}
	err := e.Client.DeleteHost(ctx, h.ID)
	deadline := time.Now().Add(hostDestroyWait)
	said := false
	for err != nil {
		var apiErr *APIError
		if !errors.As(err, &apiErr) {
			return err
		}
		if reason, _ := apiErr.Detail["reason"].(string); reason != "host_has_projects" {
			return err
		}
		on := detailStrings(apiErr.Detail["projects"])
		if len(on) == 0 || !allDestroying(ctx, e, on) || time.Now().After(deadline) {
			return err
		}
		if !said {
			_, _ = fmt.Fprintf(e.ErrOut, "Waiting for %s to be destroyed.\n", joinNames(on))
			said = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		err = e.Client.DeleteHost(ctx, h.ID)
	}
	return nil
}

// allDestroying is whether every slug is a machine of the user's being
// destroyed now.
func allDestroying(ctx context.Context, e *Env, slugs []string) bool {
	ps, err := e.Client.ListProjects(ctx)
	if err != nil {
		return false
	}
	state := map[string]string{}
	for _, p := range ps {
		state[p.Slug] = p.State
	}
	for _, s := range slugs {
		if state[s] != "destroying" {
			return false
		}
	}
	return true
}

// needsHostPlan is `POST /hosts` refused for having no plan.
func needsHostPlan(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	reason, _ := apiErr.Detail["reason"].(string)
	return reason == "own_hardware_plan_required"
}

// hostPlanSentence is `POST /hosts`'s own_hardware_plan_required in the
// api's words, which the dashboard's Add a host shows too: one sentence
// for "a host needs a plan" wherever it is read, with the plans and the
// price from the plan table (billing.OwnHardwareRequiredMessage). At a
// terminal the billing page's address is said by the wait line that
// follows, so withURL false drops it from the sentence. An api that
// sends no sentence gets this command's own.
func hostPlanSentence(err error, withURL bool) string {
	var apiErr *APIError
	msg := ""
	if errors.As(err, &apiErr) {
		msg = strings.TrimSpace(apiErr.Message)
	}
	if msg == "" {
		msg = "A host of your own needs a plan: Own hardware, or any cloud plan. Choose one at " + billingURL + "."
	}
	if !withURL {
		msg = choosePlanAt.ReplaceAllString(msg, ".")
	}
	return msg
}

// choosePlanAt is the clause that names the billing page at the end of
// the api's sentence: ": choose one at URL." or ". Choose one at URL.".
var choosePlanAt = regexp.MustCompile(`[:.] [Cc]hoose (?:one|it) at \S+?\.?$`)

// hostErr turns the api's answers on the host routes into the line the
// user reads: an api from before these routes, a name that is taken, a
// host that is not theirs, a plan's host limit (none is sold since
// I-1594; an api from before it answers one), hosts still waiting to
// join, a deployment with no host address left, and an account with no
// plan.
func hostErr(err error, name string) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	reason, _ := apiErr.Detail["reason"].(string)
	switch {
	case apiErr.Status == 404 && apiErr.Code != "not_found":
		return exitf(ExitGeneric, "This repose api does not take hardware of your own yet.")
	case apiErr.Code == "not_found" && name != "":
		return exitf(ExitGeneric, "You have no host named %s.", name)
	case reason == "name_taken" && name != "":
		return exitf(ExitGeneric, "You already have a host named %s.", name)
	case reason == "host_limit" && apiErr.Code == "payment_required" && strings.TrimSpace(apiErr.Message) != "":
		// The trial's three hosts (I-1814): a plan is the way past them,
		// so exit 7, in the api's two sentences on two lines.
		return exitf(ExitPaymentRequired, "%s", twoLines(apiErr.Message))
	case reason == "host_limit":
		return exitf(ExitGeneric, "Your plan takes %s. `repose host ls` lists what you have.", hostCount(detailInt(apiErr.Detail["limit"])))
	case reason == "waiting_limit":
		// One waiting host is named, so the command that clears it is
		// whole; an api from before I-1754 sends no names.
		return waitingErr(detailStrings(apiErr.Detail["hosts"]), detailInt(apiErr.Detail["limit"]))
	case reason == "host_address_exhausted":
		// Every host address in the deployment is held (ENG-215,
		// I-1754): nothing the user did, nothing they can fix, and
		// exit 8, as a script that retries on capacity should retry it.
		return exitf(ExitCapacity, "Repose has no room for another host right now.\nTry again later.")
	case reason == "own_hardware_plan_required":
		// Every plan includes hosts since I-1704, so this is an account
		// with no plan; an older api also says it to a hosted plan.
		return exitf(ExitPaymentRequired, "%s", hostPlanSentence(err, true))
	case reason == "host_has_projects":
		// A machine moves host only by restore (DESIGN §3), so the api
		// refuses rather than leave them with nowhere to run. It names
		// them; this says it in the command that clears them.
		//
		// It named `repose snapshots restore` as a second way out until
		// I-1418, and that was not one: the refusal is shown for the
		// machines on the host, which may have no snapshot to restore --
		// rig1, the machine this was found on, had none and never had
		// (ENG-119). It is not needed either, because `repose rm` keeps
		// the final snapshot for 30 days, so the work a restore would
		// have saved survives the removal it asks for.
		on := detailStrings(apiErr.Detail["projects"])
		if len(on) == 0 {
			break
		}
		return exitf(ExitGeneric, "%s still has %s on it. `repose rm` each of them first, or run `repose host rm %s --force` to destroy them with the host.", name, joinNames(on), name)
	}
	return err
}

// waitingErr is waiting_limit in two lines: how many hosts wait, then
// how many must go, with the command that removes one. With a limit of
// one, removing is the way out: the install step is shown once, at
// add. An api from before I-1754 sends no names and always 10.
func waitingErr(on []string, limit int) error {
	n := len(on)
	if n == 0 {
		n = limit
	}
	drop := n - limit + 1
	switch {
	case len(on) == 1:
		return exitf(ExitGeneric, "%s has not joined yet.\nRemove it before you add another: repose host rm %s", on[0], on[0])
	case len(on) > 1 && drop >= n:
		return exitf(ExitGeneric, "%s have not joined yet.\nRemove them before you add another: repose host rm NAME", joinNames(on))
	case drop <= 1:
		return exitf(ExitGeneric, "%d hosts have not joined yet.\nFinish installing one, or remove one before you add another: repose host rm NAME", n)
	}
	return exitf(ExitGeneric, "%d hosts have not joined yet.\nRemove %d of them before you add another: repose host rm NAME", n, drop)
}

// hostCount is a number of hosts in words, for a refusal that quotes
// the plan's own limit.
func hostCount(n int) string {
	if n == 1 {
		return "one host"
	}
	return fmt.Sprintf("%d hosts", n)
}

// detailInt is a detail field that carries a number; JSON decodes it as
// a float64.
func detailInt(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

// detailStrings is a detail field that carries a list of names.
func detailStrings(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// hostsOffline is the hosts of the account that are not answering, by
// id, read only when a project says its host is unreachable. An api
// without the route (an older one, or one this account has no hosts on)
// answers nothing, and the caller words the line without a name.
func hostsOffline(ctx context.Context, c *Client) map[string]Host {
	hosts, err := c.ListHosts(ctx)
	if err != nil {
		return nil
	}
	out := map[string]Host{}
	for _, h := range hosts {
		out[h.ID] = h
	}
	return out
}

// hostUnreachableLine is what `repose ls` says under a project whose
// host has stopped answering. A host of the user's own is named, with
// how long it has been quiet, because the user is the one who can turn
// it back on; one of repose's is not theirs to fix.
func hostUnreachableLine(p *Project, own map[string]Host, now time.Time) string {
	if !p.HostUnreachable {
		return ""
	}
	h, ok := own[p.HostID]
	if !ok {
		return "its server is not answering"
	}
	// "your host <name>" is the api's own wording for a placement it
	// refused (ops.ownHostRefusal), so the two say the same thing.
	if h.LastHeartbeatAt == nil {
		return fmt.Sprintf("your host %s has not answered", h.Name)
	}
	return fmt.Sprintf("your host %s has not answered for %s", h.Name, humanDuration(now.Sub(*h.LastHeartbeatAt)))
}

// ownHostName is the name of the host a machine is on while that host is
// one the account owns, and "" while it is one of repose's: the
// project's `host_name` (I-1392), or, for an api that does not send the
// field, the hosts already read because one of them is quiet.
// unsized reports whether p has no size: a machine on a host of the
// account's own shares that host's memory and cores (DECISIONS I-1630),
// so its class says nothing and it shows what it uses instead (I-1632).
// An api older than the field never says so.
func unsized(p *Project) bool { return p.Sized != nil && !*p.Sized }

// classNote is " (large)" after a machine's name in a one-line report
// (connected, running, restored), or "" for a machine with no size
// (DECISIONS I-1654): those lines named a class a machine on the user's
// own host does not have.
func classNote(p *Project) string {
	if unsized(p) || p.Class == "" {
		return ""
	}
	return " (" + p.Class + ")"
}

// usedCell is the memory an unsized machine uses while it runs, "1.4 GB
// used", or "" when it is not running or the api has no sample yet.
func usedCell(p *Project) string {
	if p.State == "running" && p.VM != nil {
		// A Mac (I-1712): what macOS gives up for the machine, 0 while it
		// rests as a save.
		return humanBytes(max(p.MemUsedBytes, 0)) + " held"
	}
	if p.State != "running" || p.MemUsedBytes <= 0 {
		return ""
	}
	return humanBytes(p.MemUsedBytes) + " used"
}

// sizeCell is a machine's size where `repose ls` and `repose status`
// print one: its class, or for an unsized machine what it uses (I-1632).
func sizeCell(p *Project) string {
	if unsized(p) {
		return usedCell(p)
	}
	return p.Class
}

// namesFailedLines is what a command says about a running machine that can
// look up no name (DECISIONS I-2677, I-2680): what does not work, and the one
// thing to do. "" for any other, and for one whose host's hostd does not
// look, about which nothing is known.
func namesFailedLines(p *Project) string {
	if p.State != "running" || !p.NamesFailed {
		return ""
	}
	return fmt.Sprintf("%s is running, but it can't open websites, so agents, git and npm will fail.\n%s", p.Slug, namesFailedAction(p))
}

func namesFailedAction(p *Project) string {
	host := p.HostName
	if host == "" {
		host = "its host"
	}
	return "Check that " + host + " can open a website."
}

// namesFailedNote is the same for a listing that names the machine already.
func namesFailedNote(p *Project) string {
	if namesFailedLines(p) == "" {
		return ""
	}
	return "can't open websites, so agents, git and npm fail. " + namesFailedAction(p)
}

// namesFailedByHost is the machines that can look up no name, by their host.
func namesFailedByHost(projects []Project) map[string][]string {
	by := map[string][]string{}
	for i := range projects {
		if p := &projects[i]; namesFailedNote(p) != "" {
			by[p.HostName] = append(by[p.HostName], p.Slug)
		}
	}
	return by
}

// someNames is "a, b and c", and "a, b and 9 more" past three.
func someNames(names []string) string {
	if len(names) > 3 {
		return fmt.Sprintf("%s, %s and %d more", names[0], names[1], len(names)-2)
	}
	return joinNames(names)
}

// sizedDownLine is the line for a running machine whose VM got less than
// it gets with its host to itself (DECISIONS I-1680): the host sized its
// start to what the machines running beside it left, and a VM's size is
// fixed until it stops. "" for any other machine.
func sizedDownLine(p *Project) string {
	v := p.VM
	if p.State != "running" || v == nil || !v.SizedDown {
		return ""
	}
	return fmt.Sprintf("runs with %s and %s of its %d and %s: the machines running beside it held the rest when it started. A start after one of them stops gives it all.",
		vcpuWord(v.VCPUs), humanBytes(v.MemBytes), v.FullVCPUs, humanBytes(v.FullMemBytes))
}

func vcpuWord(n uint32) string {
	if n == 1 {
		return "1 vCPU"
	}
	return fmt.Sprintf("%d vCPUs", n)
}

// sizeIgnored is the one stderr line for --size on a machine of a host of
// the account's own (I-1632): accepted, so an old script keeps working,
// and ignored, because the machine there has no size. host may be "",
// for a host the api did not name.
func sizeIgnored(w io.Writer, slug, host string) {
	where := "a host of your own"
	if host != "" {
		where = "your host " + host
	}
	_, _ = fmt.Fprintf(w, "--size is ignored: %s runs on %s, where a machine has no size and the host gives it its memory and cores.\n", slug, where)
}

func ownHostName(p *Project, own map[string]Host) string {
	if p.HostName != "" {
		return p.HostName
	}
	if p.HostID == "" {
		return ""
	}
	return own[p.HostID].Name
}

// hostCell is `repose ls`'s HOST cell and `repose status`'s `host` row
// (I-1392, which amends I-616): the name of a host of the account's own,
// `repose` for a machine on repose's servers, which is the word
// `repose run --host repose` takes for them, and "" for one not placed
// yet, which the table prints as `-`. A host of repose's keeps I-616's
// ruling and is never named here: it is a platform internal, and its
// name and the machine's address stay under `-v`.
func hostCell(p *Project, own map[string]Host) string {
	if name := ownHostName(p, own); name != "" {
		return name
	}
	if p.HostID == "" {
		return ""
	}
	return "repose"
}

// HostStorageSetOptions carries the flags and optional test hooks for
// `repose host storage set` (DECISIONS I-3048).
type HostStorageSetOptions struct {
	Bucket     string
	Region     string
	Endpoint   string
	Prefix     string
	DisableSSE bool
	Getenv     func(string) string
	ReadLine   func(prompt string) (string, error)
	ReadSecret func(prompt string) (string, error)
	Stdin      io.Reader
}

// HostStorageShowCmd implements `repose host storage` and `repose host storage show`.
func HostStorageShowCmd(ctx context.Context, e *Env) error {
	st, err := e.Client.GetHostStorage(ctx)
	if err != nil {
		return hostErr(err, "")
	}
	if e.JSON {
		return writeJSONOut(e.Out, st)
	}
	if !st.Configured {
		_, _ = fmt.Fprintln(e.Out, "No off-host snapshot storage configured.")
		return nil
	}
	tw := tabwriter.NewWriter(e.Out, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "bucket\t%s\n", st.Bucket)
	_, _ = fmt.Fprintf(tw, "region\t%s\n", st.Region)
	if st.Endpoint != "" {
		_, _ = fmt.Fprintf(tw, "endpoint\t%s\n", st.Endpoint)
	}
	if st.Prefix != "" {
		_, _ = fmt.Fprintf(tw, "prefix\t%s\n", st.Prefix)
	}
	if st.DisableSSE {
		_, _ = fmt.Fprintln(tw, "sse\tdisabled")
	}
	if st.AccessKeyHint != "" {
		_, _ = fmt.Fprintf(tw, "access key\t%s\n", st.AccessKeyHint)
	}
	if st.UpdatedAt != nil {
		_, _ = fmt.Fprintf(tw, "updated\t%s\n", tableTime(*st.UpdatedAt))
	}
	return tw.Flush()
}

// HostStorageSetCmd implements `repose host storage set` (DECISIONS I-3048).
// Reads AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY from the environment when
// set, otherwise prompts interactively and hides secret input on a terminal.
func HostStorageSetCmd(ctx context.Context, e *Env, opts HostStorageSetOptions) error {
	bucket := strings.TrimSpace(opts.Bucket)
	region := strings.TrimSpace(opts.Region)
	endpoint := strings.TrimSpace(opts.Endpoint)
	prefix := strings.TrimSpace(opts.Prefix)
	if bucket == "" {
		return exitf(ExitUsage, "--bucket is required.")
	}
	if region == "" {
		return exitf(ExitUsage, "--region is required.")
	}
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	accessKeyID := strings.TrimSpace(getenv("AWS_ACCESS_KEY_ID"))
	secretAccessKey := strings.TrimSpace(getenv("AWS_SECRET_ACCESS_KEY"))

	in := opts.Stdin
	if in == nil {
		in = os.Stdin
	}
	var br *bufio.Reader
	readPlainLine := func(prompt string) (string, error) {
		if opts.ReadLine != nil {
			return opts.ReadLine(prompt)
		}
		if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			_, _ = fmt.Fprint(e.ErrOut, prompt)
		}
		if br == nil {
			br = bufio.NewReader(in)
		}
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimSpace(line), nil
	}
	readSecretLine := func(prompt string) (string, error) {
		if opts.ReadSecret != nil {
			return opts.ReadSecret(prompt)
		}
		if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			_, _ = fmt.Fprint(e.ErrOut, prompt)
			raw, err := term.ReadPassword(int(f.Fd()))
			_, _ = fmt.Fprintln(e.ErrOut)
			if err != nil {
				return "", err
			}
			return strings.TrimSpace(string(raw)), nil
		}
		if br == nil {
			br = bufio.NewReader(in)
		}
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		return strings.TrimSpace(line), nil
	}

	if accessKeyID == "" {
		v, err := readPlainLine("Access key ID: ")
		if err != nil {
			return exitf(ExitUsage, "Could not read access key ID: %v", err)
		}
		accessKeyID = strings.TrimSpace(v)
	}
	if accessKeyID == "" {
		return exitf(ExitUsage, "Access key ID is required. Set AWS_ACCESS_KEY_ID or enter it at the prompt.")
	}
	if secretAccessKey == "" {
		v, err := readSecretLine("Secret access key: ")
		if err != nil {
			return exitf(ExitUsage, "Could not read secret access key: %v", err)
		}
		secretAccessKey = strings.TrimSpace(v)
	}
	if secretAccessKey == "" {
		return exitf(ExitUsage, "Secret access key is required. Set AWS_SECRET_ACCESS_KEY or enter it at the prompt.")
	}

	st, err := e.Client.PutHostStorage(ctx, PutHostStorageRequest{
		Bucket:          bucket,
		Region:          region,
		Endpoint:        endpoint,
		Prefix:          prefix,
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		DisableSSE:      opts.DisableSSE,
	})
	if err != nil {
		return hostErr(err, "")
	}
	if e.JSON {
		return writeJSONOut(e.Out, st)
	}
	_, _ = fmt.Fprintf(e.Out, "Configured off-host snapshot storage: %s (%s).\n", st.Bucket, st.Region)
	return nil
}

// HostStorageTestCmd implements `repose host storage test` (DECISIONS I-3048).
func HostStorageTestCmd(ctx context.Context, e *Env) error {
	res, err := e.Client.TestHostStorage(ctx)
	if err != nil {
		return hostErr(err, "")
	}
	if e.JSON {
		return writeJSONOut(e.Out, res)
	}
	_, _ = fmt.Fprintln(e.Out, "Off-host snapshot storage check passed.")
	return nil
}

// HostStorageRmCmd implements `repose host storage rm` (DECISIONS I-3048).
func HostStorageRmCmd(ctx context.Context, e *Env, yes bool, confirm func(prompt string) (bool, error)) error {
	if !yes {
		if confirm == nil {
			return exitf(ExitUsage, "Removing off-host snapshot storage needs a confirmation; pass --yes to skip it.")
		}
		const prompt = "Remove off-host snapshot storage? New snapshots on your hosts stay on their disks until you configure a bucket again. [y/N] "
		if err := confirmOr(confirm, prompt, "Nothing removed."); err != nil {
			return err
		}
	}
	res, err := e.Client.DeleteHostStorage(ctx)
	if err != nil {
		return hostErr(err, "")
	}
	if e.JSON {
		return writeJSONOut(e.Out, res)
	}
	_, _ = fmt.Fprintln(e.Out, "Removed off-host snapshot storage.")
	return nil
}
