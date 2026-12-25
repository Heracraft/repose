//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The first `repose run` of an account with no plan and no host of its
// own asks where the machine should run instead of opening the billing
// page (DECISIONS I-1750, ENG-289): repose's servers on a trial, or a
// Linux machine or Mac mini the user leaves on. It never suggests the laptop
// the command runs on: a closed lid sleeps every machine on it, which is
// the one thing repose is for (DESIGN.md §1).
//
// Whether the account may add a host without a plan is the api's answer,
// /me's limits.hosts, and not a figure here: above 0 the Own hardware trial
// (I-1814) may start or runs and the second choice adds a host with
// nothing to buy; at 0 (an api from before it, or a trial that ended) it
// goes through the Own hardware plan's checkout.

// firstRunAsk asks prompt and returns the answer; eof is true when the
// input ended before any answer. Tests replace it.
var firstRunAsk = func(ctx context.Context, e *Env, prompt string) (answer string, eof bool, err error) {
	return readAnswer(ctx, os.Stdin, os.Stderr, prompt)
}

// hostPoll is how often the wait for a first host reads the account. The
// wait has no end of its own: it lasts while the person keeps the
// terminal open, and Ctrl-C ends it, because a Linux machine's install takes
// as long as its download and its owner's walk to it.
var hostPoll = 3 * time.Second

// cliInstallLine is the one step that puts the CLI on a computer, as the
// docs' install page gives it.
const cliInstallLine = "curl -fsSL https://repose.run/install.sh | sh"

// thisIsLaptop is whether this computer has a built-in battery: a laptop,
// whose machines sleep when its lid closes. On a Mac pmset lists the
// battery (Apple silicon MacBooks report `Mac14,2` and the like as their
// model, so the model name does not tell); on Linux the kernel lists it
// under /sys/class/power_supply. Tests replace it.
var thisIsLaptop = func() bool {
	switch goos() {
	case "darwin":
		out, err := exec.Command("pmset", "-g", "batt").Output()
		return err == nil && strings.Contains(string(out), "InternalBattery")
	case "linux":
		types, _ := filepath.Glob("/sys/class/power_supply/*/type")
		for _, t := range types {
			if b, err := os.ReadFile(t); err == nil && strings.TrimSpace(string(b)) == "Battery" {
				return true
			}
		}
	}
	return false
}

// thisComputerLine is the line that offers this computer as the host, or
// "": only where it can be a host (a Mac with Apple silicon, a Linux
// x86_64 box), and on a laptop with what its lid does.
func thisComputerLine() string {
	switch {
	case onAppleSilicon() && thisIsLaptop():
		return "To use this MacBook instead, run repose host add here; closing its lid puts its machines to sleep."
	case onLinuxX86() && thisIsLaptop():
		return "To use this laptop instead, run repose host add here; closing its lid puts its machines to sleep."
	case onAppleSilicon() || onLinuxX86():
		return "To use this computer instead, run repose host add here."
	}
	return ""
}

// firstRun is what an account with no plan and no host knows about its
// two ways in: the cloud plans' trial, and what a host of its own costs.
type firstRun struct {
	// hostsNow is /me's limits.hosts on an account with no plan: more
	// than 0 is an account that may add a host without paying now, in
	// or before its Own hardware trial (I-1814).
	hostsNow int
	// trialDays is the Own hardware trial's length while the account may
	// still start it (/me's billing.own_trial with no ends_at), else 0.
	trialDays int
	// cloudOpen is whether a hosted plan has a seat for this user now
	// (plans[].available); cloudTrialDays is that plan's trial, 0 when
	// the api did not say.
	cloudOpen      bool
	cloudTrialDays int
	// cloudCardless is true when the account qualifies for an instant
	// cardless Cloud Solo trial (DECISIONS I-2361).
	cloudCardless      bool
	cloudTrialReason   string
	cloudCardAvailable bool
	// ownCents and ownTrialDays are the Own hardware plan's price and
	// Polar trial (0 since I-1814; an older api's 7); ownCents 0 when the
	// deployment does not sell it.
	ownCents     int64
	ownTrialDays int
}

// liveHosts is the hosts an account still has: a removed or lost host is
// not one (the api's placement does not count them either).
func liveHosts(hosts []Host) int {
	n := 0
	for _, h := range hosts {
		if h.State != "retired" && h.State != "lost" {
			n++
		}
	}
	return n
}

