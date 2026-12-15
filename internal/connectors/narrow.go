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
	// ResourceCovers, when set, reports whether a grant on resource have
	// covers resource want (e.g. an S3 bucket covers bucket/prefix, or a
	// shorter S3/SSM prefix covers a longer one, DECISIONS I-2337).
	ResourceCovers func(have, want string) bool
	// SensitiveRead marks products whose :read access reads secret values,
	// parameter values, or raw application data/object/queue stores
	// (DECISIONS I-2344). Such scopes are never auto-approved by --auto-read.
	SensitiveRead bool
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

// needCovers reports whether a reaches everything b does: the same product,
// edit or the same access, and all of it, the same resource, or a resource
// covering b's according to the product's ResourceCovers rule.
func needCovers(a, b Need, products map[string]NarrowProduct) bool {
	if a.Product != b.Product || (a.Access != "edit" && a.Access != b.Access) {
		return false
	}
	if a.Resource == "" || a.Resource == b.Resource {
		return true
	}
	if b.Resource == "" {
		return false
	}
	if p, ok := products[a.Product]; ok && p.ResourceCovers != nil {
		return p.ResourceCovers(a.Resource, b.Resource)
	}
	return false
}

// canonicalizeNeeds drops redundant covered needs, sorts, and returns the
// canonical comma-joined scope string.
func canonicalizeNeeds(all []Need, products map[string]NarrowProduct) ([]Need, string) {
	needs := make([]Need, 0, len(all))
	for i, n := range all {
		covered := false
		for j, m := range all {
			if i != j && needCovers(m, n, products) && (!needCovers(n, m, products) || j < i) {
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
	return needs, strings.Join(parts, ",")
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
	needs, canonical = canonicalizeNeeds(all, products)
	return needs, canonical, true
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

// NarrowProblem returns a plain sentence explaining why s was refused as a
// narrow scope of d when s parses against d.Products but fails d.NarrowCheck,
// or "" when s is valid or syntactically not a narrow scope of d
// (DECISIONS I-2337).
func (d *Definition) NarrowProblem(s string) string {
	needs, _, ok := ParseNarrow(s, d.Products)
	if !ok {
		return ""
	}
	if d.NarrowCheck != nil && !d.NarrowCheck(needs) {
		if d.NarrowReason != nil {
			return d.NarrowReason(needs)
		}
		return "The scope is not supported."
	}
	return ""
}

// IsNarrow reports whether s is a narrow scope of d.
func (d *Definition) IsNarrow(s string) bool {
	_, _, ok := d.Narrow(s)
	return ok
}

// HasNarrow reports whether d supports narrow scopes.
func (d *Definition) HasNarrow() bool {
	return len(d.Products) > 0
}

// IsAutoReadable reports whether s may be approved automatically when a
// connector has auto_read enabled (DECISIONS I-2344): s must be a valid narrow
// scope of d (never a broad preset like viewer or editor), every part must
// request read access only, and no referenced product may be marked
// SensitiveRead.
func (d *Definition) IsAutoReadable(s string) bool {
	needs, _, ok := d.Narrow(s)
	if !ok || len(needs) == 0 {
		return false
	}
	for _, n := range needs {
		if n.Access != "read" {
			return false
		}
		if p, ok := d.Products[n.Product]; !ok || p.SensitiveRead {
			return false
		}
	}
	return true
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
	c, _, ok := d.NarrowUnionReason(a, b)
	return c, ok
}

// NarrowUnionReason combines two narrow scopes a and b and, when both are
// valid narrow scopes of d but their union is refused (past MaxNeeds or
// failing NarrowCheck), returns the reason why (DECISIONS I-2337).
func (d *Definition) NarrowUnionReason(a, b string) (canonical, reason string, ok bool) {
	na, _, okA := d.Narrow(a)
	if !okA {
		return "", "", false
	}
	nb, _, okB := d.Narrow(b)
	if !okB {
		return "", "", false
	}
	combined := make([]Need, 0, len(na)+len(nb))
	combined = append(combined, na...)
	combined = append(combined, nb...)
	merged, canon := canonicalizeNeeds(combined, d.Products)
	if len(merged) > MaxNeeds {
		return "", "The combined scope exceeds the 10-part narrow scope limit.", false
	}
	if d.NarrowCheck != nil && !d.NarrowCheck(merged) {
		if d.NarrowReason != nil {
			return "", d.NarrowReason(merged), false
		}
		return "", "The combined scope exceeds the provider's narrow scope limit.", false
	}
	return canon, "", true
}

// scopeTextRe is the characters a scope may hold: a preset's name, or a
// narrow scope's parts. Includes #, +, =, and @ for AWS log groups,
// Secrets Manager secret names, S3 prefixes, and CodePipeline names
// (DECISIONS I-2337).
var scopeTextRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.:,/ #+=@-]{0,511}$`)

// ValidScopeText reports whether s has a scope's shape, the check hostd
// and repose-ask make before the api checks it against the connector.
func ValidScopeText(s string) bool { return scopeTextRe.MatchString(s) }

// ScopeCovers reports whether a grant at have reaches everything want
// names: the same scope, a preset covering a narrow scope (when
// PresetCovers allows it), or narrow scopes where want adds nothing.
func (d *Definition) ScopeCovers(have, want string) bool {
	if have == want {
		return true
	}
	if d.isPreset(have) {
		if d.PresetCovers == nil {
			return false
		}
		wantNeeds, _, ok := d.Narrow(want)
		return ok && d.PresetCovers(have, wantNeeds)
	}
	haveNeeds, haveCanon, okH := d.Narrow(have)
	if !okH {
		return false
	}
	wantNeeds, wantCanon, okW := d.Narrow(want)
	if !okW {
		return false
	}
	if haveCanon == wantCanon {
		return true
	}
	for _, wn := range wantNeeds {
		covered := false
		for _, hn := range haveNeeds {
			if needCovers(hn, wn, d.Products) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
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

// compactScopeHelpThreshold is the product count above which ScopeHelp
// switches from listing every full pattern to a compact product-name list
// pointing at `repose-mcp status --json` for resource formats (DECISIONS
// I-2337). Small kinds (GitHub, Cloudflare) keep their exact full line.
const compactScopeHelpThreshold = 8

func formatCompactNarrowList(narrow []string) string {
	items := make([]string, 0, len(narrow))
	for _, s := range narrow {
		name, rest, _ := strings.Cut(s, ":")
		// Keep ":read" on read-only products so agents know immediately
		// which products accept only read without trying edit first.
		if rest == "read" || strings.HasPrefix(rest, "read:") || strings.HasPrefix(rest, "read[") {
			items = append(items, name+":read")
		} else {
			items = append(items, name)
		}
	}
	return "<product>:<read|edit>[:<resource>] for " + strings.Join(items, ", ") + " (join with commas; run repose-mcp status --json for resource formats)"
}

func formatScopeHelp(narrow, presets []string) string {
	narrowPart := ""
	if len(narrow) > compactScopeHelpThreshold {
		narrowPart = "narrow scopes: " + formatCompactNarrowList(narrow)
	} else if len(narrow) > 0 {
		narrowPart = "narrow scopes: " + strings.Join(narrow, ", ") + " (join with commas)"
	}
	switch {
	case narrowPart != "" && len(presets) > 0:
		return narrowPart + "; presets: " + strings.Join(presets, ", ")
	case narrowPart != "":
		return narrowPart
	case len(presets) > 0:
		return "presets: " + strings.Join(presets, ", ")
	default:
		return ""
	}
}

// formatScopeHint returns a targeted hint when invalidScope names known
// product(s) from narrow (e.g. "pricing:edit" -> "pricing accepts pricing:read"),
// falling back to formatScopeHelp when no product matches (DECISIONS I-2337).
func formatScopeHint(invalidScope string, narrow, presets []string) string {
	if invalidScope != "" && len(narrow) > compactScopeHelpThreshold {
		byName := make(map[string]string, len(narrow))
		for _, s := range narrow {
			name, _, _ := strings.Cut(s, ":")
			byName[name] = s
		}
		var matched []string
		seen := map[string]bool{}
		for _, part := range strings.Split(invalidScope, ",") {
			prod, _, _ := strings.Cut(strings.TrimSpace(part), ":")
			prod = strings.ToLower(prod)
			if pat, ok := byName[prod]; ok && !seen[prod] {
				seen[prod] = true
				matched = append(matched, pat)
				if len(matched) == 4 {
					break
				}
			}
		}
		if len(matched) > 0 {
			out := "accepted syntax: " + strings.Join(matched, ", ")
			if len(presets) > 0 {
				out += "; presets: " + strings.Join(presets, ", ")
			}
			return out
		}
	}
	return formatScopeHelp(narrow, presets)
}

func (d *Definition) initNarrowCache() {
	d.narrowOnce.Do(func() {
		if len(d.Products) > 0 {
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
			d.narrowSummary = out
		}
		d.scopeHelp = formatScopeHelp(d.narrowSummary, d.ScopeNames())
	})
}

// NarrowSummary returns the sorted product:access[:resource] patterns d accepts
// for narrow scopes, or nil when d has no narrow products (DECISIONS I-2088).
func (d *Definition) NarrowSummary() []string {
	d.initNarrowCache()
	if len(d.narrowSummary) == 0 {
		return nil
	}
	return append([]string(nil), d.narrowSummary...)
}

// ScopeHelp is one plain line naming d's narrow scopes (when it has any) and
// its preset scopes, for agent-facing errors and usage hints (DECISIONS I-2088).
func (d *Definition) ScopeHelp() string {
	d.initNarrowCache()
	return d.scopeHelp
}

// ScopeHintFor returns targeted syntax guidance when invalidScope names known
// products of d, else d.ScopeHelp() (DECISIONS I-2337).
func (d *Definition) ScopeHintFor(invalidScope string) string {
	d.initNarrowCache()
	return formatScopeHint(invalidScope, d.narrowSummary, d.ScopeNames())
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
