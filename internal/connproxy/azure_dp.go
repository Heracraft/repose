package connproxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/connectors"
)

// Azure data-plane RG ownership verification and proxy-side ACR token
// exchange (DECISIONS I-2344).
//
// Security invariants:
//   - RG ownership checks use the grant's sealed ARM token inside connproxy,
//     keyed per sealed child SID (never shared across grants/tenants), bounded
//     in memory, deduplicated with singleflight, and fail CLOSED (403
//     ScopeDenied) on any miss or error.
//   - ACR authentication (/oauth2/exchange and /oauth2/token) runs wholly
//     inside connproxy using the sealed Entra containerregistry token. No real
//     Entra token, ACR refresh token, or ACR access JWT ever leaves connproxy.
//   - Never log resource names, RG names, paths, or tokens.

const (
	azureRGCacheTTL     = 60 * time.Second
	azureRGCacheMax     = 1024
	azureRGSubsMax      = 50
	azureRGLookupBudget = 10 * time.Second
	azureARMMaxPages    = 5

	acrCacheMax       = 256
	acrRefreshTTL     = 10 * time.Minute
	acrAccessTTL      = 4 * time.Minute
	acrExchangeBudget = 10 * time.Second
)

type azureSubsEntry struct {
	subs []string
	exp  time.Time
}

type azureRGEntry struct {
	rgs map[string]bool // lowercase RG names verified to own the resource
	exp time.Time
}

type azureRGFlight struct {
	done chan struct{}
	ok   bool
}

type azureRGCache struct {
	mu      sync.Mutex
	subs    map[string]azureSubsEntry
	hits    map[string]azureRGEntry
	flights map[string]*azureRGFlight
}

func (s *Server) verifyAzureRG(ctx context.Context, c connectors.Child, target connectors.AzureDataPlaneTarget, workspaceID string, requiredRGs []string) bool {
	if len(requiredRGs) == 0 {
		return true
	}
	resKey := target.Host
	if target.Product == "logs" {
		resKey = target.Host + "/" + strings.ToLower(workspaceID)
	}
	cacheKey := c.SID + "\x00" + resKey
	flightKey := cacheKey + "\x00" + strings.Join(requiredRGs, ",")
	now := s.now()

	// Check cache and singleflight atomically under one lock so a concurrent
	// caller can never slip between a flight completing and the cache write.
	s.azRG.mu.Lock()
	if s.azRG.hasHitLocked(cacheKey, requiredRGs, now) {
		s.azRG.mu.Unlock()
		return true
	}
	if s.azRG.flights == nil {
		s.azRG.flights = map[string]*azureRGFlight{}
	}
	if fl, inFlight := s.azRG.flights[flightKey]; inFlight {
		s.azRG.mu.Unlock()
		select {
		case <-fl.done:
			return fl.ok
		case <-ctx.Done():
			return false
		}
	}
	fl := &azureRGFlight{done: make(chan struct{})}
	s.azRG.flights[flightKey] = fl
	s.azRG.mu.Unlock()

	ok := false
	matchedRG := ""
	defer func() {
		s.azRG.mu.Lock()
		if matchedRG != "" {
			s.azRG.putHitLocked(cacheKey, matchedRG, s.now().Add(azureRGCacheTTL))
		}
		delete(s.azRG.flights, flightKey)
		s.azRG.mu.Unlock()
		fl.ok = ok
		close(fl.done)
	}()

	// Detach from the first caller's cancel signal (P4) so an early disconnect
	// cannot abort a singleflight lookup shared with coalesced waiters.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), azureRGLookupBudget)
	defer cancel()

	matchedRG = s.lookupAzureResourceRG(lctx, c.SID, c.Azure.Token, target, workspaceID, requiredRGs)
	if matchedRG == "" {
		return false
	}
	ok = true
	return true
}

func (c *azureRGCache) hasHitLocked(key string, requiredRGs []string, now time.Time) bool {
	ent, ok := c.hits[key]
	if !ok || !now.Before(ent.exp) {
		return false
	}
	for _, rg := range requiredRGs {
		if ent.rgs[strings.ToLower(rg)] {
			return true
		}
	}
	return false
}

