package billing

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CloudTrialConfig tunes the cardless Cloud Solo trial gate and anti-abuse
// guardrails (DECISIONS I-2361, I-2362). Zero values use the documented
// defaults via Config.CloudTrialPolicy().
type CloudTrialConfig struct {
	// Disabled turns off automatic/self-serve cardless Cloud Solo trial grants
	// when true (CLOUD_TRIAL_ENABLED=false|0).
	Disabled bool
	// Days is the trial duration (default 7, CLOUD_TRIAL_DAYS).
	Days int
	// MinGitHubAgeDays is the minimum GitHub account age in days (default 90,
	// CLOUD_TRIAL_MIN_GITHUB_AGE_DAYS). Negative allows 0 days.
	MinGitHubAgeDays int
	// MinPublicActivity is the minimum public repo + public gist count
	// (default 1, CLOUD_TRIAL_MIN_PUBLIC_ACTIVITY). Negative allows 0.
	MinPublicActivity int
	// DiskGB is the tighter storage cap for unpaid cloud trials (default 50,
	// CLOUD_TRIAL_DISK_GB).
	DiskGB int
	// EgressGB is the hard egress stop for unpaid cloud trials (default 25,
	// CLOUD_TRIAL_EGRESS_GB).
	EgressGB int
	// SeatPct is the maximum percentage of fleet seats unpaid cloud trials
	// may hold at once (default 20, CLOUD_TRIAL_SEAT_PCT). Negative sets 0%.
	SeatPct int
	// PauseAfter is the idle pause cadence for unpaid cloud trials (default
	// 10m, CLOUD_TRIAL_PAUSE_AFTER).
	PauseAfter time.Duration
	// FreezeAfter is the total idle time before freezing unpaid cloud trials
	// (default 20m, CLOUD_TRIAL_FREEZE_AFTER).
	FreezeAfter time.Duration
	// CPUPct is the sustained unattended CPU percentage threshold (default 90,
	// CLOUD_TRIAL_CPU_PCT).
	CPUPct int
	// CPUWindow is the sustained unattended CPU duration (default 30m,
	// CLOUD_TRIAL_CPU_WINDOW).
	CPUWindow time.Duration
}

// CloudTrialPolicy returns the normalized CloudTrialConfig with defaults filled.
func (c Config) CloudTrialPolicy() CloudTrialConfig {
	p := c.CloudTrial
	if p.Days <= 0 {
		p.Days = CloudTrialDefaultDays
	}
	if p.MinGitHubAgeDays == 0 {
		p.MinGitHubAgeDays = CloudTrialDefaultMinGitHubAgeDays
	} else if p.MinGitHubAgeDays < 0 {
		p.MinGitHubAgeDays = 0
	}
	if p.MinPublicActivity == 0 {
		p.MinPublicActivity = CloudTrialDefaultMinPublicActivity
	} else if p.MinPublicActivity < 0 {
		p.MinPublicActivity = 0
	}
	if p.DiskGB <= 0 {
		p.DiskGB = CloudTrialDefaultDiskGB
	}
	if p.EgressGB <= 0 {
		p.EgressGB = CloudTrialDefaultEgressGB
	}
	if p.SeatPct == 0 {
		p.SeatPct = CloudTrialDefaultSeatPct
	} else if p.SeatPct < 0 {
		p.SeatPct = 0
	}
	if p.PauseAfter <= 0 {
		p.PauseAfter = CloudTrialDefaultPauseAfter
	}
	if p.FreezeAfter <= 0 {
		p.FreezeAfter = CloudTrialDefaultFreezeAfter
	}
	if p.CPUPct <= 0 || p.CPUPct > 100 {
		p.CPUPct = CloudTrialDefaultCPUPct
	}
	if p.CPUWindow <= 0 {
		p.CPUWindow = CloudTrialDefaultCPUWindow
	}
	return p
}

