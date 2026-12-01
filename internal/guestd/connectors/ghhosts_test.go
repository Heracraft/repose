package connectors

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/guestd/sysdep"
)

// ghDelivery is a live GitHub delivery that carries gh-user (App mode,
// DECISIONS I-1872).
func ghDelivery(name, login, token string) *hostdv1.ConnectorDelivery {
	d := githubDelivery(name, token, "acme/web\n", "")
	d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: connectors.GitHubGhUserFile, Value: []byte(login)})
	return d
}

// newGhHandler is a handler whose dev home exists, with the log kept.
func newGhHandler(t *testing.T) (*Handler, sysdep.Paths, *bytes.Buffer) {
	t.Helper()
	h, p := newTestHandler(t)
	var buf bytes.Buffer
	h.log = slog.New(slog.NewJSONHandler(&buf, nil))
	if err := os.MkdirAll(p.Home(), 0o755); err != nil {
		t.Fatal(err)
	}
	return h, p, &buf
}

func ghLink(p sysdep.Paths) string { return filepath.Join(p.Home(), ".config", "gh", "hosts.yml") }

func writeSet(t *testing.T, h *Handler, list ...*hostdv1.ConnectorDelivery) {
	t.Helper()
	if err := h.Write(context.Background(), list); err != nil {
		t.Fatal(err)
	}
}

// linkTarget is where ~/.config/gh/hosts.yml points, "" when it is not a
// symlink.
func linkTarget(t *testing.T, p sysdep.Paths) string {
	t.Helper()
	fi, err := os.Lstat(ghLink(p))
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return ""
	}
	dest, err := os.Readlink(ghLink(p))
	if err != nil {
		t.Fatal(err)
	}
	return dest
}

// A delivery with gh-user: hosts.yml under its directory, 0400, in gh's
// format; dev's ~/.config/gh/hosts.yml links to it; config.yml says
// version 1, so gh does not try to migrate the read-only file.
func TestGhHostsSymlinkCreated(t *testing.T) {
	h, p, logs := newGhHandler(t)
	writeSet(t, h, ghDelivery("github", "octo-cat", "ghu_tok1"), coolify("none", ""))

	want := filepath.Join(h.Dir(), "github", ghHostsFile)
	if got := linkTarget(t, p); got != want {
		t.Fatalf("link points at %q, want %q", got, want)
	}
	if m := mode(t, want); m != 0o400 {
		t.Fatalf("hosts.yml mode %o", m)
	}
	b, err := os.ReadFile(ghLink(p))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"github.com:\n", "    oauth_token: ghu_tok1\n", "    user: octo-cat\n", "    git_protocol: https\n", "    users:\n        octo-cat:\n            oauth_token: ghu_tok1\n"} {
		if !strings.Contains(string(b), line) {
			t.Fatalf("hosts.yml lacks %q:\n%s", line, b)
		}
	}
	if m := mode(t, filepath.Dir(ghLink(p))); m != 0o700 {
		t.Fatalf("~/.config/gh mode %o", m)
	}
	cfg, err := os.ReadFile(filepath.Join(filepath.Dir(ghLink(p)), "config.yml"))
	if err != nil || string(cfg) != "version: \"1\"\n" {
		t.Fatalf("config.yml %q, %v", cfg, err)
	}
	if strings.Contains(logs.String(), "ghu_tok1") || strings.Contains(logs.String(), "octo-cat") || strings.Contains(logs.String(), p.Root) {
		t.Fatalf("the log carries a token, login or path:\n%s", logs)
	}

	// The real gh, when it is on PATH, reads the token through the link
	// without writing.
	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Log("no gh on PATH; the file checks above stand")
		return
	}
	c := exec.Command(gh, "auth", "token", "--hostname", "github.com")
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + p.Home(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1"}
	out, err := c.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ghu_tok1" {
		t.Fatalf("gh auth token: %v\n%s", err, out)
	}
}

// A config.yml of the user's without a version keeps its lines and gains
// version 1; one with a version is not touched.
func TestGhHostsConfigVersionAdded(t *testing.T) {
	h, p, _ := newGhHandler(t)
	cfg := filepath.Join(filepath.Dir(ghLink(p)), "config.yml")
	_ = os.MkdirAll(filepath.Dir(cfg), 0o700)
	if err := os.WriteFile(cfg, []byte("aliases:\n    co: pr checkout\n    version: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok1"))
	b, _ := os.ReadFile(cfg)
	if string(b) != "aliases:\n    co: pr checkout\n    version: x\nversion: \"1\"\n" {
		t.Fatalf("config.yml:\n%s", b)
	}
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok2"))
	if b2, _ := os.ReadFile(cfg); !bytes.Equal(b, b2) {
		t.Fatalf("config.yml changed again:\n%s", b2)
	}
}

