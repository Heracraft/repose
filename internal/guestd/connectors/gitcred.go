package connectors

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// The GitHub connector's git path (proposal §11.4, DECISIONS I-1860): for
// each GitHub connector in the set, guestd writes a credential helper into
// /run/repose/connectors/gitconfig, which the base's system git config
// includes; the file resets GitHub's helpers and lists repose's before
// `gh auth git-credential`. git asks the
// helpers in order: `repose-mcp git-credential NAME` answers only for a
// repository its installation reaches (the `repositories` file), with the
// token read from the `token` file at each call, and prints nothing for
// any other, so git asks the next helper, `gh`. useHttpPath gives the
// helper the repository's path. No GH_TOKEN is set. In `login` mode gh
// answers with the login carried from the laptop; in App mode (DECISIONS
// I-1872) nothing is carried, and gh answers with the token of the
// delivery that carries `gh-user`, whose hosts.yml dev's
// ~/.config/gh/hosts.yml links to (ghhosts.go).

// GitConfigName is the file under the connectors directory the base's
// /etc/gitconfig includes.
const GitConfigName = "gitconfig"

// gitHostFile, in a delivery's files, names the git host the helper is
// for (host[:port]); without it the host is github.com.
const gitHostFile = "git-host"

// GitConfig is the include file's text for list: one credential helper per
// GitHub connector, by name, for its git host. Empty when there is none.
func GitConfig(list []*hostdv1.ConnectorDelivery) string {
	byHost := map[string][]string{}
	relayed := map[string]bool{}
	for _, c := range list {
		if c.GetKind() != string(connectors.KindGitHub) || !connectors.ValidName(c.GetName()) {
			continue
		}
		host := "github.com"
		for _, f := range c.GetFiles() {
			if f.GetName() == gitHostFile {
				if h := strings.TrimSpace(string(f.GetValue())); validGitHost(h) {
					host = h
				}
			}
		}
		byHost[host] = append(byHost[host], c.GetName())
		if host == "github.com" && c.GetTransport() == string(connectors.TransportRelay) {
			relayed[host] = true
		}
	}
	if len(byHost) == 0 {
		return ""
	}
	hosts := make([]string, 0, len(byHost))
	for h := range byHost {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	var b strings.Builder
	b.WriteString("# Written by guestd from the machine's connectors (DECISIONS I-1860).\n")
	for _, h := range hosts {
		names := byHost[h]
		sort.Strings(names)
		// The empty helper resets the list, so the order holds wherever
		// the base puts the include (NixOS sorts /etc/gitconfig's
		// sections): repose's helpers, then gh's, then the user's own.
		b.WriteString("[credential \"https://" + h + "\"]\n\tuseHttpPath = true\n\thelper =\n")
		for _, n := range names {
			b.WriteString("\thelper = !repose-mcp git-credential " + n + "\n")
		}
		if !relayed[h] {
			// A relayed grant's helper always has the last word (it says
			// how to get a grant, then tells git to stop): gh's would only
			// answer with the placeholder in its hosts.yml.
			b.WriteString("\thelper = !gh auth git-credential\n")
		}
	}
	if _, ok := byHost["github.com"]; ok {
		// No machine holds an SSH key for GitHub (I-247), so a remote in
		// SSH form, the agent's clone or a submodule, goes over HTTPS,
		// where the grant is (DECISIONS I-1984).
		b.WriteString("[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n\tinsteadOf = ssh://git@github.com/\n")
	}
	if relayed["github.com"] {
		// git reaches github.com through guestd, which relays it with the
		// grant's sealed child (DECISIONS I-1982).
		b.WriteString("[http \"https://github.com/\"]\n\tproxy = " + GitHubProxyURL + "\n\tsslCAInfo = " + filepath.Join(connectors.GuestDir, ghProxyCAFile) + "\n")
	}
	return b.String()
}

// GitHubProxyURL is guestd's loopback proxy as git and gh name it.
var GitHubProxyURL = "http://127.0.0.1:" + strconv.Itoa(connectors.GuestPort)

func validGitHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != ':' {
			return false
		}
	}
	return true
}

// writeGitConfig writes the include file for list (0644 root: dev's git
// reads it; it holds no secret), or removes it when no GitHub connector
// is left.
func (h *Handler) writeGitConfig(list []*hostdv1.ConnectorDelivery) error {
	p := filepath.Join(h.Dir(), GitConfigName)
	text := GitConfig(list)
	for _, c := range list {
		if c.GetKind() == string(connectors.KindGitHub) && c.GetTransport() == string(connectors.TransportRelay) {
			// The CA git is told to trust is in place before git is told
			// to use the proxy.
			h.writeGitHubProxyCA()
			break
		}
	}
	if text == "" {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return sysdep.Errf(sysdep.CodeInternal, "remove connectors git config: %w", err)
		}
		return nil
	}
	if err := sysdep.WriteFileAtomic(p, []byte(text), 0o644, 0, 0); err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "write connectors git config: %w", err)
	}
	h.cleanGhSetupGit()
	return nil
}

// ghSetupGitCleanup takes out of dev's ~/.gitconfig what `gh auth
// setup-git` (and `gh auth login`) writes for GitHub: an empty `helper =`,
// which would reset the system's list and with it the connector's helper,
// and gh's own line, which the system config already has after it. The
// NixOS base runs the same at login (git.nix, I-526); on both bases guestd
// runs it at each push that carries a GitHub connector, about hourly.
const ghSetupGitCleanup = `g="$HOME/.gitconfig"
[ -f "$g" ] && [ ! -L "$g" ] || exit 0
gh='^!(/nix/store/[^ ]*gh[^ ]*|/usr/bin/gh|/usr/local/bin/gh|gh) auth git-credential$'
for h in https://github.com https://gist.github.com; do
  k="credential.$h.helper"
  v=$(git config --file "$g" --get-all "$k" 2>/dev/null) || continue
  printf '%s\n' "$v" | grep -qE "$gh" || continue
  git config --file "$g" --unset-all "$k" "$gh"
  git config --file "$g" --unset-all "$k" '^$' || true
done
`

// cleanGhSetupGit runs ghSetupGitCleanup as dev; a failure costs only
// that git asks gh first, which is what the user set up.
func (h *Handler) cleanGhSetupGit() {
	if h.run == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := h.run.Run(ctx, sysdep.RunSpec{
		Argv:      []string{"bash", "-c", ghSetupGitCleanup},
		User:      "dev",
		Env:       sysdep.DevEnv(h.paths, "dev"),
		MaxOutput: 4 << 10,
	})
	if err != nil || res.ExitCode != 0 {
		h.log.Warn("gh's git helper not taken out of ~/.gitconfig", "event", "write_connectors")
	}
}
