package connproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/heracraft/repose/internal/api/notify"
	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// PublicTransport is the transport every upstream request goes through:
// notify.PublicClient's, imported and not changed (I-444, I-1858), so the
// proxy refuses every address that file refuses -- private ranges,
// loopback, link-local (the metadata service), CGNAT (tailnets), Azure's
// wireserver -- checked on the address actually dialled. It is a clone of
// that transport, with the same dialer, plus a bound on the wait for a
// provider's response headers. A transport follows no redirect by
// itself, so a 3xx goes back as it came. There is no overall timeout: a
// relayed MCP stream may stay open for the agent's whole session once
// its headers have come.
func PublicTransport() http.RoundTripper {
	t := notify.PublicClient(0).Transport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = ResponseHeaderTimeout
	return t
}

// ResponseHeaderTimeout bounds the wait for a provider's response
// headers after the request is sent (critic P3-7): an MCP server that
// streams sends its event-stream headers at once, and a plain JSON answer
// to a tool call (a Coolify deploy is queued, not awaited) comes in
// seconds. Two minutes leaves a slow tool call room and stops a provider
// that accepts and never answers from holding the request forever. The
// dial (10 s) and the TLS handshake (10 s) are bounded by the dialer.
const ResponseHeaderTimeout = 2 * time.Minute

// manageTimeout bounds one management call's whole upstream work: a
// connect check (a few GETs and the two MCP list calls), a mint, a revoke
// or a sweep. The api's client gives up at 30 s.
const manageTimeout = 25 * time.Second

// upstreamError classifies a failed upstream call for the management
// routes.
type upstreamError struct {
	code   string // cpc.CodeUpstream*
	status int
}

func (e *upstreamError) Error() string { return fmt.Sprintf("%s (%d)", e.code, e.status) }

func codeFor(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return cpc.CodeUpstreamAuth
	default:
		return cpc.CodeUpstreamError
	}
}

// call sends one request to the parent's origin with its credential and
// returns the status and up to 4 MiB of the body. A dial, TLS or timeout
// failure is upstream_unreachable.
func (s *Server) call(ctx context.Context, upstream string, inj connectors.InjectSpec, method, path string, hdr http.Header, body []byte) (int, http.Header, []byte, error) {
	if !strings.HasPrefix(path, "/") {
		return 0, nil, nil, &upstreamError{code: cpc.CodeBadRequest}
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(upstream, "/")+path, rd)
	if err != nil {
		return 0, nil, nil, &upstreamError{code: cpc.CodeBadRequest}
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	req.Header.Set(inj.Header, injectValue(inj))
	resp, err := s.Upstream.RoundTrip(req)
	if err != nil {
		return 0, nil, nil, &upstreamError{code: cpc.CodeUpstreamUnreachable}
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, &upstreamError{code: cpc.CodeUpstreamUnreachable, status: resp.StatusCode}
	}
	return resp.StatusCode, resp.Header, b, nil
}

// mcpProtocol is the MCP revision the proxy's list calls ask for.
const mcpProtocol = "2025-06-18"

// mcpLists calls initialize and tools/list on the provider's MCP server
// at path, as a client of the Streamable HTTP transport, and returns the
// answers as the cache the shim answers from (DECISIONS I-1846).
func (s *Server) mcpLists(ctx context.Context, upstream string, inj connectors.InjectSpec, path string) (connectors.MCPCache, error) {
	var cache connectors.MCPCache
	hdr := http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json, text/event-stream"}}
	init := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": mcpProtocol, "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "repose-connector-proxy", "version": "1"}}}
	res, h, err := s.rpc(ctx, upstream, inj, path, hdr, init, 1)
	if err != nil {
		return cache, err
	}
	var ir struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(res, &ir) // a missing version leaves it empty; the shim answers its own
	cache.ProtocolVersion, cache.Initialize = ir.ProtocolVersion, res
	if sid := h.Get("Mcp-Session-Id"); sid != "" {
		hdr.Set("Mcp-Session-Id", sid)
	}
	if ir.ProtocolVersion != "" {
		hdr.Set("Mcp-Protocol-Version", ir.ProtocolVersion)
	}
	note, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if st, _, _, err := s.call(ctx, upstream, inj, http.MethodPost, path, hdr, note); err != nil || st >= 300 {
		if err == nil {
			err = &upstreamError{code: codeFor(st), status: st}
		}
		return cache, err
	}
	res, _, err = s.rpc(ctx, upstream, inj, path, hdr, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}, 2)
	if err != nil {
		return cache, err
	}
	var tl struct {
		Tools []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(res, &tl); err != nil {
		return cache, &upstreamError{code: cpc.CodeUpstreamError}
	}
	cache.Tools = tl.Tools
	cache.Fetched = s.now().UTC().Format(time.RFC3339)
	return cache, nil
}

// rpc posts one JSON-RPC request and returns its result, read from a
// JSON answer or from the server-sent event stream that carries it.
func (s *Server) rpc(ctx context.Context, upstream string, inj connectors.InjectSpec, path string, hdr http.Header, msg any, id int) (json.RawMessage, http.Header, error) {
	b, _ := json.Marshal(msg)
	st, h, body, err := s.call(ctx, upstream, inj, http.MethodPost, path, hdr, b)
	if err != nil {
		return nil, h, err
	}
	if st >= 300 {
		return nil, h, &upstreamError{code: codeFor(st), status: st}
	}
	var frames [][]byte
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		frames = sseData(body)
	} else {
		frames = [][]byte{body}
	}
	for _, f := range frames {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(f, &m) != nil || string(m.ID) != fmt.Sprint(id) {
			continue
		}
		if len(m.Error) > 0 || len(m.Result) == 0 {
			return nil, h, &upstreamError{code: cpc.CodeUpstreamError, status: st}
		}
		return m.Result, h, nil
	}
	return nil, h, &upstreamError{code: cpc.CodeUpstreamError, status: st}
}

// sseData returns each event's data, its data lines joined by newlines.
func sseData(b []byte) [][]byte {
	var out [][]byte
	var cur []byte
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Bytes()
		switch {
		case len(line) == 0:
			if cur != nil {
				out = append(out, cur)
				cur = nil
			}
		case bytes.HasPrefix(line, []byte("data:")):
			d := bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))
			if cur != nil {
				cur = append(cur, '\n')
			}
			cur = append(cur, d...)
		}
	}
	if cur != nil {
		out = append(out, cur)
	}
	return out
}

// asUpstream reads an upstreamError's code and status from err.
func asUpstream(err error) (string, int) {
	var ue *upstreamError
	if errors.As(err, &ue) {
		return ue.code, ue.status
	}
	return cpc.CodeUpstreamError, 0
}
