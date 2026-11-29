package cli

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// The first `repose run` of an account with no plan and no host of its
// own asks where the machine should run instead of opening the billing
// page (DECISIONS I-1750, ENG-289): repose's servers on a trial, or a
// Linux box or Mac mini the user leaves on. It never suggests the laptop
// the command runs on: a closed lid sleeps every machine on it, which is
// the one thing repose is for (DESIGN.md §1).
//
// Whether the account may add a host without a plan is the api's answer,
// /me's limits.hosts, and not a figure here: until the Free plan ships
// (ENG-283) it is 0 and the second choice goes through the Own hardware
// plan's checkout; once it ships the same code offers the host for free.

// firstRunAsk asks the question and returns the answer, "" for no answer
// (EOF); tests replace it.
var firstRunAsk = func(ctx context.Context, e *Env, prompt string) (string, error) {
	return askLine(ctx, prompt)
}

// hostPoll is how often the wait for a first host reads the account;
// hostWaitMax is how long it waits. A Linux box's install takes minutes,
// a download included, so the wait is longer than the plan's.
var (
	hostPoll    = 3 * time.Second
	hostWaitMax = 60 * time.Minute
)

// macIsLaptop is whether this computer is a Mac with a built-in battery:
// a MacBook, whose machines sleep when its lid closes. Apple silicon
// MacBooks report `Mac14,2` and the like as their model, so the battery
// is what tells. Tests replace it.
var macIsLaptop = func() bool {
	if goos() != "darwin" {
		return false
	}
	out, err := exec.Command("pmset", "-g", "batt").Output()
	return err == nil && strings.Contains(string(out), "InternalBattery")
}

// firstRun is what an account with no plan and no host knows about its
// two ways in: the cloud plans' trial, and what a host of its own costs.
type firstRun struct {
	// freeHosts is /me's limits.hosts on an account with no plan: more
	// than 0 is the Free plan (ENG-283).
	freeHosts int
	// cloudTrialDays is the hosted plans' trial; 0 when the api did not
	// say.
	cloudTrialDays int
	// ownCents and ownTrialDays are the Own hardware plan's price and
	// trial; ownCents 0 when the deployment does not sell it.
	ownCents     int64
	ownTrialDays int
}

