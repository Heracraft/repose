//go:build !desktopd

package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// quietAllowed are the strings outside a failure path that may still name
// a repose command, each with why (DECISIONS I-484). The key is
// file:function:the string's first 40 characters.
var quietAllowed = map[string]string{
	"frozen.go:notFrozenLine: has no TPM chip, so you decide whether ":            "unblocks: the machine keeps its memory until its owner makes this choice, and nothing else on the screen names it (I-2722)",
	"connectors.go:nextLine:`repose connectors check ":                            "the connector does not work until its setup at the provider is made and checked; the api's next step names the setup (rv-cli P2-3)",
	"frozen.go:notAnsweringLine:not answering for %s. `repose start %s` ":         "a failure: the machine has hung, and the restart that brings it back loses its memory, which the user decides (I-1652)",
	"helptopics.go:unknownTopicMessage:\n`repose help` lists the commands and to": "a refusal: exit 2, no command or help topic of that name (I-635)",
	"sync.go:mergeMessage: (repose sync)":                                         "the subject of the merge commit a sync makes on the guest (I-574), not output",
	"repoconfig.go:lastRepoConfigStands:%s did not build last time (revision %s:": "a failure: the last build of this repose.nix failed",
	"repoconfig.go:applyRepoConfig:%s was not applied (%s). `repose config ":      "a refusal: the api refused the repose.nix",
	"repoconfig.go:applyRepoConfig:Could not send %s (%s); the machine keep":      "a failure: the repose.nix could not be sent",
	"mux_herdr.go:herdrFocusScript:%s has no checkout %s. `repose run --on ":      "a refusal: exit 2, the machine has no such checkout (herdr)",
	"checkout.go:noCheckoutMsg:%s has no checkout %s. `repose run --on ":          "a refusal: exit 2, the machine has no such checkout",
	"mux_herdr.go:herdrFocusNamedScript:%s has no agent %s. `repose ps %s` lists": "a refusal: exit 2, the herdr session has no such agent",
	"run.go:attachNamedCommand:%s has no window %s. `repose ps %s` list":          "a refusal: exit 2, the session has no such window",
	"buildprogress.go:printApplied:Built revision %s. It changes the kernel":      "the change does nothing until a restart the user times",
	"stop_left.go:withStopLeft: Run `repose start ":                               "the fetch the line counts fails on a stopped machine with ssh's `Permission denied (publickey)`, which reads as a broken key (review 2026-12-08, I-2072)",
	"restore.go:writeDestroyedTable:A live project is called %s; this one co":     "the plain `repose restore NAME` is wrong for this row",
	"status.go:writeStatus:  repose's service on the machine is not":              "a failure that status reports",
	"hosts.go:hostExpiredLine:never finished installing. Remove it and":           "a failure: the host's install died and it can no longer join, and starting over is the only way back (ENG-60)",
	"hosts.go:hostExpiredLine:, then repose host add":                             "the same failure line's second half (ENG-60)",
	"run.go:ensureRunningFrom:. `repose stop ":                                    "cut from a failed stop's reason, never printed (I-730)",
	"hosts.go:HostRmLocalCmd:%s is still on your account, with %s. Re":            "unblocks: the removal leaves a host holding machines that have nowhere to run, and until it goes the machines cannot be destroyed and no replacement can be added (I-1440)",
	"status.go:diskFullLine:%s; `repose resize %s %dG` grows it":                  "a full disk fails writes, a loss the user cannot undo (I-567)",
	"lifecycle.go:destroyOne:`repose rm %s` tries again.":                         "the failed destroy's next step, passed to opFailed",
	"inputproxy.go:files:%s is %s; dropped files are copied up to":                "a refusal: the dropped file is too large",
	"creds.go:skippedCredNotice: login an earlier repose run copied to t":         "says why a copy was removed",
	"sync.go:Warnings:Removed the .env file an earlier repose ":                   "says why a copy was removed",
	"sync.go:Warnings:Removed the %d .env files an earlier rep":                   "says why a copy was removed",
	"logins.go:loginsHeader:Copied at each repose run, for every pro":             "names when, not what to type",
	"logins.go:loginsHeader: at each repose run (its own list)":                   "names when, not what to type",
	"logins.go:loginsHeader: at each repose run (the shared list)":                "names when, not what to type",
	"secrets.go:SecretsListCmd:Copied from this laptop at each repose r":          "names when, not what to type",
	"questions.go:QuestionsCmd:Waiting at a prompt in their terminal; `":          "the header of rows only run -w answers; it replaced the line that said reply can't (I-639)",
	"cert.go:refreshSSHAccess:Could not renew your SSH certificate for":           "a failure",
	"login.go:setUpPlainSSH:warning: could not write ~/.ssh/repose/c":             "a failure",
	"run.go:failedStart:Fix it with `repose config edit %s`.\n":                   "a failure: the config did not build",
	"payment.go:namePlanFix: is using it. `repose stop ":                          "a refusal: exit 7, the gate's plan_limit (I-610)",
	"payment.go:namePlanFix: are using it. `repose stop ":                         "a refusal: exit 7, the gate's plan_limit for several machines (I-633)",
	"resize_class.go:fixOr:`repose stop %s` frees it":                             "a refusal: exit 7, the plan's memory (I-610)",
	"carry_mcp.go:mcpLines: repose mcp forward NAME runs one from h":              "unblocks: a server was left on the laptop (I-556, I-557)",
	"carry_mcp.go:mcpLines: repose mcp forward ":                                  "unblocks: a server was left on the laptop (I-556, I-557)",
	"carry_mcp.go:mcpLines: repose mcp forward NAME runs ":                        "unblocks: a server was left on the laptop (I-556, I-557)",
	"carry_mcp.go:mcpLines:, which the machine lacks. repose config":              "unblocks: a carried server's command is missing (I-556)",
	"carry_mcp.go:mcpLines: Set it from your laptop's value with re":              "unblocks: a carried server lacks its secret (I-556)",
	"carry_mcp.go:mcpLines: Set them from your laptop's values with":              "unblocks: carried servers lack their secrets (I-556)",
	"carry_mcp.go:mcpLines: Set each with repose secrets set NAME.":               "unblocks: carried servers lack their secrets (I-556)",
	"carry_mcp.go:mcpLines: from your laptop's values with repose s":              "unblocks: carried servers lack their secrets (I-556)",
	"carry_env.go:scanEnvCloudKeys:Warning: %s %s cloud keys (%s). Use `rep":    "security warning: carried .env files copy long-lived cloud keys onto the machine; names connectors and how to stop copying .env, printed once via carryNoter (I-2805)",
	"firstrun.go:refusal:Cloud at %s, or %d days free: repose hos":                "a refusal: exit 7, no plan and no host, and this names the two ways in (I-1750, I-1814)",
	"firstrun.go:refusal:, or run repose host add":                                "a refusal: exit 7, no plan and no host, and this names the two ways in (I-1750, I-1814)",
	"firstrun.go:waitForFirstHost:), then run repose host add.":                   "unblocks: the step the user just chose, which the run waits on (I-1750)",
	"firstrun.go:thisComputerLine:To use this MacBook instead, run repose ":       "unblocks: the same step on this computer, with the lid's cost (I-1750)",
	"firstrun.go:thisComputerLine:To use this laptop instead, run repose h":       "unblocks: the same step on this computer, with the lid's cost (I-1750)",
	"firstrun.go:thisComputerLine:To use this computer instead, run repose":       "unblocks: the same step on this computer (I-1750)",
}

