package connectors

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/connectors"
	fakegh "github.com/heracraft/repose/internal/fakes/github"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func githubDelivery(name, token, repos, host string) *hostdv1.ConnectorDelivery {
	d := &hostdv1.ConnectorDelivery{Name: name, ConnectorId: "0193d000-0000-7000-8000-0000000000aa", Kind: "github", Transport: "direct",
		Grant: connectors.GrantLive, GrantExpiresUnix: 1893456000, State: connectors.StateOK, UpstreamMcp: connectors.GitHubMCPURL,
		DirectOrigin: "https://api.githubcopilot.com", DirectHeader: "Authorization", DirectFormat: "Bearer %s", Scope: "editor", EnvDefault: true}
	if token != "" {
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: connectors.TokenFile, Value: []byte(token)},
			&hostdv1.ConnectorFile{Name: connectors.GitHubRepositoriesFile, Value: []byte(repos)})
	}
	if host != "" {
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: gitHostFile, Value: []byte(host)})
	}
	return d
}

// The include file: one helper per GitHub connector, nothing for others,
// removed when no GitHub connector is left.
func TestGitConfigWrittenAndRemoved(t *testing.T) {
	h, _ := newTestHandler(t)
	ctx := context.Background()
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{githubDelivery("github", "ghs_x", "acme/web\n", ""), githubDelivery("github-work", "", "", ""), coolify("none", "")}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(h.Dir(), GitConfigName))
	if err != nil {
		t.Fatal(err)
	}
	want := "[credential \"https://github.com\"]\n\tuseHttpPath = true\n\thelper =\n\thelper = !repose-mcp git-credential github\n\thelper = !repose-mcp git-credential github-work\n\thelper = !gh auth git-credential\n"
	if !strings.Contains(string(b), want) || strings.Contains(string(b), "coolify") || strings.Contains(string(b), "ghs_") || strings.Contains(string(b), "proxy") {
		t.Fatalf("gitconfig:\n%s", b)
	}
	// ENG-394, DECISIONS I-1984: no machine holds an SSH key, so GitHub's
	// SSH remotes go over HTTPS, where the grant is.
	if !strings.Contains(string(b), "[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n\tinsteadOf = ssh://git@github.com/\n") {
		t.Fatalf("gitconfig:\n%s", b)
	}
	if m := mode(t, filepath.Join(h.Dir(), GitConfigName)); m != 0o644 {
		t.Fatalf("mode %o", m)
	}
	if err := h.Write(ctx, []*hostdv1.ConnectorDelivery{coolify("none", "")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(h.Dir(), GitConfigName)); !os.IsNotExist(err) {
		t.Fatalf("gitconfig left after the last GitHub connector: %v", err)
	}
}

