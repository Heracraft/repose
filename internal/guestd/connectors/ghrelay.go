package connectors

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
)

// A relayed GitHub grant (DECISIONS I-1982): the machine holds the
// grant's sealed child and the owners it covers (github-owners), never a
// token. git reaches github.com, and gh reaches api.github.com and
// uploads.github.com, through guestd's loopback proxy on 9228, which the
// connectors git config (gitcred.go) and the gh wrapper point them at
// with guestd's own CA. guestd ends their TLS, drops whatever credential
// they sent, and relays the request with the child, the host and the
// owner it is about; the connector proxy adds that owner's token. A git
// request about an owner no grant lists goes through the one live grant
// when there is one (the proxy sends its primary token), and to GitHub
// straight, with no credential, when there are several.

// githubRelayed reports whether e is a GitHub connector the api relays.
func githubRelayed(e *Entry) bool {
	return connectors.Kind(e.Kind) == connectors.KindGitHub && e.Transport == string(connectors.TransportRelay)
}

// githubRelayPresent reports whether the set holds a relayed GitHub
// connector, live or not: git and gh then go through guestd for GitHub.
func (h *Handler) githubRelayPresent() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, e := range h.set {
		if githubRelayed(e) {
			return true
		}
	}
	return false
}

// githubOwners is the owners name's child covers, the primary first.
func (h *Handler) githubOwners(name string) []string {
	b, err := os.ReadFile(filepath.Join(h.Dir(), name, connectors.GitHubOwnersFile))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if o := strings.ToLower(strings.TrimSpace(l)); connectors.ValidGitHubOwner(o) {
			out = append(out, o)
		}
	}
	return out
}