// quietFailureCalls are the calls whose string arguments are a failure or
// a refusal, where the next command belongs (I-153).
var quietFailureCalls = map[string]bool{
	"exitf": true, "exitCausef": true, "opFailed": true, "withNext": true, "Errorf": true, "New": true,
}

// quietFailureFuncs are functions whose every string is a failure, a
// refusal or help text: error builders, cobra command definitions.
var quietFailureFuncs = map[string]bool{
	"notRunningMessage": true, "nextAfterFailedStart": true, "again": true,
	"waitForSSH": true, "briefErr": true, "Error": true, "ReadPNG": true,
	"exitCodeFor": true, // the login and rate-limit refusals
	// A download that did not finish, and the install step that
	// continues it: `repose host add` already minted the host, so the
	// plain command would be refused by the one-host limit (ENG-117).
	"macInstallFailed": true,
	"applyScript":      true, // a shell script run on the guest, not output
	// The api's refusals as sentences, the unknown project, the project
	// cap and a failed revoke (I-623, I-627).
	"apiErrorExit": true, "noSuchProjectMessage": true, "projectLimitMessage": true,
}

// reposeCommand finds "repose NAME" past the string's start; at its start
// it is a message's own prefix ("repose paste needs xclip").
var reposeCommand = regexp.MustCompile("(.)repose ([a-z][a-z-]*)")

