package connectors

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// githubRelayDelivery is a relayed GitHub delivery (DECISIONS I-1982):
// the sealed child and the owners it covers, never a token.
func githubRelayDelivery(name, sealed, owners string) *hostdv1.ConnectorDelivery {
	d := &hostdv1.ConnectorDelivery{Name: name, ConnectorId: "0193d000-0000-7000-8000-0000000000bb", Kind: "github", Transport: "relay",
		Grant: cn.GrantNone, State: cn.StateOK, UpstreamMcp: cn.GitHubMCPURL, Scope: "editor", EnvDefault: true}
	if sealed != "" {
		d.Grant, d.Sealed, d.GrantExpiresUnix = cn.GrantLive, []byte(sealed), time.Now().Add(time.Hour).Unix()
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubOwnersFile, Value: []byte(owners)},
			&hostdv1.ConnectorFile{Name: cn.GitHubGhUserFile, Value: []byte("octocat")})
	} else {
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubAskFile, Value: []byte(cn.Message(cn.ErrNoGrant, name, "") + "\n")})
	}
	return d
}

// gitBackend serves the bare repositories under root over smart HTTP with
// git's own http-backend, pushes allowed.
func gitBackend(t *testing.T, gitBin, root string) http.Handler {
	t.Helper()
	return &cgi.Handler{Path: gitBin, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}}
}