// Config is the POLAR_* environment the api reads (09-billing.md §5.11,
// DECISIONS I-289, I-604). With no POLAR_ACCESS_TOKEN the api starts
// normally, the billing routes answer 503 billing_disabled and the gate
// refuses every non-exempt start with subscription_required: a deploy
// without a token is safe and useless rather than free.
type Config struct {
	AccessToken string
	// Env is POLAR_ENVIRONMENT, sandbox or production. Polar's tokens do
	// not say which they belong to, so it is required with the token.
	Env           string
	WebhookSecret string
	// ProductSolo, ProductPlus and ProductPro are the Polar product ids of
	// the three hosted plans; each carries the plan's monthly price, the
	// metered egress overage price and the trial.
	ProductSolo string
	ProductPlus string
	ProductPro  string
	// ProductSoloAnnual, ProductPlusAnnual and ProductProAnnual are the Polar
	// product ids of the three hosted annual plans (DECISIONS I-2360). Optional:
	// an annual interval is offered only where its product id is configured, so
	// deploying before running polar-bootstrap does not break startup.
	ProductSoloAnnual string
	ProductPlusAnnual string
	ProductProAnnual  string
	// ProductOwn is the Polar product of the Own hardware plan (DECISIONS
	// I-1364): the monthly price and the trial, and no overage price,
	// because the plan meters no egress. It is optional, and that is the switch
	// that decides where the plan is sold: a plan whose product is unset is not
	// listed by GET /billing and a checkout for it is refused (ForSale). The api
	// sells Own hardware where the operator has pasted this, and nowhere else,
	// so the deployment that has no Mac behind it offers nothing it cannot keep.
	ProductOwn string
	// ProductLegacy maps retired Polar product ids to their plan id (optionally
	// suffixed with ":month" or ":year", e.g. "solo" or "solo:year"), read from
	// POLAR_PRODUCT_LEGACY (DECISIONS I-2358). Existing subscriptions on old
	// prices keep resolving through webhooks after a price change, while new
	// checkouts and plan changes always use the active products above.
	ProductLegacy map[string]string
	legacyErr     error
	// DiscountIntro is the id of the introductory discount that a first
	// checkout of the intro plan carries (DECISIONS I-497).
	DiscountIntro string
	// PortalReturnURL is where Polar's customer portal sends the user back.
	PortalReturnURL string
	// DashboardURL is the dashboard's origin, which every refusal names.
	DashboardURL string
	// BaseURL overrides the API origin (tests); empty derives it from Env.
	BaseURL string
	// Enforce is BILLING_ENFORCE (§8). False keeps rolling up but stops
	// blocking starts and stopping machines.
	Enforce bool
	// SeatsTotal is SEATS_TOTAL for the stub seat count (0 = unlimited);
	// the real count derives it from the hosts (I-290).
	SeatsTotal int
	// CloudTrial configures the GitHub-gated cardless 7-day Cloud Solo trial
	// and its anti-abuse guardrails (DECISIONS I-2361, I-2362).
	CloudTrial CloudTrialConfig
}

// Environments.
const (
	EnvSandbox    = "sandbox"
	EnvProduction = "production"

	sandboxBaseURL    = "https://sandbox-api.polar.sh/v1"
	productionBaseURL = "https://api.polar.sh/v1"
)

// Environment is sandbox or production.
func (c Config) Environment() string { return c.Env }

// Enabled reports whether Polar is configured at all.
func (c Config) Enabled() bool { return c.AccessToken != "" }

// PlanProduct is the monthly Polar product id for a plan, empty when the plan
// has none configured.
func (c Config) PlanProduct(plan string) string {
	return c.PlanProductFor(plan, IntervalMonth)
}

// PlanProductFor is the Polar product id for a plan and billing interval
// (month or year), empty when that combination is not configured.
func (c Config) PlanProductFor(plan, interval string) string {
	switch interval {
	case "", IntervalMonth:
		switch plan {
		case Solo.ID:
			return c.ProductSolo
		case Plus.ID:
			return c.ProductPlus
		case Pro.ID:
			return c.ProductPro
		case Own.ID:
			return c.ProductOwn
		}
	case IntervalYear:
		switch plan {
		case Solo.ID:
			return c.ProductSoloAnnual
		case Plus.ID:
			return c.ProductPlusAnnual
		case Pro.ID:
			return c.ProductProAnnual
		}
	}
	return ""
}

// ForSale reports whether a plan can be checked out here on its monthly
// product. The three hosted plans always do (Validate), so this is what keeps
// the Own hardware plan out of a deployment that has not pasted
// POLAR_PRODUCT_OWN (DECISIONS I-1364).
func (c Config) ForSale(plan string) bool { return c.PlanProduct(plan) != "" }

// ForSaleInterval reports whether a plan can be checked out on the given
// billing interval (month or year).
func (c Config) ForSaleInterval(plan, interval string) bool {
	return c.PlanProductFor(plan, interval) != ""
}

