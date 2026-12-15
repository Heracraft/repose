package connproxy

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// manage serves the api's management routes (contract "Management
// routes"). A parent opens only here; the request path takes only
// children.
func (s *Server) manage(w http.ResponseWriter, r *http.Request) {
	route := r.URL.Path
	if s.Ring == nil {
		s.mgmtDone(route, cpc.CodeKeysUnavailable)
		writeError(w, http.StatusServiceUnavailable, cpc.CodeKeysUnavailable, "the proxy has no key yet")
		return
	}
	if route == cpc.PathHealth {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, cpc.CodeBadRequest, "GET")
			return
		}
		k := s.Ring.Active()
		age := int64(-1)
		if s.Lists != nil && s.Lists.Age() < 1<<62 {
			age = s.Lists.Age().Milliseconds()
		}
		writeJSON(w, cpc.HealthResponse{KID: k.ID, BoxPublic: k.Pub[:], Fresh: s.Lists != nil && s.Lists.Fresh(), StateAge: age})
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, cpc.CodeBadRequest, "POST")
		return
	}
	dec := func(v any) bool {
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxBody))
		if err := d.Decode(v); err != nil {
			s.mgmtDone(route, cpc.CodeBadRequest)
			writeError(w, http.StatusBadRequest, cpc.CodeBadRequest, "the body is not the route's JSON")
			return false
		}
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), manageTimeout)
	defer cancel()
	switch route {
	case cpc.PathCheck:
		var req cpc.CheckRequest
		if dec(&req) {
			s.check(ctx, w, req)
		}
	case cpc.PathDerive:
		var req cpc.DeriveRequest
		if dec(&req) {
			s.derive(w, req)
		}
	case cpc.PathMint:
		var req cpc.MintRequest
		if dec(&req) {
			s.mint(ctx, w, req)
		}
	case cpc.PathRevoke:
		var req cpc.RevokeRequest
		if dec(&req) {
			s.revoke(ctx, w, req)
		}
	case cpc.PathSweep:
		var req cpc.SweepRequest
		if dec(&req) {
			s.sweep(ctx, w, req)
		}
	case cpc.PathReseal:
		var req cpc.ResealRequest
		if dec(&req) {
			out, kid, err := s.Ring.Reseal(req.Parent)
			if err != nil {
				s.mgmtFail(w, route, http.StatusBadRequest, cpc.CodeBadSeal)
				return
			}
			s.mgmtDone(route, "ok")
			writeJSON(w, cpc.ResealResponse{Parent: out, KID: kid})
		}
	case cpc.PathRotate:
		k, err := s.Ring.Rotate(ctx)
		if err != nil {
			s.log().Error("key rotation failed", "event", "connector_proxy_key", "outcome", "rotate_failed", "err", err.Error())
			s.mgmtFail(w, route, http.StatusServiceUnavailable, cpc.CodeKeysUnavailable)
			return
		}
		s.Metrics.keyEvent("rotated")
		s.log().Info("key rotated", "event", "connector_proxy_key", "outcome", "rotated", "key_id", k.ID,
			"cert_fingerprint", connectors.Fingerprint(k.Pub[:]))
		s.mgmtDone(route, "ok")
		writeJSON(w, cpc.RotateResponse{KID: k.ID, BoxPublic: k.Pub[:]})
	default:
		s.mgmtFail(w, route, http.StatusNotFound, "not_found")
	}
}

func (s *Server) mgmtDone(route, code string) {
	s.Metrics.managed(route, code)
	s.log().Info("management call", "event", "connector_proxy_manage", "route", route, "outcome", code)
}

func (s *Server) mgmtFail(w http.ResponseWriter, route string, status int, code string) {
	s.mgmtDone(route, code)
	writeError(w, status, code, code)
}

