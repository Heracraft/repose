package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// loginOptions configures runLogin so tests can stub the browser and the
// clock; the real command builds this from cobra flags and the OS.
type loginOptions struct {
	// Browser asks for the authorization-code-with-PKCE loopback flow. Off
	// by default since v0.1.2 (DECISIONS I-101): the Logto application is a
	// Native app with device flow and no registered redirect URIs, so the
	// loopback flow ends in oidc.invalid_redirect_uri.
	Browser   bool
	NoBrowser bool
	Display   string // GOOS "" means "no DISPLAY env"; darwin/windows ignore it
	GOOS      string
	GuestEnv  bool // REPOSE=1
	Stdout    *os.File
	// Stderr takes the line said while the login server is slow to
	// answer; nil means os.Stderr.
	Stderr io.Writer
	// Open opens a URL in a browser; nil means openBrowser. Tests replace
	// it with a stub that hits the loopback callback directly instead of
	// launching a real browser.
	Open func(string) error
}

func runLogin(ctx context.Context, dir string, cfg Config, httpClient *http.Client, opts loginOptions) error {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	// The login server is asked twice before the code can be shown (its
	// discovery document, then a device code), and either can wait out
	// the 30 s timeout on a blocked network.
	answered := slowNotice(stderr, "Waiting for the login server, "+hostOf(cfg.LogtoIssuer)+"...")
	defer answered()
	doc, err := discover(ctx, httpClient, dir, cfg.LogtoIssuer)
	if err != nil {
		return loginFailed(err)
	}

	open := opts.Open
	if open == nil {
		open = openBrowser
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	canOpen := browserAvailable(opts.NoBrowser, opts.GuestEnv, opts.Display, opts.GOOS)
	var tr *tokenResponse
	if opts.Browser && canOpen {
		answered()
		tr, err = loginPKCE(ctx, httpClient, doc, cfg.LogtoClientID, open)
	} else {
		// The device code is printed, and opened in this computer's
		// browser when it has one (DECISIONS I-627): the page is the same
		// one the link leads to, so a failed open costs nothing.
		tr, err = loginDeviceCode(ctx, httpClient, doc, cfg.LogtoClientID, func(da deviceAuthResponse) {
			answered()
			_, _ = fmt.Fprintln(stdout, deviceInstructions(da))
			if canOpen {
				u := da.VerificationURIComplete
				if u == "" {
					u = da.VerificationURI
				}
				_ = open(u)
			}
		})
	}
	if err != nil {
		return loginFailed(err)
	}

	creds := Credentials{
		RefreshToken:  tr.RefreshToken,
		AccessToken:   tr.AccessToken,
		ExpiresAt:     time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second),
		LogtoIssuer:   cfg.LogtoIssuer,
		LogtoClientID: cfg.LogtoClientID,
	}
	if err := saveCredentials(dir, creds); err != nil {
		return err
	}
	// The next account's GitHub answer is not the last one's (I-1340).
	forgetAccount(dir)

	client := newClient(cfg.APIURL, staticToken(tr.AccessToken))
	client.HTTP = httpClient
	me, err := client.GetMe(ctx)
	if err != nil {
		return exitf(ExitGeneric, "Logged in, but could not fetch your account: %v", err)
	}
	_, _ = fmt.Fprintf(stdout, "Logged in as %s (%s)\n", me.Handle, me.Email)
	if !opts.GuestEnv {
		setUpPlainSSH()
	}
	return nil
}

