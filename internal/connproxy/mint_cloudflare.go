package connproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// cloudflareMinter mints Cloudflare account API tokens (proposal §11.5,
// DECISIONS I-1856) from a parent token that holds Account API Tokens
// Edit: POST /accounts/<id>/tokens with the scope's policies
// (connectors.CloudflarePolicies), expires_on at the grant's end and the
// name the api chose. Never an IP condition: Cloudflare's MCP server
// refuses IP-filtered tokens. Permission groups are resolved by name from
// the account's own list at each mint, since their ids are Cloudflare's to
// change. The handle is the token's id. A grant's token is sealed into
// its child and stays in the proxy (DECISIONS I-1886); only the api's
// connect check asks for one in clear (Plaintext). A narrow scope mints
// just the products it names (I-1912).
type cloudflareMinter struct{}

func init() { RegisterMinter(connectors.KindCloudflare, cloudflareMinter{}) }

func (cloudflareMinter) Plaintext() bool { return true }

// cfNow is the clock a token's expires_on is counted from.
var cfNow = time.Now

var cfAccountRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
var cfTokenIDRe = regexp.MustCompile(`^[0-9a-zA-Z]{1,64}$`)

func cfAccount(p connectors.Parent) (string, error) {
	a := p.Mint["account_id"]
	if !cfAccountRe.MatchString(a) {
		return "", &upstreamError{code: cpc.CodeBadRequest}
	}
	return a, nil
}

// cfEnvelope is every Cloudflare v4 answer.
type cfEnvelope struct {
	Success    bool            `json:"success"`
	Result     json.RawMessage `json:"result"`
	ResultInfo *struct {
		Page       int `json:"page"`
		PerPage    int `json:"per_page"`
		TotalCount int `json:"total_count"`
		TotalPages int `json:"total_pages"`
	} `json:"result_info"`
}

func cfDo(ctx context.Context, up Upstream, method, path string, body any, out any) (*cfEnvelope, error) {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	st, _, rb, err := up.Do(ctx, method, path, jsonHdr, b)
	if err != nil {
		return nil, err
	}
	if st == http.StatusNotFound && method == http.MethodDelete {
		return &cfEnvelope{Success: true}, nil
	}
	if st < 200 || st >= 300 {
		return nil, &upstreamError{code: codeFor(st), status: st}
	}
	var env cfEnvelope
	if err := json.Unmarshal(rb, &env); err != nil || !env.Success {
		return nil, &upstreamError{code: cpc.CodeUpstreamError, status: st}
	}
	if out != nil && len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, out); err != nil {
			return nil, &upstreamError{code: cpc.CodeUpstreamError, status: st}
		}
	}
	return &env, nil
}

// cfGroup is a permission group the account lists.
type cfGroup struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// cfGroupIDs is the account's permission groups by lower-case name.
func cfGroupIDs(ctx context.Context, up Upstream, acct string) (map[string]string, error) {
	var groups []cfGroup
	if _, err := cfDo(ctx, up, http.MethodGet, "/client/v4/accounts/"+acct+"/tokens/permission_groups", nil, &groups); err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, g := range groups {
		byName[strings.ToLower(g.Name)] = g.ID
	}
	return byName, nil
}

// cfIDs resolves perms by name: the first listed name of each; an
// Optional one the account lacks is left out, and any other missing one
// fails the mint rather than mint a token short of it.
func cfIDs(byName map[string]string, perms []connectors.CloudflarePermission) ([]map[string]string, error) {
	var out []map[string]string
	for _, p := range perms {
		id := ""
		for _, n := range p.Names {
			if id = byName[strings.ToLower(n)]; id != "" {
				break
			}
		}
		if id == "" && p.Optional {
			continue
		}
		if id == "" {
			return nil, &upstreamError{code: cpc.CodeUpstreamError}
		}
		out = append(out, map[string]string{"id": id})
	}
	return out, nil
}

