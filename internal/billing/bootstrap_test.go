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
	// meter, four monthly products, three annual products, the webhook endpoint (no intro discount since I-2359).
	if len(res.Created) != 9 || len(res.Found) != 0 {
		t.Fatalf("first run: created %v found %v", res.Created, res.Found)
	}
	if res.ProductSolo == "" || res.ProductPlus == "" || res.ProductPro == "" || res.ProductOwn == "" ||
		res.ProductSoloAnnual == "" || res.ProductPlusAnnual == "" || res.ProductProAnnual == "" ||
		res.DiscountIntro != "" || res.MeterOverage == "" || res.WebhookSecret != f.Secret() || res.Environment != "sandbox" || res.Organization != "repose-fake" {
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
	// 4 monthly + 3 annual (Solo, Plus, Pro) = 7 products.
	if len(products) != 7 {
		t.Fatalf("%d products created, want 7", len(products))
	}
	type wantProd struct {
		plan     billing.Plan
		interval string
		key      string
		amount   int64
	}
	wantProds := []wantProd{
		{billing.Solo, "month", "plan-solo-" + itoa(billing.Solo.PriceCents), billing.Solo.PriceCents},
		{billing.Solo, "year", "plan-solo-annual-" + itoa(billing.Solo.AnnualPriceCents), billing.Solo.AnnualPriceCents},
		{billing.Plus, "month", "plan-plus-" + itoa(billing.Plus.PriceCents), billing.Plus.PriceCents},
		{billing.Plus, "year", "plan-plus-annual-" + itoa(billing.Plus.AnnualPriceCents), billing.Plus.AnnualPriceCents},
		{billing.Pro, "month", "plan-pro-" + itoa(billing.Pro.PriceCents), billing.Pro.PriceCents},
		{billing.Pro, "year", "plan-pro-annual-" + itoa(billing.Pro.AnnualPriceCents), billing.Pro.AnnualPriceCents},
		{billing.Own, "month", "plan-own-" + itoa(billing.Own.PriceCents), billing.Own.PriceCents},
	}
	for i, pr := range products {
		w := wantProds[i]
		plan := w.plan
		if pr["recurring_interval"] != w.interval || pr["metadata"].(map[string]any)["repose"] != w.key {
			t.Fatalf("product %d body: %v (want interval %s key %s)", i, pr, w.interval, w.key)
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
		if fixed["amount_type"] != "fixed" || fixed["price_amount"] != float64(w.amount) || fixed["price_currency"] != "usd" || fixed["tax_behavior"] != "exclusive" {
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
		if metered["amount_type"] != "metered_unit" || metered["meter_id"] != res.MeterOverage || metered["unit_amount"] != itoa(billing.OveragePerGBCents) || metered["tax_behavior"] != "exclusive" {
			t.Fatalf("metered price: %v", metered)
		}
	}
	// No introductory discount is created since I-2359 dropped the founding offer.
	if ds := f.Bodies["POST /discounts/"]; len(ds) != 0 {
		t.Fatalf("discounts created unexpectedly: %v", ds)
	}
	we := f.Bodies["POST /webhooks/endpoints"][0]
	if we["url"] != hook || we["format"] != "raw" || we["api_version"] != billing.APIVersion || len(we["events"].([]any)) != len(billing.WebhookEvents) {
		t.Fatalf("webhook endpoint: %v", we)
	}
	block := res.EnvBlock()
	for _, want := range []string{
		"POLAR_ENVIRONMENT=sandbox",
		"POLAR_PRODUCT_SOLO=" + res.ProductSolo,
		"POLAR_PRODUCT_PLUS=" + res.ProductPlus,
		"POLAR_PRODUCT_PRO=" + res.ProductPro,
		"POLAR_PRODUCT_SOLO_ANNUAL=" + res.ProductSoloAnnual,
		"POLAR_PRODUCT_PLUS_ANNUAL=" + res.ProductPlusAnnual,
		"POLAR_PRODUCT_PRO_ANNUAL=" + res.ProductProAnnual,
		"POLAR_PRODUCT_OWN=" + res.ProductOwn,
		"POLAR_WEBHOOK_SECRET=" + f.Secret(),
	} {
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
	if len(again.Created) != 0 || len(again.Found) != 10 || again.ProductSolo != res.ProductSolo || again.ProductSoloAnnual != res.ProductSoloAnnual || again.ProductPlus != res.ProductPlus || again.ProductPro != res.ProductPro || again.ProductOwn != res.ProductOwn || again.WebhookSecret != f.Secret() {
		t.Fatalf("rerun: created %v found %v", again.Created, again.Found)
	}
	for _, r := range f.Requests[before:] {
		if strings.HasPrefix(r, "POST ") || strings.HasPrefix(r, "PATCH ") {
			t.Fatalf("rerun made %s", r)
		}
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
	// new product, and the old one surfaces in POLAR_PRODUCT_LEGACY (I-2358).
	oldSoloID := res.ProductSolo
	for id, pr := range f.products {
		if pr["metadata"].(map[string]any)["repose"] == "plan-solo-"+itoa(billing.Solo.PriceCents) {
			pr["prices"].([]any)[0].(map[string]any)["price_amount"] = float64(4900)
			delete(f.products, id)
			pr["metadata"] = map[string]any{"repose": "plan-solo-4900"}
			f.products[id] = pr
		}
	}
	third, err := billing.Bootstrap(ctx, p, billing.BootstrapOptions{})
	if err != nil || len(third.Created) != 1 || third.ProductSolo == oldSoloID {
		t.Fatalf("changed price: created %v, %v", third.Created, err)
	}
	if third.LegacyProducts[oldSoloID] != "solo" || !strings.Contains(third.EnvBlock(), "POLAR_PRODUCT_LEGACY="+oldSoloID+"=solo") {
		t.Fatalf("legacy product not surfaced: %+v\n%s", third.LegacyProducts, third.EnvBlock())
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
