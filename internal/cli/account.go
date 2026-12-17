//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func newAccountCmd(env func() (*Env, error)) *cobra.Command {
	return &cobra.Command{
		Use:   "account",
		Short: "Show your account, plan, and limits",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			e, err := env()
			if err != nil {
				return err
			}
			return runAccount(cmd.Context(), e)
		},
	}
}

func runAccount(ctx context.Context, e *Env) error {
	if _, ok := e.Client.Tokens.(notLoggedInSource); ok {
		return exitf(ExitNotLoggedIn, "Not logged in.")
	}
	me, err := e.Client.GetMe(ctx)
	if err != nil {
		return err
	}
	b, _ := e.Client.GetBilling(ctx)
	if e.JSON {
		out := map[string]any{"account": me}
		if b != nil {
			out["billing"] = b
		}
		return writeJSONOut(e.Out, out)
	}

	line := me.Handle
	if me.Email != "" {
		line += " (" + me.Email + ")"
	}
	_, _ = fmt.Fprintf(e.Out, "Account: %s\n", line)
	if me.GitHubLogin != "" {
		_, _ = fmt.Fprintf(e.Out, "GitHub:  @%s\n", me.GitHubLogin)
	}
	_, _ = fmt.Fprintf(e.Out, "Server:  %s\n", hostOf(e.Cfg.APIURL))
	_, _ = fmt.Fprintf(e.Out, "Plan:    %s\n", accountPlanLine(me, b, time.Now().UTC()))

	hasActiveFleet := me.Billing.Status == "exempt" ||
		(me.Billing.Plan != nil && *me.Billing.Plan != "" && *me.Billing.Plan != "own") ||
		(me.Billing.Pass != nil && me.Billing.Pass.Active)
	if !hasActiveFleet && me.Billing.CloudTrial != nil && me.Billing.CloudTrial.Eligible {
		ct := me.Billing.CloudTrial
		_, _ = fmt.Fprintf(e.Out, "Trial:   %d GB RAM · %d GB disk · %d GB egress (%d days, no card)\n",
			ct.MemoryGB, ct.DiskGB, ct.EgressGB, ct.Days)
	}
	var limits []string
	if hasActiveFleet {
		if me.Limits.MemoryGB > 0 {
			limits = append(limits, fmt.Sprintf("%d GB RAM", me.Limits.MemoryGB))
		}
		if me.Limits.DiskGB > 0 {
			limits = append(limits, fmt.Sprintf("%d GB disk", me.Limits.DiskGB))
		}
		if me.Limits.EgressGB > 0 {
			limits = append(limits, fmt.Sprintf("%d GB egress", me.Limits.EgressGB))
		}
	}
	if me.Limits.Hosts > 0 {
		if me.Limits.Hosts >= unlimitedHosts {
			limits = append(limits, "unlimited own hosts")
		} else {
			limits = append(limits, fmt.Sprintf("%d own hosts", me.Limits.Hosts))
		}
	}
	if len(limits) > 0 {
		_, _ = fmt.Fprintf(e.Out, "Limits:  %s\n", strings.Join(limits, " · "))
	}
	if b != nil && hasActiveFleet && me.Limits.MemoryGB > 0 {
		_, _ = fmt.Fprintf(e.Out, "Usage:   %d/%d GB RAM running · %.1f/%d GB disk · %.1f/%d GB egress\n",
			b.Usage.RunningGB, me.Limits.MemoryGB,
			derefFloat(b.Usage.DiskHeldGB), me.Limits.DiskGB,
			b.Usage.EgressGB, me.Limits.EgressGB)
	}
	return nil
}

func derefFloat(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

func accountPlanLine(me *Me, b *Billing, now time.Time) string {
	switch {
	case me.Billing.Status == "exempt":
		return "exempt"
	case me.Billing.Status == "suspended":
		return "suspended"
	case me.Billing.Plan != nil && *me.Billing.Plan != "":
		s := planTitle(*me.Billing.Plan)
		if b != nil {
			if c := chargeClause(b); c != "" {
				return s + ", " + c
			}
		}
		if me.Billing.Status != "" && me.Billing.Status != "active" {
			return s + " (" + strings.ReplaceAll(me.Billing.Status, "_", " ") + ")"
		}
		return s
	case me.Billing.Pass != nil && me.Billing.Pass.Active:
		p := me.Billing.Pass
		day := p.EndsAt.UTC().Format("2 January")
		if p.IsCloudTrial() {
			rem := p.EndsAt.UTC().Sub(now)
			if rem > 0 && rem <= 48*time.Hour {
				hours := int(rem.Hours())
				if hours < 1 {
					hours = 1
				}
				return fmt.Sprintf("%s free trial (%dh left, ends %s, no card)", planTitle(p.Plan), hours, day)
			}
			return fmt.Sprintf("%s free trial until %s (no card)", planTitle(p.Plan), day)
		}
		return fmt.Sprintf("%s pass until %s", planTitle(p.Plan), day)
	case me.Billing.Pass != nil && !me.Billing.Pass.Active:
		p := me.Billing.Pass
		day := p.EndsAt.UTC().Format("2 January")
		if p.IsCloudTrial() {
			return fmt.Sprintf("%s free trial ended %s (choose a plan at %s)", planTitle(p.Plan), day, billingURL)
		}
		return fmt.Sprintf("%s pass ended %s (choose a plan at %s)", planTitle(p.Plan), day, billingURL)
	case me.Billing.CloudTrial != nil && me.Billing.CloudTrial.Eligible:
		ct := me.Billing.CloudTrial
		return fmt.Sprintf("no plan (%s %d-day free trial available, no card)", planTitle(ct.Plan), ct.Days)
	case me.Billing.CloudTrial != nil && me.Billing.CloudTrial.Reason == "trial_seats_full":
		if me.Billing.CloudTrial.CardAvailable {
			return "no plan (free trial spots full; card-backed 7-day trial open at " + billingURL + ")"
		}
		return "no plan (fleet full; waitlist at " + billingURL + ")"
	case me.Billing.OwnTrial != nil && me.Billing.OwnTrial.EndsAt != nil && me.Billing.OwnTrial.EndsAt.After(now):
		return "Own hardware trial until " + me.Billing.OwnTrial.EndsAt.UTC().Format("2 January")
	default:
		return "no plan"
	}
}
