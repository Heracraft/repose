package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/heracraft/repose/internal/connectors"
)

// RepositoriesFile is the file a connector's delivery carries with the
// repositories its token reaches, one owner/repo per line (DECISIONS
// I-1860: GitHub answers git through a helper scoped to its
// installation's repositories).
const RepositoriesFile = "repositories"

// gitCredential is `repose-mcp git-credential CONNECTOR ACTION`, which
// git runs as a credential helper. For `get` with a host and path the
// connector reaches, it prints the connector's current token, read from
// its file at each call so a rotation never touches env. For anything
// else it prints nothing, and git asks its next helper: gh, with the
// login carried from the laptop, or in App mode the token of the delivery
// that carries `gh-user` (DECISIONS I-1872). With no token it prints the
// delivery's ask line, if any, on stderr: in App mode with no grant, so
// the agent learns to ask (I-1910). It always exits 0, as git expects of
// a helper with no answer.
func gitCredential(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 2 || !connectors.ValidName(args[0]) {
		return 0
	}
	if args[1] != "get" {
		return 0 // store and erase: the token is repose's to rotate
	}
	req := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(stdin, 64<<10))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		req[k] = v
	}
	dir := filepath.Join(connectorsDir(), args[0])
	if req["protocol"] != "https" || req["host"] == "" {
		return 0
	}
	repo := strings.TrimSuffix(strings.Trim(req["path"], "/"), ".git")
	if strings.Count(repo, "/") != 1 {
		return 0
	}
	if host, err := os.ReadFile(filepath.Join(dir, "git-host")); err == nil && strings.TrimSpace(string(host)) != req["host"] {
		return 0
	} else if err != nil && req["host"] != "github.com" {
		return 0
	}
	if relayedGitHub(args[0]) {
		// A relayed grant (DECISIONS I-1982): guestd relays every request
		// about an owner a grant covers, so git asks a helper only when
		// GitHub refused a request that went without a credential. No
		// helper has a credential to give: name repo with the narrow scope
		// command (I-2088), and tell git to stop asking.
		if ask, err := os.ReadFile(filepath.Join(dir, connectors.GitHubAskFile)); err == nil && len(strings.TrimSpace(string(ask))) > 0 {
			_, _ = fmt.Fprintln(stderr, connectors.GitHubRepoMessage(connectors.ErrNoGrant, args[0], repo))
		} else {
			_, _ = fmt.Fprintf(stderr, "The %s grant on this machine does not reach %s. Ask for it: repose-ask --grant %s --scope repo:edit:%s \"<why>\" (or repo:read:%s).\n", args[0], repo, args[0], repo, repo)
		}
		_, _ = fmt.Fprintln(stdout, "quit=1")
		return 0
	}
	// Multi-org unified GitHub grants carry a per-repository token map so
	// git gets the right org's scoped token for each repository.
	if raw, err := os.ReadFile(filepath.Join(dir, connectors.GitHubRepoTokensFile)); err == nil {
		var byRepo map[string]string
		if json.Unmarshal(raw, &byRepo) == nil {
			if rt := strings.TrimSpace(byRepo[strings.ToLower(repo)]); rt != "" && !strings.ContainsAny(rt, "\r\n") {
				_, _ = fmt.Fprintf(stdout, "username=x-access-token\npassword=%s\n", rt)
				return 0
			}
		}
	}
	tok, err := os.ReadFile(filepath.Join(dir, connectors.TokenFile))
	t := strings.TrimSpace(string(tok))
	if err != nil || t == "" || strings.ContainsAny(t, "\r\n") {
		if ask, err := os.ReadFile(filepath.Join(dir, connectors.GitHubAskFile)); err == nil && len(strings.TrimSpace(string(ask))) > 0 {
			_, _ = fmt.Fprintln(stderr, connectors.GitHubRepoMessage(connectors.ErrNoGrant, args[0], repo))
		}
		return 0
	}
	list, err := os.ReadFile(filepath.Join(dir, RepositoriesFile))
	if err != nil {
		return 0
	}
	found := false
	for _, l := range strings.Split(string(list), "\n") {
		if strings.EqualFold(strings.TrimSpace(l), repo) {
			found = true
			break
		}
	}
	if !found {
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "username=x-access-token\npassword=%s\n", t)
	return 0
}

// connectorsDir is /run/repose/connectors; REPOSE_CONNECTORS_DIR moves it
// (tests).
func connectorsDir() string {
	if d := os.Getenv("REPOSE_CONNECTORS_DIR"); d != "" {
		return d
	}
	return connectors.GuestDir
}

// relayedGitHub reports whether name is a GitHub connector the api
// relays, as mcp.json says.
func relayedGitHub(name string) bool {
	b, err := os.ReadFile(filepath.Join(connectorsDir(), "mcp.json"))
	if err != nil {
		return false
	}
	var gf connectors.GuestFile
	if json.Unmarshal(b, &gf) != nil {
		return false
	}
	e, ok := gf.Connectors[name]
	return ok && e.Kind == connectors.KindGitHub && e.Transport == connectors.TransportRelay
}
