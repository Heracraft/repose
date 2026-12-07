package connectors

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// gh in App mode (DECISIONS I-1872): the GitHub delivery that carries a
// `gh-user` file (the GitHub login) gives gh its login. guestd writes
// <name>/hosts.yml (0400 dev) from that login and the delivery's token
// (on a relayed delivery, I-1982, the word repose-connector in its place),
// and makes dev's ~/.config/gh/hosts.yml a symlink to it, so the token
// stays on the tmpfs and out of snapshots. The file is rewritten at each
// push, since the token rotates; gh reads it at each call. A regular file
// or another link at ~/.config/gh/hosts.yml (a login copied in `login`
// mode, or a `gh auth login` on the machine) is replaced: modes never mix.
// When no delivery carries `gh-user`, the link goes, but only while it
// still points into the connectors directory.
//
// gh writes hosts.yml when it migrates a config dir to multi-account
// (gh 2.40+), which it does whenever ~/.config/gh/config.yml has no
// `version: "1"`; through the link that write meets a 0400 file and every
// gh command fails. So guestd writes the multi-account shape and adds
// `version: "1"` to config.yml (creating it when missing), which is what
// gh's own migration would write there.

// ghHostsFile is the file under the delivery's directory dev's
// ~/.config/gh/hosts.yml links to.
const ghHostsFile = connectors.GhHostsFile

// ghLoginRe is GitHub's username rule: alphanumerics and single hyphens,
// neither first nor last; the length (at most 39) is checked apart.
var ghLoginRe = regexp.MustCompile(`^[A-Za-z0-9]+(-[A-Za-z0-9]+)*$`)

// ghTokenRe is the token's alphabet (gho_, ghu_, ghs_ and the like), so
// it goes into YAML as a plain scalar.
var ghTokenRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func validGhLogin(s string) bool { return len(s) <= 39 && ghLoginRe.MatchString(s) }

// ghHostsFor picks the delivery whose hosts.yml gh uses: of the GitHub
// deliveries carrying `gh-user`, the lowest name (the api sends one). It
// returns that name and the file's text, or "" and nil when none carries
// it, the login is not a GitHub username, or the delivery has no token
// (no live grant). Several carriers, and a refused login, are logged as
// the event only.
func (h *Handler) ghHostsFor(list []*hostdv1.ConnectorDelivery) (string, []byte) {
	var carriers []*hostdv1.ConnectorDelivery
	for _, c := range list {
		if c.GetKind() != string(connectors.KindGitHub) {
			continue
		}
		for _, f := range c.GetFiles() {
			if f.GetName() == connectors.GitHubGhUserFile {
				carriers = append(carriers, c)
				break
			}
		}
	}
	if len(carriers) == 0 {
		return "", nil
	}
	sort.Slice(carriers, func(i, j int) bool { return carriers[i].GetName() < carriers[j].GetName() })
	if len(carriers) > 1 {
		h.log.Warn("several GitHub connectors carry a gh login; the first by name is used", "event", "write_connectors", "count", len(carriers))
	}
	c := carriers[0]
	var login, token string
	for _, f := range c.GetFiles() {
		switch f.GetName() {
		case connectors.GitHubGhUserFile:
			login = strings.TrimSpace(string(f.GetValue()))
		case connectors.TokenFile:
			token = strings.TrimSpace(string(f.GetValue()))
		}
	}
	if !validGhLogin(login) {
		h.log.Warn("a GitHub connector's gh login is not a GitHub username; gh gets no login", "event", "write_connectors", "connector_id", c.GetConnectorId())
		return "", nil
	}
	if c.GetTransport() == string(connectors.TransportRelay) {
		// A relayed grant (DECISIONS I-1982): gh holds a word, not a
		// token, and reaches GitHub through guestd, which drops it and
		// relays the call; the proxy adds the token.
		token = ""
		if c.GetGrant() == connectors.GrantLive && len(c.GetSealed()) > 0 {
			token = connectors.GitHubPlaceholderToken
		}
	}
	if token == "" {
		return "", nil
	}
	if !ghTokenRe.MatchString(token) {
		h.log.Warn("a GitHub connector's token is not one word; gh gets no login", "event", "write_connectors", "connector_id", c.GetConnectorId())
		return "", nil
	}
	// The multi-account shape gh 2.40+ writes with insecure storage, which
	// keeps the host-level keys older gh reads.
	text := "github.com:\n" +
		"    users:\n" +
		"        " + login + ":\n" +
		"            oauth_token: " + token + "\n" +
		"    oauth_token: " + token + "\n" +
		"    user: " + login + "\n" +
		"    git_protocol: https\n"
	return c.GetName(), []byte(text)
}

