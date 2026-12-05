package connproxy

import (
	"context"
	"net/http"
	"sync"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Minter mints, revokes and lists a provider's short-lived children on a
// sealed parent (DECISIONS I-1856): Grafana's service account tokens
// here, Cloudflare's API tokens in slice D's mint_cloudflare.go. The
// parent's credential is in the clear only inside these calls.
type Minter interface {
	// Mint makes one child named name living secondsToLive under scope
	// and returns its handle (the provider's id, never the value), the
	// token and its expiry in unix seconds (0: the proxy's clock plus
	// secondsToLive).
	Mint(ctx context.Context, up Upstream, p connectors.Parent, scope, name string, secondsToLive int64) (handle, token string, expires int64, err error)
	// Revoke deletes one child; a child the provider no longer has is
	// revoked.
	Revoke(ctx context.Context, up Upstream, p connectors.Parent, handle string) error
	// Sweep lists every child whose name starts with prefix.
	Sweep(ctx context.Context, up Upstream, p connectors.Parent, prefix string) ([]cpc.ProviderChild, error)
	// Plaintext reports whether the kind's token may go back to the api
	// in clear (Cloudflare's, for wrangler); never for a relayed kind.
	Plaintext() bool
}

// Upstream is what a Minter may do: one request to the parent's origin
// with its credential, through the proxy's public-only transport.
type Upstream interface {
	Do(ctx context.Context, method, path string, hdr http.Header, body []byte) (status int, respHdr http.Header, respBody []byte, err error)
}

var (
	mintersMu sync.RWMutex
	minters   = map[connectors.Kind]Minter{}
)

// RegisterMinter adds kind's Minter; each mint_<kind>.go calls it from
// init.
func RegisterMinter(kind connectors.Kind, m Minter) {
	mintersMu.Lock()
	defer mintersMu.Unlock()
	minters[kind] = m
}

func minterFor(kind connectors.Kind) Minter {
	mintersMu.RLock()
	defer mintersMu.RUnlock()
	return minters[kind]
}

// parentUpstream is Upstream for one parent.
type parentUpstream struct {
	s *Server
	p connectors.Parent
}

func (u parentUpstream) Do(ctx context.Context, method, path string, hdr http.Header, body []byte) (int, http.Header, []byte, error) {
	return u.s.call(ctx, u.p.Upstream, u.p.Inject, method, path, hdr, body)
}

// WithToken is the parent's upstream with another token on its calls: a
// minter's own short-lived helper token (Cloudflare's zone lookup).
func (u parentUpstream) WithToken(tok string) Upstream {
	p := u.p
	p.Inject.Token = tok
	return parentUpstream{s: u.s, p: p}
}

// tokenUpstream is an Upstream that can call with another token.
type tokenUpstream interface {
	WithToken(tok string) Upstream
}
