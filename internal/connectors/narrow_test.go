package connectors

import "testing"

// TestParseNarrow (DECISIONS I-1912): parts in a canonical order, a zone
// without case, a part another covers dropped (edit over read of the same
// thing, every zone over one), and anything else refused.
func TestParseNarrow(t *testing.T) {
	cf := Lookup(KindCloudflare)
	for in, want := range map[string]string{
		"workers:read":                               "workers:read",
		"Workers:Edit, dns:read":                     "dns:read,workers:edit",
		"dns:edit:Example.COM,workers:read":          "dns:edit:example.com,workers:read",
		"dns:read:example.com,dns:edit:example.com":  "dns:edit:example.com",
		"dns:edit,dns:read:example.com":              "dns:edit",
		"dns:read,dns:edit:example.com":              "dns:read,dns:edit:example.com",
		"r2:read,r2:read":                            "r2:read",
		"kv:edit,d1:read,pages:read,dns:read:a.b.io": "d1:read,dns:read:a.b.io,kv:edit,pages:read",
	} {
		_, got, ok := ParseNarrow(in, cf.Products)
		if !ok || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
		if !cf.HasScope(in) || cf.CanonicalScope(in) != want {
			t.Errorf("%q: HasScope %v CanonicalScope %q", in, cf.HasScope(in), cf.CanonicalScope(in))
		}
	}
	for _, in := range []string{"", "workers", "workers:admin", "workers:read:my-script", "dns:edit:not a zone", "dns:edit:localhost", "email:read",
		"a:read,b:read,c:read,d:read,e:read,f:read,g:read,h:read,i:read,j:read,k:read", ":read", "dns:edit:example.com:443"} {
		if _, _, ok := ParseNarrow(in, cf.Products); ok || (in != "" && cf.HasScope(in) && in != "viewer") {
			t.Errorf("%q parsed", in)
		}
	}
	if !cf.HasScope("viewer") || cf.CanonicalScope("editor") != "editor" || cf.IsNarrow("viewer") {
		t.Error("the presets changed")
	}
	if u, ok := cf.NarrowUnion("workers:edit", "dns:read,workers:read"); !ok || u != "dns:read,workers:edit" {
		t.Errorf("union %q %v", u, ok)
	}
	if _, ok := cf.NarrowUnion("viewer", "dns:read"); ok {
		t.Error("a preset joined a narrow scope")
	}
	if gh := Lookup(KindGitHub); gh.HasScope("contents:read") {
		t.Error("GitHub took a narrow scope")
	}
}