// ghConfigDir is dev's ~/.config/gh.
func (h *Handler) ghConfigDir() string { return filepath.Join(h.paths.Home(), ".config", "gh") }

// linkGhHosts points dev's ~/.config/gh/hosts.yml at name's hosts.yml, or,
// with name "", removes the link if it still points into the connectors
// directory. Dev's home is dev's: a failure here is logged and costs only
// gh's login, never the rest of the set.
func (h *Handler) linkGhHosts(name string) {
	link := filepath.Join(h.ghConfigDir(), ghHostsFile)
	if name == "" {
		h.unlinkGhHosts(link, false)
		return
	}
	if err := h.linkGhHostsTo(link, filepath.Join(h.Dir(), name, ghHostsFile)); err != nil {
		h.log.Warn("gh's login not linked into the home", "event", "write_connectors")
	}
}

// unlinkGhHosts removes link when it is a symlink into the connectors
// directory (and, with danglingOnly, only when its target is gone).
// Anything else there is the user's and stays.
func (h *Handler) unlinkGhHosts(link string, danglingOnly bool) {
	fi, err := os.Lstat(link)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return
	}
	dest, err := os.Readlink(link)
	if err != nil || !strings.HasPrefix(dest, h.Dir()+string(filepath.Separator)) {
		return
	}
	if danglingOnly {
		if _, err := os.Stat(link); err == nil {
			return
		}
	}
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		h.log.Warn("gh's login link not removed from the home", "event", "write_connectors")
	}
}

func (h *Handler) linkGhHostsTo(link, target string) error {
	home := h.paths.Home()
	if _, err := os.Stat(home); err != nil {
		return err
	}
	for _, d := range []struct {
		path string
		mode os.FileMode
	}{{filepath.Join(home, ".config"), 0o755}, {h.ghConfigDir(), 0o700}} {
		if _, err := os.Stat(d.path); os.IsNotExist(err) {
			if err := os.Mkdir(d.path, d.mode); err != nil {
				return err
			}
			if err := os.Lchown(d.path, h.uid, h.gid); err != nil && !os.IsPermission(err) {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	if err := h.ghConfigVersion(); err != nil {
		return err
	}
	if dest, err := os.Readlink(link); err == nil && dest == target {
		return nil
	}
	// A new link renamed over the old path: gh never sees the file missing,
	// and a regular file there is replaced in the same step.
	tmp := filepath.Join(h.ghConfigDir(), ".hosts.yml.repose-tmp")
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Lchown(tmp, h.uid, h.gid); err != nil && !os.IsPermission(err) {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, link); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ghConfigVersion makes dev's ~/.config/gh/config.yml say `version: "1"`,
// so gh does not migrate the read-only hosts.yml: it writes the file
// when it is missing, and adds the line to a file without a top-level
// `version:`. A config.yml that is a link is the user's and stays.
func (h *Handler) ghConfigVersion() error {
	p := filepath.Join(h.ghConfigDir(), "config.yml")
	fi, err := os.Lstat(p)
	switch {
	case os.IsNotExist(err):
		return sysdep.WriteFileAtomic(p, []byte("version: \"1\"\n"), 0o600, h.uid, h.gid)
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "version:") {
			return nil
		}
	}
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		b = append(b, '\n')
	}
	return sysdep.WriteFileAtomic(p, append(b, "version: \"1\"\n"...), fi.Mode().Perm(), h.uid, h.gid)
}