// PlansForSale are the plans this deployment sells, in Plans' order.
func (c Config) PlansForSale() []Plan {
	out := make([]Plan, 0, len(Plans))
	for _, p := range Plans {
		if c.ForSale(p.ID) {
			out = append(out, p)
		}
	}
	return out
}

// PlanForProduct is the plan a Polar product sells (active monthly, active
// annual, or legacy); "" for an unknown one.
func (c Config) PlanForProduct(productID string) string {
	plan, _ := c.PlanAndIntervalForProduct(productID)
	return plan
}

// PlanAndIntervalForProduct resolves a Polar product id to its plan id and
// billing interval (month, year, or "" when a legacy mapping did not pin one,
// in which case the webhook reads Polar's recurring_interval).
func (c Config) PlanAndIntervalForProduct(productID string) (planID, interval string) {
	switch productID {
	case "":
		return "", ""
	case c.ProductSolo:
		return Solo.ID, IntervalMonth
	case c.ProductPlus:
		return Plus.ID, IntervalMonth
	case c.ProductPro:
		return Pro.ID, IntervalMonth
	case c.ProductOwn:
		return Own.ID, IntervalMonth
	case c.ProductSoloAnnual:
		return Solo.ID, IntervalYear
	case c.ProductPlusAnnual:
		return Plus.ID, IntervalYear
	case c.ProductProAnnual:
		return Pro.ID, IntervalYear
	}
	if val, ok := c.ProductLegacy[productID]; ok {
		planID, iv, _ := parseLegacyTarget(val)
		return planID, iv
	}
	return "", ""
}

func parseLegacyTarget(val string) (planID, interval string, hasColon bool) {
	val = strings.TrimSpace(strings.ToLower(val))
	if p, iv, has := strings.Cut(val, ":"); has {
		return strings.TrimSpace(p), strings.TrimSpace(iv), true
	}
	return val, "", false
}

// ParseLegacyProducts parses POLAR_PRODUCT_LEGACY: comma-separated entries of
// the form "product_id=plan_id" or "product_id=plan_id:month|year".
func ParseLegacyProducts(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		prodID, target, ok := strings.Cut(part, "=")
		if !ok {
			return nil, fmt.Errorf("POLAR_PRODUCT_LEGACY entry %q must be product_id=plan", part)
		}
		prodID = strings.TrimSpace(prodID)
		target = strings.TrimSpace(strings.ToLower(target))
		if prodID == "" || target == "" {
			return nil, fmt.Errorf("POLAR_PRODUCT_LEGACY entry %q has an empty product id or plan", part)
		}
		planID, iv, hasColon := parseLegacyTarget(target)
		plan, known := PlanByID(planID)
		if !known {
			return nil, fmt.Errorf("POLAR_PRODUCT_LEGACY entry %q names unknown plan %q", part, planID)
		}
		if hasColon && !ValidInterval(iv) {
			return nil, fmt.Errorf("POLAR_PRODUCT_LEGACY entry %q names invalid interval %q (must be month or year)", part, iv)
		}
		if iv == IntervalYear && !plan.HasAnnual() {
			return nil, fmt.Errorf("POLAR_PRODUCT_LEGACY entry %q names annual interval for plan %q which has no annual billing", part, planID)
		}
		if prev, dup := out[prodID]; dup {
			return nil, fmt.Errorf("POLAR_PRODUCT_LEGACY lists product %q twice (%s and %s)", prodID, prev, target)
		}
		out[prodID] = target
	}
	return out, nil
}

func env(name, def string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return def
}

