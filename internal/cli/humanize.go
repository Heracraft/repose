package cli

import (
	"fmt"
	"strings"
)

// This file turns what the api and hostd say (state words, `code:
// message` op errors, `last_error`) into the sentence a user reads, with
// the command that moves them forward (DECISIONS I-153). Raw codes stay
// visible in parentheses so a support thread can still grep for them, but
// never alone and never with a guest id: "guestd unreachable for guest
// 01a0…" means nothing to the person who typed `repose run`.

// reasonFor renders an op error code (and, for codes we do not know, the
// api's own message) as a clause that completes "because …" or stands
// after a colon. It never includes ids.
func reasonFor(code, message string) string {
	// Since I-159 the api's message is already the sentence to show
	// ("the environment's agent (guestd) stopped answering; `repose start`
	// restarts it"); older builds sent the host's wording, which carries a
	// guest id and is replaced by the mapping below.
	if m := strings.TrimSuffix(strings.TrimSpace(firstLine(message)), "."); m != "" && !containsUUID(m) {
		return machineWords(m)
	}
	switch code {
	case "guest_unresponsive":
		return "repose's service on the machine stopped answering"
	case "boot_failed":
		return "the machine did not boot"
	case "insufficient_capacity", "capacity":
		return "no server had room for it"
	case "build_failed":
		return "its Nix configuration failed to build"
	case "eval_failed":
		return "its Nix configuration has an error"
	case "build_timeout":
		return "building its configuration took too long"
	case "closure_too_large":
		return "its configuration is larger than the machine allows"
	case "not_found":
		return "the host no longer has the machine"
	case "store_path_hidden":
		return "a nix garbage collection inside the machine hid parts of its new system"
	case "host_unreachable", "unreachable":
		return "its host is not reachable"
	case "volume_unavailable":
		return "the server's machine disks are unavailable right now; the machine's disk is intact"
	case "payment_required":
		return "the account needs a plan"
	case "":
		return humaneMessage(message)
	default:
		if m := humaneMessage(message); m != "" {
			return m
		}
		return "the operation failed"
	}
}

// machineWords puts the api's older words for the machine into the
// CLI's: the api's op messages say "the environment" and "the
// environment's agent (guestd)", and the CLI says "machine" everywhere
// (review C4, DECISIONS I-630).
var machineWordsReplacer = strings.NewReplacer(
	"the environment's agent (guestd)", "repose's service on the machine",
	"The environment's agent (guestd)", "Repose's service on the machine",
	"the environment's", "the machine's",
	"the environment", "the machine",
	"The environment", "The machine",
)

func machineWords(s string) string { return machineWordsReplacer.Replace(s) }

// humaneMessage strips what is noise to a user from a raw message: guest
// and op UUIDs, trailing detail after the first line.
func humaneMessage(msg string) string {
	msg = firstLine(strings.TrimSpace(msg))
	fields := strings.Fields(msg)
	out := fields[:0]
	for _, f := range fields {
		if looksLikeUUID(strings.Trim(f, ".,;:()")) {
			continue
		}
		out = append(out, f)
	}
	s := strings.Join(out, " ")
	s = strings.TrimSuffix(strings.TrimSpace(strings.TrimSuffix(s, "for guest")), ":")
	return machineWords(s)
}

func containsUUID(s string) bool {
	for _, f := range strings.Fields(s) {
		if looksLikeUUID(strings.Trim(f, ".,;:()")) {
			return true
		}
	}
	return false
}

func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
				return false
			}
		}
	}
	return true
}

// splitLastError parses the api's `last_error` ("code: message", written
// by the ops engine) into its halves. A value without a recognisable code
// prefix is all message.
func splitLastError(s string) (code, message string) {
	s = strings.TrimSpace(s)
	c, m, ok := strings.Cut(s, ": ")
	if ok && c != "" && !strings.ContainsAny(c, " \t") && strings.ToLower(c) == c {
		return c, m
	}
	return "", s
}

// projectReason is the humane reason a project is in its state, from
// `last_error` and `host_unreachable`; "" when the api gave none.
func projectReason(p *Project) string {
	if p.HostUnreachable {
		return reasonFor("host_unreachable", "")
	}
	if p.LastError == nil || strings.TrimSpace(*p.LastError) == "" {
		return ""
	}
	code, msg := splitLastError(*p.LastError)
	return reasonFor(code, msg)
}