func bareRepo(t *testing.T, gitBin, root, path string) {
	t.Helper()
	dir := filepath.Join(root, path)
	for _, args := range [][]string{{"init", "-q", "--bare", "-b", "main", dir}, {"-C", dir, "config", "http.receivepack", "true"}} {
		if out, err := exec.Command(gitBin, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// The ruling of 2026-12-06 (DECISIONS I-1982), with real git: the machine
// holds no GitHub token; a clone of an SSH remote, a commit and a push all
// go through guestd to the connector proxy, which adds the owner's token;
// a second owner's repository gets the second owner's token; an owner
// the one grant does not list (an organisation's old name) goes through
// it with its primary token. With two grants, a public repository of an
// owner neither covers goes to GitHub with no credential, and a private
// one fails with the helper's line on how to get a grant; git never
// prompts.
func TestGitThroughTheRelayHoldsNoToken(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git on PATH")
	}
	tmp := t.TempDir()
	relayRoot, anonRoot := filepath.Join(tmp, "relayed"), filepath.Join(tmp, "anon")
	bareRepo(t, gitBin, relayRoot, "acme/app.git")
	bareRepo(t, gitBin, relayRoot, "beta/lib.git")
	bareRepo(t, gitBin, relayRoot, "acme-old/app.git")
	bareRepo(t, gitBin, anonRoot, "stranger/pub.git")

	// The connector proxy, as hostd reaches it: it opens the child (here
	// a word), picks the owner's token and serves git with it checked.
	tokens := map[string]string{"acme": "ghu_acme_token", "beta": "ghu_beta_token"}
	relayed := gitBackend(t, gitBin, relayRoot)
	var mu sync.Mutex
	var seen []string
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		owner := r.Header.Get(cn.HeaderGitHubOwner)
		mu.Lock()
		seen = append(seen, r.Header.Get(cn.HeaderGitHubHost)+" "+owner+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get(cn.HeaderSealed) != "U0VBTEVE" || r.Header.Get(cn.HeaderGitHubHost) != "github.com" || r.Header.Get("Authorization") != "" {
			http.Error(w, "bad relay", http.StatusBadRequest)
			return
		}
		tok := tokens[owner]
		if tok == "" {
			tok = tokens["acme"]
		}
		// What the proxy adds, checked where GitHub would check it.
		r.Header.Set("Authorization", cn.GitHubAuthorization("github.com", tok))
		rest := strings.TrimPrefix(r.URL.Path, "/r/0193d000-0000-7000-8000-0000000000bb")
		want := tokens[strings.Split(strings.TrimPrefix(rest, "/"), "/")[0]]
		if want == "" {
			want = tokens["acme"] // GitHub redirects an old name to acme's repository
		}
		if r.Header.Get("Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+want)) {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "wrong token", http.StatusUnauthorized)
			return
		}
		r.URL.Path = rest
		relayed.ServeHTTP(w, r)
	}}
	// GitHub as the machine reaches it with no credential: public
	// repositories serve, a private one asks for a login.
	anonBackend := gitBackend(t, gitBin, anonRoot)
	anon := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "a credential reached GitHub straight", http.StatusBadRequest)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/stranger/secret") {
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		anonBackend.ServeHTTP(w, r)
	}))
	defer anon.Close()

	h, _ := newTestHandler(t)
	h.DialHost = host.dial
	h.ghSystemCA = filepath.Join(tmp, "no-system-ca.pem")
	h.ghAPIUpstream = anon.URL
	h.ghClient = anon.Client()
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubRelayDelivery("github", "U0VBTEVE", "acme\nbeta\n")}); err != nil {
		t.Fatal(err)
	}

	// No token anywhere on the machine's side.
	_ = filepath.Walk(h.Dir(), func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte("ghu_")) {
				t.Fatalf("%s holds a token", p)
			}
		}
		return nil
	})
	hosts, err := os.ReadFile(filepath.Join(h.Dir(), "github", ghHostsFile))
	if err != nil || !strings.Contains(string(hosts), cn.GitHubPlaceholderToken) {
		t.Fatalf("gh's hosts.yml: %q %v", hosts, err)
	}

	// The base's system config includes guestd's, with the test's port
	// and directory in place of 9228 and /run/repose/connectors.
	inc, err := os.ReadFile(filepath.Join(h.Dir(), GitConfigName))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(inc), GitHubProxyURL, base)
	text = strings.ReplaceAll(text, filepath.Join(cn.GuestDir, ghProxyCAFile), h.GitHubProxyCAPath())
	if !strings.Contains(text, "proxy = "+base) || !strings.Contains(text, "insteadOf = git@github.com:") {
		t.Fatalf("git config:\n%s", inc)
	}
	incPath := filepath.Join(tmp, "connectors-gitconfig")
	if err := os.WriteFile(incPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	system := filepath.Join(tmp, "gitconfig")
	if err := os.WriteFile(system, []byte("[include]\n\tpath = "+incPath+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tmp, "bin")
	_ = os.MkdirAll(bin, 0o755)
	if out, err := exec.Command("go", "build", "-o", filepath.Join(bin, "repose-hook"), "github.com/heracraft/repose/cmd/repose-hook").CombinedOutput(); err != nil {
		t.Fatalf("build repose-hook: %v\n%s", err, out)
	}
	if err := os.Symlink("repose-hook", filepath.Join(bin, "repose-mcp")); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "GIT_CONFIG_SYSTEM="+system, "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "HOME="+tmp, "REPOSE_CONNECTORS_DIR="+h.Dir(), "GIT_ASKPASS=", "SSH_ASKPASS=",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	git := func(dir string, args ...string) (string, error) {
		c := exec.Command(gitBin, args...)
		c.Dir, c.Env = dir, env
		out, err := c.CombinedOutput()
		return string(out), err
	}
	must := func(dir string, args ...string) {
		t.Helper()
		if out, err := git(dir, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// ENG-394: an SSH remote, cloned, committed to and pushed.
	work := filepath.Join(tmp, "work")
	must(tmp, "clone", "-q", "git@github.com:acme/app.git", work)
	must(work, "commit", "-q", "--allow-empty", "-m", "agent work")
	must(work, "push", "-q", "origin", "HEAD:main")
	if out, err := exec.Command(gitBin, "-C", filepath.Join(relayRoot, "acme/app.git"), "log", "--oneline", "main").CombinedOutput(); err != nil || !strings.Contains(string(out), "agent work") {
		t.Fatalf("the push did not land: %v %s", err, out)
	}
	// A second organisation in the same grant gets its own token.
	must(tmp, "clone", "-q", "https://github.com/beta/lib.git", filepath.Join(tmp, "lib"))
	must(filepath.Join(tmp, "lib"), "commit", "-q", "--allow-empty", "-m", "beta work")
	must(filepath.Join(tmp, "lib"), "push", "-q", "origin", "HEAD:main")
	mu.Lock()
	for _, s := range seen {
		if !strings.HasSuffix(s, " ") {
			t.Fatalf("a credential left the machine: %q", s)
		}
	}
	owners := strings.Join(seen, "|")
	mu.Unlock()
	if !strings.Contains(owners, "github.com acme") || !strings.Contains(owners, "github.com beta") {
		t.Fatalf("relayed requests: %s", owners)
	}

	// An owner the grant does not list, with one grant: through it.
	must(tmp, "clone", "-q", "https://github.com/acme-old/app.git", filepath.Join(tmp, "old"))
	mu.Lock()
	if !strings.Contains(strings.Join(seen, "|"), "github.com acme-old ") {
		t.Fatalf("the old name did not go through the grant: %s", strings.Join(seen, "|"))
	}
	mu.Unlock()

	// Two grants, and an owner neither lists: a public repository clones
	// with no credential; a private one fails with the helper's line.
	work2 := githubRelayDelivery("github-work", "U0VBTEVF", "gamma\n")
	work2.ConnectorId = "0193d000-0000-7000-8000-0000000000cc"
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubRelayDelivery("github", "U0VBTEVE", "acme\nbeta\n"), work2}); err != nil {
		t.Fatal(err)
	}
	inc2, err := os.ReadFile(filepath.Join(h.Dir(), GitConfigName))
	if err != nil {
		t.Fatal(err)
	}
	text = strings.ReplaceAll(string(inc2), GitHubProxyURL, base)
	text = strings.ReplaceAll(text, filepath.Join(cn.GuestDir, ghProxyCAFile), h.GitHubProxyCAPath())
	if err := os.WriteFile(incPath, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	must(tmp, "clone", "-q", "https://github.com/stranger/pub.git", filepath.Join(tmp, "pub"))
	out, err := git(tmp, "clone", "-q", "https://github.com/stranger/secret.git", filepath.Join(tmp, "secret"))
	if err == nil || !strings.Contains(out, "repose-ask --grant github") {
		t.Fatalf("private repository outside the grant: %v\n%s", err, out)
	}
	t.Logf("outside the grant, git says:\n%s", out)
}

// A grant that ended: git's request is refused by guestd in words git
// prints, and nothing reaches the proxy.
func TestGitHubRelayRefusalReadsInGit(t *testing.T) {
	h, _ := newTestHandler(t)
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"error":"grant_ended","message":"The grant for this connector ended."}`)
	}}
	h.DialHost = host.dial
	h.ghSystemCA = filepath.Join(t.TempDir(), "none.pem")
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubRelayDelivery("github", "U0VBTEVE", "acme\n")}); err != nil {
		t.Fatal(err)
	}
	c := connectClient(t, h, base)
	resp, err := c.Get("https://github.com/acme/app.git/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || !strings.Contains(string(b), "repose-ask --grant github --scope repo:edit:acme/app") {
		t.Fatalf("refusal: %d %s %q", resp.StatusCode, resp.Header.Get("Content-Type"), b)
	}
	// gh reads a JSON message from the API host, naming the exact repo scope (I-2088).
	resp, err = c.Get("https://api.github.com/repos/acme/app")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&m)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || m["error"] != cn.ErrGrantEnded || !strings.Contains(m["message"], "repose-ask --grant github --scope repo:edit:acme/app") {
		t.Fatalf("api refusal: %d %v", resp.StatusCode, m)
	}
}

// gh's calls to the API name their owner: REST by path, GraphQL by body;
// a call about no owner rides the primary target.
func TestGitHubRelayRoutesTheAPIByOwner(t *testing.T) {
	h, _ := newTestHandler(t)
	var mu sync.Mutex
	var got []string
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.Header.Get(cn.HeaderGitHubHost)+" "+r.Header.Get(cn.HeaderGitHubOwner)+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}}
	h.DialHost = host.dial
	h.ghSystemCA = filepath.Join(t.TempDir(), "none.pem")
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubRelayDelivery("github", "U0VBTEVE", "acme\nbeta\n")}); err != nil {
		t.Fatal(err)
	}
	c := connectClient(t, h, base)
	do := func(method, u, body string) {
		t.Helper()
		req, _ := http.NewRequest(method, u, strings.NewReader(body))
		req.Header.Set("Authorization", "token "+cn.GitHubPlaceholderToken)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("%s %s: %d", method, u, resp.StatusCode)
		}
	}
	do("GET", "https://api.github.com/repos/Beta/lib/pulls", "")
	do("POST", "https://api.github.com/graphql", `{"query":"query($owner:String!,$name:String!){repository(owner:$owner,name:$name){id}}","variables":{"owner":"acme","name":"app"}}`)
	do("GET", "https://api.github.com/user", "")
	do("POST", "https://uploads.github.com/repos/beta/lib/releases/1/assets?name=x", "bytes")
	want := []string{"api.github.com beta ", "api.github.com acme ", "api.github.com  ", "uploads.github.com beta "}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("relayed:\n%q\nwant\n%q", got, want)
	}
}

// connectClient is gh as the wrapper sets it up: HTTPS_PROXY at guestd,
// guestd's CA trusted.
func connectClient(t *testing.T, h *Handler, base string) *http.Client {
	t.Helper()
	pem, err := os.ReadFile(h.GitHubProxyCAPath())
	if err != nil {
		t.Fatalf("no proxy CA: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	pu, _ := url.Parse(base)
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: pool}}}
}

// GitHub's MCP server through the relay: a tools/call about the second
// owner runs in that owner's own session, opened once through the relay
// with that owner named; a call about the primary owner names none.
func TestGitHubMCPRelayRoutesByOwner(t *testing.T) {
	h, _ := newTestHandler(t)
	var mu sync.Mutex
	var calls []string
	host := &fakeHost{h: func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var rpc struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &rpc)
		owner := r.Header.Get(cn.HeaderGitHubOwner)
		mu.Lock()
		calls = append(calls, rpc.Method+" "+owner+" "+r.Header.Get("Mcp-Session-Id")+" "+r.Header.Get(cn.HeaderGitHubHost))
		mu.Unlock()
		if rpc.Method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "sess-"+owner)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}}
	h.DialHost = host.dial
	base := serve(t, h)
	if err := h.Write(context.Background(), []*hostdv1.ConnectorDelivery{githubRelayDelivery("github", "U0VBTEVE", "acme\nbeta\n")}); err != nil {
		t.Fatal(err)
	}
	call := func(owner string) {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"list_issues","arguments":{"owner":"` + owner + `","repo":"x"}}}`
		req, _ := http.NewRequest("POST", base+"/github/mcp/", strings.NewReader(body))
		req.Header.Set("Mcp-Session-Id", "sess-primary")
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Mcp-Session-Id") != "" && owner == "beta" {
			t.Fatalf("%s: %d %q", owner, resp.StatusCode, resp.Header.Get("Mcp-Session-Id"))
		}
	}
	call("Beta")
	call("beta")
	call("acme")
	want := []string{
		"initialize beta  ", "notifications/initialized beta sess-beta ", "tools/call beta sess-beta ",
		"tools/call beta sess-beta ", "tools/call  sess-primary ",
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("relayed:\n%q\nwant\n%q", calls, want)
	}
}
