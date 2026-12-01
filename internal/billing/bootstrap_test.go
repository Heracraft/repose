package billing_test

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/billing"
)

// The bootstrap creates every object once and finds it on every rerun;
// production needs --production; the block names every id and never the
// token; the organization ends up set the way I-604 says.
func TestBootstrapIsIdempotent(t *testing.T) {
	f := newFakePolar()
	defer f.Close()
	cfg := testConfig(f)
	p := billing.NewPolar(cfg, quiet())
	ctx := context.Background()
	const hook = "https://api.repose.test/v1/billing/webhook"
	var progress bytes.Buffer
	res, err := billing.Bootstrap(ctx, p, billing.BootstrapOptions{WebhookURL: hook, Progress: &progress})
	if err != nil {
		t.Fatal(err)
	}
	// meter, four products, the discount, the webhook endpoint.
	if len(res.Created) != 7 || len(res.Found) != 0 {
		t.Fatalf("first run: created %v found %v", res.Created, res.Found)
	}
	if res.ProductSolo == "" || res.ProductPlus == "" || res.ProductPro == "" || res.ProductOwn == "" || res.MeterOverage == "" || res.WebhookSecret != f.Secret() || res.Environment != "sandbox" || res.Organization != "repose-fake" {
		t.Fatalf("result: %+v", res)
	}
	org := f.Bodies["PATCH /organizations/org_fake"]
	if len(org) != 1 || org[0]["default_tax_behavior"] != "exclusive" {
		t.Fatalf("organization update: %v", org)
	}
	ss := org[0]["subscription_settings"].(map[string]any)
	ps := org[0]["customer_portal_settings"].(map[string]any)["subscription"].(map[string]any)
	if ss["allow_multiple_subscriptions"] != false || ss["prevent_trial_abuse"] != true || ps["update_plan"] != false || ps["update_seats"] != false {
		t.Fatalf("organization settings: %v", org[0])
	}
	// The emails repose sends itself are off at Polar; receipts and the
	// renewal reminder stay on, sent back as they were.
	es := org[0]["customer_email_settings"].(map[string]any)
	for _, k := range []string{"subscription_trial_conversion_reminder", "subscription_past_due", "subscription_cancellation", "subscription_revoked", "subscription_updated"} {
		if es[k] != false {
			t.Errorf("email %s is %v", k, es[k])
		}
	}
	if es["order_confirmation"] != true || es["subscription_renewal_reminder"] != true {
		t.Fatalf("emails repose does not send were changed: %v", es)
	}
	m := f.Bodies["POST /meters/"][0]
	clause := m["filter"].(map[string]any)["clauses"].([]any)[0].(map[string]any)
	if clause["property"] != "name" || clause["operator"] != "eq" || clause["value"] != billing.OverageEvent || m["aggregation"].(map[string]any)["property"] != "gb" {
		t.Fatalf("meter body: %v", m)
	}
	products := f.Bodies["POST /products/"]
	if len(products) != len(billing.Plans) {
		t.Fatalf("%d products created for %d plans", len(products), len(billing.Plans))
	}
	for i, pr := range products {
		plan := billing.Plans[i]
		if pr["recurring_interval"] != "month" || pr["metadata"].(map[string]any)["repose"] != "plan-"+plan.ID+"-"+itoa(plan.PriceCents) {
			t.Fatalf("product body: %v", pr)
		}
		// The hosted plans' seven-day trial; Own hardware has none since
		// I-1814, and its product carries no trial field at all.
		if plan.TrialDays > 0 && (pr["trial_interval"] != "day" || pr["trial_interval_count"] != float64(7)) {
			t.Fatalf("product body: %v", pr)
		}
		if _, has := pr["trial_interval"]; plan.TrialDays == 0 && has {
			t.Fatalf("%s has no trial, and its product asks for one: %v", plan.ID, pr)
		}
		prices := pr["prices"].([]any)
		fixed := prices[0].(map[string]any)
		if fixed["amount_type"] != "fixed" || fixed["price_amount"] != float64(plan.PriceCents) || fixed["price_currency"] != "usd" || fixed["tax_behavior"] != "exclusive" {
			t.Fatalf("fixed price: %v", fixed)
		}
		// A plan that meters no egress has the fixed price alone: a
		// metered price on the Own hardware product would promise a
		// charge that can never arrive (I-1364).
		if !plan.EgressMetered() {
			if len(prices) != 1 {
				t.Fatalf("%s has %d prices; a plan that meters no egress has one", plan.ID, len(prices))
			}
			continue
		}
		if len(prices) != 2 {
			t.Fatalf("%s has %d prices; a metered plan has two", plan.ID, len(prices))
		}
		metered := prices[1].(map[string]any)
		if metered["amount_type"] != "metered_unit" || metered["meter_id"] != res.MeterOverage || metered["unit_amount"] != "5" || metered["tax_behavior"] != "exclusive" {
			t.Fatalf("metered price: %v", metered)
		}
	}
	// The founding discount: $10 off Solo for twelve months.
	ds := f.Bodies["POST /discounts/"]
	if len(ds) != 1 || res.DiscountIntro == "" {
		t.Fatalf("discounts created: %v (%q)", ds, res.DiscountIntro)
	}
	d := ds[0]
	if d["type"] != "fixed" || d["amount"] != float64(1000) || d["currency"] != "usd" || d["duration"] != "repeating" || d["duration_in_months"] != float64(12) ||
		len(d["products"].([]any)) != 1 || d["products"].([]any)[0] != res.ProductSolo || d["metadata"].(map[string]any)["repose"] != "intro-solo-3900-12" || d["code"] != nil {
		t.Fatalf("discount body: %v", d)
	}
	we := f.Bodies["POST /webhooks/endpoints"][0]
	if we["url"] != hook || we["format"] != "raw" || we["api_version"] != billing.APIVersion || len(we["events"].([]any)) != len(billing.WebhookEvents) {
		t.Fatalf("webhook endpoint: %v", we)
	}
	block := res.EnvBlock()
	for _, want := range []string{"POLAR_ENVIRONMENT=sandbox", "POLAR_PRODUCT_SOLO=" + res.ProductSolo, "POLAR_PRODUCT_PLUS=" + res.ProductPlus, "POLAR_PRODUCT_PRO=" + res.ProductPro, "POLAR_PRODUCT_OWN=" + res.ProductOwn, "POLAR_DISCOUNT_INTRO=" + res.DiscountIntro, "POLAR_WEBHOOK_SECRET=" + f.Secret()} {
		if !strings.Contains(block, want) {
			t.Errorf("block lacks %q:\n%s", want, block)
		}
	}
	if strings.Contains(block, cfg.AccessToken) || strings.Contains(progress.String(), cfg.AccessToken) {
		t.Fatal("the token was printed")
	}
	if f.TokenSeen != cfg.AccessToken || f.Version != billing.APIVersion {
		t.Fatalf("headers: token %q, version %q", f.TokenSeen, f.Version)
	}
	// Rerun: everything found, nothing created or changed.
	before := len(f.Requests)
	again, err := billing.Bootstrap(ctx, p, billing.BootstrapOptions{WebhookURL: hook})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Created) != 0 || len(again.Found) != 8 || again.DiscountIntro != res.DiscountIntro || again.ProductSolo != res.ProductSolo || again.ProductPlus != res.ProductPlus || again.ProductPro != res.ProductPro || again.ProductOwn != res.ProductOwn || again.WebhookSecret != f.Secret() {
		t.Fatalf("rerun: created %v found %v", again.Created, again.Found)
	}
	for _, r := range f.Requests[before:] {
		if strings.HasPrefix(r, "POST ") || strings.HasPrefix(r, "PATCH ") {
			t.Fatalf("rerun made %s", r)
		}
	}
	// The discount reads as the founding price at Polar; an older name is
	// corrected on a rerun without making a new discount.
	if d := f.Bodies["POST /discounts/"][0]; d["name"] != "Solo founding price" {
		t.Fatalf("discount name %v", d["name"])
	}
	f.discounts[res.DiscountIntro]["name"] = "Solo introductory price"
	if renamed, err := billing.Bootstrap(ctx, p, billing.BootstrapOptions{WebhookURL: hook}); err != nil || len(renamed.Created) != 0 || f.discounts[res.DiscountIntro]["name"] != "Solo founding price" {
		t.Fatalf("rename: %v %v %v", renamed, err, f.discounts[res.DiscountIntro]["name"])
	}
	// An endpoint missing an event is brought up to date.
	f.endpoints[again.WebhookID]["events"] = []any{"order.paid"}
	if _, err := billing.Bootstrap(ctx, p, billing.BootstrapOptions{WebhookURL: hook}); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Bodies["PATCH /webhooks/endpoints/"+again.WebhookID]); n != 1 {
		t.Fatalf("endpoint updated %d times", n)
	}
	// A product with another price is not reused: a changed price makes a
	// new product, and the introductory discount follows it.
	for id, pr := range f.products {
		if pr["metadata"].(map[string]any)["repose"] == "plan-solo-4900" {
			pr["prices"].([]any)[0].(map[string]any)["price_amount"] = float64(1900)
			delete(f.products, id)
			pr["metadata"] = map[string]any{"repose": "plan-solo-1900"}
			f.products[id] = pr
		}
	}
	third, err := billing.Bootstrap(ctx, p, billing.BootstrapOptions{})
	if err != nil || len(third.Created) != 2 || third.ProductSolo == res.ProductSolo || third.DiscountIntro == res.DiscountIntro {
		t.Fatalf("changed price: created %v, %v", third.Created, err)
	}
	// Production is refused without --production, before any call.
	prod := billing.NewPolar(billing.Config{AccessToken: "polar_oat_prod", Env: billing.EnvProduction, BaseURL: f.URL()}, quiet())
	calls := len(f.Requests)
	if _, err := billing.Bootstrap(ctx, prod, billing.BootstrapOptions{}); !errors.Is(err, billing.ErrProduction) || len(f.Requests) != calls {
		t.Fatalf("production without --production: %v (%d calls)", err, len(f.Requests)-calls)
	}
	if _, err := billing.Bootstrap(ctx, prod, billing.BootstrapOptions{Production: true}); err != nil {
		t.Fatalf("production with --production: %v", err)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