// cfPolicies builds the scope's policies from the account's permission
// groups. A preset: one policy for the account's permissions and one for
// every zone in the account. A narrow scope (DECISIONS I-1912): the
// account's permissions of the products it names, and each DNS part on
// every zone or on the zone it names.
func cfPolicies(ctx context.Context, up Upstream, acct, scope, name string) ([]map[string]any, error) {
	byName, err := cfGroupIDs(ctx, up, acct)
	if err != nil {
		return nil, err
	}
	res := "com.cloudflare.api.account." + acct
	allZones := map[string]any{res: map[string]any{"com.cloudflare.api.account.zone.*": "*"}}
	var out []map[string]any
	if perms, ok := connectors.CloudflarePolicies[scope]; ok {
		var account, zone []connectors.CloudflarePermission
		for _, p := range perms {
			if p.Zone {
				zone = append(zone, p)
			} else {
				account = append(account, p)
			}
		}
		ag, err := cfIDs(byName, account)
		if err != nil {
			return nil, err
		}
		zg, err := cfIDs(byName, zone)
		if err != nil {
			return nil, err
		}
		if len(ag) > 0 {
			out = append(out, map[string]any{"effect": "allow", "resources": map[string]any{res: "*"}, "permission_groups": ag})
		}
		if len(zg) > 0 {
			out = append(out, map[string]any{"effect": "allow", "resources": allZones, "permission_groups": zg})
		}
		return out, nil
	}
	def := connectors.Lookup(connectors.KindCloudflare)
	needs, _, ok := connectors.ParseNarrow(scope, def.Products)
	if !ok {
		return nil, &upstreamError{code: cpc.CodeBadRequest}
	}
	account := []connectors.CloudflarePermission{connectors.CloudflareAccountRead}
	var zones []string
	for _, n := range needs {
		rw := connectors.CloudflareProductPerms[n.Product]
		if !rw[0].Zone {
			account = append(account, rw[0])
			if n.Access == "edit" {
				account = append(account, rw[1])
			}
		} else if n.Resource != "" {
			zones = append(zones, n.Resource)
		}
	}
	ag, err := cfIDs(byName, account)
	if err != nil {
		return nil, err
	}
	if len(ag) > 0 {
		out = append(out, map[string]any{"effect": "allow", "resources": map[string]any{res: "*"}, "permission_groups": ag})
	}
	ids, err := cfZoneIDs(ctx, up, acct, name, byName, zones)
	if err != nil {
		return nil, err
	}
	for _, n := range needs {
		rw := connectors.CloudflareProductPerms[n.Product]
		if !rw[0].Zone {
			continue
		}
		perms := []connectors.CloudflarePermission{rw[0]}
		if n.Access == "edit" {
			perms = append(perms, rw[1])
		}
		zg, err := cfIDs(byName, perms)
		if err != nil {
			return nil, err
		}
		resources := allZones
		if n.Resource != "" {
			resources = map[string]any{"com.cloudflare.api.account.zone." + ids[n.Resource]: "*"}
		}
		out = append(out, map[string]any{"effect": "allow", "resources": resources, "permission_groups": zg})
	}
	return out, nil
}

// cfZoneIDs finds named zones' ids. The parent may make tokens but not
// read zones, so a token that may only read zones and lives five minutes
// does the lookup, and is deleted after it (DECISIONS I-1912). A zone the
// account does not hold fails the mint.
func cfZoneIDs(ctx context.Context, up Upstream, acct, name string, byName map[string]string, zones []string) (map[string]string, error) {
	ids := map[string]string{}
	if len(zones) == 0 {
		return ids, nil
	}
	tu, ok := up.(tokenUpstream)
	zr := byName["zone read"]
	if !ok || zr == "" {
		return nil, &upstreamError{code: cpc.CodeUpstreamError}
	}
	exp := cfNow().UTC().Add(5 * time.Minute).Truncate(time.Second)
	body := map[string]any{"name": name + "-zones", "expires_on": exp.Format(time.RFC3339), "policies": []map[string]any{{
		"effect": "allow", "permission_groups": []map[string]string{{"id": zr}},
		"resources": map[string]any{"com.cloudflare.api.account." + acct: map[string]any{"com.cloudflare.api.account.zone.*": "*"}},
	}}}
	var helper struct {
		ID    string `json:"id"`
		Value string `json:"value"`
	}
	if _, err := cfDo(ctx, up, http.MethodPost, "/client/v4/accounts/"+acct+"/tokens", body, &helper); err != nil {
		return nil, err
	}
	if !cfTokenIDRe.MatchString(helper.ID) || helper.Value == "" {
		return nil, &upstreamError{code: cpc.CodeUpstreamError}
	}
	defer func() {
		_, _ = cfDo(context.WithoutCancel(ctx), up, http.MethodDelete, "/client/v4/accounts/"+acct+"/tokens/"+helper.ID, nil, nil)
	}()
	zup := tu.WithToken(helper.Value)
	for _, z := range zones {
		var found []cfGroup
		if _, err := cfDo(ctx, zup, http.MethodGet, "/client/v4/zones?per_page=5&account.id="+acct+"&name="+url.QueryEscape(z), nil, &found); err != nil {
			return nil, err
		}
		for _, f := range found {
			if strings.EqualFold(f.Name, z) && cfZoneIDRe.MatchString(f.ID) {
				ids[z] = f.ID
			}
		}
		if ids[z] == "" {
			return nil, &upstreamError{code: cpc.CodeBadRequest}
		}
	}
	return ids, nil
}

var cfZoneIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (cloudflareMinter) Mint(ctx context.Context, up Upstream, p connectors.Parent, scope, name string, secondsToLive int64) (string, string, int64, error) {
	acct, err := cfAccount(p)
	if err != nil {
		return "", "", 0, err
	}
	pols, err := cfPolicies(ctx, up, acct, scope, name)
	if err != nil {
		return "", "", 0, err
	}
	exp := cfNow().UTC().Add(time.Duration(secondsToLive) * time.Second).Truncate(time.Second)
	body := map[string]any{"name": name, "policies": pols, "expires_on": exp.Format(time.RFC3339)}
	var out struct {
		ID        string `json:"id"`
		Value     string `json:"value"`
		ExpiresOn string `json:"expires_on"`
	}
	if _, err := cfDo(ctx, up, http.MethodPost, "/client/v4/accounts/"+acct+"/tokens", body, &out); err != nil {
		return "", "", 0, err
	}
	if !cfTokenIDRe.MatchString(out.ID) || out.Value == "" {
		return "", "", 0, &upstreamError{code: cpc.CodeUpstreamError}
	}
	expires := exp.Unix()
	if t, err := time.Parse(time.RFC3339, out.ExpiresOn); err == nil {
		expires = t.Unix()
	}
	return out.ID, out.Value, expires, nil
}

func (cloudflareMinter) Revoke(ctx context.Context, up Upstream, p connectors.Parent, handle string) error {
	acct, err := cfAccount(p)
	if err != nil {
		return err
	}
	if !cfTokenIDRe.MatchString(handle) {
		return &upstreamError{code: cpc.CodeBadRequest}
	}
	_, err = cfDo(ctx, up, http.MethodDelete, "/client/v4/accounts/"+acct+"/tokens/"+handle, nil, nil)
	return err
}

func (cloudflareMinter) Sweep(ctx context.Context, up Upstream, p connectors.Parent, prefix string) ([]cpc.ProviderChild, error) {
	acct, err := cfAccount(p)
	if err != nil {
		return nil, err
	}
	var out []cpc.ProviderChild
	for page := 1; page <= 50; page++ {
		var toks []struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			ExpiresOn string `json:"expires_on"`
		}
		env, err := cfDo(ctx, up, http.MethodGet, "/client/v4/accounts/"+acct+"/tokens?per_page=50&page="+strconv.Itoa(page), nil, &toks)
		if err != nil {
			return nil, err
		}
		for _, t := range toks {
			if !strings.HasPrefix(t.Name, prefix) {
				continue
			}
			c := cpc.ProviderChild{Handle: t.ID, Name: t.Name}
			if e, err := time.Parse(time.RFC3339, t.ExpiresOn); err == nil {
				c.Expires = e.Unix()
			}
			out = append(out, c)
		}
		if len(toks) < 50 || env.ResultInfo == nil || (env.ResultInfo.TotalPages > 0 && page >= env.ResultInfo.TotalPages) {
			break
		}
	}
	return out, nil
}
