package connectors

import (
	"errors"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"sync"
)

// Narrow scopes (DECISIONS I-1912): a scope may name what a grant reaches
// instead of a preset (viewer, editor): comma-joined product:access
// [:resource] parts, access read or edit, like
// "dns:edit:example.com,workers:read". A kind lists its products, and a
// product takes a resource only where the provider's token or policy
// enforces it, so a grant never claims less than it gives.

// Need is one part of a narrow scope.
type Need struct {
	Product, Access, Resource string
}

// String is the part as written: product:access[:resource].
func (n Need) String() string {
	if n.Resource == "" {
		return n.Product + ":" + n.Access
	}
	return n.Product + ":" + n.Access + ":" + n.Resource
}

// NarrowProduct is one product a kind's narrow scope may name.
type NarrowProduct struct {
	// Access lists the allowed access levels ("read", "edit"); empty means
	// both read and edit (DECISIONS I-2097).
	Access []string
	// Resource names a part's third field ("zone"); "" when the product
	// takes none, and the part then reaches all of the product.
	Resource string
	// ResourceRe checks a resource; ResourceNeeded makes one required.
	ResourceRe     *regexp.Regexp
	ResourceNeeded bool
	// Fold lowercases the resource: a name the provider reads without case.
	Fold bool
}

func (p NarrowProduct) allowsAccess(a string) bool {
	if a != "read" && a != "edit" {
		return false
	}
	if len(p.Access) == 0 {
		return true
	}
	for _, x := range p.Access {
		if x == a {
			return true
		}
	}
	return false
}

// MaxNeeds bounds a narrow scope's parts.
const MaxNeeds = 10

// covers reports whether a reaches everything b does: the same product,
// edit or the same access, and all of it or the same resource.
func (a Need) covers(b Need) bool {
	return a.Product == b.Product && (a.Access == "edit" || a.Access == b.Access) && (a.Resource == "" || a.Resource == b.Resource)
}

// ParseNarrow returns scope's needs, in order and with none another one
// covers, and their canonical scope; ok is false for anything else.
func ParseNarrow(scope string, products map[string]NarrowProduct) (needs []Need, canonical string, ok bool) {
	if len(products) == 0 || scope == "" || len(scope) > 1024 {
		return nil, "", false
	}
	var all []Need
	for _, part := range strings.Split(scope, ",") {
		f := strings.Split(strings.TrimSpace(part), ":")
		if len(f) < 2 || len(f) > 3 {
			return nil, "", false
		}
		n := Need{Product: strings.ToLower(f[0]), Access: strings.ToLower(f[1])}
		if len(f) == 3 {
			n.Resource = f[2]
		}
		p, known := products[n.Product]
		if !known || !p.allowsAccess(n.Access) {
			return nil, "", false
		}
		if p.Fold {
			n.Resource = strings.ToLower(n.Resource)
		}
		switch {
		case n.Resource == "" && p.ResourceNeeded:
			return nil, "", false
		case n.Resource != "" && (p.Resource == "" || p.ResourceRe == nil || !p.ResourceRe.MatchString(n.Resource)):
			return nil, "", false
		}
		all = append(all, n)
	}
	if len(all) == 0 || len(all) > MaxNeeds {
		return nil, "", false
	}
	for i, n := range all {
		covered := false
		for j, m := range all {
			if i != j && m.covers(n) && (!n.covers(m) || j < i) {
				covered = true
				break
			}
		}
		if !covered {
			needs = append(needs, n)
		}
	}
	sort.Slice(needs, func(i, j int) bool {
		a, b := needs[i], needs[j]
		if a.Product != b.Product {
			return a.Product < b.Product
		}
		if a.Resource != b.Resource {
			return a.Resource < b.Resource
		}
		return a.Access < b.Access
	})
	parts := make([]string, len(needs))
	for i, n := range needs {
		parts[i] = n.String()
	}
	return needs, strings.Join(parts, ","), true
}

// Narrow parses s as d's narrow scope: its needs and canonical form, ok
// false for anything else, the kind's own check included.
func (d *Definition) Narrow(s string) ([]Need, string, bool) {
	needs, c, ok := ParseNarrow(s, d.Products)
	if !ok || (d.NarrowCheck != nil && !d.NarrowCheck(needs)) {
		return nil, "", false
	}
	return needs, c, true
}

// IsNarrow reports whether s is a narrow scope of d.
func (d *Definition) IsNarrow(s string) bool {
	_, _, ok := d.Narrow(s)
	return ok
}

// CanonicalScope is s as the api stores it: a narrow scope in its
// canonical form, anything else as it is.
func (d *Definition) CanonicalScope(s string) string {
	if _, c, ok := d.Narrow(s); ok {
		return c
	}
	return s
}

// NarrowBaseOf is the preset narrow scope s rides on, "" when d names
// none or s is not narrow (DECISIONS I-1914).
func (d *Definition) NarrowBaseOf(s string) string {
	if d.NarrowBase == nil {
		return ""
	}
	needs, _, ok := d.Narrow(s)
	if !ok {
		return ""
	}
	return d.NarrowBase(needs)
}