func (c *azureRGCache) putHitLocked(key, rg string, exp time.Time) {
	if c.hits == nil {
		c.hits = map[string]azureRGEntry{}
	}
	if len(c.hits) >= azureRGCacheMax {
		// Evict expired first; if still full, reset to keep memory strictly bounded.
		now := exp.Add(-azureRGCacheTTL)
		for k, v := range c.hits {
			if !now.Before(v.exp) {
				delete(c.hits, k)
			}
		}
		if len(c.hits) >= azureRGCacheMax {
			c.hits = map[string]azureRGEntry{}
		}
	}
	ent := c.hits[key]
	if ent.rgs == nil {
		ent.rgs = map[string]bool{}
	}
	ent.rgs[strings.ToLower(rg)] = true
	ent.exp = exp
	c.hits[key] = ent
}

func armNextPath(nextLink string) (string, bool) {
	if nextLink == "" {
		return "", false
	}
	u, err := url.Parse(nextLink)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || !strings.EqualFold(u.Host, "management.azure.com") {
		return "", false
	}
	p := u.EscapedPath()
	if p == "" || !strings.HasPrefix(p, "/") {
		return "", false
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p, true
}

func (s *Server) azureSubscriptions(ctx context.Context, sid, armToken string) ([]string, bool) {
	now := s.now()
	s.azRG.mu.Lock()
	if ent, ok := s.azRG.subs[sid]; ok && now.Before(ent.exp) {
		subs := append([]string(nil), ent.subs...)
		s.azRG.mu.Unlock()
		return subs, len(subs) > 0
	}
	s.azRG.mu.Unlock()

	var subs []string
	nextPath := "/subscriptions?api-version=2022-12-01"
	for page := 0; page < azureARMMaxPages && nextPath != "" && len(subs) < azureRGSubsMax; page++ {
		body, status, ok := s.armGetJSON(ctx, armToken, nextPath)
		if !ok || status != http.StatusOK {
			if page == 0 {
				return nil, false
			}
			break
		}
		var resp struct {
			Value []struct {
				SubscriptionID string `json:"subscriptionId"`
			} `json:"value"`
			NextLink string `json:"nextLink"`
		}
		if json.Unmarshal(body, &resp) != nil {
			if page == 0 {
				return nil, false
			}
			break
		}
		for _, item := range resp.Value {
			id := strings.TrimSpace(item.SubscriptionID)
			if id == "" || strings.ContainsAny(id, "/?# \r\n") {
				continue
			}
			subs = append(subs, id)
			if len(subs) >= azureRGSubsMax {
				break
			}
		}
		np, ok := armNextPath(resp.NextLink)
		if !ok {
			break
		}
		nextPath = np
	}
	if len(subs) == 0 {
		return nil, false
	}
	s.azRG.mu.Lock()
	if s.azRG.subs == nil {
		s.azRG.subs = map[string]azureSubsEntry{}
	}
	if len(s.azRG.subs) >= azureRGCacheMax {
		s.azRG.subs = map[string]azureSubsEntry{}
	}
	s.azRG.subs[sid] = azureSubsEntry{subs: subs, exp: s.now().Add(azureRGCacheTTL)}
	s.azRG.mu.Unlock()
	return subs, true
}

func (s *Server) lookupAzureResourceRG(ctx context.Context, sid, armToken string, target connectors.AzureDataPlaneTarget, workspaceID string, requiredRGs []string) string {
	subs, ok := s.azureSubscriptions(ctx, sid, armToken)
	if !ok {
		return ""
	}
	for _, rg := range requiredRGs {
		escRG := url.PathEscape(rg)
		for _, sub := range subs {
			escSub := url.PathEscape(sub)
			switch target.Product {
			case "storage":
				p := "/subscriptions/" + escSub + "/resourceGroups/" + escRG + "/providers/Microsoft.Storage/storageAccounts/" + url.PathEscape(target.ResourceLabel) + "?api-version=2023-05-01"
				if _, status, ok := s.armGetJSON(ctx, armToken, p); ok && status == http.StatusOK {
					return rg
				}
			case "acr":
				p := "/subscriptions/" + escSub + "/resourceGroups/" + escRG + "/providers/Microsoft.ContainerRegistry/registries/" + url.PathEscape(target.ResourceLabel) + "?api-version=2023-07-01"
				if _, status, ok := s.armGetJSON(ctx, armToken, p); ok && status == http.StatusOK {
					return rg
				}
			case "keyvault":
				p := "/subscriptions/" + escSub + "/resourceGroups/" + escRG + "/providers/Microsoft.KeyVault/vaults/" + url.PathEscape(target.ResourceLabel) + "?api-version=2023-07-01"
				if _, status, ok := s.armGetJSON(ctx, armToken, p); ok && status == http.StatusOK {
					return rg
				}
			case "openai":
				// First try direct account GET by label; verify endpoint
				// hostname matches host strictly (no account-name fallback).
				p := "/subscriptions/" + escSub + "/resourceGroups/" + escRG + "/providers/Microsoft.CognitiveServices/accounts/" + url.PathEscape(target.ResourceLabel) + "?api-version=2023-05-01"
				if body, status, ok := s.armGetJSON(ctx, armToken, p); ok && status == http.StatusOK {
					if cognitiveAccountMatchesHost(body, target.Host, target.ResourceLabel) {
						return rg
					}
				}
				// Fallback: list accounts in this RG (following nextLink up to
				// azureARMMaxPages) to support customSubDomainName != account name.
				listPath := "/subscriptions/" + escSub + "/resourceGroups/" + escRG + "/providers/Microsoft.CognitiveServices/accounts?api-version=2023-05-01"
				for page := 0; page < azureARMMaxPages && listPath != ""; page++ {
					body, status, ok := s.armGetJSON(ctx, armToken, listPath)
					if !ok || status != http.StatusOK {
						break
					}
					matched, nextLink := cognitiveAccountListMatchesHost(body, target.Host, target.ResourceLabel)
					if matched {
						return rg
					}
					np, ok := armNextPath(nextLink)
					if !ok {
						break
					}
					listPath = np
				}
			case "logs":
				listPath := "/subscriptions/" + escSub + "/resourceGroups/" + escRG + "/providers/Microsoft.OperationalInsights/workspaces?api-version=2023-09-01"
				for page := 0; page < azureARMMaxPages && listPath != ""; page++ {
					body, status, ok := s.armGetJSON(ctx, armToken, listPath)
					if !ok || status != http.StatusOK {
						break
					}
					matched, nextLink := logAnalyticsWorkspaceListMatches(body, workspaceID)
					if matched {
						return rg
					}
					np, ok := armNextPath(nextLink)
					if !ok {
						break
					}
					listPath = np
				}
			}
		}
	}
	return ""
}

type cognitiveAccountObj struct {
	Name       string `json:"name"`
	Properties struct {
		CustomSubDomainName string            `json:"customSubDomainName"`
		Endpoint            string            `json:"endpoint"`
		Endpoints           map[string]string `json:"endpoints"`
	} `json:"properties"`
}

func cognitiveObjMatchesHost(obj cognitiveAccountObj, host, label string) bool {
	hasEndpoints := obj.Properties.Endpoint != "" || len(obj.Properties.Endpoints) > 0
	if obj.Properties.Endpoint != "" {
		if u, err := url.Parse(obj.Properties.Endpoint); err == nil && strings.EqualFold(u.Hostname(), host) {
			return true
		}
	}
	for _, ep := range obj.Properties.Endpoints {
		if u, err := url.Parse(ep); err == nil && strings.EqualFold(u.Hostname(), host) {
			return true
		}
	}
	if !hasEndpoints && obj.Properties.CustomSubDomainName != "" {
		return strings.EqualFold(obj.Properties.CustomSubDomainName, label)
	}
	return false
}

func cognitiveAccountMatchesHost(body []byte, host, label string) bool {
	var obj cognitiveAccountObj
	if json.Unmarshal(body, &obj) != nil {
		return false
	}
	return cognitiveObjMatchesHost(obj, host, label)
}

func cognitiveAccountListMatchesHost(body []byte, host, label string) (bool, string) {
	var list struct {
		Value    []cognitiveAccountObj `json:"value"`
		NextLink string                `json:"nextLink"`
	}
	if json.Unmarshal(body, &list) != nil {
		return false, ""
	}
	for _, obj := range list.Value {
		if cognitiveObjMatchesHost(obj, host, label) {
			return true, ""
		}
	}
	return false, list.NextLink
}

func logAnalyticsWorkspaceListMatches(body []byte, workspaceID string) (bool, string) {
	var list struct {
		Value []struct {
			Properties struct {
				CustomerID string `json:"customerId"`
			} `json:"properties"`
		} `json:"value"`
		NextLink string `json:"nextLink"`
	}
	if json.Unmarshal(body, &list) != nil {
		return false, ""
	}
	for _, ws := range list.Value {
		if ws.Properties.CustomerID != "" && strings.EqualFold(ws.Properties.CustomerID, workspaceID) {
			return true, ""
		}
	}
	return false, list.NextLink
}

// checkAzureStorageCopySource enforces RG isolation on x-ms-copy-source for
// RG-scoped storage grants so a caller cannot copy blobs from an account
// outside the granted resource group (B4).
func (s *Server) checkAzureStorageCopySource(ctx context.Context, c connectors.Child, decision connectors.AzureDataPlaneDecision, headers http.Header) (bool, string) {
	if decision.Target.Product != "storage" || len(decision.RequiredRGs) == 0 {
		return true, ""
	}
	for _, rawSrc := range headers.Values("X-Ms-Copy-Source") {
		src := strings.TrimSpace(rawSrc)
		if src == "" {
			continue
		}
		u, err := url.Parse(src)
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
			return false, "Cross-account Storage copy source must be an HTTPS Azure Storage URL in the granted resource group."
		}
		host := u.Hostname()
		if p := u.Port(); p != "" && p != "443" {
			return false, "Cross-account Storage copy source must use port 443."
		}
		srcTarget, ok := connectors.ParseAzureHost(host)
		if !ok || srcTarget.IsARM || srcTarget.Product != "storage" {
			return false, "Cross-account Storage copy source host is not an allowlisted Azure Storage account."
		}
		if strings.EqualFold(srcTarget.Host, decision.Target.Host) {
			continue
		}
		if !s.verifyAzureRG(ctx, c, srcTarget, "", decision.RequiredRGs) {
			return false, "Cross-account Storage copy source account was not found in the granted resource group."
		}
	}
	return true, ""
}

