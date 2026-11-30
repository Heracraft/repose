package connproxy

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

const cfAcct = "0123456789abcdef0123456789abcdef"

// cloudflareDouble is Cloudflare's account token API: permission groups,
// create, delete and list, for the parent token only.
type cloudflareDouble struct {
	noResources bool // the account lists no "Account Resources Read"
	mu          sync.Mutex
	created     []map[string]any // each create's body
	live        map[string]string
	n           int
}

var cfGroups = []map[string]string{
	{"id": "g-acct-settings-read", "name": "Account Settings Read"},
	{"id": "g-acct-resources-read", "name": "Account Resources Read"},
	{"id": "g-workers-read", "name": "Workers Scripts Read"}, {"id": "g-workers-write", "name": "Workers Scripts Write"},
	{"id": "g-pages-read", "name": "Cloudflare Pages Read"}, {"id": "g-pages-write", "name": "Pages Write"},
	{"id": "g-kv-read", "name": "Workers KV Storage Read"}, {"id": "g-kv-write", "name": "Workers KV Storage Write"},
	{"id": "g-d1-read", "name": "D1 Read"}, {"id": "g-d1-write", "name": "D1 Write"},
	{"id": "g-r2-read", "name": "Workers R2 Storage Read"}, {"id": "g-r2-write", "name": "Workers R2 Storage Write"},
	{"id": "g-dns-read", "name": "DNS Read"}, {"id": "g-dns-write", "name": "DNS Write"},
}

func (c *cloudflareDouble) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ok := func(v any, info any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "errors": []any{}, "result": v, "result_info": info})
	}
	if r.Header.Get("Authorization") != "Bearer cf-parent" {
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`))
		return
	}
	base := "/client/v4/accounts/" + cfAcct + "/tokens"
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case r.Method == "GET" && r.URL.Path == base+"/permission_groups":
		var gs []map[string]string
		for _, g := range cfGroups {
			if !(c.noResources && g["name"] == "Account Resources Read") {
				gs = append(gs, g)
			}
		}
		ok(gs, nil)
	case r.Method == "POST" && r.URL.Path == base:
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		c.created = append(c.created, b)
		c.n++
		id := "tok" + strings.Repeat("0", 3) + string(rune('0'+c.n))
		c.live[id] = b["name"].(string)
		ok(map[string]any{"id": id, "name": b["name"], "value": "cfat_child_" + id, "expires_on": b["expires_on"], "status": "active"}, nil)
	case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, base+"/"):
		id := strings.TrimPrefix(r.URL.Path, base+"/")
		if _, found := c.live[id]; !found {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"success":false,"errors":[{"code":1003,"message":"Not found"}]}`))
			return
		}
		delete(c.live, id)
		ok(map[string]any{"id": id}, nil)
	case r.Method == "GET" && r.URL.Path == base:
		var out []map[string]any
		for id, n := range c.live {
			out = append(out, map[string]any{"id": id, "name": n})
		}
		out = append(out, map[string]any{"id": "ownersown", "name": "deploy from laptop"})
		ok(out, map[string]any{"page": 1, "per_page": 50, "total_count": len(out), "total_pages": 1})
	default:
		w.WriteHeader(404)
	}
}