// loginFailed is a failed login flow: the login server out of reach is a
// network problem; a refusal (the code expired, the user declined) is
// the login's.
func loginFailed(err error) error {
	var lu *loginUnreachableError
	if errors.As(err, &lu) {
		return exitf(ExitGeneric, "%s", lu.Error())
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return exitf(ExitNotLoggedIn, "Login failed: %v.", strings.TrimSuffix(err.Error(), "."))
}

// loginStatus is `repose login --status` (DECISIONS I-627): the account
// this laptop is logged in as, read from the api so a revoked or expired
// login shows as one, and nothing else. Exit 3 when there is none.
func loginStatus(ctx context.Context, e *Env) error {
	if _, ok := e.Client.Tokens.(notLoggedInSource); ok {
		return exitf(ExitNotLoggedIn, "Not logged in.")
	}
	me, err := e.Client.GetMe(ctx)
	if err != nil {
		return err
	}
	if me.Token != nil {
		// REPOSE_TOKEN (I-1314): the token, not a login, is what the
		// api answered to.
		reach := "all projects"
		if me.Token.Project != nil && me.Token.Project.Slug != nil {
			reach = *me.Token.Project.Slug + " only"
		}
		_, _ = fmt.Fprintf(e.Out, "%s with token %s (%s, %s, until %s) on %s\n", me.Handle, me.Token.Name, strings.Join(me.Token.Scopes, ", "), reach, me.Token.ExpiresAt.Local().Format("2006-01-02"), hostOf(e.Cfg.APIURL))
		return nil
	}
	plan := "no plan"
	switch {
	case (me.Billing.Plan == nil || *me.Billing.Plan == "") && me.Billing.Status != "exempt" && me.Billing.Status != "suspended" &&
		me.Billing.Pass != nil && me.Billing.Pass.Active:
		if me.Billing.Pass.IsCloudTrial() {
			plan = planTitle(me.Billing.Pass.Plan) + " free trial until " + me.Billing.Pass.EndsAt.UTC().Format("2 January") + " (no card)"
		} else {
			plan = planTitle(me.Billing.Pass.Plan) + " pass until " + me.Billing.Pass.EndsAt.UTC().Format("2 January")
		}
	case (me.Billing.Plan == nil || *me.Billing.Plan == "") && me.Billing.Status != "exempt" && me.Billing.Status != "suspended" &&
		me.Billing.CloudTrial != nil && me.Billing.CloudTrial.Eligible:
		plan = fmt.Sprintf("no plan (%s %d-day free trial available, no card)", planTitle(me.Billing.CloudTrial.Plan), me.Billing.CloudTrial.Days)
	case (me.Billing.Plan == nil || *me.Billing.Plan == "") && me.Billing.Status != "exempt" &&
		me.Billing.OwnTrial != nil && me.Billing.OwnTrial.EndsAt != nil && me.Billing.OwnTrial.EndsAt.After(time.Now()):
		// No plan, in the Own hardware trial (I-1814): when it ends, and
		// what the plan costs after it.
		// The UTC day, as the api's refusal, the email and the dashboard
		// name it (cr-free P3-3).
		plan = "Own hardware trial until " + me.Billing.OwnTrial.EndsAt.UTC().Format("2 January")
		if b, err := e.Client.GetBilling(ctx); err == nil {
			for _, p := range b.Plans {
				if p.ID == "own" && p.PriceCents > 0 {
					plan += ", then " + dollars(p.PriceCents) + "/month"
				}
			}
		}
	case me.Billing.Plan != nil && *me.Billing.Plan != "":
		plan = planTitle(*me.Billing.Plan) + " plan"
		charge := ""
		if b, err := e.Client.GetBilling(ctx); err == nil {
			charge = chargeClause(b)
		}
		if charge != "" {
			// What it costs and when (ENG-39): the one CLI line that
			// names a plan names its price too.
			plan += ", " + charge
		} else if me.Billing.Status != "" && me.Billing.Status != "active" && me.Billing.Status != "exempt" {
			plan += " (" + strings.ReplaceAll(me.Billing.Status, "_", " ") + ")"
		}
	case me.Billing.Status == "exempt":
		// An exempt account has no plan and is refused nothing (I-1090).
		// "no plan" is the account every start is refused on, and the
		// dashboard's Billing page says billing-exempt: the two said
		// different things about one account (ENG-40, I-1396).
		plan = "billing-exempt"
	}
	_, _ = fmt.Fprintf(e.Out, "%s (%s) on %s, %s\n", me.Handle, me.Email, hostOf(e.Cfg.APIURL), plan)
	return nil
}

// chargeClause is what the subscription costs next and when, from GET
// /billing: "trial until 2026-12-04, then $39", "next charge $39 on
// 2026-12-04", "ends 2026-12-04" for one cancelled; "" when the api says
// none of it.
func chargeClause(b *Billing) string {
	s := b.Subscription
	if s == nil {
		return ""
	}
	day := func(t time.Time) string { return t.Local().Format("2006-01-02") }
	switch {
	case s.CancelAt != nil:
		return "ends " + day(*s.CancelAt)
	case s.Status == "trialing" && s.TrialEnd != nil:
		if s.NextChargeCents != nil {
			return "trial until " + day(*s.TrialEnd) + ", then " + dollars(*s.NextChargeCents)
		}
		return "trial until " + day(*s.TrialEnd)
	case s.NextChargeCents != nil && s.NextBilledAt != nil:
		return "next charge " + dollars(*s.NextChargeCents) + " on " + day(*s.NextBilledAt)
	}
	return ""
}

// dollars is cents as "$39" or "$39.50".
func dollars(cents int64) string {
	if cents%100 == 0 {
		return fmt.Sprintf("$%d", cents/100)
	}
	return fmt.Sprintf("$%d.%02d", cents/100, cents%100)
}

func planTitle(p string) string {
	if p == "" {
		return p
	}
	return strings.ToUpper(p[:1]) + p[1:]
}

// hostOf is a URL's host, or the URL when it has none.
func hostOf(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// setUpPlainSSH writes ~/.ssh/repose/config and the Include line at login,
// so `ssh <project>.repose` works for every project straight after it,
// before any `repose run` (I-281): the first ssh writes the certificate
// and the Host block. A failure is a warning; run and attach try again.
func setUpPlainSSH() {
	sd, err := sshDir()
	if err == nil {
		err = writeSSHEntry(sd)
	}
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "warning: could not write ~/.ssh/repose/config (%v); `repose run` tries again.\n", err)
		return
	}
	usc, err := userSSHConfig()
	if err != nil {
		return
	}
	if err := ensureIncludeLine(usc); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "warning: %s\n", includeProblemText(usc, err))
	}
}

