package connproxy

import (
	"context"
	"encoding/json"
	"errors"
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
// the service account the scope names in the parent's mint map. The
// handle is "<service account id>:<token id>", since a token is deleted
// under its account (DELETE /api/serviceaccounts/<id>/tokens/<token id>).
type grafanaMinter struct{}

func init() { RegisterMinter(connectors.KindGrafana, grafanaMinter{}) }

func (grafanaMinter) Plaintext() bool { return false }

var jsonHdr = http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}

func grafanaAccount(p connectors.Parent, scope string) (string, error) {
	id := p.Mint[scope]
	if _, err := strconv.ParseUint(id, 10, 64); err != nil {
		return "", errors.New("no service account for scope")
	}
	return id, nil
}

func (grafanaMinter) Mint(ctx context.Context, up Upstream, p connectors.Parent, scope, name string, secondsToLive int64) (string, string, int64, error) {
	sa, err := grafanaAccount(p, scope)
	if err != nil {
		return "", "", 0, &upstreamError{code: cpc.CodeBadRequest}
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
	mine := false
	for _, id := range p.Mint {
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
	var out []cpc.ProviderChild
	seen := map[string]bool{}
	for _, sa := range p.Mint {
		if _, err := strconv.ParseUint(sa, 10, 64); err != nil || seen[sa] {
			continue
		}
		seen[sa] = true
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