// firstRunOf reads the account for the question. ok is false when this is
// not a first run (a plan, a host already, an exempt account), when the
// account could not be read, or when there is no second way in (no trial
// to start, and a deployment that does not sell Own hardware), and the
// caller goes on as before.
func firstRunOf(ctx context.Context, e *Env) (firstRun, bool) {
	me, err := e.Client.GetMe(ctx)
	if err != nil || hasPlan(me) {
		return firstRun{}, false
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil || liveHosts(hosts) > 0 {
		return firstRun{}, false
	}
	f := firstRun{hostsNow: me.Limits.Hosts}
	if t := me.Billing.OwnTrial; t != nil && t.EndsAt == nil && me.Limits.Hosts > 0 {
		f.trialDays = t.Days
	}
	if ct := me.Billing.CloudTrial; ct != nil {
		f.cloudTrialReason = ct.Reason
		f.cloudCardAvailable = ct.CardAvailable
		if ct.Eligible {
			f.cloudCardless = true
			f.cloudOpen = true
			f.cloudTrialDays = ct.Days
		}
	}
	if b, err := e.Client.GetBilling(ctx); err == nil {
		for _, p := range b.Plans {
			switch {
			case p.ID == "own":
				f.ownCents, f.ownTrialDays = p.PriceCents, p.TrialDays
			case p.Available && !f.cloudOpen:
				f.cloudOpen, f.cloudTrialDays = true, p.TrialDays
			}
		}
	}
	if f.hostsNow == 0 && f.ownCents == 0 && !f.cloudCardless {
		return firstRun{}, false
	}
	return f, true
}

// cloudTerms is the first choice's terms: the trial while a seat is free,
// and the waitlist while none is.
func (f firstRun) cloudTerms() string {
	switch {
	case f.cloudCardless && f.cloudTrialDays > 0:
		return fmt.Sprintf("%d-day free trial (no card); runs while your laptop is closed", f.cloudTrialDays)
	case f.cloudCardless:
		return "free trial (no card); runs while your laptop is closed"
	case f.cloudTrialReason == "trial_seats_full" && f.cloudCardAvailable:
		return "free spots full; card-backed 7-day trial open at " + billingURL
	case !f.cloudOpen:
		return "full now; the billing page has the waitlist"
	case f.cloudTrialDays > 0:
		return fmt.Sprintf("%d-day free trial; runs while your laptop is closed", f.cloudTrialDays)
	}
	return "free trial; runs while your laptop is closed"
}

// ownTerms is what a host of your own costs, as the second choice says it.
func (f firstRun) ownTerms() string {
	switch {
	case f.trialDays > 0 && f.ownCents > 0:
		return fmt.Sprintf("%d days free, then %s/month", f.trialDays, dollars(f.ownCents))
	case f.trialDays > 0:
		return fmt.Sprintf("%d days free", f.trialDays)
	case f.hostsNow > 0:
		// The trial runs already (its hosts were all removed).
		return "in your free trial"
	case f.ownTrialDays > 0:
		return fmt.Sprintf("%s/month after a %d-day trial", dollars(f.ownCents), f.ownTrialDays)
	}
	return dollars(f.ownCents) + "/month"
}

// question is the question and its two choices; the prompt is asked
// after it, and again after an answer that is neither.
func (f firstRun) question(slug string) string {
	return "Where should " + slug + " run?\n" +
		"  1. Repose cloud: " + f.cloudTerms() + "\n" +
		"  2. Your own hardware: " + f.ownTerms() + "\n" +
		"     on a Linux machine or Mac mini you leave on\n"
}

const firstRunPrompt = "Choose 1 or 2: "

// refusal is the run's exit 7 when nobody can answer the question: two
// plain lines naming both ways in (I-1724's shape), short enough for the
// docs' code column.
func (f firstRun) refusal(slug string) error {
	second := "Choose Repose cloud or Own hardware at " + billingURL + "."
	if f.hostsNow > 0 {
		// A host of the account's own needs nothing bought first (the
		// trial, I-1814). At most 70 columns, as the docs quote it.
		second = "Cloud at " + billingURL + ", or run repose host add"
		if f.trialDays > 0 {
			// The host path's terms, as the question says them (cr-free
			// P3-8).
			second = fmt.Sprintf("Cloud at %s, or %d days free: repose host add", billingURL, f.trialDays)
		}
	}
	return exitf(ExitPaymentRequired, "Could not start %s: no cloud plan and no host of your own.\n%s", slug, second)
}

// unlimitedHosts is billing.UnlimitedHosts, the finite figure /me sends
// for "any number".
const unlimitedHosts = 2147483647

// firstRunPlace is the question and what the answer starts. On a first
// run it ends in one of two ways: true, the create should be sent again
// (a cloud plan was bought, or a host joined), or an error, the exit 7
// that names both ways in. false, nil is not a first run, and the caller
// goes on as before (waitForPlan).
func firstRunPlace(ctx context.Context, e *Env, slug string, pr *progress) (bool, error) {
	f, ok := firstRunOf(ctx, e)
	if !ok {
		return false, nil
	}
	if !planWaitable(e) {
		return false, f.refusal(slug)
	}
	if pr != nil {
		pr.Fail()
	}
	_, _ = fmt.Fprint(e.ErrOut, f.question(slug))
	for {
		answer, eof, err := firstRunAsk(ctx, e, firstRunPrompt)
		if err != nil {
			return false, err
		}
		if eof {
			return false, f.refusal(slug)
		}
		switch strings.TrimSpace(answer) {
		case "1":
			if f.cloudCardless {
				if p, err := e.Client.ActivateCloudTrial(ctx); err == nil && p != nil {
					_, _ = fmt.Fprintf(e.ErrOut, "Started your %d-day %s free trial (until %s, no card).\n",
						f.cloudTrialDays, planTitle(p.Plan), p.EndsAt.UTC().Format("2 January"))
					return true, nil
				}
			}
			ok, err := waitForPlan(ctx, e, pr)
			if err != nil {
				return false, err
			}
			if !ok {
				return false, f.refusal(slug)
			}
			if !ownPlanOnly(ctx, e) {
				return true, nil
			}
			// Own hardware bought from the cloud's choice: it runs
			// nothing on repose's servers, so the run goes on as the
			// second choice does (the api refuses the create with "no
			// host of your own yet" until a host joins).
			f.hostsNow = 1
			return waitForFirstHost(ctx, e, f, true, pr)
		case "2":
			return waitForFirstHost(ctx, e, f, false, pr)
		case "":
			// Enter alone: ask again.
		default:
			_, _ = fmt.Fprintln(e.ErrOut, "Type 1 or 2.")
		}
	}
}

// ownPlanOnly is whether the account's plan is Own hardware, which sells
// no memory on repose's servers.
func ownPlanOnly(ctx context.Context, e *Env) bool {
	me, err := e.Client.GetMe(ctx)
	return err == nil && me.Billing.Plan != nil && *me.Billing.Plan == "own"
}

// waitForFirstHost is the second choice: the step to take on the Linux
// box or Mac mini, and a wait until a host of the account's appears, so
// the run goes on there (I-1700 waits from then on for it to finish
// installing). With the Own hardware trial to start or running there is
// nothing to buy first; without it (an api from before I-1814, or a trial
// that ended) the step starts at the Own hardware checkout, which the
// billing page opens for. The wait reads the plan
// too: a cloud plan bought on that page instead runs the machine there
// at once. planned is true when Own hardware is already the account's.
func waitForFirstHost(ctx context.Context, e *Env, f firstRun, planned bool, pr *progress) (bool, error) {
	step := "install repose (" + cliInstallLine + "), then run repose host add."
	switch {
	case planned:
		_, _ = fmt.Fprintln(e.ErrOut, "Own hardware runs machines on a host of your own. On your Linux machine or Mac mini, "+step)
	case f.hostsNow == 0:
		opts := loginOptsFromEnv(false, false)
		if browserAvailable(opts.NoBrowser, opts.GuestEnv, opts.Display, opts.GOOS) {
			_ = openForPlan(billingURL)
		}
		_, _ = fmt.Fprintf(e.ErrOut, "Choose Own hardware at %s. Then, on your Linux machine or Mac mini, %s\n", billingURL, step)
	default:
		_, _ = fmt.Fprintln(e.ErrOut, "On your Linux machine or Mac mini, "+step)
	}
	if l := thisComputerLine(); l != "" {
		_, _ = fmt.Fprintln(e.ErrOut, l)
	}
	const waiting = "Waiting for a host to join your account"
	if pr == nil {
		_, _ = fmt.Fprintln(e.ErrOut, waiting+"...")
	} else {
		pr.Phase(waiting, "")
		defer pr.End()
	}
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(hostPoll):
		}
		hosts, err := e.Client.ListHosts(ctx)
		if err != nil {
			if transientAPIError(err) {
				continue
			}
			return false, err
		}
		if liveHosts(hosts) > 0 {
			return true, nil
		}
		if planned {
			continue
		}
		me, err := e.Client.GetMe(ctx)
		if err != nil {
			if transientAPIError(err) {
				continue
			}
			return false, err
		}
		if hasPlan(me) {
			if me.Billing.Plan == nil || *me.Billing.Plan != "own" {
				// A cloud plan, bought on the page this opened: the
				// machine runs there now.
				return true, nil
			}
			planned = true
		}
	}
}
