package billing_test

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/billing"
)

// TestPlansMatchPricingDoc parses the plan table in docs/PRICING.md and
// fails when plans.go disagrees with it (PRICING.md "Changing prices":
// the numbers live in two places and nowhere else).
func TestPlansMatchPricingDoc(t *testing.T) {
	b, err := os.ReadFile("../../docs/PRICING.md")
	if err != nil {
		t.Fatal(err)
	}
	// | Solo | $29 a month | 8 GB: ... | 100 GB | 250 GB | 1 |
	row := regexp.MustCompile(`(?m)^\| (Solo|Plus|Pro) \| \$(\d+) a month \| (\d+) GB[^|]*\| (\d+) GB \| (\d+) GB \| (\d+) \|`)
	found := map[string]bool{}
	for _, m := range row.FindAllStringSubmatch(string(b), -1) {
		plan, ok := billing.PlanByID(strings.ToLower(m[1]))
		if !ok {
			t.Fatalf("PRICING.md names plan %q, plans.go has no such plan", m[1])
		}
		found[plan.ID] = true
		n := func(s string) int { v, _ := strconv.Atoi(s); return v }
		if plan.PriceCents != int64(n(m[2]))*100 || plan.MemoryGB != n(m[3]) || plan.DiskGB != n(m[4]) || plan.EgressGB != n(m[5]) || plan.Seats != n(m[6]) {
			t.Errorf("%s: PRICING.md says $%s, %s GB, %s GB disk, %s GB egress, %s seats; plans.go has %+v", plan.Name, m[2], m[3], m[4], m[5], m[6], plan)
		}
	}
	for _, p := range billing.HostedPlans() {
		if !found[p.ID] {
			t.Errorf("PRICING.md's table has no row for %s", p.Name)
		}
	}
	doc := string(b)
	// The Own hardware plan is not a row of that table: it sells no
	// memory, disk, egress or seat, so every column of it would be a
	// dash. Its own section carries the two figures it has (I-1364).
	own, hasOwn := billing.OwnPlan()
	if !hasOwn {
		t.Fatal("plans.go has no own-hardware plan")
	}
	if found[own.ID] {
		t.Errorf("PRICING.md's hosted plan table has a row for %s", own.Name)
	}
	if m := regexp.MustCompile(`\*\*Own hardware is \$(\d+) a month for (any number of) hosts\.\*\*`).FindStringSubmatch(doc); m == nil {
		t.Errorf("PRICING.md no longer states the Own hardware price and host count in one sentence")
	} else {
		if n, _ := strconv.Atoi(m[1]); int64(n)*100 != own.PriceCents {
			t.Errorf("PRICING.md's Own hardware price $%s; plans.go has %d cents", m[1], own.PriceCents)
		}
		if own.Hosts != billing.UnlimitedHosts {
			t.Errorf("PRICING.md says any number of hosts; plans.go has %d", own.Hosts)
		}
	}
	if own.MemoryGB != 0 || own.DiskGB != 0 || own.EgressGB != 0 || own.Seats != 0 || own.BurstCoreHours != 0 || own.HasIntro() {
		t.Errorf("the own-hardware plan sells none of repose's compute and has no founding price: %+v", own)
	}
	// No Polar trial on Own hardware since I-1814: its trial is repose's,
	// OwnTrialDays with no card, stated in PRICING.md in one sentence.
	if own.TrialDays != 0 {
		t.Errorf("Own hardware's Polar trial is %d days; it has none (I-1814)", own.TrialDays)
	}
	if m := regexp.MustCompile(`\*\*Own hardware starts with a (\d+)-day trial, with no card\.\*\*`).FindStringSubmatch(doc); m == nil {
		t.Errorf("PRICING.md no longer states the Own hardware trial in one sentence")
	} else if n, _ := strconv.Atoi(m[1]); n != billing.OwnTrialDays {
		t.Errorf("PRICING.md's Own hardware trial is %s days; plans.go has %d", m[1], billing.OwnTrialDays)
	}
	if own.EgressMetered() || own.EgressHardStopBytes() != 0 || !own.AllowsXL() {
		t.Errorf("the own-hardware plan meters no egress, stops at nothing and allows every class: %+v", own)
	}
	if gb, cents := billing.OverageCents(own, 900<<30); gb != 0 || cents != 0 {
		t.Errorf("900 GB on the own-hardware plan: %d GB %d cents, want nothing", gb, cents)
	}
	for _, want := range []string{"$0.02 a GB", fmt.Sprintf("%d projects per account", billing.ProjectCap), "four times the", "Seven days free", "$276 a year", "$528 a year", "$1,044 a year"} {
		if !strings.Contains(doc, want) {
			t.Errorf("PRICING.md no longer says %q", want)
		}
	}
	if billing.OveragePerGBCents != 2 || billing.EgressHardStopMultiplier != 4 || billing.ProjectCap != 100 || billing.Solo.TrialDays != 7 {
		t.Errorf("plans.go constants drifted from PRICING.md")
	}
	if billing.Solo.AnnualPriceCents != 27600 || billing.Plus.AnnualPriceCents != 52800 || billing.Pro.AnnualPriceCents != 104400 || billing.Own.AnnualPriceCents != 0 {
		t.Errorf("annual prices drifted: solo=%d plus=%d pro=%d own=%d", billing.Solo.AnnualPriceCents, billing.Plus.AnnualPriceCents, billing.Pro.AnnualPriceCents, billing.Own.AnnualPriceCents)
	}
	// Launch pricing drops Solo's founding-30 intro discount cleanly (DECISIONS I-2359).
	if billing.Solo.HasIntro() || billing.Plus.HasIntro() || billing.Pro.HasIntro() || billing.Own.HasIntro() {
		t.Errorf("launch pricing has no introductory discount")
	}
	if _, ok := billing.IntroPlan(); ok {
		t.Errorf("IntroPlan() returned ok; launch pricing has no intro offer")
	}
	if billing.PriceVersion != "plan-v1" {
		t.Errorf("PriceVersion %q", billing.PriceVersion)
	}
}

