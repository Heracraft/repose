package workspace

import "strings"

const (
	// claudeAuthFailedError is the value Claude Code puts on a stream event of
	// a logged-out turn.
	claudeAuthFailedError = "authentication_failed"
	// claudeNotLoggedInText is the turn error Claude Code 2.1.332 prints when
	// logged out.
	claudeNotLoggedInText = "Not logged in · Please run /login"
	// codexUnauthorizedText is the turn error of a logged-out Codex 0.172.0,
	// which sends its request with no credential at all
	// (testdata/agentlogin/turns/codex-0.172-logged-out.txt, a real turn in a
	// fresh HOME on 2026-12-21). The whole phrase is matched: "401
	// Unauthorized" alone is also what a wrong key for a custom provider or a
	// refusing MCP server prints, and neither means Codex is logged out.
	codexUnauthorizedText = "unexpected status 401 Unauthorized: Missing bearer or basic authentication in header"
)

// turnLoginErrorCode returns "not_logged_in" when a failed turn ended on the
// agent CLI's own login error, and "" for every other failure. It reads the
// CLI's error channel only (the stream's error field, the turn's error
// text), never assistant prose: an agent that writes "401 Unauthorized" in
// an answer about HTTP is not logged out.
func turnLoginErrorCode(agent AgentKind, res cliRunResult) string {
	if res.ErrMsg == "" || res.Cancelled {
		return ""
	}
	notLoggedIn := false
	switch agent {
	case AgentClaude:
		notLoggedIn = res.AuthFailed || strings.Contains(res.ErrMsg, claudeNotLoggedInText)
	case AgentCodex:
		notLoggedIn = strings.Contains(res.ErrMsg, codexUnauthorizedText)
	case AgentAgy:
		notLoggedIn = res.ErrMsg == acpNotSignedInMessage
	}
	if notLoggedIn {
		return turnErrorCodeNotLoggedIn
	}
	return ""
}