// checkAzureLogsQueryBody validates the JSON payload of a POST
// /v1|beta/workspaces/{id}/query request on an RG-scoped Log Analytics grant,
// blocking cross-workspace `"workspaces"` arrays and cross-workspace KQL
// operators (workspace(), app(), adx(), cluster()) (B5).
func checkAzureLogsQueryBody(body []byte) (bool, string) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return false, "Log Analytics query body must be valid JSON on resource-group-scoped grants."
	}
	for k, raw := range payload {
		if strings.EqualFold(k, "workspaces") {
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("[]")) {
				return false, "Cross-workspace queries are not allowed on resource-group-scoped Log Analytics grants."
			}
		}
		if strings.EqualFold(k, "query") {
			var q string
			if err := json.Unmarshal(raw, &q); err != nil {
				return false, "Log Analytics query field must be a JSON string."
			}
			if connectors.AzureKQLCrossRefRe.MatchString(q) {
				return false, "Cross-workspace KQL queries (workspace/app/adx/cluster) are not allowed on resource-group-scoped Log Analytics grants."
			}
		}
	}
	return true, ""
}

func (s *Server) armGetJSON(ctx context.Context, armToken, pathAndQuery string) ([]byte, int, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, connectors.AzureARMOrigin+pathAndQuery, nil)
	if err != nil {
		return nil, 0, false
	}
	req.Header.Set("Authorization", "Bearer "+armToken)
	req.Header.Set("Accept", "application/json")
	resp, err := s.Upstream.RoundTrip(req)
	if err != nil {
		return nil, 0, false
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, resp.StatusCode, false
	}
	return b, resp.StatusCode, true
}

