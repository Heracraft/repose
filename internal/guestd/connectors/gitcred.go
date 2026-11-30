package connectors

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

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
// any other, so git asks the next helper, `gh` with the user's own login.
// useHttpPath gives the helper the repository's path. No GH_TOKEN is set,
// so gh keeps the carried login.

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
		b.WriteString("\thelper = !gh auth git-credential\n")
	}
	return b.String()
}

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
	if text == "" {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return sysdep.Errf(sysdep.CodeInternal, "remove connectors git config: %w", err)
		}
		return nil
	}
	if err := sysdep.WriteFileAtomic(p, []byte(text), 0o644, 0, 0); err != nil {
		return sysdep.Errf(sysdep.CodeInternal, "write connectors git config: %w", err)
	}
	return nil
}