// ConfigFromEnv reads the billing configuration; enabled is Enabled().
func ConfigFromEnv() (cfg Config, enabled bool) {
	dash := env("DASHBOARD_URL", DefaultDashboardURL)
	legacy, legacyErr := ParseLegacyProducts(os.Getenv("POLAR_PRODUCT_LEGACY"))
	cfg = Config{
		AccessToken:       strings.TrimSpace(os.Getenv("POLAR_ACCESS_TOKEN")),
		Env:               strings.TrimSpace(os.Getenv("POLAR_ENVIRONMENT")),
		WebhookSecret:     strings.TrimSpace(os.Getenv("POLAR_WEBHOOK_SECRET")),
		ProductSolo:       strings.TrimSpace(os.Getenv("POLAR_PRODUCT_SOLO")),
		ProductPlus:       strings.TrimSpace(os.Getenv("POLAR_PRODUCT_PLUS")),
		ProductPro:        strings.TrimSpace(os.Getenv("POLAR_PRODUCT_PRO")),
		ProductSoloAnnual: strings.TrimSpace(os.Getenv("POLAR_PRODUCT_SOLO_ANNUAL")),
		ProductPlusAnnual: strings.TrimSpace(os.Getenv("POLAR_PRODUCT_PLUS_ANNUAL")),
		ProductProAnnual:  strings.TrimSpace(os.Getenv("POLAR_PRODUCT_PRO_ANNUAL")),
		ProductOwn:        strings.TrimSpace(os.Getenv("POLAR_PRODUCT_OWN")),
		ProductLegacy:     legacy,
		legacyErr:         legacyErr,
		DiscountIntro:     strings.TrimSpace(os.Getenv("POLAR_DISCOUNT_INTRO")),
		PortalReturnURL:   env("POLAR_PORTAL_RETURN_URL", dash+"/billing"),
		DashboardURL:      dash,
		Enforce:           os.Getenv("BILLING_ENFORCE") != "false",
	}
	if v := strings.TrimSpace(os.Getenv("SEATS_TOTAL")); v != "" {
		n := 0
		for _, r := range v {
			if r < '0' || r > '9' {
				n = 0
				break
			}
			n = n*10 + int(r-'0')
		}
		cfg.SeatsTotal = n
	}
	cfg.CloudTrial = cloudTrialConfigFromEnv()
	return cfg, cfg.Enabled()
}

func cloudTrialConfigFromEnv() CloudTrialConfig {
	var ct CloudTrialConfig
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("CLOUD_TRIAL_ENABLED"))); v == "false" || v == "0" || v == "off" {
		ct.Disabled = true
	}
	if n, ok := envInt("CLOUD_TRIAL_DAYS"); ok && n > 0 && n <= PassMaxDays {
		ct.Days = n
	}
	if n, ok := envInt("CLOUD_TRIAL_MIN_GITHUB_AGE_DAYS"); ok && n >= 0 {
		if n == 0 {
			ct.MinGitHubAgeDays = -1
		} else {
			ct.MinGitHubAgeDays = n
		}
	}
	if n, ok := envInt("CLOUD_TRIAL_MIN_PUBLIC_ACTIVITY"); ok && n >= 0 {
		if n == 0 {
			ct.MinPublicActivity = -1
		} else {
			ct.MinPublicActivity = n
		}
	}
	if n, ok := envInt("CLOUD_TRIAL_DISK_GB"); ok && n > 0 {
		ct.DiskGB = n
	}
	if n, ok := envInt("CLOUD_TRIAL_EGRESS_GB"); ok && n > 0 {
		ct.EgressGB = n
	}
	if n, ok := envInt("CLOUD_TRIAL_SEAT_PCT"); ok && n >= 0 && n <= 100 {
		if n == 0 {
			ct.SeatPct = -1
		} else {
			ct.SeatPct = n
		}
	}
	if d, ok := envDuration("CLOUD_TRIAL_PAUSE_AFTER"); ok && d > 0 {
		ct.PauseAfter = d
	}
	if d, ok := envDuration("CLOUD_TRIAL_FREEZE_AFTER"); ok && d > 0 {
		ct.FreezeAfter = d
	}
	if n, ok := envInt("CLOUD_TRIAL_CPU_PCT"); ok && n > 0 && n <= 100 {
		ct.CPUPct = n
	}
	if d, ok := envDuration("CLOUD_TRIAL_CPU_WINDOW"); ok && d > 0 {
		ct.CPUWindow = d
	}
	return ct
}

func envInt(name string) (int, bool) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil
}

func envDuration(name string) (time.Duration, bool) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return 0, false
	}
	d, err := time.ParseDuration(v)
	return d, err == nil
}