// --- Proxy-side ACR token exchange (zero real tokens in guest) ---

type acrTokEntry struct {
	token string
	exp   time.Time
}

type acrTokenCache struct {
	mu      sync.Mutex
	refresh map[string]acrTokEntry // sid + "\x00" + host -> ACR refresh token
	access  map[string]acrTokEntry // sid + "\x00" + host + "\x00" + scope -> ACR access JWT
}

func (c *acrTokenCache) getRefresh(key string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.refresh[key]
	if !ok || !now.Before(e.exp) {
		return "", false
	}
	return e.token, true
}

func (c *acrTokenCache) putRefresh(key, tok string, now, exp time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refresh == nil {
		c.refresh = map[string]acrTokEntry{}
	}
	if len(c.refresh) >= acrCacheMax {
		for k, v := range c.refresh {
			if !now.Before(v.exp) {
				delete(c.refresh, k)
			}
		}
		if len(c.refresh) >= acrCacheMax {
			c.refresh = map[string]acrTokEntry{}
		}
	}
	c.refresh[key] = acrTokEntry{token: tok, exp: exp}
}

func (c *acrTokenCache) deleteRefresh(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.refresh, key)
}

func (c *acrTokenCache) getAccess(key string, now time.Time) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.access[key]
	if !ok || !now.Before(e.exp) {
		return "", false
	}
	return e.token, true
}

