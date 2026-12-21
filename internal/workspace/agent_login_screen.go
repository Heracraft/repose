package workspace

import (
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// hiddenText carries text a tenant typed or a CLI printed for one person: the
// sign-in URL, the device code, the pasted code. It formats as "[hidden]"
// through fmt, slog and encoding/json, and the value sits behind a pointer so
// that a %+v of a struct holding one prints an address. Only reveal() returns
// the text, and only the GET handler and the tmux paste call it
// (docs/interfaces/workspace-agent-logins.md, "Where the URL and the code
// live").
type hiddenText struct{ p *string }

const hiddenTextPlaceholder = "[hidden]"

func hideText(s string) hiddenText {
	if s == "" {
		return hiddenText{}
	}
	return hiddenText{p: &s}
}

func (h hiddenText) reveal() string {
	if h.p == nil {
		return ""
	}
	return *h.p
}

func (h hiddenText) empty() bool                  { return h.p == nil }
func (h hiddenText) String() string               { return hiddenTextPlaceholder }
func (h hiddenText) GoString() string             { return hiddenTextPlaceholder }
func (h hiddenText) LogValue() slog.Value         { return slog.StringValue(hiddenTextPlaceholder) }
func (h hiddenText) MarshalText() ([]byte, error) { return []byte(hiddenTextPlaceholder), nil }

// loginScreen is what a parser says about one capture of a login pane. It
// holds typed facts and never the screen's text: Go code in this feature has
// no screen text to put in a log line or an error.
type loginScreen struct {
	blank      bool          // nothing printed yet
	menu       bool          // the known menu, with the known option selected
	foreign    bool          // a menu or a sign-in URL that fails its check
	url        hiddenText    // the sign-in URL, checked
	deviceCode hiddenText    // the code to enter on the sign-in page
	validFor   time.Duration // the validity the CLI printed, 0 when none
	codePrompt bool          // the CLI waits for a pasted code now
	retries    int           // times the CLI asked for the code again
	refused    bool          // the CLI refused the code
	exited     bool          // the wrapper printed its exit line
	exitCode   int
}

// loginExitMarker opens the line the pane's wrapper prints once the CLI has
// ended. A pasted code that holds it is refused before tmux sees it, so the
// CLI's echo of a code cannot forge an exit.
const loginExitMarker = "[repose-login-exit "

var (
	loginExitLineRE     = regexp.MustCompile(`^\[repose-login-exit (\d{1,3})\]$`)
	codexDeviceCodeRE   = regexp.MustCompile(`^[A-Z0-9]{4}-[A-Z0-9]{5}$`)
	codexValidityRE     = regexp.MustCompile(`expires in (\d{1,3}) minutes?`)
	loginURLRunRE       = regexp.MustCompile(`^[A-Za-z0-9\-._~:/?#\[\]@!$&'()*+,;=%]+$`)
	agyMenuSelectedRE   = regexp.MustCompile(`^\s*>\s*1\.\s+Google OAuth\s*$`)
	agyMenuAnySelection = regexp.MustCompile(`^\s*>\s*\d+\.\s`)
)

const (
	codexDeviceURL = "https://auth.openai.com/codex/device"

	claudeCodePrompt = "Paste code here if prompted >"
	// claudeIncompleteCodeLine is Claude Code's own check of a pasted code's
	// shape (it wants the # in the middle). The CLI then asks again, as often
	// as it takes; its server's refusal ("Couldn't log in:") ends it.
	claudeIncompleteCodeLine = "That doesn't look like the full code"
)

func splitScreen(text string) []string {
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t\r")
	}
	return lines
}

func parseCommonScreen(lines []string) loginScreen {
	sc := loginScreen{blank: true}
	for _, l := range lines {
		if l == "" {
			continue
		}
		sc.blank = false
		if m := loginExitLineRE.FindStringSubmatch(l); m != nil {
			sc.exited = true
			sc.exitCode, _ = strconv.Atoi(m[1])
		}
	}
	return sc
}