type logoutOptions struct {
	Purge      bool
	AllDevices bool
	Yes        bool
	Confirm    func(prompt string) (bool, error)
	Now        func() time.Time
}

func certLiveAt(cert *ssh.Certificate, now time.Time) bool {
	if cert == nil || cert.Serial == 0 || cert.Serial > math.MaxInt64 {
		return false
	}
	if cert.ValidBefore > math.MaxInt64 {
		return true
	}
	return time.Unix(int64(cert.ValidBefore), 0).After(now)
}

func runLogout(ctx context.Context, dir string, cfg Config, httpClient *http.Client, opts logoutOptions, out io.Writer) error {
	creds, ok, err := loadCredentials(dir)
	if err != nil {
		return err
	}
	hasTokens := ok && (creds.AccessToken != "" || creds.RefreshToken != "")
	if opts.AllDevices {
		if !hasTokens {
			return exitf(ExitNotLoggedIn, "Not logged in.")
		}
		if !opts.Yes {
			if opts.Confirm == nil {
				return exitf(ExitUsage, "Revoking every device's SSH certificates needs a confirmation; pass --yes to skip it.")
			}
			const prompt = "Revoke your SSH certificates on every device? Connections they opened close within 30 seconds. [y/N] "
			if err := confirmOr(opts.Confirm, prompt, "Stayed logged in."); err != nil {
				return err
			}
		}
	}
	sd, err := sshDir()
	if err != nil {
		return err
	}
	certPath := filepath.Join(sd, reposeKeyName+"-cert.pub")
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	// Plain logout revokes only this laptop's certificate serial so other
	// devices stay connected (DECISIONS I-2329, amending I-627).
	// --all-devices revokes every device's certificates on the account.
	// Logto's own refresh-token revocation is not called (not part of the
	// discovery document this CLI reads); an un-revoked refresh token
	// expires on its own.
	var revokeErr error
	var revoked bool
	if hasTokens {
		client := newClient(cfg.APIURL, newOIDCTokenSource(dir, httpClient, creds))
		client.HTTP = httpClient
		if opts.AllDevices {
			revokeErr = client.RevokeCertsAll(ctx)
			revoked = revokeErr == nil
		} else if cert := parseCertFile(certPath); certLiveAt(cert, now()) {
			if err := client.RevokeCert(ctx, cert.Serial); err != nil {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Raw || apiErr.Code != "not_found" {
					revokeErr = err
				}
			} else {
				revoked = true
			}
		}
	}
	if err := deleteCredentials(dir); err != nil {
		return err
	}
	if !ok && keychainAvailable() {
		// An unreadable credentials file names no login server, so its
		// keychain entry is found by the configured one (I-2074).
		_ = keychainDelete(cfg.LogtoIssuer)
	}
	forgetAccount(dir) // I-1340: the account's answer goes with the account
	exitAllMasters(ctx, sd)
	_ = os.Remove(certPath)
	if opts.Purge {
		if err := purgeCLIFiles(dir, sd); err != nil {
			return err
		}
	}
	switch {
	case !ok:
		_, _ = fmt.Fprintln(out, "Not logged in.")
	case revokeErr != nil && opts.AllDevices:
		return exitf(ExitGeneric, "Logged out on this laptop, but the SSH certificates were not revoked: %s They stop working within 24 hours.", revokeReason(revokeErr))
	case revokeErr != nil:
		return exitf(ExitGeneric, "Logged out on this laptop, but its SSH certificate was not revoked: %s It stops working within 24 hours.", revokeReason(revokeErr))
	case opts.AllDevices:
		_, _ = fmt.Fprintln(out, "Logged out. Your SSH certificates on every device are revoked; connections they opened close within 30 seconds.")
	case revoked:
		_, _ = fmt.Fprintln(out, "Logged out. This laptop's SSH certificate is revoked; connections it opened close within 30 seconds.")
	default:
		_, _ = fmt.Fprintln(out, "Logged out.")
	}
	return nil
}

// revokeReason is why a revoke failed, as a sentence. A "try again"
// is dropped: with the login gone there is nothing to try again with.
func revokeReason(err error) string {
	var b strings.Builder
	_ = exitCodeFor(err, &b)
	s := strings.TrimSpace(b.String())
	if i := strings.Index(s, " Try again"); i > 0 {
		s = s[:i]
	}
	return s
}
