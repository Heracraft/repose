package questions

import "testing"

// TestValidGrantTakesNarrowScopes (DECISIONS I-1912): repose-ask lets a
// narrow scope through to guestd, which checks it against the connector.
func TestValidGrantTakesNarrowScopes(t *testing.T) {
	for _, s := range []string{"", "viewer", "dns:edit:example.com,workers:read", "Workers:Edit, dns:read"} {
		if !ValidGrant("cloudflare", s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"dns:edit;x", "$(id)", ":read", "a\tb"} {
		if ValidGrant("cloudflare", s) {
			t.Errorf("%q taken", s)
		}
	}
}