// NarrowUnion is a and b's needs together, canonical, when both are
// narrow scopes of d: asks add up on a machine (DECISIONS I-1912).
func (d *Definition) NarrowUnion(a, b string) (string, bool) {
	if !d.IsNarrow(a) || !d.IsNarrow(b) {
		return "", false
	}
	_, c, ok := d.Narrow(a + "," + b)
	return c, ok
}

// scopeTextRe is the characters a scope may hold: a preset's name, or a
// narrow scope's parts.
var scopeTextRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:,/ -]{0,511}$`)

// ValidScopeText reports whether s has a scope's shape, the check hostd
// and repose-ask make before the api checks it against the connector.
func ValidScopeText(s string) bool { return scopeTextRe.MatchString(s) }

// ScopeCovers reports whether a grant at have reaches everything want
// names: the same scope, or narrow scopes where want adds nothing.
func (d *Definition) ScopeCovers(have, want string) bool {
	if have == want || d.CanonicalScope(have) == d.CanonicalScope(want) {
		return true
	}
	u, ok := d.NarrowUnion(have, want)
	return ok && u == d.CanonicalScope(have)
}

// zoneRe is a DNS zone name: labels of letters, digits and hyphens.
var zoneRe = regexp.MustCompile(`^(?i)[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

func formatAccess(access []string) string {
	if len(access) == 0 {
		return "<read|edit>"
	}
	if len(access) == 1 {
		return access[0]
	}
	return "<" + strings.Join(access, "|") + ">"
}

func formatProductSummary(name string, access []string, resource string, needed bool) string {
	s := name + ":" + formatAccess(access)
	if resource != "" {
		if needed {
			s += ":<" + resource + ">"
		} else {
			s += "[:<" + resource + ">]"
		}
	}
	return s
}

func formatScopeHelp(narrow, presets []string) string {
	switch {
	case len(narrow) > 0 && len(presets) > 0:
		return "narrow scopes: " + strings.Join(narrow, ", ") + " (join with commas); presets: " + strings.Join(presets, ", ")
	case len(narrow) > 0:
		return "narrow scopes: " + strings.Join(narrow, ", ") + " (join with commas)"
	case len(presets) > 0:
		return "presets: " + strings.Join(presets, ", ")
	default:
		return ""
	}
}

// NarrowSummary returns the sorted product:access[:resource] patterns d accepts
// for narrow scopes, or nil when d has no narrow products (DECISIONS I-2088).
func (d *Definition) NarrowSummary() []string {
	if len(d.Products) == 0 {
		return nil
	}
	names := make([]string, 0, len(d.Products))
	for k := range d.Products {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, k := range names {
		p := d.Products[k]
		out = append(out, formatProductSummary(k, p.Access, p.Resource, p.ResourceNeeded))
	}
	return out
}

// ScopeHelp is one plain line naming d's narrow scopes (when it has any) and
// its preset scopes, for agent-facing errors and usage hints (DECISIONS I-2088).
func (d *Definition) ScopeHelp() string {
	return formatScopeHelp(d.NarrowSummary(), d.ScopeNames())
}

// Bounds on delivered narrow-scope resource regexes (DECISIONS I-2097).
// Go's regexp uses RE2 (linear-time match, no ReDoS); these bounds also stop
// compile-time NFA blow-up from nested counted repetitions like a{500}{500}.
const (
	maxPatternRepeat    = 512
	maxPatternExpansion = 2048
	maxPatternCacheSize = 256
)

var (
	patternCacheMu sync.RWMutex
	patternCache   = map[string]*regexp.Regexp{}
)

// SafeCompilePattern parses pat as an RE2 regex, verifies its repetition
// bounds against compile-time blow-up, and returns the compiled regexp from a
// bounded cache.
func SafeCompilePattern(pat string) (*regexp.Regexp, error) {
	if pat == "" || len(pat) > MaxResourcePatternBytes || strings.ContainsRune(pat, 0) {
		return nil, errors.New("invalid resource pattern")
	}
	patternCacheMu.RLock()
	if re, ok := patternCache[pat]; ok {
		patternCacheMu.RUnlock()
		return re, nil
	}
	patternCacheMu.RUnlock()

	ast, err := syntax.Parse(pat, syntax.Perl)
	if err != nil {
		return nil, err
	}
	if !checkPatternAST(ast, 1) {
		return nil, errors.New("resource pattern repetition exceeds limit")
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, err
	}
	patternCacheMu.Lock()
	if len(patternCache) >= maxPatternCacheSize {
		patternCache = map[string]*regexp.Regexp{}
	}
	patternCache[pat] = re
	patternCacheMu.Unlock()
	return re, nil
}

func checkPatternAST(re *syntax.Regexp, mult int) bool {
	if re == nil {
		return true
	}
	if re.Op == syntax.OpRepeat {
		hi := re.Max
		if hi < 0 || re.Min > hi {
			hi = re.Min
		}
		if re.Min > maxPatternRepeat || re.Max > maxPatternRepeat {
			return false
		}
		if hi > 1 {
			if mult > maxPatternExpansion/hi {
				return false
			}
			mult *= hi
		}
	}
	for _, sub := range re.Sub {
		if !checkPatternAST(sub, mult) {
			return false
		}
	}
	return true
}