// findLoginURL returns the first https URL on host and whether any URL on
// that host was seen. A URL whose line reaches the pane's last column (cols)
// is joined with the lines the program wrapped it onto: indented runs of URL
// characters, each as wide as the first, and the shorter run that ends it.
// tmux's own wraps are joined by capture-pane -J before this runs.
func findLoginURL(lines []string, host string, cols int) (raw string, lineIdx int, seen bool) {
	prefix := "https://" + host
	for i, l := range lines {
		for _, tok := range strings.Fields(l) {
			if !strings.HasPrefix(tok, prefix) {
				continue
			}
			rest := tok[len(prefix):]
			if rest != "" && rest[0] != '/' && rest[0] != '?' {
				continue // https://claude.ai.example.com is another host
			}
			joined := tok
			if width := len(l); strings.HasSuffix(l, tok) && width >= cols-1 {
				for j := i + 1; j < len(lines) && len(lines[j-1]) == width; j++ {
					cont := strings.TrimLeft(lines[j], " ")
					indent := len(lines[j]) - len(cont)
					if cont == "" || indent > 4 || !loginURLRunRE.MatchString(cont) {
						break
					}
					joined += cont
				}
			}
			return joined, i, true
		}
	}
	return "", -1, false
}

// checkLoginURL parses raw and applies the provider's rule. A URL that fails
// is never shown to anybody.
func checkLoginURL(raw, host, path string, minQuery int, queryKeys ...string) bool {
	if len(raw) > 4096 || !loginURLRunRE.MatchString(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != host || u.Path != path || u.Fragment != "" {
		return false
	}
	if len(u.RawQuery) < minQuery {
		return false
	}
	if len(queryKeys) > 0 {
		q, qerr := url.ParseQuery(u.RawQuery)
		if qerr != nil {
			return false
		}
		for _, k := range queryKeys {
			if q.Get(k) == "" {
				return false
			}
		}
	}
	return true
}

// parseClaudeLoginScreen reads `claude auth login` (Claude Code 2.1.332).
func parseClaudeLoginScreen(text string, cols int) loginScreen {
	lines := splitScreen(text)
	sc := parseCommonScreen(lines)
	if raw, _, seen := findLoginURL(lines, "claude.ai", cols); seen {
		if checkLoginURL(raw, "claude.ai", "/oauth/authorize", 20) {
			sc.url = hideText(raw)
		} else {
			sc.foreign = true
		}
	}
	last := ""
	for _, l := range lines {
		if l != "" {
			last = l
		}
		switch {
		case strings.HasPrefix(l, "Couldn't log in:"):
			sc.refused = true
		case strings.HasPrefix(l, claudeIncompleteCodeLine):
			sc.retries++
		}
	}
	// The CLI waits for a code when its prompt is the last line and holds
	// nothing yet. A prompt further up has a pasted code echoed after it.
	sc.codePrompt = last == claudeCodePrompt
	return sc
}

// parseCodexLoginScreen reads `codex login --device-auth` (Codex 0.172.0).
func parseCodexLoginScreen(text string, cols int) loginScreen {
	lines := splitScreen(text)
	sc := parseCommonScreen(lines)
	raw, at, seen := findLoginURL(lines, "auth.openai.com", cols)
	if !seen {
		return sc
	}
	if raw != codexDeviceURL {
		sc.foreign = true
		return sc
	}
	for _, l := range lines[at+1:] {
		if codexDeviceCodeRE.MatchString(strings.TrimSpace(l)) {
			sc.url = hideText(raw)
			sc.deviceCode = hideText(strings.TrimSpace(l))
			break
		}
	}
	for _, l := range lines {
		if m := codexValidityRE.FindStringSubmatch(l); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
				sc.validFor = time.Duration(n) * time.Minute
			}
			break
		}
	}
	return sc
}

// parseAgyLoginScreen reads the interactive start of the Antigravity CLI
// (1.5.20), which has no login subcommand.
func parseAgyLoginScreen(text string, cols int) loginScreen {
	lines := splitScreen(text)
	sc := parseCommonScreen(lines)
	menuTitle, known, selections := false, false, 0
	for _, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case t == "Select login method:":
			menuTitle = true
		case agyMenuAnySelection.MatchString(l):
			selections++
			if agyMenuSelectedRE.MatchString(l) {
				known = true
			}
		case strings.Contains(t, "paste the authorization code below"):
			sc.codePrompt = true
		case strings.HasPrefix(t, "Got an error:"):
			sc.refused = true
		}
	}
	switch {
	case menuTitle && known && selections == 1:
		sc.menu = true
	case menuTitle || selections > 0:
		sc.foreign = true
	}
	if raw, _, seen := findLoginURL(lines, "accounts.google.com", cols); seen {
		if checkLoginURL(raw, "accounts.google.com", "/o/oauth2/auth", 0, "client_id", "redirect_uri", "code_challenge", "state") {
			sc.url = hideText(raw)
		} else {
			sc.foreign = true
		}
	}
	return sc
}
