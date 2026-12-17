//go:build !desktopd

package cli

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// A start or create the plan's memory refuses (payment_required,
// plan_limit) asks on a terminal to stop the machines in the way, then
// starts, in one command (DECISIONS I-637). On Solo every second large
// machine hits it, and the refusal named `repose stop api`, after which
// the run was typed again. The question is stop's own, with stop's
// busy-agent clause, and a yes runs stop's path and prints the stop
// lines. Without a terminal, or with --json, the refusal exits 7 as
// before.

// planStopAsk asks prompt and says whether it could ask at all; tests
// replace it.
var planStopAsk = func(ctx context.Context, e *Env, prompt string) (asked, yes bool, err error) {
	if !planWaitable(e) {
		return false, false, nil
	}
	yes, err = askYesNo(ctx, prompt, false, "stopping")
	return true, yes, err
}

// planLimitSlugs is the gate's plan_limit refusal's machines using the
// memory; nil for any other error, or a refusal no stop lifts (a class
// bigger than the plan).
func planLimitSlugs(err error) []string {
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "payment_required" {
		return nil
	}
	if r, _ := ae.Detail["reason"].(string); r != "plan_limit" {
		return nil
	}
	ps, _ := ae.Detail["projects"].([]any)
	var slugs []string
	for _, p := range ps {
		if s, _ := p.(string); s != "" {
			slugs = append(slugs, s)
		}
	}
	return slugs
}

// planLimitHolder is one machine returned in detail.holders of a
// plan_limit refusal (DECISIONS I-2581).
type planLimitHolder struct {
	ID        string
	Slug      string
	Class     string
	MemoryGB  int
	State     string
	CanFreeze bool
}

func planLimitHolders(err error) []planLimitHolder {
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != "payment_required" {
		return nil
	}
	if r, _ := ae.Detail["reason"].(string); r != "plan_limit" {
		return nil
	}
	raw, _ := ae.Detail["holders"].([]any)
	var out []planLimitHolder
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		h := planLimitHolder{}
		h.ID, _ = m["id"].(string)
		h.Slug, _ = m["slug"].(string)
		h.Class, _ = m["class"].(string)
		h.State, _ = m["state"].(string)
		h.CanFreeze, _ = m["can_freeze"].(bool)
		if gb, ok := m["memory_gb"].(float64); ok {
			h.MemoryGB = int(gb)
		}
		if h.Slug != "" {
			out = append(out, h)
		}
	}
	return out
}

// machinesToStop picks, among the running projects holding plan memory,
// the fewest whose memory makes room for one machine of class, preferring
// those with no agent working or waiting, then unused ones, then the
// biggest. The guest running the CLI (selfID/selfSlug) still counts toward
// used memory but is never selected to stop or freeze (DECISIONS I-2583).
// Frozen machines and owned-host machines hold no plan memory and are
// skipped (DECISIONS I-1934, I-2581). nil when freeing all eligible machines
// would not make room, or the plan is unknown.
func machinesToStop(me *Me, projects []Project, except, class, selfID, selfSlug string) []*Project {
	if me == nil || me.Limits.MemoryGB <= 0 {
		return nil
	}
	need := classSpecs[class].MemGB
	if need == 0 {
		need = classSpecs["large"].MemGB
	}
	used := 0
	var cands []*Project
	for i := range projects {
		p := &projects[i]
		if p.ID == except || p.Slug == except || !memoryStates[p.State] {
			continue
		}
		if frozenTier(p) || p.Freezing || p.HostName != "" {
			continue
		}
		used += classSpecs[p.Class].MemGB
		if isSelfGuest(selfID, selfSlug, p) {
			continue
		}
		cands = append(cands, p)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		bi, bj := len(busyAgentList(cands[i])), len(busyAgentList(cands[j]))
		if (bi == 0) != (bj == 0) {
			return bi == 0
		}
		ui, uj := cands[i].Idle != nil, cands[j].Idle != nil
		if ui != uj {
			return ui
		}
		return classSpecs[cands[i].Class].MemGB > classSpecs[cands[j].Class].MemGB
	})
	var out []*Project
	for _, p := range cands {
		if used+need <= me.Limits.MemoryGB {
			break
		}
		used -= classSpecs[p.Class].MemGB
		out = append(out, p)
	}
	if used+need > me.Limits.MemoryGB {
		return nil
	}
	return out
}

// swapPlanResult describes what swapOrStopToFit decided after a
// plan_limit refusal: either SwapFreezeIDs (pass to Start/Wake/Create so
// the API freezes them atomically before opening target), or Stopped
// (legacy stop fallback already ran for non-freezable machines).
type swapPlanResult struct {
	SwapFreezeIDs   []string
	SwapFreezeSlugs []string
	Stopped         bool
}