// Validate refuses a half-configured Polar: a token with no environment
// could charge real cards from a sandbox deploy or the reverse, no
// product ids would sell nothing, no webhook secret would leave every
// subscription event unverified and dropped, and no introductory
// discount would charge the full price to a user the dashboard promised
// the introductory one.
func (c Config) Validate() error {
	if !c.Enabled() {
		return nil
	}
	if c.Env != EnvSandbox && c.Env != EnvProduction {
		return errors.New("POLAR_ACCESS_TOKEN is set but POLAR_ENVIRONMENT is not sandbox or production")
	}
	var missing []string
	for name, v := range map[string]string{
		"POLAR_WEBHOOK_SECRET": c.WebhookSecret,
		"POLAR_PRODUCT_SOLO":   c.ProductSolo,
		"POLAR_PRODUCT_PLUS":   c.ProductPlus,
		"POLAR_PRODUCT_PRO":    c.ProductPro,
		"POLAR_DISCOUNT_INTRO": c.DiscountIntro,
	} {
		if name == "POLAR_DISCOUNT_INTRO" {
			if _, ok := IntroPlan(); !ok {
				continue
			}
		}
		if v == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return errors.New("POLAR_ACCESS_TOKEN is set but " + strings.Join(missing, ", ") + " is not")
	}
	if c.legacyErr != nil {
		return c.legacyErr
	}
	// Hosted annual products are all-or-nothing: a half-configured annual
	// catalog would show the Annual tab on /billing and fail checkouts on the
	// unconfigured tiers (DECISIONS I-2360).
	var annualMissing []string
	annualSet := 0
	for _, entry := range []struct {
		name string
		id   string
	}{
		{"POLAR_PRODUCT_SOLO_ANNUAL", c.ProductSoloAnnual},
		{"POLAR_PRODUCT_PLUS_ANNUAL", c.ProductPlusAnnual},
		{"POLAR_PRODUCT_PRO_ANNUAL", c.ProductProAnnual},
	} {
		if entry.id != "" {
			annualSet++
		} else {
			annualMissing = append(annualMissing, entry.name)
		}
	}
	if annualSet > 0 && len(annualMissing) > 0 {
		sort.Strings(annualMissing)
		return errors.New("annual billing is partially configured; missing " + strings.Join(annualMissing, ", "))
	}
	// One product per plan and interval, so PlanAndIntervalForProduct answers
	// unambiguously: two plans or intervals on the same product would sell one
	// price as another.
	seen := map[string]string{}
	for _, entry := range []struct {
		name string
		id   string
	}{
		{"POLAR_PRODUCT_SOLO", c.ProductSolo},
		{"POLAR_PRODUCT_PLUS", c.ProductPlus},
		{"POLAR_PRODUCT_PRO", c.ProductPro},
		{"POLAR_PRODUCT_OWN", c.ProductOwn},
		{"POLAR_PRODUCT_SOLO_ANNUAL", c.ProductSoloAnnual},
		{"POLAR_PRODUCT_PLUS_ANNUAL", c.ProductPlusAnnual},
		{"POLAR_PRODUCT_PRO_ANNUAL", c.ProductProAnnual},
	} {
		if entry.id == "" {
			continue
		}
		if other, dup := seen[entry.id]; dup {
			return errors.New(other + " and " + entry.name + " are the same product")
		}
		seen[entry.id] = entry.name
	}
	// Validate manually populated ProductLegacy entries as well (tests or callers
	// constructing Config directly without ConfigFromEnv).
	legacyKeys := make([]string, 0, len(c.ProductLegacy))
	for k := range c.ProductLegacy {
		legacyKeys = append(legacyKeys, k)
	}
	sort.Strings(legacyKeys)
	for _, prodID := range legacyKeys {
		if strings.TrimSpace(prodID) == "" {
			return errors.New("POLAR_PRODUCT_LEGACY contains an empty product id")
		}
		target := c.ProductLegacy[prodID]
		planID, iv, hasColon := parseLegacyTarget(target)
		plan, ok := PlanByID(planID)
		if !ok {
			return fmt.Errorf("POLAR_PRODUCT_LEGACY maps %q to unknown plan %q", prodID, planID)
		}
		if hasColon && !ValidInterval(iv) {
			return fmt.Errorf("POLAR_PRODUCT_LEGACY maps %q to invalid interval %q", prodID, iv)
		}
		if iv == IntervalYear && !plan.HasAnnual() {
			return fmt.Errorf("POLAR_PRODUCT_LEGACY maps %q to annual interval for plan %q which has no annual billing", prodID, planID)
		}
		if active, dup := seen[prodID]; dup {
			return fmt.Errorf("POLAR_PRODUCT_LEGACY product %q is also %s", prodID, active)
		}
	}
	return nil
}

// DefaultDashboardURL is where the dashboard lives when DASHBOARD_URL
// says nothing: the one default, which the api's config and
// `internal/api/http`'s host refusals read too (DECISIONS I-1366), so
// three places cannot disagree about the address a user is sent to.
const DefaultDashboardURL = "https://repose.run"

// BillingURL is the dashboard page every refusal points at.
func (c Config) BillingURL() string {
	dash := c.DashboardURL
	if dash == "" {
		dash = DefaultDashboardURL
	}
	return strings.TrimRight(dash, "/") + "/billing"
}
