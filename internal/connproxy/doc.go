// Package connproxy is the connector proxy (DECISIONS I-1836, I-1838,
// I-1840, I-1858): the one place a relayed connector's credential is in
// the clear, for the length of one request. A guest holds a child sealed
// to the proxy's X25519 key; hostd vouches for which guest sent the
// request; the proxy opens the child, checks it, adds the credential and
// sends the request to the one origin sealed inside it. It keeps one key
// seed in memory and no credential table. The contract is
// docs/interfaces/connector-proxy.md; the design is
// docs/proposals/2026-11-30-connectors.md §4 to §6.
//
// The sealing scheme, the inject processor's header and format, the
// carrying headers stripped before a request leaves, private upstreams
// refused and the redacted logging are taken from the Fly.io Tokenizer
// (github.com/superfly/tokenizer, Apache-2.0, read at b6d819bc). No code
// is copied from it: the Tokenizer is a forward proxy where the client
// names the host, and this is a reverse proxy keyed by connector, where
// the upstream is sealed and only children the proxy made (a MAC under a
// seed-derived key) work on the request path (proposal §5.2).
//
// Files: keys.go (the seed, HKDF, the wrapped rows and their chain),
// seal.go (opening and making payloads), state.go (the api's revocation
// and placement lists, failing closed after 30 s), server.go (callers by
// certificate), relay.go (the request path), manage.go (the api's
// management routes), upstream.go (the public-only dial and the MCP list
// calls), mint.go and mint_grafana.go (minting on a sealed parent).
package connproxy
