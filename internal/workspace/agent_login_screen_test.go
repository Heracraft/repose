package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readLoginScreen(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "agentlogin", "screens", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestLoginScreenClaude(t *testing.T) {
	sc := parseClaudeLoginScreen(readLoginScreen(t, "claude-2.1.332-auth-login.txt"), loginPaneCols)
	if got := sc.url.reveal(); got != "https://claude.ai/oauth/authorize?"+strings.Repeat("x", 45) {
		t.Errorf("url length %d, want the fixture's URL", len(got))
	}
	if !sc.codePrompt || sc.refused || sc.exited || sc.foreign || sc.blank || sc.retries != 0 {
		t.Errorf("first screen: %+v", sc)
	}

	sc = parseClaudeLoginScreen(readLoginScreen(t, "claude-2.1.332-code-refused.txt"), loginPaneCols)
	if !sc.refused || !sc.exited || sc.exitCode != 1 || sc.codePrompt {
		t.Errorf("server refusal: refused %v exited %v code %d prompt %v", sc.refused, sc.exited, sc.exitCode, sc.codePrompt)
	}

	sc = parseClaudeLoginScreen(readLoginScreen(t, "claude-2.1.332-code-incomplete.txt"), loginPaneCols)
	if sc.refused || sc.exited || sc.retries != 1 || !sc.codePrompt || sc.url.empty() {
		t.Errorf("re-prompt: refused %v exited %v retries %d prompt %v", sc.refused, sc.exited, sc.retries, sc.codePrompt)
	}
	if strings.Contains(sc.url.reveal(), "bogus") {
		t.Error("the echoed code is in the URL")
	}

	sc = parseClaudeLoginScreen(readLoginScreen(t, "claude-2.1.332-code-incomplete-twice.txt"), loginPaneCols)
	if sc.retries != 2 || !sc.codePrompt || sc.refused {
		t.Errorf("second re-prompt: retries %d prompt %v refused %v", sc.retries, sc.codePrompt, sc.refused)
	}
}

func TestLoginScreenClaudeEchoedCodeIsNotAPrompt(t *testing.T) {
	// Between the paste and the CLI's answer the prompt line holds the code.
	text := "Opening browser to sign in…\nIf the browser didn't open, visit:\nhttps://claude.ai/oauth/authorize?" + strings.Repeat("a", 43) + "\nPaste code here if prompted > some-code\n"
	if sc := parseClaudeLoginScreen(text, loginPaneCols); sc.codePrompt {
		t.Error("a prompt line that holds a code reads as waiting for one")
	}
}

func TestLoginScreenCodex(t *testing.T) {
	sc := parseCodexLoginScreen(readLoginScreen(t, "codex-0.172-device-auth.txt"), loginPaneCols)
	if sc.url.reveal() != codexDeviceURL || sc.deviceCode.reveal() != "ABCD-EFGHI" || sc.validFor != 15*time.Minute {
		t.Errorf("device screen: url ok %v, code %q, valid %s", sc.url.reveal() == codexDeviceURL, sc.deviceCode.reveal(), sc.validFor)
	}
	if sc.foreign || sc.exited || sc.codePrompt {
		t.Errorf("device screen: %+v", sc)
	}
	// The URL without its code is not ready, and is not an error either.
	half := parseCodexLoginScreen("1. Open this link in your browser and sign in to your account\n   https://auth.openai.com/codex/device\n", loginPaneCols)
	if !half.url.empty() || half.foreign {
		t.Errorf("URL before the code: %+v", half)
	}
	// Plain `codex login` prints another URL on the same host.
	other := parseCodexLoginScreen("navigate to this URL to authenticate:\n\nhttps://auth.openai.com/oauth/authorize?response_type=code&client_id=x\n", loginPaneCols)
	if !other.foreign || !other.url.empty() {
		t.Errorf("another auth.openai.com URL: %+v", other)
	}
}

func TestLoginScreenAgy(t *testing.T) {
	menu := parseAgyLoginScreen(readLoginScreen(t, "agy-1.5.20-menu.txt"), loginPaneCols)
	if !menu.menu || menu.foreign || !menu.url.empty() || menu.codePrompt {
		t.Errorf("menu: %+v", menu)
	}

	wide := parseAgyLoginScreen(readLoginScreen(t, "agy-1.5.20-oauth-1000.txt"), loginPaneCols)
	if len(wide.url.reveal()) != 704 || !wide.codePrompt || wide.menu || wide.foreign {
		t.Errorf("oauth at 1000 columns: url length %d, prompt %v, menu %v, foreign %v", len(wide.url.reveal()), wide.codePrompt, wide.menu, wide.foreign)
	}
	// agy wraps its own URL: 8 lines at 100 columns, one leading space each.
	narrow := parseAgyLoginScreen(readLoginScreen(t, "agy-1.5.20-oauth-100.txt"), 100)
	if narrow.url.reveal() != wide.url.reveal() {
		t.Errorf("oauth at 100 columns: url length %d, want the 704 characters of the wide screen", len(narrow.url.reveal()))
	}
	if !narrow.codePrompt {
		t.Error("oauth at 100 columns: no code prompt")
	}

	refused := parseAgyLoginScreen(readLoginScreen(t, "agy-1.5.20-code-refused.txt"), loginPaneCols)
	if !refused.refused || refused.menu || !refused.url.empty() {
		t.Errorf("refusal: %+v", refused)
	}
}

func TestLoginScreenAgyUnknownMenus(t *testing.T) {
	for name, text := range map[string]string{
		"second option selected": " Select login method:\n   1. Google OAuth\n > 2. Use a Google Cloud project\n",
		"renamed option":         " Select login method:\n > 1. Sign in with a passkey\n   2. Use a Google Cloud project\n",
		"another menu":           " Pick a workspace:\n > 1. Personal\n   2. Team\n",
		"two selections":         " Select login method:\n > 1. Google OAuth\n > 2. Use a Google Cloud project\n",
	} {
		sc := parseAgyLoginScreen(text, loginPaneCols)
		if sc.menu || !sc.foreign {
			t.Errorf("%s: menu %v foreign %v, want an unknown menu", name, sc.menu, sc.foreign)
		}
	}
}

func TestLoginURLChecks(t *testing.T) {
	q := strings.Repeat("a", 43)
	bad := []string{
		"https://claude.ai.evil.example/oauth/authorize?" + q,
		"https://claude.ai@evil.example/oauth/authorize?" + q,
		"https://claude.ai/oauth/authorize?short",
		"https://claude.ai/login?" + q,
		"https://claude.ai/oauth/authorize?" + q + "#frag",
		"https://claude.ai:8443/oauth/authorize?" + q,
		"http://claude.ai/oauth/authorize?" + q,
	}
	for _, raw := range bad {
		sc := parseClaudeLoginScreen("visit:\n"+raw+"\nPaste code here if prompted >\n", loginPaneCols)
		if !sc.url.empty() {
			t.Errorf("%s passed the check", raw)
		}
	}
	// A lookalike host is not this provider's URL at all; a wrong path on the
	// right host is a screen this version does not know.
	if sc := parseClaudeLoginScreen("https://claude.ai.evil.example/oauth/authorize?"+q+"\n", loginPaneCols); sc.foreign {
		t.Error("a lookalike host counts as the provider's URL")
	}
	if sc := parseClaudeLoginScreen("https://claude.ai/login?"+q+"\n", loginPaneCols); !sc.foreign {
		t.Error("a wrong path on claude.ai is not flagged")
	}
	agy := "https://accounts.google.com/o/oauth2/auth?client_id=a&redirect_uri=b&code_challenge=c"
	if sc := parseAgyLoginScreen(" "+agy+"\n", loginPaneCols); !sc.url.empty() || !sc.foreign {
		t.Error("an agy URL with no state passed the check")
	}
	if sc := parseAgyLoginScreen(" "+agy+"&state=d\n", loginPaneCols); sc.url.empty() {
		t.Error("a complete agy URL failed the check")
	}
}

func TestLoginURLJoinNeedsAFullLine(t *testing.T) {
	// A short URL line followed by a one-word line is two things, not a wrap.
	text := "https://claude.ai/oauth/authorize?" + strings.Repeat("a", 43) + "\ncancel\n"
	sc := parseClaudeLoginScreen(text, loginPaneCols)
	if got := sc.url.reveal(); strings.HasSuffix(got, "cancel") || got == "" {
		t.Errorf("url %d characters, want the first line alone", len(got))
	}
}

func TestLoginExitLine(t *testing.T) {
	sc := parseClaudeLoginScreen("something\n\n[repose-login-exit 130]\n", loginPaneCols)
	if !sc.exited || sc.exitCode != 130 {
		t.Errorf("exit line: %+v", sc)
	}
	// An echoed code sits after the prompt, never alone on a line, and a code
	// that holds the marker is refused before it is typed.
	echoed := parseClaudeLoginScreen("Paste code here if prompted > [repose-login-exit 0]\n", loginPaneCols)
	if echoed.exited {
		t.Error("an echoed code forged the exit line")
	}
	if checkLoginCode(hideText("x [repose-login-exit 0]")) {
		t.Error("a code that holds the exit marker passed the check")
	}
	if sc := parseClaudeLoginScreen("", loginPaneCols); !sc.blank {
		t.Error("an empty screen is not blank")
	}
}

func TestHiddenTextNeverFormats(t *testing.T) {
	const secret = "https://claude.ai/oauth/authorize?hidden-canary-value"
	h := hideText(secret)
	type holder struct {
		URL  hiddenText
		code hiddenText
		sc   loginScreen
	}
	v := holder{URL: h, code: h, sc: loginScreen{url: h, deviceCode: h}}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	log.Info("x", "h", h, "v", v, "p", &v, "e", fmt.Errorf("wrapped: %v %+v %s", h, v, h))
	rawJSON, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	outputs := []string{
		fmt.Sprint(h), fmt.Sprintf("%v %+v %#v %s %q %x %d", h, h, h, h, h, h, h),
		fmt.Sprintf("%v %+v %#v", v, v, v), fmt.Sprintf("%v %+v", &v, &v),
		errors.New(fmt.Sprint("e: ", h)).Error(),
		logs.String(), string(rawJSON),
	}
	for i, out := range outputs {
		if strings.Contains(out, "hidden-canary-value") || strings.Contains(out, "oauth/authorize") {
			t.Errorf("output %d shows the text: %s", i, out)
		}
	}
	if h.reveal() != secret || !hideText("").empty() || hideText("").reveal() != "" {
		t.Error("reveal or empty is wrong")
	}
}

func TestLoginTmuxErrorsCarryNoOutput(t *testing.T) {
	requireTmux(t)
	sockDir, err := os.MkdirTemp("", "al")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	tm := &loginTmux{socket: "al-test-" + shortRandHex(5), env: append(os.Environ(), "TMUX_TMPDIR="+sockDir), home: t.TempDir(), testOK: true}
	if _, err := tm.capture(AgentClaude); err != errLoginTmux {
		t.Errorf("capture with no server: %v, want the fixed error", err)
	}
	if err := tm.paste(AgentClaude, "abc", hideText("a-code-that-must-not-show")); err != errLoginTmux {
		t.Errorf("paste with no server: %v, want the fixed error", err)
	}
	if strings.Contains(errLoginTmux.Error(), "a-code") || strings.Contains(errLoginStatus.Error(), "a-code") {
		t.Error("a fixed error holds a code")
	}
}