// abuseStopCode is the last_error code the api writes when it stopped a
// guest for abuse (DECISIONS I-239).
const abuseStopCode = "abuse_stopped"

// abuseStopReason is the api's sentence for a project the platform
// stopped because a miner was running ("stopped: a cryptocurrency miner
// (xmrig) was running; ..."), or "" for any other project. It is shown on
// a stopped project, where last_error is otherwise not news.
func abuseStopReason(p *Project) string {
	if p.State != "stopped" || p.LastError == nil {
		return ""
	}
	code, msg := splitLastError(*p.LastError)
	if code != abuseStopCode {
		return ""
	}
	return strings.TrimSpace(msg)
}

// oomStopCode is the last_error code the api writes when repose
// stopped a machine because a host of the account's own ran out of
// memory (DECISIONS I-1632).
const oomStopCode = "oom_stopped"

// oomStopReason is the api's sentence for such a machine ("stopped:
// your host mac-mini ran out of memory, so repose stopped api to keep
// the others running. `repose start api` starts it again"; I-1654's
// "..., the machine started last, ..." reads the same way), or ""
// for any other project. It is shown on a stopped project, as
// abuseStopReason is.
func oomStopReason(p *Project) string {
	if p.State != "stopped" || p.LastError == nil {
		return ""
	}
	code, msg := splitLastError(*p.LastError)
	if code != oomStopCode && code != diskStopCode {
		return ""
	}
	return strings.TrimSpace(msg)
}

// diskStopCode is the last_error code the api writes when repose stopped
// a machine that was filling the disk pool of a host of the account's
// own (DECISIONS I-1992). oomStopReason shows it as it shows its own.
const diskStopCode = "disk_stopped"

// diskErrorsCode is the last_error code of a running machine whose host's
// disk pool ran out of space while it ran (I-1992).
const diskErrorsCode = "disk_errors"

// diskErrorsLine is the api's sentence for a running machine whose writes
// failed when its host's disk filled ("your host box's disk filled up
// while api ran, so api's disk may be read-only. `repose restart api`
// checks and repairs it"), or "" for any other project: such a machine
// still reads `running`, and this line says what is wrong with it.
func diskErrorsLine(p *Project) string {
	if p.State != "running" || p.LastError == nil {
		return ""
	}
	code, msg := splitLastError(*p.LastError)
	if code != diskErrorsCode {
		return ""
	}
	return strings.TrimSpace(msg)
}

// notRunningError is what every command that needs a running guest says
// when the project is not running: the true state, why (when known), and
// the command that fixes it. The exit code stays 5 (cli-config.md).
func notRunningError(p *Project) error {
	return exitf(ExitGuestNotRunning, "%s", notRunningMessage(p))
}

func notRunningMessage(p *Project) string {
	s := p.Slug
	switch p.State {
	case "stopped":
		if r := abuseStopReason(p); r != "" {
			return fmt.Sprintf("%s is %s", s, strings.TrimSuffix(r, ".")+".")
		}
		if r := oomStopReason(p); r != "" {
			return fmt.Sprintf("%s is %s", s, strings.TrimSuffix(r, ".")+".")
		}
		return fmt.Sprintf("%s is stopped. `repose start %s` starts it.", s, s)
	case "creating", "building", "starting":
		return fmt.Sprintf("%s is still %s. `repose attach %s` waits for it and attaches.", s, p.State, s)
	case "stopping":
		return fmt.Sprintf("%s is stopping. `repose start %s` waits for the stop and starts it again.", s, s)
	case "restoring":
		return fmt.Sprintf("%s is being restored from a snapshot. `repose status %s` shows when it is done.", s, s)
	case "destroying":
		return fmt.Sprintf("%s is being destroyed. `%s` brings it back once it is gone.", s, restoreHint(s))
	case "destroyed":
		return fmt.Sprintf("%s is %s; its last snapshot is kept for 30 days, and `%s` brings it back.", s, p.State, restoreHint(s))
	case "error":
		reason := projectReason(p)
		if reason == "" {
			reason = "its last operation failed"
		}
		return fmt.Sprintf("%s is in an error state: %s", s, withNext(reason, fmt.Sprintf("`repose start %s` restarts it.", s)))
	default:
		return fmt.Sprintf("%s is %s, not running. Try `repose start %s`.", s, p.State, s)
	}
}

