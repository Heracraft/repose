package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Environment variables the CLI reads that a user may set. Every read of
// one goes through these names, and userEnvVars lists them all: each one is
// in the "Environment variables" table of apps/web/src/content/docs/cli.md,
// and docs_test.go fails when one is added here but not there, or when a
// REPOSE_* name is read anywhere in this package without being listed
// (DECISIONS I-242).
const (
	envProject         = "REPOSE_PROJECT"
	envAPIURL          = "REPOSE_API_URL"
	envTiming          = "REPOSE_TIMING"
	envNoSpinner       = "REPOSE_NO_SPINNER"
	envNoForward       = "REPOSE_NO_FORWARD"
	envNoFastPath      = "REPOSE_NO_FASTPATH"
	envSSHDirect       = "REPOSE_SSH_DIRECT" // "off" skips direct LAN/VPN probing for owned hosts (I-3042)
	envNoBrowser       = "REPOSE_NO_BROWSER"
	envNoInputProxy    = "REPOSE_NO_INPUT_PROXY"    // "1": run and attach become ssh, no drops or Ctrl+V images (I-280)
	envNoClipboardPath = "REPOSE_NO_CLIPBOARD_PATH" // "1": no path on an image-only clipboard, so Cmd+V pastes nothing (I-341)
	// The =0 spellings of the two above, from before each switch was
	// spelled as a "no" set to 1 (I-621); read for a release.
	envInputProxy      = "REPOSE_INPUT_PROXY"
	envClipboardPath   = "REPOSE_CLIPBOARD_PATH"
	envInGuest         = "REPOSE" // "1" inside a repose guest: login never tries a browser there
	envXDGConfigHome   = "XDG_CONFIG_HOME"
	envClaudeConfigDir = "CLAUDE_CONFIG_DIR"
	envVisual          = "VISUAL"
	envEditor          = "EDITOR"
	envWaylandDisplay  = "WAYLAND_DISPLAY" // repose paste: read the Wayland clipboard (I-252)
	envDisplay         = "DISPLAY"         // repose paste: else the X11 one
	envReposeEditor    = "REPOSE_EDITOR"   // repose code: the editor when --editor is not given (I-282)
	envToken           = "REPOSE_TOKEN"    // an API token used in place of the login (I-1314)
)

var userEnvVars = []string{
	envProject, envAPIURL, envTiming, envNoSpinner, envNoForward, envNoFastPath, envSSHDirect, envNoBrowser,
	envInGuest, envXDGConfigHome, envClaudeConfigDir,
	envWaylandDisplay, envDisplay, envNoInputProxy, envNoClipboardPath, envInputProxy, envClipboardPath,
	envReposeEditor, envToken,
}

// Env bundles what almost every command needs: config, the API client,
// and the laptop-local caches (docs/interfaces/cli-config.md).
type Env struct {
	// listed is the account's projects as connect's slow path read
	// them, for the laptop herdr's reconcile (I-510); nil until then.
	listed []Project
	// home caches inHome: the working directory is the home folder.
	home *bool
	// session is the conversation `--session` names (DECISIONS I-1328),
	// read from the laptop before the machine is touched and kept for
	// the import that follows; nil until then.
	session *laptopSession
	// adopted is the project this command linked the working directory
	// to after asking (adoptByName, I-2072), so the run adds its
	// `repose` remote; "" otherwise.
	adopted string
	// macBase is `repose host add`'s early download, nil in every other
	// command (I-2676).
	macBase *macBase

	Dir     string // ~/.config/repose
	Cfg     Config
	Client  *Client
	Cache   ProjectsCache
	Cwd     string
	HomeDir string
	Out     io.Writer
	ErrOut  io.Writer
	JSON    bool
	Verbose bool
	// Quiet is -q on a listing: only the names or ids, one per line, for
	// a pipe into xargs (DECISIONS I-276).
	Quiet bool
	// jsonLines makes printJSON write one compact line, for a command
	// that prints a value per refresh (`status -f --json`, I-609).
	jsonLines bool
	// acted is the project run or sync acted on, for `sync --json`.
	acted *Project
	// TTY is whether stderr is a terminal: a spinner there, plain phase
	// lines otherwise (I-154).
	TTY bool
	// Command is what the user ran with PROJECT in it ("repose attach
	// PROJECT", "repose secrets set NAME --project PROJECT"), for hints
	// that show the command again naming a project (hintCommand).
	Command string

	active *progress // the command's progress display, so warnings do not tear its line

	// TargetFor builds the sshTarget for a project's slug; nil means
	// hostTarget (the real "<slug>.repose" alias). Tests point it at an
	// in-process fake guest instead.
	TargetFor func(slug string) sshTarget

	httpClient *http.Client

	// early is `run`'s probe started before the api answered (I-223), or
	// the one started the moment its guest's start finished (I-237).
	early *earlyProbe
	// guestUp, when set, is called by ensureRunningFrom the moment an op that
	// started the guest has finished, before anything else is read.
	guestUp func(p *Project)
	// readGuest stands in for the guest's answer to the status script
	// (tests); nil reads it over ssh (readGuestFor).
	readGuest func(ctx context.Context, slug string, have []string, budget time.Duration) guestStatus
	// stopEarly is `repose stop`'s reads of the machines it names,
	// started beside the api's read of them (I-740), by slug.
	stopEarly map[string]*stopProbe
	// longSSHWait is set by run, start and attach, which may have just
	// booted the machine: its first ssh may take the whole minute
	// (I-634).
	longSSHWait bool
}

