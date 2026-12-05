package localcache

import (
	"testing"

	"github.com/heracraft/repose/internal/connectors"
)

// TestLocalCacheMatchesThePin: every kind with a pinned local server
// ships its tool list for that pin. A pin that moved without
// `ops/dev/connector-tool-cache.py KIND` fails here.
func TestLocalCacheMatchesThePin(t *testing.T) {
	for _, k := range connectors.Built() {
		d := connectors.Lookup(k)
		if d.Local == nil {
			continue
		}
		c := For(k, d.Local)
		if c == nil {
			t.Errorf("%s: no shipped tool list for %q; run ops/dev/connector-tool-cache.py %s", k, Key(d.Local), k)
			continue
		}
		if len(c.Tools) == 0 || len(c.Initialize) == 0 {
			t.Errorf("%s: the shipped list is empty", k)
		}
		t.Logf("%s: %d tools for %s", k, len(c.Tools), c.Pin)
	}
}