// namesCommand is whether s names a repose command to run.
func namesCommand(s string, commands map[string]bool) bool {
	for _, m := range reposeCommand.FindAllStringSubmatch(s, -1) {
		if commands[m[2]] {
			return true
		}
	}
	return false
}

// TestSuccessOutputNamesNoCommand holds what a command prints when it
// worked, and what a listing prints, to what happened (DECISIONS I-484).
// A string naming a `repose ...` command fails here unless it is an
// argument of a failure call (quietFailureCalls), cobra help text, or in
// quietAllowed with why. Stderr is not exempt: run and attach print notes
// there too, and a note for something that worked is held to the same rule. The next command belongs on
// failures and refusals, where the user is stuck (I-153); on a success
// line it is a lesson the user did not ask for, printed every time.
func TestSuccessOutputNamesNoCommand(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	commands := map[string]bool{}
	for _, c := range docsRoot().Commands() {
		commands[c.Name()] = true
		for _, a := range c.Aliases {
			commands[a] = true
		}
	}
	fset := token.NewFileSet()
	seen := map[string]bool{}
	var bad []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || quietFailureFuncs[fn.Name.Name] || isCobraCmd(fn.Name.Name) {
				continue
			}
			var stack []ast.Node
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil || !namesCommand(s, commands) || onFailurePath(stack) {
					return true
				}
				key := name + ":" + fn.Name.Name + ":" + firstN(s, 40)
				seen[key] = true
				if _, ok := quietAllowed[key]; !ok {
					bad = append(bad, fset.Position(lit.Pos()).String()+" "+strconv.Quote(s)+"\n    key "+strconv.Quote(key))
				}
				return true
			})
		}
	}
	sort.Strings(bad)
	for _, b := range bad {
		t.Errorf("names a repose command outside a failure: %s", b)
	}
	if len(bad) > 0 {
		t.Log("Say what happened and stop: a next command goes on a failure or refusal only (DECISIONS I-484).\n" +
			"If the user cannot get the result without that command (a kernel change that waits for a restart),\n" +
			"add the key to quietAllowed with why.")
	}
	for key := range quietAllowed {
		if !seen[key] {
			t.Errorf("quietAllowed has %q, which no longer matches a string; remove it", key)
		}
	}
}

// onFailurePath is whether the literal at the top of stack is an argument
// of a failure call, a write to stderr, or cobra help text.
func onFailurePath(stack []ast.Node) bool {
	for i := len(stack) - 2; i >= 0; i-- {
		switch v := stack[i].(type) {
		case *ast.CallExpr:
			name := callName(v.Fun)
			if quietFailureCalls[name] {
				return true
			}
		case *ast.KeyValueExpr:
			if k, ok := v.Key.(*ast.Ident); ok {
				switch k.Name {
				case "Use", "Short", "Long", "Example":
					return true
				}
			}
		}
	}
	return false
}

// isCobraCmd is a newXCmd function: its strings are help and flag text.
func isCobraCmd(name string) bool {
	return strings.HasPrefix(name, "new") && strings.HasSuffix(name, "Cmd")
}

func callName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// cliUnasked is the CLI's twin of apps/web/src/lib/unasked.ts: phrasings
// of help nobody asked for (DECISIONS I-485).
var cliUnasked = regexp.MustCompile(`(?i)\b(nothing to type|don'?t worry|no need to worry|that'?s it|that'?s all|you'?re all set|you can now|simply|just (run|type|open|click)|in other words|happy (coding|hacking))\b`)

// TestCLIReassures fails on a CLI string that reassures or narrates
// instead of stating what happened (DECISIONS I-485).
func TestCLIReassures(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if s, err := strconv.Unquote(lit.Value); err == nil {
				if m := cliUnasked.FindString(s); m != "" {
					t.Errorf("%s: %q says %q (DECISIONS I-485)", fset.Position(lit.Pos()), s, m)
				}
			}
			return true
		})
	}
}