func (e *Env) target(slug string) sshTarget {
	if e.TargetFor != nil {
		return e.TargetFor(slug)
	}
	return hostTarget(slug)
}

// newEnv builds an Env from the on-disk config and credentials. apiURLFlag
// and projectFlag are the --api-url/--project overrides ("" means unset).
func newEnv(apiURLFlag string, jsonOut, verbose bool) (*Env, error) {
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		return nil, err
	}
	warnConfig(os.Stderr, cfg)
	if v := os.Getenv(envAPIURL); v != "" {
		cfg.APIURL = v
	}
	if apiURLFlag != "" {
		cfg.APIURL = apiURLFlag
	}
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	cache, err := loadProjectsCache(dir)
	if err != nil {
		return nil, err
	}

	httpClient := withVerbose(withTiming(&http.Client{Timeout: 30 * time.Second}), cfg.APIURL)
	var tokens TokenSource
	if tok := strings.TrimSpace(os.Getenv(envToken)); tok != "" {
		// An API token (I-1314) stands in for the login: no refresh, and
		// the api's refusal is the whole answer.
		tokens = apiTokenSource(tok)
	} else if creds, ok, err := loadCredentials(dir); err == nil && ok && (creds.RefreshToken != "" || creds.AccessToken != "") {
		tokens = newOIDCTokenSource(dir, httpClient, creds)
	} else {
		tokens = notLoggedInSource{}
	}

	return &Env{
		Dir: dir, Cfg: cfg, Cache: cache, Cwd: cwd, HomeDir: home,
		Client: newClient(cfg.APIURL, tokens), Out: os.Stdout, ErrOut: os.Stderr,
		JSON: jsonOut, Verbose: verbose, httpClient: httpClient,
		TTY: canDrawSpinner(os.Stderr),
	}, nil
}

// newProgress is the command's progress display on stderr (I-154). A
// --json command gets none: its stdout is a document, and a pipe reading
// it does not want phase lines on the terminal either.
func (e *Env) newProgress() *progress {
	if e.JSON {
		return nil
	}
	e.active = newProgress(e.ErrOut, e.TTY)
	return e.active
}

type notLoggedInSource struct{}

// loggedIn is the not-logged-in error (exit 3) when this laptop holds no
// login and no REPOSE_TOKEN, before a command says anything about the
// account that only the api knows (DECISIONS I-2074).
func (e *Env) loggedIn() error {
	if _, ok := e.Client.Tokens.(notLoggedInSource); ok {
		return &notLoggedInError{cause: errors.New("not logged in")}
	}
	return nil
}

func (notLoggedInSource) AccessToken(context.Context, bool) (string, error) {
	return "", errors.New("not logged in")
}

// resolveArg resolves --project/$REPOSE_PROJECT plus cwd, per §5.3.
func (e *Env) resolveArg(explicit string) string {
	if explicit != "" {
		return explicit
	}
	return os.Getenv(envProject)
}

func (e *Env) saveCache() error { return saveProjectsCache(e.Dir, e.Cache) }

// exitCodeFor maps any error this package returns to a process exit code
// and prints the right message, per docs/interfaces/cli-config.md's table.
// It is the single place main.go's error handling goes through.
func exitCodeFor(err error, stderr io.Writer) int {
	if err == nil {
		return ExitOK
	}
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.msg != "" {
			_, _ = fmt.Fprintln(stderr, ee.msg)
		}
		return ee.code
	}
	var loginAway *loginUnreachableError
	if errors.As(err, &loginAway) {
		// Offline or the login server's outage: a network problem, and
		// `repose login` would fail the same way (DECISIONS I-623).
		_, _ = fmt.Fprintln(stderr, loginAway.Error())
		return ExitGeneric
	}
	var refused *tokenRefusedError
	if errors.As(err, &refused) {
		_, _ = fmt.Fprintln(stderr, refused.Error())
		return ExitNotLoggedIn
	}
	var notLoggedIn *notLoggedInError
	if errors.As(err, &notLoggedIn) {
		// A refresh Logto refused (invalid_grant: the refresh token expired
		// or was revoked) is an expired login, not a missing one.
		msg := notLoggedIn.Error()
		switch {
		case strings.Contains(msg, "invalid_grant"):
			_, _ = fmt.Fprintln(stderr, "Your login has expired. Run `repose login`.")
		case strings.HasPrefix(msg, "refreshing session"):
			_, _ = fmt.Fprintf(stderr, "The login server refused to renew your login (%v). Run `repose login`.\n", errors.Unwrap(notLoggedIn.cause))
		default:
			_, _ = fmt.Fprintln(stderr, "Not logged in. Run `repose login`.")
		}
		return ExitNotLoggedIn
	}
	var unreachable *unreachableError
	if errors.As(err, &unreachable) {
		_, _ = fmt.Fprintln(stderr, unreachable.message())
		return ExitGeneric
	}
	var noV1 *missingV1Error
	if errors.As(err, &noV1) {
		_, _ = fmt.Fprintln(stderr, noV1.Error())
		return ExitGeneric
	}
	var notAPI *notAPIError
	if errors.As(err, &notAPI) {
		_, _ = fmt.Fprintln(stderr, notAPI.Error())
		return ExitGeneric
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErrorExit(apiErr, stderr)
	}
	msg := err.Error()
	if msg != "" {
		msg = strings.ToUpper(msg[:1]) + msg[1:]
	}
	_, _ = fmt.Fprintln(stderr, msg)
	return ExitGeneric
}

