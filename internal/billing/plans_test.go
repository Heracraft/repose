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
	for _, want := range []string{"$0.05 a GB", fmt.Sprintf("%d projects per account", billing.ProjectCap), "four times the", "Seven days free"} {
		if !strings.Contains(doc, want) {
			t.Errorf("PRICING.md no longer says %q", want)
		}
	}
	if billing.OveragePerGBCents != 5 || billing.EgressHardStopMultiplier != 4 || billing.ProjectCap != 100 || billing.Solo.TrialDays != 7 {
		t.Errorf("plans.go constants drifted from PRICING.md")
	}
	// The introductory price is a sentence under the table (DECISIONS I-497).
	intro := regexp.MustCompile(`Solo costs \$(\d+) a month for its first (\d+) months`).FindStringSubmatch(doc)
	if intro == nil {
		t.Errorf("PRICING.md no longer states Solo's introductory price")
	} else if n, _ := strconv.Atoi(intro[1]); int64(n)*100 != billing.Solo.IntroCents {
		t.Errorf("PRICING.md's introductory price $%s; plans.go has %d cents", intro[1], billing.Solo.IntroCents)
	} else if m, _ := strconv.Atoi(intro[2]); m != billing.Solo.IntroMonths {
		t.Errorf("PRICING.md's introductory months %s; plans.go has %d", intro[2], billing.Solo.IntroMonths)
	}
	// The founding offer keeps Solo's egress and is capped at the first
	// 30 subscribers (DECISIONS I-672).
	if billing.Solo.IntroEgressGB != 0 || strings.Contains(doc, "introductory offer also has less egress") {
		t.Errorf("the founding offer keeps the plan's egress; plans.go has %d GB and PRICING.md must not say less", billing.Solo.IntroEgressGB)
	}
	if m := regexp.MustCompile(`for the first (\d+) subscribers`).FindStringSubmatch(doc); m == nil {
		t.Errorf("PRICING.md no longer states how many subscribers the founding price is for")
	} else if n, _ := strconv.Atoi(m[1]); n != billing.Solo.IntroLimit {
		t.Errorf("PRICING.md's founding limit %s; plans.go has %d", m[1], billing.Solo.IntroLimit)
	}
	if billing.Plus.HasIntro() || billing.Pro.HasIntro() || billing.Own.HasIntro() {
		t.Errorf("only Solo has an introductory price")
	}
	if billing.Solo.IntroDiscountCents() != 1000 {
		t.Errorf("Solo's discount %d cents, want 1000", billing.Solo.IntroDiscountCents())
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
		{billing.Solo, 250 * gb, 0, 0},
		{billing.Solo, 250*gb + 1, 1, 5},
		{billing.Solo, 300 * gb, 50, 250},
		{billing.Plus, 500 * gb, 0, 0},
		{billing.Plus, 600*gb + gb/2, 101, 505},
		{billing.Pro, 1000 * gb, 0, 0},
		{billing.Pro, 1200 * gb, 200, 1000},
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
	if billing.Solo.EgressHardStopBytes() != 1000*gb || billing.Plus.EgressHardStopBytes() != 2000*gb || billing.Pro.EgressHardStopBytes() != 4000*gb {
		t.Error("the hard stop is 1 TB on Solo, 2 TB on Plus, 4 TB on Pro")
	}
	r := billing.Price(billing.Inputs{Class: "large", RunningSeconds: 7200, GBAlloc: 40, EgressBytes: -5})
	if r.RunningSeconds != 3600 || r.EgressBytes != 0 || r.CostCents != 0 || r.EgressCents != 0 || r.GBAlloc != 40 {
		t.Errorf("Price normalises and prices nothing: %+v", r)
	}
}
