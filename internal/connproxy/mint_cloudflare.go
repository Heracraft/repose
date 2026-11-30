package connproxy

import (
	"context"
	"encoding/json"
	"net/http"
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
// change. The handle is the token's id. The guest needs the token itself
// for wrangler, so it goes back to the api in clear (Plaintext) and is
// never sealed into a child.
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

// cfPolicies builds the scope's policies from the account's permission
// groups: one policy for the account's permissions and one for every zone
// in the account.
func cfPolicies(ctx context.Context, up Upstream, acct, scope string) ([]map[string]any, error) {
	perms, ok := connectors.CloudflarePolicies[scope]
	if !ok {
		return nil, &upstreamError{code: cpc.CodeBadRequest}
	}
	var groups []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if _, err := cfDo(ctx, up, http.MethodGet, "/client/v4/accounts/"+acct+"/tokens/permission_groups", nil, &groups); err != nil {
		return nil, err
	}
	byName := map[string]string{}
	for _, g := range groups {
		byName[strings.ToLower(g.Name)] = g.ID
	}
	var account, zone []map[string]string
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
			// The account does not list a permission the scope means:
			// nothing is minted rather than a token short of it.
			return nil, &upstreamError{code: cpc.CodeUpstreamError}
		}
		if p.Zone {
			zone = append(zone, map[string]string{"id": id})
		} else {
			account = append(account, map[string]string{"id": id})
		}
	}
	res := "com.cloudflare.api.account." + acct
	var out []map[string]any
	if len(account) > 0 {
		out = append(out, map[string]any{"effect": "allow", "resources": map[string]any{res: "*"}, "permission_groups": account})
	}
	if len(zone) > 0 {
		out = append(out, map[string]any{"effect": "allow", "resources": map[string]any{res: map[string]any{"com.cloudflare.api.account.zone.*": "*"}}, "permission_groups": zone})
	}
	return out, nil
}

func (cloudflareMinter) Mint(ctx context.Context, up Upstream, p connectors.Parent, scope, name string, secondsToLive int64) (string, string, int64, error) {
	acct, err := cfAccount(p)
	if err != nil {
		return "", "", 0, err
	}
	pols, err := cfPolicies(ctx, up, acct, scope)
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