// Real git, the real repose-mcp helper and a stand-in for gh's helper,
// against a fake GitHub over TLS: a push to a repository in the
// installation carries the App's token as x-access-token; a push to one
// outside it carries the user's own gh login; with the grant gone, every
// push carries gh's login. gh keeps the carried hosts.yml: the delivery
// sets no GH_TOKEN (gh auth status, when the real gh is on PATH).
func TestGitPushUsesAppTokenOnlyForInstallation(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on PATH")
	}
	k, _ := rsa.GenerateKey(rand.Reader, 2048)
	gh := fakegh.NewTLS(&k.PublicKey, "app")
	defer gh.Close()
	host := strings.TrimPrefix(gh.URL(), "https://")
	tmp := t.TempDir()

	// The fake's certificate, for git.
	ca := filepath.Join(tmp, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gh.Server().Certificate().Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	// repose-mcp, built from cmd/repose-hook, and a gh whose helper
	// answers with the user's login.
	bin := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(bin, 0o755)
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "repose-hook"), "github.com/heracraft/repose/cmd/repose-hook")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build repose-hook: %v\n%s", err, out)
	}
	if err := os.Symlink("repose-hook", filepath.Join(bin, "repose-mcp")); err != nil {
		t.Fatal(err)
	}
	ghScript := "#!/bin/sh\n[ \"$1 $2 $3\" = \"auth git-credential get\" ] || exit 0\ncat >/dev/null\nprintf 'username=octocat\\npassword=gho_user_login\\n'\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(ghScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// guestd writes the set; the base's system config names gh's helper
	// and includes the file after it, as NixOS's sorted /etc/gitconfig
	// does; the file's reset puts repose's helpers first anyway.
	h, _ := newTestHandler(t)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubDelivery("github", "ghs_fake_app_token", "acme/web\nacme/api\n", host)}); err != nil {
		t.Fatal(err)
	}
	system := filepath.Join(tmp, "gitconfig")
	sysText := "[credential \"https://" + host + "\"]\n\thelper = !gh auth git-credential\n[include]\n\tpath = " + filepath.Join(h.Dir(), GitConfigName) + "\n"
	if err := os.WriteFile(system, []byte(sysText), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(tmp, "repo")
	env := append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "GIT_CONFIG_SYSTEM="+system, "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_SSL_CAINFO="+ca, "GIT_TERMINAL_PROMPT=0", "HOME="+tmp, "REPOSE_CONNECTORS_DIR="+h.Dir(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	git := func(dir string, args ...string) string {
		c := exec.Command(gitBin, args...)
		c.Dir, c.Env = dir, env
		out, _ := c.CombinedOutput() // the fake answers 403 after the credential: every push fails
		return string(out)
	}
	_ = os.MkdirAll(repo, 0o755)
	git(repo, "init", "-q")
	git(repo, "commit", "-q", "--allow-empty", "-m", "x")
	push := func(path string) fakegh.GitRequest {
		t.Helper()
		before := len(gh.GitRequests())
		git(repo, "push", "https://"+host+"/"+path+".git", "HEAD:main")
		reqs := gh.GitRequests()[before:]
		for _, r := range reqs {
			if r.Username != "" {
				t.Logf("push %s: git sent %s:%s...", path, r.Username, r.Password[:8])
				return r
			}
		}
		t.Fatalf("push %s: no credential reached GitHub (%+v)", path, reqs)
		return fakegh.GitRequest{}
	}
	if r := push("acme/web"); r.Username != "x-access-token" || r.Password != "ghs_fake_app_token" || r.Service != "git-receive-pack" {
		t.Fatalf("installation repo: %+v", r)
	}
	if r := push("other/lib"); r.Username != "octocat" || r.Password != "gho_user_login" {
		t.Fatalf("repo outside the installation: %+v", r)
	}
	// The grant ends: the token and the list go, gh answers for both.
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubDelivery("github", "", "", host)}); err != nil {
		t.Fatal(err)
	}
	if r := push("acme/web"); r.Username != "octocat" {
		t.Fatalf("after the grant: %+v", r)
	}

	// gh keeps the carried login: no GH_TOKEN in the delivery, and with
	// the carried hosts.yml gh reports that file as its source.
	for _, e := range ReadEnvRows(h.paths) {
		if e.Name == "GH_TOKEN" || e.Name == "GITHUB_TOKEN" {
			t.Fatalf("connector env sets %s", e.Name)
		}
	}
	realGH, err := exec.LookPath("gh")
	if err != nil || strings.HasPrefix(realGH, bin) {
		t.Log("gh auth status: no real gh on PATH; the env check above stands")
		return
	}
	cfg := filepath.Join(tmp, "ghcfg")
	_ = os.MkdirAll(cfg, 0o700)
	_ = os.WriteFile(filepath.Join(cfg, "hosts.yml"), []byte("github.com:\n    users:\n        octocat:\n            oauth_token: gho_user_login\n    git_protocol: https\n    oauth_token: gho_user_login\n    user: octocat\n"), 0o600)
	c := exec.Command(realGH, "auth", "status", "--hostname", "github.com")
	c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + tmp, "GH_CONFIG_DIR=" + cfg, "GH_PROMPT_DISABLED=1"}
	for _, e := range ReadEnvRows(h.paths) {
		c.Env = append(c.Env, e.Name+"="+e.Value)
	}
	out, _ := c.CombinedOutput()
	t.Logf("gh auth status (carried hosts.yml, connector env applied):\n%s", out)
	if !strings.Contains(string(out), filepath.Join(cfg, "hosts.yml")) || strings.Contains(string(out), "GH_TOKEN") {
		t.Fatalf("gh does not read the carried login:\n%s", out)
	}
}

// A delivery with mcp_off (a Coolify with MCP off) gets no mcpServers
// entry; with it false the entry stays (owner ruling 2026-11-30).
func TestMCPOffRendersNoEntry(t *testing.T) {
	h, _ := newTestHandler(t)
	off := coolify("live", "c2VhbGVk")
	off.McpOff = true
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{off}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(h.Dir(), "mcp.json"))
	var gf connectors.GuestFile
	_ = json.Unmarshal(b, &gf)
	if _, ok := gf.MCPServers["coolify"]; ok || gf.Connectors["coolify"].ID == "" {
		t.Fatalf("mcp_off rendered: %s", b)
	}
	off.McpOff = false
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{off}); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(filepath.Join(h.Dir(), "mcp.json"))
	gf = connectors.GuestFile{}
	_ = json.Unmarshal(b, &gf)
	if _, ok := gf.MCPServers["coolify"]; !ok {
		t.Fatalf("mcp on not rendered: %s", b)
	}
}