// A regular hosts.yml (a copy from login mode, or a gh auth login made
// on the machine) is replaced by the link.
func TestGhHostsRegularFileReplaced(t *testing.T) {
	h, p, _ := newGhHandler(t)
	_ = os.MkdirAll(filepath.Dir(ghLink(p)), 0o700)
	if err := os.WriteFile(ghLink(p), []byte("github.com:\n    oauth_token: gho_laptop\n    user: octocat\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok1"))
	if got := linkTarget(t, p); got != filepath.Join(h.Dir(), "github", ghHostsFile) {
		t.Fatalf("the regular file was not replaced by the link (target %q)", got)
	}
	if b, _ := os.ReadFile(ghLink(p)); strings.Contains(string(b), "gho_laptop") {
		t.Fatalf("the copied login is still read:\n%s", b)
	}
}

// Each push rewrites the file with the rotated token; the link stays.
func TestGhHostsTokenRotation(t *testing.T) {
	h, p, _ := newGhHandler(t)
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_old"))
	before, err := os.Lstat(ghLink(p))
	if err != nil {
		t.Fatal(err)
	}
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_new"))
	b, _ := os.ReadFile(ghLink(p))
	if !strings.Contains(string(b), "oauth_token: ghu_new") || strings.Contains(string(b), "ghu_old") {
		t.Fatalf("hosts.yml after rotation:\n%s", b)
	}
	after, err := os.Lstat(ghLink(p))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("the link was replaced on rotation: %v", err)
	}
}