// apiErrorExit prints the sentence for an api refusal and returns its
// exit code: one sentence per kind of answer, the code in parentheses
// where support needs it, and the request id on a failure of the api's
// own (DECISIONS I-623).
func apiErrorExit(apiErr *APIError, stderr io.Writer) int {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(stderr, format+"\n", args...) }
	switch apiErr.Code {
	case "unauthenticated":
		say("Not logged in. Run `repose login`.")
		return ExitNotLoggedIn
	case "payment_required":
		say("%s", paymentRequiredMessage(apiErr))
		return ExitPaymentRequired
	case "capacity":
		if reason, _ := apiErr.Detail["reason"].(string); reason == "no_runtime_host" {
			say("%s", noRuntimeHost)
			return ExitCapacity
		}
		say("%s", capacityRefusal(apiErr))
		return ExitCapacity
	case "waitlisted":
		// A first project while the fleet is near full (DECISIONS
		// I-269): the user is on the waitlist and gets an email.
		say("%s", waitlistedMessage(apiErr))
		return ExitCapacity
	case "rate_limited":
		// Only after the client waited out rateLimitBudget (I-187).
		say("Too many requests from this account in the last minute. Try again in a minute.")
		return ExitGeneric
	case "billing_disabled":
		// A 503 that is an answer, not an outage (api.md).
		say("%s", apiRefusal(apiErr))
		return ExitGeneric
	case "invalid":
		// One wording for the project cap whichever command met it
		// (I-569), and the plan-limit exit code (I-623).
		if have, limit, n, ok := projectLimitOf(apiErr); ok {
			say("%s", projectLimitMessage(have, limit, n))
			return ExitPaymentRequired
		}
	}
	if apiErr.Raw || apiErr.Status >= 500 {
		rid := ""
		if apiErr.RequestID != "" {
			rid = ", request " + apiErr.RequestID
		}
		// No code and no status in brackets: the user can do nothing
		// with them (I-1724). The request id is what support asks for.
		if apiErr.RequestID != "" {
			rid = " If it keeps happening, give support this: " + apiErr.RequestID + "."
		}
		say("Repose had a problem on its side. Try again in a minute.%s", rid)
		return ExitGeneric
	}
	say("%s", apiRefusal(apiErr))
	return ExitGeneric
}

// apiRefusal is a 4xx refusal as a sentence: the api's message, which
// since I-159 is written for the user. Its code is not shown: the user
// can do nothing with it, and --json and the exit code carry it (I-1724,
// amending I-159).
func apiRefusal(apiErr *APIError) string {
	m := strings.TrimSuffix(strings.TrimSpace(apiErr.Message), ".")
	if m == "" {
		return "Repose refused it."
	}
	return capitalFirst(m) + "."
}

// capitalFirst capitalises a sentence's first letter, unless its first
// word is a name, which is written as the user wrote it: one with a
// hyphen or a digit in it ("e2e-rc-f2 has no usable volume", review-cli
// 2026-11-27), or a project's name or slug this run has seen from the
// api ("nixapp runs the NixOS base", rv-cli pass 2 P3-2).
func capitalFirst(m string) string {
	first, _, _ := strings.Cut(m, " ")
	first = strings.TrimRight(first, ":,;.")
	if strings.ContainsAny(first, "-0123456789_") || knownName(first) {
		return m
	}
	return strings.ToUpper(m[:1]) + m[1:]
}

// names are the project names and slugs this run of the CLI has read
// from the api, which capitalFirst leaves as they are. One run is one
// command, so the set is the command's own.
var names sync.Map

// noteNames remembers names the api answered with.
func noteNames(ns ...string) {
	for _, n := range ns {
		if n != "" {
			names.Store(n, true)
		}
	}
}

func knownName(s string) bool {
	_, ok := names.Load(s)
	return ok
}