func (c *acrTokenCache) putAccess(key, tok string, now, exp time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.access == nil {
		c.access = map[string]acrTokEntry{}
	}
	if len(c.access) >= acrCacheMax {
		for k, v := range c.access {
			if !now.Before(v.exp) {
				delete(c.access, k)
			}
		}
		if len(c.access) >= acrCacheMax {
			c.access = map[string]acrTokEntry{}
		}
	}
	c.access[key] = acrTokEntry{token: tok, exp: exp}
}

// acrScopeIsReadOnly reports whether an ACR OAuth2 scope string requests only
// read/pull/catalog actions (never push, delete, metadata_write, or wildcard on
// a repository).
func acrScopeIsReadOnly(scope string) bool {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return true
	}
	for _, part := range strings.Fields(scope) {
		f := strings.Split(part, ":")
		if len(f) < 3 {
			return false
		}
		typ := strings.ToLower(f[0])
		name := strings.ToLower(f[1])
		actions := strings.Split(strings.ToLower(f[len(f)-1]), ",")
		switch typ {
		case "registry":
			// registry:catalog:* is ACR's standard read-only catalog scope.
			if name != "catalog" {
				return false
			}
			for _, a := range actions {
				if a != "*" && a != "read" {
					return false
				}
			}
		case "repository", "artifact-repository":
			for _, a := range actions {
				switch a {
				case "pull", "metadata_read", "content/read":
				default:
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

func makeACRPlaceholderJWT(host, reqScope string, exp int64) string {
	hdr, _ := json.Marshal(map[string]string{"alg": "none", "typ": "JWT"})
	var access []map[string]any
	for _, part := range strings.Fields(reqScope) {
		f := strings.Split(part, ":")
		if len(f) >= 3 {
			access = append(access, map[string]any{
				"type":    f[0],
				"name":    strings.Join(f[1:len(f)-1], ":"),
				"actions": strings.Split(f[len(f)-1], ","),
			})
		}
	}
	pay, _ := json.Marshal(map[string]any{
		"aud":    host,
		"exp":    exp,
		"access": access,
	})
	enc := base64.RawURLEncoding
	return enc.EncodeToString(hdr) + "." + enc.EncodeToString(pay) + "." + enc.EncodeToString([]byte(connectors.Placeholder))
}

func azureTenantID(az *connectors.AzureSpec) string {
	if az.TenantID != "" {
		return az.TenantID
	}
	// Fallback: extract tid claim from the Entra JWT if present.
	for _, tok := range []string{az.Tokens["acr"], az.Token} {
		parts := strings.Split(tok, ".")
		if len(parts) != 3 {
			continue
		}
		b, err := base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			continue
		}
		var claims struct {
			TID string `json:"tid"`
		}
		if json.Unmarshal(b, &claims) == nil && claims.TID != "" {
			return claims.TID
		}
	}
	return ""
}

func (s *Server) relayAzureACR(w http.ResponseWriter, r *http.Request, rl *relayed, c connectors.Child, name string, decision connectors.AzureDataPlaneDecision, sub, escSub string) {
	host := decision.Target.Host
	entraTok := c.Azure.Tokens["acr"]

	// Normalize trailing slash so /oauth2/exchange/ and /oauth2/token/ never
	// fall through to sendACR (B6).
	cleanSub := strings.TrimRight(sub, "/")
	if cleanSub == "" {
		cleanSub = "/"
	}

	// 1. Unauthenticated GET /v2/ probe from az acr / OCI clients: answer with
	// a synthetic Bearer challenge pointing at this same host's /oauth2/token.
	if r.Header.Get(connectors.HeaderAzureProbe) == "1" && r.Method == http.MethodGet && cleanSub == "/v2" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://`+host+`/oauth2/token",service="`+host+`"`)
		w.Header().Set(connectors.HeaderACRChallenge, "1")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`+"\n")
		rl.status = http.StatusUnauthorized
		rl.outcome = OutcomeAllowed
		s.finish(rl)
		return
	}

	// 2. Synthetic POST /oauth2/exchange: never return a real ACR refresh token
	// to the guest; return the non-secret placeholder instead.
	if strings.EqualFold(cleanSub, "/oauth2/exchange") {
		if r.Method != http.MethodPost {
			s.scopeDenied(w, rl, name, c.Azure.Scope, "Method is not allowed on /oauth2/exchange.")
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 64<<10))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"refresh_token": connectors.Placeholder})
		rl.status = http.StatusOK
		rl.outcome = OutcomeAllowed
		s.finish(rl)
		return
	}

	// 3. Synthetic GET or POST /oauth2/token: validate service and ALL scope
	// parameters (never just vals.Get) and return a non-secret placeholder JWT.
	if strings.EqualFold(cleanSub, "/oauth2/token") {
		if r.Method != http.MethodPost && r.Method != http.MethodGet {
			s.scopeDenied(w, rl, name, c.Azure.Scope, "Method is not allowed on /oauth2/token.")
			return
		}
		var allScopes []string
		var services []string
		if q := r.URL.Query(); len(q) > 0 {
			allScopes = append(allScopes, q["scope"]...)
			services = append(services, q["service"]...)
		}
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
			if vals, err := url.ParseQuery(string(body)); err == nil {
				allScopes = append(allScopes, vals["scope"]...)
				services = append(services, vals["service"]...)
			}
		}
		for _, svc := range services {
			if sTrim := strings.TrimSpace(svc); sTrim != "" && !strings.EqualFold(sTrim, host) {
				s.scopeDenied(w, rl, name, c.Azure.Scope, "ACR token service does not match target registry host.")
				return
			}
		}
		if decision.ReadOnly {
			for _, sc := range allScopes {
				if !acrScopeIsReadOnly(sc) {
					s.scopeDenied(w, rl, name, c.Azure.Scope, "ACR write or delete actions require acr:edit.")
					return
				}
			}
		}
		reqScope := strings.Join(allScopes, " ")
		tok := makeACRPlaceholderJWT(host, reqScope, s.now().Add(5*time.Minute).Unix())
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": tok})
		rl.status = http.StatusOK
		rl.outcome = OutcomeAllowed
		s.finish(rl)
		return
	}

	// Reject any other /oauth2 or /oauth2/* path so no OAuth endpoint ever
	// falls through to sendACR (B6).
	if strings.EqualFold(cleanSub, "/oauth2") || strings.HasPrefix(strings.ToLower(cleanSub), "/oauth2/") {
		s.scopeDenied(w, rl, name, c.Azure.Scope, "Direct ACR OAuth2 requests are handled by the connector proxy.")
		return
	}

	// 4. Real ACR data-plane request (/v2/..., /acr/v1/...): buffer body up to
	// MaxBody so we can transparently handle ACR's 401 WWW-Authenticate Bearer
	// challenge inside connproxy and retry with a proxy-minted ACR access JWT.
	var body []byte
	if r.Body != nil && r.ContentLength != 0 {
		var berr error
		body, berr = io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
		if berr != nil {
			var mbe *http.MaxBytesError
			if errors.As(berr, &mbe) {
				s.tooLarge(w, rl)
				return
			}
			s.fail(w, rl, OutcomeBadRequest, connectors.ErrNoGrant, name, "")
			return
		}
	}
	rl.toProvider = int64(len(body))

	sendACR := func(bearer string) (*http.Response, error) {
		target := &url.URL{Scheme: "https", Host: host, Path: sub, RawPath: escSub, RawQuery: r.URL.RawQuery}
		var reqBody io.Reader
		if len(body) > 0 {
			reqBody = bytes.NewReader(body)
		}
		out, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), reqBody)
		if err != nil {
			return nil, err
		}
		out.ContentLength = int64(len(body))
		for k, vs := range r.Header {
			if dropRequestHeader(k) {
				continue
			}
			out.Header[k] = append([]string(nil), vs...)
		}
		if bearer != "" {
			out.Header.Set("Authorization", "Bearer "+bearer)
		}
		return s.Upstream.RoundTrip(out)
	}

	// Try cached scope if we can predict it; otherwise let ACR send its exact
	// WWW-Authenticate challenge and fulfill it inside connproxy.
	inferredScope := inferACRScope(sub, r.Method, decision.ReadOnly)
	var bearer string
	if inferredScope != "" {
		if tok, ok := s.acrTok.getAccess(c.SID+"\x00"+host+"\x00"+inferredScope, s.now()); ok {
			bearer = tok
		}
	}

	resp, err := sendACR(bearer)
	if err != nil {
		s.fail(w, rl, OutcomeUpstreamError, connectors.ErrUpstreamUnreachable, name, host)
		return
	}

	if resp.StatusCode == http.StatusUnauthorized {
		challenge := resp.Header.Get("WWW-Authenticate")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()

		realm, service, chalScope, ok := parseACRChallenge(challenge, host)
		if ok {
			if decision.ReadOnly && !acrScopeIsReadOnly(chalScope) {
				s.scopeDenied(w, rl, name, c.Azure.Scope, "ACR write or delete actions require acr:edit.")
				return
			}
			acrJWT, err := s.exchangeACRToken(r.Context(), c, host, realm, service, chalScope, entraTok)
			if err == nil && acrJWT != "" {
				resp, err = sendACR(acrJWT)
				if err != nil {
					s.fail(w, rl, OutcomeUpstreamError, connectors.ErrUpstreamUnreachable, name, host)
					return
				}
			} else {
				rl.outcome, rl.status = OutcomeUpstream401, http.StatusForbidden
				writeError(w, rl.status, "forbidden", host+" refused this request.")
				s.finish(rl)
				return
			}
		} else {
			rl.outcome, rl.status = OutcomeUpstream401, http.StatusForbidden
			writeError(w, rl.status, "forbidden", host+" refused this request.")
			s.finish(rl)
			return
		}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		rl.outcome, rl.status = OutcomeRefusedByPath, http.StatusForbidden
		writeError(w, rl.status, "forbidden", host+" refused this request.")
		s.finish(rl)
		return
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		s.auth.ok(credKey(c), s.now())
	}
	for k, vs := range resp.Header {
		if dropResponseHeader(k) {
			continue
		}
		w.Header()[k] = append([]string(nil), vs...)
	}
	w.WriteHeader(resp.StatusCode)
	rl.status = resp.StatusCode
	rl.outcome = OutcomeAllowed
	rl.fromProvider, _ = streamCopy(w, resp.Body)
	s.finish(rl)
}

func inferACRScope(sub, method string, readOnly bool) string {
	if sub == "/v2/_catalog" || sub == "/acr/v1/_catalog" {
		return "registry:catalog:*"
	}
	if strings.HasPrefix(sub, "/v2/") {
		rest := strings.TrimPrefix(sub, "/v2/")
		for _, marker := range []string{"/tags/", "/manifests/", "/blobs/"} {
			if idx := strings.Index(rest, marker); idx > 0 {
				repo := rest[:idx]
				if readOnly || method == http.MethodGet || method == http.MethodHead {
					return "repository:" + repo + ":pull"
				}
				return "repository:" + repo + ":pull,push,delete"
			}
		}
	}
	return ""
}

// parseAuthParams parses RFC 7235/6750 comma-separated key=value / key="quoted,value"
// auth parameters without splitting commas inside quoted strings (B6).
func parseAuthParams(rest string) map[string]string {
	params := map[string]string{}
	i := 0
	n := len(rest)
	for i < n {
		for i < n && (rest[i] == ' ' || rest[i] == '\t' || rest[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		kStart := i
		for i < n && rest[i] != '=' && rest[i] != ',' {
			i++
		}
		if i >= n || rest[i] != '=' {
			for i < n && rest[i] != ',' {
				i++
			}
			continue
		}
		key := strings.ToLower(strings.TrimSpace(rest[kStart:i]))
		i++ // skip '='
		for i < n && (rest[i] == ' ' || rest[i] == '\t') {
			i++
		}
		var val string
		if i < n && rest[i] == '"' {
			i++ // skip opening '"'
			var sb strings.Builder
			for i < n {
				if rest[i] == '\\' && i+1 < n {
					sb.WriteByte(rest[i+1])
					i += 2
					continue
				}
				if rest[i] == '"' {
					i++ // skip closing '"'
					break
				}
				sb.WriteByte(rest[i])
				i++
			}
			val = sb.String()
			for i < n && rest[i] != ',' {
				i++
			}
		} else {
			vStart := i
			for i < n && rest[i] != ',' {
				i++
			}
			val = strings.TrimSpace(rest[vStart:i])
		}
		if key != "" {
			params[key] = val
		}
	}
	return params
}

// parseACRChallenge parses a Docker/ACR WWW-Authenticate: Bearer header and
// enforces that realm is https://<same-host>/oauth2/token and service matches
// expectedHost so connproxy never sends an Entra or refresh token elsewhere.
func parseACRChallenge(hdr, expectedHost string) (realm, service, scope string, ok bool) {
	trimmed := strings.TrimSpace(hdr)
	if len(trimmed) < 7 || !strings.EqualFold(trimmed[:7], "Bearer ") {
		return "", "", "", false
	}
	params := parseAuthParams(trimmed[7:])
	realm = params["realm"]
	service = params["service"]
	scope = params["scope"]
	u, err := url.Parse(realm)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), expectedHost) || u.Path != "/oauth2/token" {
		return "", "", "", false
	}
	if service == "" {
		service = expectedHost
	} else if !strings.EqualFold(service, expectedHost) {
		return "", "", "", false
	}
	return realm, service, scope, true
}

func (s *Server) exchangeACRToken(ctx context.Context, c connectors.Child, host, realm, service, chalScope, entraTok string) (string, error) {
	now := s.now()
	accKey := c.SID + "\x00" + host + "\x00" + chalScope
	if tok, ok := s.acrTok.getAccess(accKey, now); ok {
		return tok, nil
	}
	ectx, cancel := context.WithTimeout(ctx, acrExchangeBudget)
	defer cancel()

	refKey := c.SID + "\x00" + host
	fetchRefresh := func() (string, error) {
		form := url.Values{
			"grant_type":   {"access_token"},
			"service":      {service},
			"access_token": {entraTok},
		}
		if tid := azureTenantID(c.Azure); tid != "" {
			form.Set("tenant", tid)
		}
		req, err := http.NewRequestWithContext(ectx, http.MethodPost, "https://"+host+"/oauth2/exchange", strings.NewReader(form.Encode()))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := s.Upstream.RoundTrip(req)
		if err != nil {
			return "", err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", errors.New("acr exchange failed")
		}
		var ex struct {
			RefreshToken string `json:"refresh_token"`
		}
		if json.Unmarshal(b, &ex) != nil || ex.RefreshToken == "" {
			return "", errors.New("acr exchange missing refresh_token")
		}
		exp := now.Add(acrRefreshTTL)
		if childExp := time.Unix(c.Exp, 0); childExp.Before(exp) {
			exp = childExp
		}
		s.acrTok.putRefresh(refKey, ex.RefreshToken, now, exp)
		return ex.RefreshToken, nil
	}

	requestAccess := func(refreshTok string) (string, int, error) {
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"service":       {service},
			"refresh_token": {refreshTok},
		}
		if chalScope != "" {
			form.Set("scope", chalScope)
		}
		req, err := http.NewRequestWithContext(ectx, http.MethodPost, realm, strings.NewReader(form.Encode()))
		if err != nil {
			return "", 0, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := s.Upstream.RoundTrip(req)
		if err != nil {
			return "", 0, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", resp.StatusCode, errors.New("acr token failed")
		}
		var tr struct {
			AccessToken string `json:"access_token"`
			Token       string `json:"token"`
		}
		if json.Unmarshal(b, &tr) != nil {
			return "", resp.StatusCode, errors.New("acr token malformed")
		}
		jwtTok := tr.AccessToken
		if jwtTok == "" {
			jwtTok = tr.Token
		}
		if jwtTok == "" {
			return "", resp.StatusCode, errors.New("acr token empty")
		}
		return jwtTok, resp.StatusCode, nil
	}

	// Step 1: Use cached refresh token if present; otherwise exchange Entra token.
	refreshTok, cached := s.acrTok.getRefresh(refKey, now)
	if !cached {
		var err error
		refreshTok, err = fetchRefresh()
		if err != nil {
			return "", err
		}
	}

	// Step 2: Exchange proxy-held refresh token for scoped ACR access JWT.
	// If a cached refresh token was rejected, evict it and retry Step 1 once (B6).
	jwtTok, status, err := requestAccess(refreshTok)
	if err != nil && cached && status != 0 {
		s.acrTok.deleteRefresh(refKey)
		if fresh, ferr := fetchRefresh(); ferr == nil {
			jwtTok, _, err = requestAccess(fresh)
		}
	}
	if err != nil {
		return "", err
	}
	exp := now.Add(acrAccessTTL)
	if childExp := time.Unix(c.Exp, 0); childExp.Before(exp) {
		exp = childExp
	}
	s.acrTok.putAccess(accKey, jwtTok, now, exp)
	return jwtTok, nil
}