func (s *Server) check(ctx context.Context, w http.ResponseWriter, req cpc.CheckRequest) {
	p, err := s.Ring.OpenParent(req.Parent)
	if err != nil || (req.ConnectorID != "" && req.ConnectorID != p.ConnectorID) {
		s.mgmtFail(w, cpc.PathCheck, http.StatusBadRequest, cpc.CodeBadSeal)
		return
	}
	defer wipeParent(&p)
	for _, c := range req.Checks {
		m := strings.ToUpper(c.Method)
		if m != http.MethodGet && m != http.MethodHead {
			// A check reads; it never changes the provider's state.
			s.mgmtFail(w, cpc.PathCheck, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		st, _, b, err := s.call(ctx, p.Upstream, p.Inject, m, c.Path, http.Header{"Accept": {"application/json"}}, nil)
		if err == nil && (st < 200 || st >= 300) {
			err = &upstreamError{code: codeFor(st), status: st}
		}
		if err == nil && len(c.Need) > 0 {
			var have map[string]json.RawMessage
			_ = json.Unmarshal(b, &have)
			for _, k := range c.Need {
				if _, ok := have[k]; !ok {
					s.mgmtDone(cpc.PathCheck, cpc.CodeMissingPermission)
					writeJSON(w, cpc.CheckResponse{OK: false, Code: cpc.CodeMissingPermission, Status: st, Failed: c.Path, Missing: k})
					return
				}
			}
		}
		if err != nil {
			code, status := asUpstream(err)
			s.mgmtDone(cpc.PathCheck, code)
			writeJSON(w, cpc.CheckResponse{OK: false, Code: code, Status: status, Failed: c.Path})
			return
		}
	}
	resp := cpc.CheckResponse{OK: true}
	if req.MCPPath != "" {
		cache, err := s.mcpLists(ctx, p.Upstream, p.Inject, req.MCPPath)
		if err != nil {
			code, status := asUpstream(err)
			s.mgmtDone(cpc.PathCheck, code)
			writeJSON(w, cpc.CheckResponse{OK: false, Code: code, Status: status, Failed: req.MCPPath})
			return
		}
		resp.MCPCache, _ = json.Marshal(cache)
	}
	s.mgmtDone(cpc.PathCheck, "ok")
	writeJSON(w, resp)
}

func (s *Server) derive(w http.ResponseWriter, req cpc.DeriveRequest) {
	if req.SigV4 != nil && req.GitHub == nil && req.Azure == nil && len(req.Parent) == 0 && len(req.Child) == 0 {
		host, ok := connectors.AWSUpstreamHost("aws-mcp", req.SigV4.Region, req.SigV4.Partition)
		if !ok {
			// Non-aws partitions (gov/cn) have no aws-mcp.api.aws; seal the regional sts origin.
			host, ok = connectors.AWSUpstreamHost("sts", req.SigV4.Region, req.SigV4.Partition)
		}
		if !ok {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		out, err := s.Ring.MakeSigV4Child(req.Binding, req.Exp, "https://"+host, req.SigV4, s.now())
		if err != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		s.mgmtDone(cpc.PathDerive, "ok")
		writeJSON(w, out)
		return
	}
	if req.GitHub != nil {
		// A GitHub grant's tokens, minted by the api with repose's App
		// (DECISIONS I-1982): sealed as they come, never stored here.
		if len(req.Parent) > 0 || len(req.Child) > 0 || req.SigV4 != nil || req.Azure != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		out, err := s.Ring.MakeGitHubChild(req.Binding, req.Exp, req.GitHub, s.now())
		if err != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		s.mgmtDone(cpc.PathDerive, "ok")
		writeJSON(w, out)
		return
	}
	if req.Azure != nil {
		// An Azure grant's short-lived Entra token and optional narrow scope
		// (DECISIONS I-2338): sealed as it comes, never stored here.
		if len(req.Parent) > 0 || len(req.Child) > 0 || req.SigV4 != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		out, err := s.Ring.MakeAzureChild(req.Binding, req.Exp, req.Azure, s.now())
		if err != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		s.mgmtDone(cpc.PathDerive, "ok")
		writeJSON(w, out)
		return
	}
	var upstream string
	var inj connectors.InjectSpec
	var connID, account string
	switch {
	case len(req.Parent) > 0 && len(req.Child) == 0 && req.SigV4 == nil:
		p, err := s.Ring.OpenParent(req.Parent)
		if err != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadSeal)
			return
		}
		if minterFor(p.Kind) != nil {
			// A minted kind's parent is a token that can make tokens
			// (Grafana's is an org admin's): it never goes into a child.
			// Its children come only from /v1/mint (critic P3-3).
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeUnsupported)
			return
		}
		upstream, inj, connID, account = p.Upstream, p.Inject, p.ConnectorID, p.AccountID
	case len(req.Child) > 0 && len(req.Parent) == 0 && req.SigV4 == nil:
		c, err := s.Ring.OpenChild(req.Child)
		if err != nil {
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadSeal)
			return
		}
		if c.SigV4 != nil || c.GitHub != nil || c.Azure != nil {
			// AWS credentials expire with STS, GitHub's scoped tokens and
			// Azure's Entra tokens within the hour: a refresh mints/exchanges
			// anew instead of re-deriving.
			s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeUnsupported)
			return
		}
		upstream, inj, connID, account = c.Upstream, c.Inject, c.ConnectorID, c.AccountID
	default:
		s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
		return
	}
	// A child serves the connector its credential came from, in the
	// account that connected it.
	if req.Binding.ConnectorID != connID || (account != "" && req.Binding.AccountID != account) {
		s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
		return
	}
	out, err := s.Ring.MakeChild(req.Binding, req.Exp, upstream, inj, s.now())
	if err != nil {
		s.mgmtFail(w, cpc.PathDerive, http.StatusBadRequest, cpc.CodeBadRequest)
		return
	}
	s.mgmtDone(cpc.PathDerive, "ok")
	writeJSON(w, out)
}