// When gh-user goes (the mode left app, or the grant ended), the link and
// the file go; the connector itself stays.
func TestGhHostsRemovedWhenGhUserGoes(t *testing.T) {
	h, p, _ := newGhHandler(t)
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok1"))
	writeSet(t, h, githubDelivery("github", "ghu_tok1", "acme/web\n", ""))
	if _, err := os.Lstat(ghLink(p)); !os.IsNotExist(err) {
		t.Fatalf("the link outlived gh-user: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.Dir(), "github", ghHostsFile)); !os.IsNotExist(err) {
		t.Fatalf("hosts.yml outlived gh-user: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.Dir(), "github", connectors.TokenFile)); err != nil {
		t.Fatalf("the connector's token went too: %v", err)
	}

	// A delivery that keeps gh-user but loses its token (no live grant)
	// gives gh nothing either; the whole connector leaving does the same.
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok1"))
	writeSet(t, h, ghDelivery("github", "octocat", ""))
	if _, err := os.Lstat(ghLink(p)); !os.IsNotExist(err) {
		t.Fatalf("the link outlived the token: %v", err)
	}
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok1"))
	writeSet(t, h, coolify("none", ""))
	if _, err := os.Lstat(ghLink(p)); !os.IsNotExist(err) {
		t.Fatalf("the link outlived the connector: %v", err)
	}
}

// With no gh-user in the set, a hosts.yml of the user's own (a regular
// file, or a link elsewhere) is left alone.
func TestGhHostsUsersOwnLeftAlone(t *testing.T) {
	h, p, _ := newGhHandler(t)
	_ = os.MkdirAll(filepath.Dir(ghLink(p)), 0o700)
	own := []byte("github.com:\n    oauth_token: gho_own\n    user: octocat\n")
	if err := os.WriteFile(ghLink(p), own, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSet(t, h, githubDelivery("github", "ghu_tok1", "acme/web\n", ""))
	if b, err := os.ReadFile(ghLink(p)); err != nil || !bytes.Equal(b, own) || linkTarget(t, p) != "" {
		t.Fatalf("the user's hosts.yml changed: %v\n%s", err, b)
	}
	elsewhere := filepath.Join(p.Home(), "dotfiles-hosts.yml")
	_ = os.WriteFile(elsewhere, own, 0o600)
	_ = os.Remove(ghLink(p))
	if err := os.Symlink(elsewhere, ghLink(p)); err != nil {
		t.Fatal(err)
	}
	writeSet(t, h, githubDelivery("github", "ghu_tok1", "acme/web\n", ""))
	if linkTarget(t, p) != elsewhere {
		t.Fatal("the user's own link was removed")
	}
}

// A login that is not a GitHub username gives gh nothing, fails nothing
// else, and is not logged.
func TestGhHostsInvalidLoginRefused(t *testing.T) {
	for _, login := range []string{"", "-octocat", "octocat-", "octo--cat", "octo_cat", "octo cat", "octocat\n    user: evil", strings.Repeat("a", 40)} {
		h, p, logs := newGhHandler(t)
		writeSet(t, h, ghDelivery("github", login, "ghu_tok1"))
		if _, err := os.Lstat(ghLink(p)); !os.IsNotExist(err) {
			t.Fatalf("login %q: linked (%v)", login, err)
		}
		if _, err := os.Stat(filepath.Join(h.Dir(), "github", ghHostsFile)); !os.IsNotExist(err) {
			t.Fatalf("login %q: hosts.yml written", login)
		}
		if _, err := os.Stat(filepath.Join(h.Dir(), "github", connectors.TokenFile)); err != nil {
			t.Fatalf("login %q: the connector was not written: %v", login, err)
		}
		if login != "" && strings.Contains(logs.String(), login) {
			t.Fatalf("login %q is in the log:\n%s", login, logs)
		}
		if strings.Contains(logs.String(), "ghu_tok1") {
			t.Fatalf("the token is in the log:\n%s", logs)
		}
	}
	h, p, _ := newGhHandler(t)
	writeSet(t, h, ghDelivery("github", strings.Repeat("a", 39), "ghu_tok1"))
	if linkTarget(t, p) == "" {
		t.Fatal("a 39-character login was refused")
	}
}

// Two deliveries carry gh-user: the lowest name wins, whatever the order
// of the set, and only it gets a hosts.yml.
func TestGhHostsTwoCarriers(t *testing.T) {
	for _, order := range [][2]string{{"github", "github-work"}, {"github-work", "github"}} {
		h, p, _ := newGhHandler(t)
		a := ghDelivery(order[0], "user-"+order[0], "ghu_"+strings.ReplaceAll(order[0], "-", "_"))
		b := ghDelivery(order[1], "user-"+order[1], "ghu_"+strings.ReplaceAll(order[1], "-", "_"))
		b.ConnectorId = "0193d000-0000-7000-8000-0000000000bb"
		writeSet(t, h, a, b)
		if got := linkTarget(t, p); got != filepath.Join(h.Dir(), "github", ghHostsFile) {
			t.Fatalf("order %v: link %q", order, got)
		}
		if _, err := os.Stat(filepath.Join(h.Dir(), "github-work", ghHostsFile)); !os.IsNotExist(err) {
			t.Fatalf("order %v: the second carrier got a hosts.yml", order)
		}
		if b, _ := os.ReadFile(ghLink(p)); !strings.Contains(string(b), "user: user-github\n") {
			t.Fatalf("order %v: hosts.yml:\n%s", order, b)
		}
	}
}

// After a boot the tmpfs is empty and the link dangles: Restore removes
// it; a link that still resolves stays.
func TestGhHostsRestoreRemovesDanglingLink(t *testing.T) {
	h, p, _ := newGhHandler(t)
	writeSet(t, h, ghDelivery("github", "octocat", "ghu_tok1"))
	h.Restore()
	if linkTarget(t, p) == "" {
		t.Fatal("Restore removed a live link")
	}
	if err := os.RemoveAll(h.Dir()); err != nil {
		t.Fatal(err)
	}
	h.Restore()
	if _, err := os.Lstat(ghLink(p)); !os.IsNotExist(err) {
		t.Fatalf("a dangling link survived Restore: %v", err)
	}
}

// A delivery may not carry a file named hosts.yml: guestd writes it.
func TestGhHostsFileNameReserved(t *testing.T) {
	d := githubDelivery("github", "ghu_tok1", "acme/web\n", "")
	d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: ghHostsFile, Value: []byte("x")})
	if err := Validate([]*hostdv1.ConnectorDelivery{d}); sysdep.CodeOf(err) != sysdep.CodeInvalidArgument {
		t.Fatalf("a delivery file named hosts.yml: %v", err)
	}
}