// githubRelayEntries are the relayed GitHub connectors, the one gh uses
// (it carries gh-user) first, then by name.
func (h *Handler) githubRelayEntries() []Entry {
	h.mu.RLock()
	var out []Entry
	for _, e := range h.set {
		if githubRelayed(e) {
			out = append(out, *e)
		}
	}
	h.mu.RUnlock()
	ghUser := func(name string) bool {
		_, err := os.Stat(filepath.Join(h.Dir(), name, connectors.GitHubGhUserFile))
		return err == nil
	}
	sort.Slice(out, func(i, j int) bool {
		gi, gj := ghUser(out[i].Name), ghUser(out[j].Name)
		if gi != gj {
			return gi
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// usable reports whether e's grant may be relayed now; code is why not.
func (h *Handler) usable(e Entry) (bool, string) {
	h.mu.RLock()
	ended := h.ended[e.Name]
	h.mu.RUnlock()
	switch {
	case e.State == connectors.StateNotOnThisHost:
		return false, connectors.ErrNotOnThisHost
	case e.State == connectors.StateBroken:
		return false, connectors.ErrConnectorBroken
	case e.Grant == connectors.GrantPending:
		return false, connectors.ErrGrantPending
	case e.Grant != connectors.GrantLive && ended:
		return false, connectors.ErrGrantEnded
	case e.Grant != connectors.GrantLive:
		return false, connectors.ErrNoGrant
	case e.GrantExpires > 0 && h.now().Unix() >= e.GrantExpires:
		return false, connectors.ErrGrantEnded
	case !e.HasSealed:
		return false, connectors.ErrNoGrant
	}
	return true, ""
}

// pickGitHubRelay chooses the connector for a request about owner at
// host: the usable one whose child covers owner; else the first usable
// one for the API hosts (its primary token answers calls about public
// repositories and the user), and for github.com when it is the only
// one (a remote under an organisation's old name, a transferred
// repository or a fork's upstream names an owner the grant does not
// list, and GitHub redirects or answers it with the grant's token);
// else nothing. code is the first connector's refusal when none is
// usable, "" when the request should go to GitHub with no credential.
func (h *Handler) pickGitHubRelay(host, owner string) (Entry, bool, string) {
	entries := h.githubRelayEntries()
	owner = strings.ToLower(owner)
	var first *Entry
	usable := 0
	refusal := ""
	for i := range entries {
		ok, code := h.usable(entries[i])
		if !ok {
			if refusal == "" {
				refusal = code
			}
			continue
		}
		usable++
		if first == nil {
			first = &entries[i]
		}
		if owner != "" && containsFold(h.githubOwners(entries[i].Name), owner) {
			return entries[i], true, ""
		}
	}
	if host == "github.com" && usable != 1 {
		// Several grants and none covers the owner: which account's
		// token to send is a guess, so none goes.
		return Entry{}, false, ""
	}
	if first != nil {
		return *first, true, ""
	}
	return Entry{}, false, refusal
}

// githubOwnerRepoOf is the owner (lower case) and owner/repo a request to host
// is about, or "".
func githubOwnerRepoOf(host, path string, body []byte) (owner, repo string) {
	if host == "github.com" {
		return connectors.GitHubOwnerOfGitPath(path), connectors.GitHubRepoOfGitPath(path)
	}
	o, r := githubAPIOwnerRepo(path, body)
	if o != "" && r != "" && connectors.ValidGitHubRepo(o+"/"+r) {
		repo = o + "/" + r
	}
	return strings.ToLower(o), repo
}

// serveGitHubRelay answers one request git or gh sent to host through the
// loopback proxy, after guestd ended its TLS.
func (h *Handler) serveGitHubRelay(host string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		var body io.Reader = r.Body
		n := r.ContentLength
		var peek []byte
		if host == "api.github.com" && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/graphql") {
			// GraphQL names its owner in the body.
			const maxBody = 10 << 20
			b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
			if err == nil && len(b) <= maxBody {
				peek, body, n = b, bytes.NewReader(b), int64(len(b))
			} else {
				body = io.MultiReader(bytes.NewReader(b), r.Body)
			}
		}
		owner, repo := githubOwnerRepoOf(host, r.URL.Path, peek)
		e, ok, refusal := h.pickGitHubRelay(host, owner)
		if !ok && refusal != "" {
			h.githubRefuse(w, host, refusal, "", repo)
			h.log.Info("github request", "event", "gh_proxy", "outcome", refusal, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		if !ok {
			// No grant covers this owner: GitHub answers as it would any
			// machine with no login. A private repository is a 401, and
			// git asks the helper, which says how to get a grant.
			h.githubAnonymous(w, r, host, body, n)
			h.log.Info("github request", "event", "gh_proxy", "outcome", "anonymous", "duration_ms", time.Since(start).Milliseconds())
			return
		}
		extra := http.Header{}
		extra.Set(connectors.HeaderGitHubHost, host)
		if owner != "" {
			extra.Set(connectors.HeaderGitHubOwner, owner)
		}
		resp, code := h.relayDo(r.Context(), e, r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header, body, n, extra)
		if code != "" {
			h.recordFor(e.Name, code)
			h.githubRefuse(w, host, code, e.Name, repo)
			h.log.Info("github request", "event", "gh_proxy", "connector_id", e.ID, "outcome", code, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		defer resp.Body.Close() //nolint:errcheck // read to the end below
		if pc := proxyCode(resp); pc != "" {
			// The connector proxy refused (a grant that ended, a token
			// GitHub no longer takes): its words, in the form git or gh
			// prints.
			h.recordFor(e.Name, pc)
			h.githubRefuse(w, host, pc, e.Name, repo)
			h.log.Info("github request", "event", "gh_proxy", "connector_id", e.ID, "outcome", pc, "status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds())
			return
		}
		if resp.StatusCode < 400 {
			h.record(e.Name, "", resp.StatusCode)
		}
		copyProxyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		flushCopy(w, resp.Body)
		h.log.Info("github request", "event", "gh_proxy", "connector_id", e.ID, "outcome", "relayed", "status", resp.StatusCode, "duration_ms", time.Since(start).Milliseconds())
	}
}

// proxyCode is the connector proxy's own error code in resp, or "" when
// the answer is GitHub's. The proxy's errors are {"error", "message"};
// GitHub's carry no "error".
func proxyCode(resp *http.Response) string {
	if resp.StatusCode < 400 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body = io.NopCloser(bytes.NewReader(b))
	var e struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &e) != nil || e.Error == "" || len(e.Error) > 64 {
		return ""
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return connectors.ErrConnectorBroken
	}
	return e.Error
}

// githubRefuse answers a refusal where git or gh shows it: git prints a
// text/plain body of a failed request as "remote: ..." lines, gh prints a
// JSON body's "message". When repo is known, no_grant and grant_ended name
// that repository's narrow scope command (DECISIONS I-2088).
func (h *Handler) githubRefuse(w http.ResponseWriter, host, code, name, repo string) {
	if name == "" {
		name = "github"
	}
	msg := connectors.GitHubRepoMessage(code, name, repo)
	status := connectors.HTTPStatus(code)
	if status == http.StatusUnauthorized || status == 0 {
		status = http.StatusForbidden
	}
	w.Header().Set("Cache-Control", "no-store")
	if host == "github.com" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, msg+"\n")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]string{"error": code, "message": msg})
}

// githubAnonymous sends the request to host from the machine's own
// egress with no credential: what git meets for an owner no grant covers.
func (h *Handler) githubAnonymous(w http.ResponseWriter, r *http.Request, host string, body io.Reader, n int64) {
	origin := "https://" + host
	if h.ghAPIUpstream != "" {
		origin = h.ghAPIUpstream
	}
	target := origin + r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target, body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	out.ContentLength = n
	copyRequestHeaders(out.Header, r.Header)
	client := h.ghClient
	if client == nil {
		client = directClient
	}
	resp, err := client.Do(out)
	if err != nil {
		h.githubRefuse(w, host, connectors.ErrUpstreamUnreachable, "", "")
		return
	}
	defer resp.Body.Close() //nolint:errcheck // read to the end below
	copyProxyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	flushCopy(w, resp.Body)
}

// flushCopy streams r to w, flushing after each read.
func flushCopy(w http.ResponseWriter, r io.Reader) {
	fl, _ := w.(http.Flusher)
	buf := make([]byte, 32<<10)
	for {
		k, err := r.Read(buf)
		if k > 0 {
			if _, werr := w.Write(buf[:k]); werr != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}
