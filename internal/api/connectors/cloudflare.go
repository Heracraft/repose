package connectors

import (
	cn "github.com/heracraft/repose/internal/connectors"
)

// Cloudflare (proposal §11.5) needs nothing of its own in the api: the
// proxy mints each grant's child from the sealed parent with the scope's
// policies (internal/connproxy/mint_cloudflare.go) and keeps it, sealed,
// as Grafana's (DECISIONS I-1886); the machine gets the sealed child, the
// relay address and a placeholder token, never a Cloudflare token. Its
// connect check lists the account's permission groups through the proxy,
// which only a token that may create tokens can.

// parentInputsChanged reports whether an input the sealed parent carries
// (Cloudflare's account id) differs between old and next: the parent must
// then be sealed again, with the token pasted again.
func parentInputsChanged(def *cn.Definition, old, next map[string]string) bool {
	for _, k := range def.ParentInputs {
		if old[k] != next[k] {
			return true
		}
	}
	return false
}