func TestOverageAndClassMemory(t *testing.T) {
	gb := int64(1) << 30
	for _, c := range []struct {
		plan  billing.Plan
		bytes int64
		gb    int64
		cents int64
	}{
		{billing.Solo, 20 * gb, 0, 0},
		{billing.Solo, 1000 * gb, 0, 0},
		{billing.Solo, 1000*gb + 1, 1, 2},
		{billing.Solo, 1050 * gb, 50, 100},
		{billing.Plus, 2000 * gb, 0, 0},
		{billing.Plus, 2100*gb + gb/2, 101, 202},
		{billing.Pro, 4000 * gb, 0, 0},
		{billing.Pro, 4200 * gb, 200, 400},
	} {
		g, cents := billing.OverageCents(c.plan, c.bytes)
		if g != c.gb || cents != c.cents {
			t.Errorf("%s %d bytes: %d GB %d cents, want %d GB %d cents", c.plan.ID, c.bytes, g, cents, c.gb, c.cents)
		}
	}
	if billing.ClassMemoryGB("tiny") != 2 || billing.ClassMemoryGB("small") != 4 || billing.ClassMemoryGB("large") != 8 || billing.ClassMemoryGB("xl") != 16 {
		t.Error("class memory drifted from docs/interfaces/README.md")
	}
	if !billing.Pro.AllowsXL() || !billing.Plus.AllowsXL() || billing.Solo.AllowsXL() {
		t.Error("xl needs 16 GB: Plus and Pro")
	}
	if billing.SmallestFor("xl") != billing.Plus || billing.SmallestFor("large") != billing.Solo {
		t.Error("SmallestFor: xl names Plus, large Solo")
	}
	if billing.Solo.EgressHardStopBytes() != 4000*gb || billing.Plus.EgressHardStopBytes() != 8000*gb || billing.Pro.EgressHardStopBytes() != 16000*gb {
		t.Error("the hard stop is 4 TB on Solo, 8 TB on Plus, 16 TB on Pro")
	}
	r := billing.Price(billing.Inputs{Class: "large", RunningSeconds: 7200, GBAlloc: 40, EgressBytes: -5})
	if r.RunningSeconds != 3600 || r.EgressBytes != 0 || r.CostCents != 0 || r.EgressCents != 0 || r.GBAlloc != 40 {
		t.Errorf("Price normalises and prices nothing: %+v", r)
	}
}