// TestCloudflareMintRevokeSweep: the proxy mints an account token with
// the scope's policies (Account Resources Read in every scope, never
// Account Settings Read in its place; zone permissions on every zone of
// the account), expires_on at the grant's end, no IP condition, the name
// the api chose; the token comes back in clear for wrangler and no child
// is sealed; revoke deletes it (one gone already counts); sweep lists
// repose's tokens of this connector only.
func TestCloudflareMintRevokeSweep(t *testing.T) {
	cf := &cloudflareDouble{live: map[string]string{}}
	r := newRig(t, cf)
	cfNow = r.clock
	t.Cleanup(func() { cfNow = time.Now })
	parent, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindCloudflare,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "cf-parent"}, Mint: map[string]string{"account_id": cfAcct}})
	bind := cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: grant1}
	grantLife := int64(6 * 3600)
	for i, scope := range []string{"viewer", "editor"} {
		name := connectors.MintName(conn1, grant1, i+1)
		st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "cloudflare", Scope: scope, Name: name, SecondsToLive: grantLife, Binding: bind, Plaintext: true, Exp: r.clock().Unix() + 3600})
		var mr cpc.MintResponse
		_ = json.Unmarshal(body, &mr)
		wantExp := r.clock().Add(time.Duration(grantLife) * time.Second).UTC()
		if st != 200 || mr.PlaintextToken != "cfat_child_"+mr.Handle || len(mr.Child) != 0 || mr.TokenExpires != wantExp.Unix() {
			t.Fatalf("%s mint: %d %s", scope, st, body)
		}
		b := cf.created[i]
		if _, has := b["condition"]; has {
			t.Fatalf("%s: an IP condition was sent: %v", scope, b)
		}
		if b["name"] != name || b["expires_on"] != wantExp.Format(time.RFC3339) {
			t.Fatalf("%s: name %v expires_on %v, want %s %s", scope, b["name"], b["expires_on"], name, wantExp.Format(time.RFC3339))
		}
		js, _ := json.Marshal(b["policies"])
		pol := string(js)
		if !strings.Contains(pol, `"g-acct-resources-read"`) || strings.Contains(pol, `"g-acct-settings-read"`) || !strings.Contains(pol, `"com.cloudflare.api.account.`+cfAcct+`":"*"`) ||
			!strings.Contains(pol, `{"com.cloudflare.api.account.zone.*":"*"}`) {
			t.Fatalf("%s policies %s", scope, pol)
		}
		if scope == "viewer" && strings.Contains(pol, "write") || scope == "editor" && !strings.Contains(pol, "g-workers-write") {
			t.Fatalf("%s policies %s", scope, pol)
		}
		t.Logf("%s mint: handle=%s token_expires=%d; create body: name=%s expires_on=%s policies=%s", scope, mr.Handle, mr.TokenExpires, b["name"], b["expires_on"], pol)
	}
	// An account that lists no Account Resources Read: minted without it,
	// never with Account Settings Read (it reads members' emails).
	cf.noResources = true
	st, body := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "cloudflare", Scope: "viewer", Name: connectors.MintName(conn1, grant1, 7), SecondsToLive: 60, Binding: bind, Plaintext: true})
	js, _ := json.Marshal(cf.created[len(cf.created)-1]["policies"])
	if st != 200 || strings.Contains(string(js), "g-acct-") {
		t.Fatalf("without Account Resources Read: %d %s policies %s", st, body, js)
	}
	cf.noResources = false
	// Grafana's rule holds for Cloudflare too: no plaintext unless asked;
	// a scope the kind has not is refused.
	if st, _ := r.manage(cpc.PathMint, cpc.MintRequest{Parent: parent, Kind: "cloudflare", Scope: "admin", Name: connectors.MintName(conn1, grant1, 9), SecondsToLive: 60, Binding: bind, Plaintext: true}); st != 400 {
		t.Fatalf("unknown scope: %d", st)
	}
	st, body = r.manage(cpc.PathSweep, cpc.SweepRequest{Parent: parent, Kind: "cloudflare", Prefix: connectors.MintPrefixFor(conn1)})
	var sr cpc.SweepResponse
	_ = json.Unmarshal(body, &sr)
	if st != 200 || len(sr.Children) != 3 {
		t.Fatalf("sweep: %d %s", st, body)
	}
	t.Logf("sweep: %s", strings.TrimSpace(string(body)))
	st, body = r.manage(cpc.PathRevoke, cpc.RevokeRequest{Parent: parent, Kind: "cloudflare", Handles: []string{sr.Children[0].Handle, sr.Children[1].Handle, sr.Children[2].Handle, "tok0404"}})
	var rr cpc.RevokeResponse
	_ = json.Unmarshal(body, &rr)
	if st != 200 || len(rr.Revoked) != 4 || len(cf.live) != 0 {
		t.Fatalf("revoke: %d %s live=%v", st, body, cf.live)
	}
	t.Logf("revoke: %s; cloudflare keeps %v", strings.TrimSpace(string(body)), cf.live)

	// A parent without token-creating rights: the mint is upstream_auth_failed.
	bad, _ := connectors.SealParent(r.ring.Active().Pub[:], connectors.Parent{ConnectorID: conn1, AccountID: acct, Kind: connectors.KindCloudflare,
		Upstream: r.up.URL, Inject: connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "cf-read-only"}, Mint: map[string]string{"account_id": cfAcct}})
	st, body = r.manage(cpc.PathMint, cpc.MintRequest{Parent: bad, Kind: "cloudflare", Scope: "viewer", Name: connectors.MintName(conn1, grant1, 3), SecondsToLive: 60, Binding: bind, Plaintext: true})
	if st != 502 || !strings.Contains(string(body), cpc.CodeUpstreamAuth) {
		t.Fatalf("bad parent: %d %s", st, body)
	}
}
