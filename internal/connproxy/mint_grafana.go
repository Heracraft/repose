package connproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// grafanaMinter mints Grafana service account tokens (proposal §11.2):
// POST /api/serviceaccounts/<id>/tokens with {name, secondsToLive}, on
// the service account the scope names in the parent's mint map, or on
// repose's own account for the scope, made on first use. The
// handle is "<service account id>:<token id>", since a token is deleted
// under its account (DELETE /api/serviceaccounts/<id>/tokens/<token id>).
type grafanaMinter struct{}

func init() { RegisterMinter(connectors.KindGrafana, grafanaMinter{}) }

func (grafanaMinter) Plaintext() bool { return false }

var jsonHdr = http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}

// grafanaRoles is the role of the service account repose makes for each
// scope when the connector names none (DECISIONS I-1878): the parent token
// may create service accounts, so the user pastes one token and nothing else.
var grafanaRoles = map[string]string{"viewer": "Viewer", "editor": "Editor"}

// grafanaAutoName is the name of the service account repose makes for scope.
func grafanaAutoName(scope string) string { return "repose-" + scope }

type grafanaSA struct {
	ID   json.Number `json:"id"`
	Name string      `json:"name"`
	Role string      `json:"role"`
}

// grafanaFind returns the id of the service account named grafanaAutoName
// (scope), or "" when there is none. One with another role is refused: the
// name is repose's, but the role decides what a grant can do.
func grafanaFind(ctx context.Context, up Upstream, scope string) (string, error) {
	name := grafanaAutoName(scope)
	st, _, b, err := up.Do(ctx, http.MethodGet, "/api/serviceaccounts/search?perpage=100&query="+url.QueryEscape(name), jsonHdr, nil)
	if err != nil {
		return "", err
	}
	if st < 200 || st >= 300 {
		return "", &upstreamError{code: codeFor(st), status: st}
	}
	var out struct {
		ServiceAccounts []grafanaSA `json:"serviceAccounts"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return "", &upstreamError{code: cpc.CodeUpstreamError, status: st}
	}
	for _, a := range out.ServiceAccounts {
		if a.Name != name {
			continue
		}
		if a.Role != grafanaRoles[scope] {
			return "", &upstreamError{code: cpc.CodeUpstreamError, status: http.StatusConflict}
		}
		return a.ID.String(), nil
	}
	return "", nil
}

// grafanaAccount returns the service account a scope's tokens are made on:
// the one the connector names, else repose's own, made on first use.
func grafanaAccount(ctx context.Context, up Upstream, p connectors.Parent, scope string) (string, error) {
	if id := p.Mint[scope]; id != "" {
		if _, err := strconv.ParseUint(id, 10, 64); err != nil {
			return "", &upstreamError{code: cpc.CodeBadRequest}
		}
		return id, nil
	}
	role, ok := grafanaRoles[scope]
	if !ok {
		return "", &upstreamError{code: cpc.CodeBadRequest}
	}
	if id, err := grafanaFind(ctx, up, scope); err != nil || id != "" {
		return id, err
	}
	body, _ := json.Marshal(map[string]any{"name": grafanaAutoName(scope), "role": role, "isDisabled": false})
	st, _, b, err := up.Do(ctx, http.MethodPost, "/api/serviceaccounts", jsonHdr, body)
	if err != nil {
		return "", err
	}
	if st >= 200 && st < 300 {
		var a grafanaSA
		if err := json.Unmarshal(b, &a); err != nil || a.ID == "" {
			return "", &upstreamError{code: cpc.CodeUpstreamError, status: st}
		}
		return a.ID.String(), nil
	}
	// Another mint made it first: use that one.
	if id, ferr := grafanaFind(ctx, up, scope); ferr == nil && id != "" {
		return id, nil
	}
	return "", &upstreamError{code: codeFor(st), status: st}
}

// grafanaAccounts is every service account the connector mints on: those
// it names and repose's own that exist. It makes none. A failed lookup of
// repose's own skips it, so it never blocks cleanup on the named ones;
// revoke then refuses a handle on it, which is the safe side.
func grafanaAccounts(ctx context.Context, up Upstream, p connectors.Parent) []string {
	var out []string
	seen := map[string]bool{}
	add := func(id string) {
		if _, err := strconv.ParseUint(id, 10, 64); err == nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range p.Mint {
		add(id)
	}
	for scope := range grafanaRoles {
		if p.Mint[scope] != "" {
			continue
		}
		if id, err := grafanaFind(ctx, up, scope); err == nil {
			add(id)
		}
	}
	return out
}

func (grafanaMinter) Mint(ctx context.Context, up Upstream, p connectors.Parent, scope, name string, secondsToLive int64) (string, string, int64, error) {
	sa, err := grafanaAccount(ctx, up, p, scope)
	if err != nil {
		return "", "", 0, err
	}
	body, _ := json.Marshal(map[string]any{"name": name, "secondsToLive": secondsToLive})
	st, _, b, err := up.Do(ctx, http.MethodPost, "/api/serviceaccounts/"+sa+"/tokens", jsonHdr, body)
	if err != nil {
		return "", "", 0, err
	}
	if st < 200 || st >= 300 {
		return "", "", 0, &upstreamError{code: codeFor(st), status: st}
	}
	var out struct {
		ID  json.Number `json:"id"`
		Key string      `json:"key"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.ID == "" || out.Key == "" {
		return "", "", 0, &upstreamError{code: cpc.CodeUpstreamError, status: st}
	}
	return sa + ":" + out.ID.String(), out.Key, 0, nil
}

func (grafanaMinter) Revoke(ctx context.Context, up Upstream, p connectors.Parent, handle string) error {
	sa, tok, ok := strings.Cut(handle, ":")
	if _, err := strconv.ParseUint(sa, 10, 64); !ok || err != nil {
		return &upstreamError{code: cpc.CodeBadRequest}
	}
	if _, err := strconv.ParseUint(tok, 10, 64); err != nil {
		return &upstreamError{code: cpc.CodeBadRequest}
	}
	// Only a token on one of the connector's own service accounts: a
	// handle naming another account would delete a token repose never
	// made (critic P3-4).
	accounts := grafanaAccounts(ctx, up, p)
	mine := false
	for _, id := range accounts {
		mine = mine || id == sa
	}
	if !mine {
		return &upstreamError{code: cpc.CodeBadRequest}
	}
	st, _, _, err := up.Do(ctx, http.MethodDelete, "/api/serviceaccounts/"+sa+"/tokens/"+tok, jsonHdr, nil)
	if err != nil {
		return err
	}
	if (st >= 200 && st < 300) || st == http.StatusNotFound {
		return nil
	}
	return &upstreamError{code: codeFor(st), status: st}
}

func (grafanaMinter) Sweep(ctx context.Context, up Upstream, p connectors.Parent, prefix string) ([]cpc.ProviderChild, error) {
	accounts := grafanaAccounts(ctx, up, p)
	var out []cpc.ProviderChild
	for _, sa := range accounts {
		st, _, b, err := up.Do(ctx, http.MethodGet, "/api/serviceaccounts/"+url.PathEscape(sa)+"/tokens", jsonHdr, nil)
		if err != nil {
			return nil, err
		}
		if st < 200 || st >= 300 {
			return nil, &upstreamError{code: codeFor(st), status: st}
		}
		var toks []struct {
			ID         json.Number `json:"id"`
			Name       string      `json:"name"`
			Expiration *time.Time  `json:"expiration"`
		}
		if err := json.Unmarshal(b, &toks); err != nil {
			return nil, &upstreamError{code: cpc.CodeUpstreamError, status: st}
		}
		for _, t := range toks {
			if !strings.HasPrefix(t.Name, prefix) {
				continue
			}
			c := cpc.ProviderChild{Handle: sa + ":" + t.ID.String(), Name: t.Name}
			if t.Expiration != nil {
				c.Expires = t.Expiration.Unix()
			}
			out = append(out, c)
		}
	}
	return out, nil
}