// swapOrStopToFit answers a plan_limit refusal of target on a terminal
// (DECISIONS I-637, I-2581). When every selected machine supports freeze
// (detail.holders reports can_freeze=true), it offers "Freeze <slug> &
// open <target>? [y/N]" so tmux, dev servers, and in-memory state survive.
// When any selected machine cannot be frozen (or the API predates
// holders), it falls back to stopping them.
func swapOrStopToFit(ctx context.Context, e *Env, err error, target, class string, pr *progress) (swapPlanResult, error) {
	slugs := planLimitSlugs(err)
	if len(slugs) == 0 || !planWaitable(e) {
		return swapPlanResult{}, nil
	}
	selfID, selfSlug := e.selfGuestIdentity()
	var chosen []*Project
	me, merr := e.Client.GetMe(ctx)
	all, lerr := e.Client.ListProjects(ctx)
	canFitWithoutSelf := true
	if merr == nil && lerr == nil {
		chosen = machinesToStop(me, all, target, class, selfID, selfSlug)
		if len(chosen) == 0 && (selfID != "" || selfSlug != "") && me != nil && me.Limits.MemoryGB > 0 {
			// If non-self machines cannot free enough memory, do not fall back
			// to gate slugs (which would include self or stop/freeze machines
			// without making room).
			if len(machinesToStop(me, all, target, class, "", "")) > 0 {
				canFitWithoutSelf = false
			}
		}
	}
	if len(chosen) == 0 && lerr == nil && canFitWithoutSelf {
		// The CLI's count disagrees with the gate's: use what the gate
		// named, never self.
		for _, s := range slugs {
			for i := range all {
				if all[i].Slug == s && !isSelfGuest(selfID, selfSlug, &all[i]) {
					chosen = append(chosen, &all[i])
				}
			}
		}
	}
	if len(chosen) == 0 {
		return swapPlanResult{}, nil
	}
	holders := planLimitHolders(err)
	canFreezeBySlug := make(map[string]bool, len(holders))
	for _, h := range holders {
		canFreezeBySlug[h.Slug] = h.CanFreeze
	}
	allFreezable := len(holders) > 0
	for _, p := range chosen {
		if !canFreezeBySlug[p.Slug] {
			allFreezable = false
			break
		}
	}
	if allFreezable {
		prompt := fmt.Sprintf("Freeze %s & open %s? [y/N] ", joinNames(slugsOf(chosen)), target)
		if pr != nil {
			pr.Fail()
		}
		asked, yes, aerr := planStopAsk(ctx, e, prompt)
		switch {
		case !asked:
			return swapPlanResult{}, nil
		case aerr != nil:
			return swapPlanResult{}, aerr
		case !yes:
			var ae *APIError
			errors.As(err, &ae)
			return swapPlanResult{}, exitf(ExitPaymentRequired, "%s", paymentRequiredMessage(ae))
		}
		ids := make([]string, 0, len(chosen))
		for _, p := range chosen {
			ids = append(ids, p.ID)
		}
		return swapPlanResult{SwapFreezeIDs: ids, SwapFreezeSlugs: slugsOf(chosen)}, nil
	}
	var b strings.Builder
	agents := 0
	for _, p := range chosen {
		if names := busyAgentList(p); len(names) > 0 {
			agents += len(names)
			fmt.Fprintf(&b, "%s has %s. ", p.Slug, joinNames(names))
		}
	}
	if agents == 1 {
		b.WriteString("Stopping ends it. ")
	} else if agents > 1 {
		b.WriteString("Stopping ends them. ")
	}
	fmt.Fprintf(&b, "Stop %s to start %s? [y/N] ", joinNames(slugsOf(chosen)), target)
	if pr != nil {
		pr.Fail()
	}
	asked, yes, aerr := planStopAsk(ctx, e, b.String())
	switch {
	case !asked:
		return swapPlanResult{}, nil
	case aerr != nil:
		return swapPlanResult{}, aerr
	case !yes:
		var ae *APIError
		errors.As(err, &ae)
		return swapPlanResult{}, exitf(ExitPaymentRequired, "%s", paymentRequiredMessage(ae))
	}
	if err := StopProjectsCmd(ctx, e, StopOptions{Projects: slugsOf(chosen), Snapshot: true, Yes: true, Wait: true, asked: true}); err != nil {
		return swapPlanResult{}, err
	}
	return swapPlanResult{Stopped: true}, nil
}