// withNext ends reason with a full stop and adds next, unless the reason
// (a sentence from the api since I-159) already names a command.
// plainLines is a sentence of the api's, "what. Action", as the two lines
// a user reads (I-1724): what happened, then the one thing to do, with
// alt (", or ...") joined to the action, or alone when there is none. A
// line that ends in a command takes no period.
func plainLines(reason, alt string) string {
	what, action, _ := strings.Cut(strings.TrimSuffix(strings.TrimSpace(reason), "."), ". ")
	out := capitalFirst(what) + "."
	switch {
	case action != "" && alt != "" && strings.Contains(action, "repose "):
		// The action is a command already: one command a line.
	case action != "" && alt != "":
		action = strings.TrimSuffix(action, ".") + ", or " + alt
	case alt != "":
		action = alt
	}
	if action == "" {
		return out
	}
	action = capitalFirst(strings.TrimSuffix(action, "."))
	if _, cmd, ok := strings.Cut(action, ": "); !ok || !strings.HasPrefix(cmd, "repose ") {
		action += "."
	}
	return out + "\n" + action
}

func withNext(reason, next string) string {
	s := strings.TrimSuffix(reason, ".") + "."
	if next != "" && !strings.Contains(reason, "`repose ") {
		s += " " + next
	}
	return s
}

// opFailed renders a failed op for verb ("start", "stop", "destroy", …)
// on slug, with the next step that fits the verb. No code and no ids
// (I-1724).
func opFailed(verb, slug string, e OpError, next string) error {
	reason := strings.TrimSuffix(strings.TrimSpace(reasonFor(e.Code, e.Message)), ".")
	// What happened on the first line, the one action on the second, and
	// no code: the user can do nothing with it, and --json and the exit
	// code carry it (owner, 2026-11-27; I-1724 amends I-159).
	what, action, _ := strings.Cut(reason, ". ")
	msg := fmt.Sprintf("Could not %s %s: %s.", verb, slug, what)
	switch {
	case action != "":
		action = capitalFirst(strings.TrimSuffix(action, "."))
		// A line that ends in a command to type ends with the command, so
		// a copy of it takes no period with it.
		if _, cmd, ok := strings.Cut(action, ": "); !ok || !strings.HasPrefix(cmd, "repose ") {
			action += "."
		}
		msg += "\n" + action
	case next != "" && !strings.Contains(strings.ToLower(reason), "try again"):
		msg += "\n" + next
	}
	return exitf(opExitCode(e.Code), "%s", msg)
}

// opExitCode is a failed op's exit code: the one the same refusal from
// the api has, so a script that retries on 8 retries a host that ran out
// of room during the boot too (DECISIONS I-623).
func opExitCode(code string) int {
	switch code {
	case "insufficient_capacity", "capacity":
		return ExitCapacity
	case "payment_required":
		return ExitPaymentRequired
	case "volume_unavailable":
		// The host's pool is down (DECISIONS I-644): not a capacity
		// refusal, which a script would retry in minutes.
		return ExitGeneric
	}
	return ExitGeneric
}

// nextAfterFailedStart is the advice after a start (or the start inside
// `repose run`) failed.
func nextAfterFailedStart(slug, code string) string {
	switch code {
	case "insufficient_capacity", "capacity":
		// The api's sentence names the cause and what works for it
		// (I-771): five producers share this code, and a lever chosen
		// from the code alone is wrong for four of them. I-724's
		// "stopping one frees room" survives as the api's sentence for
		// the one cause it is true of.
		return ""
	case "volume_unavailable":
		// The api's sentence already says when `repose start` works.
		return ""
	case "guest_unresponsive", "boot_failed":
		// hostd kept the console of this boot (DECISIONS I-592).
		return fmt.Sprintf("`repose logs %s --kind console` shows what the machine printed; `repose start %s` tries again.", slug, slug)
	default:
		return fmt.Sprintf("`repose start %s` tries again.", slug)
	}
}

// bootFallbackReason is what a running project's last_error says after
// a start or reboot whose new system did not boot, so that it runs its
// previous one (DECISIONS I-590), or after a switch refused because a nix
// garbage collection inside the machine hid the new system (I-589); ""
// for any other project.
func bootFallbackReason(p *Project) string {
	if p.State != "running" || p.LastError == nil {
		return ""
	}
	code, msg := splitLastError(*p.LastError)
	if code != "boot_failed" && code != "store_path_hidden" {
		return ""
	}
	return strings.TrimSpace(msg)
}