func (s *Server) mint(ctx context.Context, w http.ResponseWriter, req cpc.MintRequest) {
	p, err := s.Ring.OpenParent(req.Parent)
	if err != nil {
		s.mgmtFail(w, cpc.PathMint, http.StatusBadRequest, cpc.CodeBadSeal)
		return
	}
	defer wipeParent(&p)
	m := minterFor(connectors.Kind(req.Kind))
	if m == nil || string(p.Kind) != req.Kind {
		s.mgmtFail(w, cpc.PathMint, http.StatusBadRequest, cpc.CodeUnsupported)
		return
	}
	if req.Plaintext && !m.Plaintext() {
		s.mgmtFail(w, cpc.PathMint, http.StatusBadRequest, cpc.CodeBadRequest)
		return
	}
	if !strings.HasPrefix(req.Name, connectors.MintPrefixFor(p.ConnectorID)) || len(req.Name) > 190 || req.SecondsToLive <= 0 || req.SecondsToLive > connectors.MaxGrantSeconds+3600 ||
		req.Binding.ConnectorID != p.ConnectorID || (p.AccountID != "" && req.Binding.AccountID != p.AccountID) {
		s.mgmtFail(w, cpc.PathMint, http.StatusBadRequest, cpc.CodeBadRequest)
		return
	}
	handle, token, expires, err := m.Mint(ctx, parentUpstream{s, p}, p, req.Scope, req.Name, req.SecondsToLive)
	if err != nil {
		code, _ := asUpstream(err)
		status := http.StatusBadGateway
		if code == cpc.CodeBadRequest {
			status = http.StatusBadRequest
		}
		s.mgmtFail(w, cpc.PathMint, status, code)
		return
	}
	if expires == 0 {
		expires = s.now().Unix() + req.SecondsToLive
	}
	s.Metrics.minted(string(p.Kind))
	resp := cpc.MintResponse{Handle: handle, TokenExpires: expires}
	if !m.Plaintext() || !req.Plaintext {
		inj := p.Inject
		inj.Token = token
		d, err := s.Ring.MakeChild(req.Binding, req.Exp, p.Upstream, inj, s.now())
		if err != nil {
			// The provider holds a child the api will never hear of; the
			// daily sweep finds it by its name.
			s.mgmtFail(w, cpc.PathMint, http.StatusBadRequest, cpc.CodeBadRequest)
			return
		}
		resp.Child, resp.SID, resp.Exp, resp.KID = d.Child, d.SID, d.Exp, d.KID
	}
	if req.Plaintext {
		resp.PlaintextToken = token
	}
	s.mgmtDone(cpc.PathMint, "ok")
	writeJSON(w, resp)
}

func (s *Server) revoke(ctx context.Context, w http.ResponseWriter, req cpc.RevokeRequest) {
	p, err := s.Ring.OpenParent(req.Parent)
	if err != nil {
		s.mgmtFail(w, cpc.PathRevoke, http.StatusBadRequest, cpc.CodeBadSeal)
		return
	}
	defer wipeParent(&p)
	m := minterFor(connectors.Kind(req.Kind))
	if m == nil || string(p.Kind) != req.Kind {
		s.mgmtFail(w, cpc.PathRevoke, http.StatusBadRequest, cpc.CodeUnsupported)
		return
	}
	resp := cpc.RevokeResponse{Revoked: []string{}}
	for _, h := range req.Handles {
		if err := m.Revoke(ctx, parentUpstream{s, p}, p, h); err != nil {
			code, _ := asUpstream(err)
			resp.Failed = append(resp.Failed, cpc.RevokeFailed{Handle: h, Code: code})
			continue
		}
		s.Metrics.revokedChild(string(p.Kind))
		resp.Revoked = append(resp.Revoked, h)
	}
	s.mgmtDone(cpc.PathRevoke, "ok")
	writeJSON(w, resp)
}

func (s *Server) sweep(ctx context.Context, w http.ResponseWriter, req cpc.SweepRequest) {
	p, err := s.Ring.OpenParent(req.Parent)
	if err != nil {
		s.mgmtFail(w, cpc.PathSweep, http.StatusBadRequest, cpc.CodeBadSeal)
		return
	}
	defer wipeParent(&p)
	m := minterFor(connectors.Kind(req.Kind))
	if m == nil || string(p.Kind) != req.Kind {
		s.mgmtFail(w, cpc.PathSweep, http.StatusBadRequest, cpc.CodeUnsupported)
		return
	}
	if !strings.HasPrefix(req.Prefix, connectors.MintPrefixFor(p.ConnectorID)) {
		// Only this connector's children are listed: a sweep never reaches
		// a token the owner made, or another connector's on the same
		// provider.
		s.mgmtFail(w, cpc.PathSweep, http.StatusBadRequest, cpc.CodeBadRequest)
		return
	}
	children, err := m.Sweep(ctx, parentUpstream{s, p}, p, req.Prefix)
	if err != nil {
		code, _ := asUpstream(err)
		s.mgmtFail(w, cpc.PathSweep, http.StatusBadGateway, code)
		return
	}
	if children == nil {
		children = []cpc.ProviderChild{}
	}
	s.Metrics.swept(string(p.Kind))
	s.mgmtDone(cpc.PathSweep, "ok")
	writeJSON(w, cpc.SweepResponse{Children: children})
}

// wipeParent drops the parent's credential from memory once a call is
// done with it (best effort: Go strings are immutable, so this clears
// the reference, not the bytes).
func wipeParent(p *connectors.Parent) { p.Inject.Token = "" }