// firstRunOf reads the account for the question. ok is false when this is
// not a first run (a plan, a host already, an exempt account), when the
// account could not be read, or when there is no second way in (no Free
// plan, and a deployment that does not sell Own hardware), and the
// caller goes on as before.
func firstRunOf(ctx context.Context, e *Env) (firstRun, bool) {
	me, err := e.Client.GetMe(ctx)
	if err != nil || hasPlan(me) {
		return firstRun{}, false
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil || len(hosts) > 0 {
		return firstRun{}, false
	}
	f := firstRun{freeHosts: me.Limits.Hosts}
	if b, err := e.Client.GetBilling(ctx); err == nil {
		for _, p := range b.Plans {
			switch {
			case p.ID == "own":
				f.ownCents, f.ownTrialDays = p.PriceCents, p.TrialDays
			case f.cloudTrialDays == 0:
				f.cloudTrialDays = p.TrialDays
			}
		}
	}
	if f.freeHosts == 0 && f.ownCents == 0 {
		return firstRun{}, false
	}
	return f, true
}

func (f firstRun) cloudTrial() string {
	if f.cloudTrialDays > 0 {
		return fmt.Sprintf("%d-day free trial", f.cloudTrialDays)
	}
	return "free trial"
}

// ownTerms is what a host of your own costs, as the second choice says it.
func (f firstRun) ownTerms() string {
	switch {
	case f.freeHosts == 1:
		return "free for 1 host"
	case f.freeHosts > 1 && f.freeHosts < unlimitedHosts:
		return fmt.Sprintf("free for %d hosts", f.freeHosts)
	case f.freeHosts > 1:
		return "free"
	case f.ownTrialDays > 0:
		return fmt.Sprintf("%s/month after a %d-day trial", dollars(f.ownCents), f.ownTrialDays)
	}
	return dollars(f.ownCents) + "/month"
}

// question is the prompt, numbered choices and all.
func (f firstRun) question(slug string) string {
	return "Where should " + slug + " run?\n" +
		"  1. Repose cloud — " + f.cloudTrial() + "; keeps running when your laptop closes\n" +
		"  2. Your own hardware — " + f.ownTerms() + " (a Linux box or Mac mini you leave on)\n" +
		"Choose 1 or 2: "
}

// refusal is the run's exit 7 when nobody can answer the question: two
// plain lines naming both ways in (I-1724's shape).
func (f firstRun) refusal(slug string) error {
	cloud := "a cloud trial"
	if f.cloudTrialDays > 0 {
		cloud = fmt.Sprintf("a %d-day cloud trial", f.cloudTrialDays)
	}
	second := "Start " + cloud + " at " + billingURL + ", or add a Linux box or Mac mini for free: repose host add"
	if f.freeHosts == 0 {
		second = "Start " + cloud + " at " + billingURL + ", or choose Own hardware (" + dollars(f.ownCents) + "/month) there for a Linux box or Mac mini, then run repose host add on it."
	}
	return exitf(ExitPaymentRequired, "Could not start %s: this account has no cloud plan and no host of your own.\n%s", slug, second)
}

// unlimitedHosts is billing.UnlimitedHosts, the finite figure /me sends
// for "any number".
const unlimitedHosts = 2147483647

// firstRunPlace is the question and what the answer starts. On a first
// run it ends in one of two ways: true, the create should be sent again
// (a plan was bought, or a host joined), or an error, the exit 7 that
// names both ways in. false, nil is not a first run, and the caller goes
// on as before (waitForPlan).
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
	for {
		answer, err := firstRunAsk(ctx, e, f.question(slug))
		if err != nil {
			return false, err
		}
		switch strings.TrimSpace(answer) {
		case "1":
			ok, err := waitForPlan(ctx, e, pr)
			if err != nil {
				return false, err
			}
			if !ok {
				return false, f.refusal(slug)
			}
			return true, nil
		case "2":
			return waitForFirstHost(ctx, e, f, slug, pr)
		case "":
			// EOF, or Enter alone: nobody chose.
			return false, f.refusal(slug)
		}
	}
}

// waitForFirstHost is the second choice: the step to take on the Linux
// box or Mac mini, and a wait until a host of the account's appears, so
// the run goes on there (I-1700 waits from then on for it to finish
// installing). Without the Free plan the step starts at the Own hardware
// checkout, which the billing page opens for.
func waitForFirstHost(ctx context.Context, e *Env, f firstRun, slug string, pr *progress) (bool, error) {
	if f.freeHosts == 0 {
		opts := loginOptsFromEnv(false, false)
		if browserAvailable(opts.NoBrowser, opts.GuestEnv, opts.Display, opts.GOOS) {
			_ = openForPlan(billingURL)
		}
		_, _ = fmt.Fprintf(e.ErrOut, "Choose Own hardware at %s, then run repose host add on your Linux box or Mac mini.\n", billingURL)
	} else {
		_, _ = fmt.Fprintln(e.ErrOut, "Run repose host add on your Linux box or Mac mini.")
	}
	switch {
	case macIsLaptop():
		_, _ = fmt.Fprintln(e.ErrOut, "To use this MacBook instead, run repose host add here; closing its lid puts its machines to sleep.")
	case onAppleSilicon() || onLinuxX86():
		_, _ = fmt.Fprintln(e.ErrOut, "To use this computer instead, run repose host add here.")
	}
	const waiting = "Waiting for your host to finish installing"
	if pr == nil {
		_, _ = fmt.Fprintln(e.ErrOut, waiting+"...")
	} else {
		pr.Phase(waiting, "")
		defer pr.End()
	}
	deadline := time.Now().Add(hostWaitMax)
	for time.Now().Before(deadline) {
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
		if len(hosts) > 0 {
			return true, nil
		}
	}
	return false, exitf(ExitPaymentRequired, "No host joined your account in time for %s. Run repose run again once one has.", slug)
}
