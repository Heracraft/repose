package guest

import "testing"

// TestCleanGrantKeepsNarrowScopes (DECISIONS I-1912): a narrow scope
// reaches the api as asked; a scope of no scope's shape drops the grant,
// never only the scope, so the api never grants wider than the ask.
func TestCleanGrantKeepsNarrowScopes(t *testing.T) {
	for _, scope := range []string{"", "viewer", "dns:edit:example.com,workers:read", "s3:read:bucket/logs"} {
		if n, s, d := cleanGrant("cloudflare", scope, 3600); n != "cloudflare" || s != scope || d != 3600 {
			t.Errorf("%q: %q %q %d", scope, n, s, d)
		}
	}
	for _, scope := range []string{"dns:edit;rm -rf", "1viewer", "a\nb", string(make([]byte, 600))} {
		if n, s, d := cleanGrant("cloudflare", scope, 3600); n != "" || s != "" || d != 0 {
			t.Errorf("%q kept: %q %q %d", scope, n, s, d)
		}
	}
	if _, _, d := cleanGrant("cloudflare", "viewer", 1<<30); d != 24*3600 {
		t.Errorf("duration %d", d)
	}
}
