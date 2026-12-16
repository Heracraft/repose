package connectors

import (
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
)

// Definition is one kind, shaped like data so a template format can come
// later without a rewrite (proposal §11; old §7.3's fields).
type Definition struct {
	Kind  Kind
	Title string // what the dashboard calls the provider
	// Method is how a grant's credential is made.
	Method Method
	// Transport is how the guest's shim reaches the MCP server.
	Transport Transport
	// Relayed: the guest's requests go through the proxy with a sealed
	// child (Coolify, Grafana). False for federate and direct kinds.
	Relayed bool
	// HasParent: the connector stores a sealed parent credential.
	HasParent bool
	// Inputs are the non-secret values asked at connect, in order.
	Inputs []Input
	// Scopes are the named presets, the first the default.
	Scopes []Scope
	// Products, for a kind whose grants can be narrower than a preset,
	// are what a narrow scope may name (DECISIONS I-1912); nil for none.
	Products map[string]NarrowProduct
	// NarrowCheck, when set, refuses a narrow scope the provider cannot
	// take (AWS: a session policy past its size, I-1914).
	NarrowCheck func([]Need) bool
	// NarrowReason, when set, explains why NarrowCheck refused needs in
	// one plain sentence for agent-facing refusals (DECISIONS I-2337).
	NarrowReason func([]Need) string
	// NarrowBase, when set, is the preset a narrow scope rides on (AWS:
	// the role it assumes, viewer or editor, I-1914).
	NarrowBase func([]Need) string
	// PresetCovers, when set, reports whether preset covers every need of
	// a narrow scope (AWS: viewer covers all read-only narrow scopes;
	// editor covers all narrow scopes except viewerOnly services excluded
	// by PowerUserAccess, DECISIONS I-2337).
	PresetCovers func(preset string, needs []Need) bool
	// narrowCache caches the immutable NarrowSummary and ScopeHelp strings.
	narrowOnce    sync.Once
	narrowSummary []string
	scopeHelp     string
	// Inject is how the proxy (relay) or guestd (direct) adds the
	// credential to a request.
	Inject Inject
	// Checks are the requests the connect check makes, through the proxy
	// for a relayed kind; each must answer 2xx.
	Checks []Check
	// MCPPath is the provider's MCP endpoint, appended to the url input,
	// for a relayed or direct kind with a remote server ("" for none).
	MCPPath string
	// MCPURL is a fixed remote MCP URL (a direct kind such as Cloudflare).
	MCPURL string
	// Local is the server the shim starts in the guest, for TransportLocal.
	Local *Local
	// Env are the env names the kind's env default sets, value templates
	// over the inputs and the grant: {file} is the token file's path,
	// {role_arn} the scope's role, {session} SessionName, {input:NAME}.
	Env []EnvVar
	// SetupOnly: the inputs come from the provider's own setup flow (the
	// GitHub App's install), never from a form, so a plain connect or an
	// input change is refused (slice D).
	SetupOnly bool
	// Upstream is a fixed origin the parent is sealed with, for a kind
	// whose API lives at one address (Cloudflare's api.cloudflare.com);
	// "" takes the url input (slice D).
	Upstream string
	// ParentInputs are connector inputs copied into the sealed parent's
	// mint map under their own names, for a minter that needs them
	// (Cloudflare's account id; slice D).
	ParentInputs []string
	// Warning is one line the connect page shows under the token field.
	Warning string
	// Steps are the owner's setup steps on the connect page, one each.
	Steps []string
}

// Input is one non-secret value asked at connect.
type Input struct {
	Name     string // key in connectors.inputs
	Label    string
	Required bool
	// Kind: "url" (old §8.3's rules), "arn", "id", "text".
	Kind string
	// Scope names the scope this input belongs to (a role ARN per scope),
	// or "" for the connector.
	Scope   string
	Default string
	// Auto: a scope input repose fills itself when it is left empty (the
	// Grafana service account, made by the proxy; DECISIONS I-1878). The
	// scope is usable without it.
	Auto bool
	// Clean, when set, checks and rewrites a value after the Kind rule
	// (a GCP provider name in any of its three spellings; slice D). Its
	// error is the form's message.
	Clean func(v string) (string, error) `json:"-"`
}

// Scope is a named preset mapped to the provider's own permissions; the
// provider enforces it (proposal §2.1).
type Scope struct {
	Name        string
	Description string
	// Confirm: a grant of this scope is approved only on the dashboard,
	// never with one tap in a channel (DECISIONS I-1876). Set where the
	// scope can spend money or delete across a whole cloud account.
	Confirm bool
}

// Confirms says whether a grant of scope takes the dashboard's confirm.
func (d *Definition) Confirms(scope string) bool {
	for _, s := range d.Scopes {
		if s.Name == scope {
			return s.Confirm
		}
	}
	return false
}

// Inject is how a credential goes on a request: header and format, the
// Tokenizer's inject processor (proposal §5.2).
type Inject struct {
	Header string // "Authorization"
	Format string // "Bearer %s"
}

// Check is one request of the connect check.
type Check struct {
	Method string
	Path   string // appended to the url input
	// Need: keys the JSON object answered must have (Grafana's
	// permissions map: the actions the token may take). NeedAuto: more,
	// needed only while an Auto input is empty, so repose makes what it
	// names (DECISIONS I-1878).
	Need     []string
	NeedAuto []string
}

// CheckNeed is what check c needs the answer to list, given inputs.
func (d *Definition) CheckNeed(c Check, inputs map[string]string) []string {
	need := append([]string(nil), c.Need...)
	for _, in := range d.Inputs {
		if in.Auto && inputs[in.Name] == "" {
			return append(need, c.NeedAuto...)
		}
	}
	return need
}

// Local is the pinned server the shim starts for a TransportLocal kind,
// through uvx (proposal §11.2, §11.3). Args may use {region}. Env values
// may use {file}, {url}, {input:NAME}; the shim fills them from the
// delivery. The pins are set by slice C's measurement (F18, F19).
type Local struct {
	Command string
	Args    []string
	Env     []EnvVar
}

// EnvVar is one name and its value template.
type EnvVar struct {
	Name  string
	Value string
}

var defs = map[Kind]*Definition{}

func register(d *Definition) {
	if _, ok := defs[d.Kind]; ok {
		panic("connectors: kind registered twice: " + string(d.Kind))
	}
	defs[d.Kind] = d
}

// Lookup returns the definition of kind, or nil when the kind is not built.
func Lookup(kind Kind) *Definition { return defs[kind] }

// Built returns the kinds with a definition, in AllKinds order.
func Built() []Kind {
	var out []Kind
	for _, k := range AllKinds {
		if defs[k] != nil {
			out = append(out, k)
		}
	}
	return out
}

// DefaultScope is the first scope.
func (d *Definition) DefaultScope() string { return d.Scopes[0].Name }

// HasScope reports whether s is one of d's scopes.
func (d *Definition) HasScope(s string) bool {
	for _, x := range d.Scopes {
		if x.Name == s {
			return true
		}
	}
	return d.IsNarrow(s)
}

// ScopeNames lists d's scopes in order.
func (d *Definition) ScopeNames() []string {
	out := make([]string, len(d.Scopes))
	for i, s := range d.Scopes {
		out[i] = s.Name
	}
	return out
}

// ScopeInput returns the input of scope s whose Kind is kind ("arn",
// "id"), or nil.
func (d *Definition) ScopeInput(s, kind string) *Input {
	for i := range d.Inputs {
		if d.Inputs[i].Scope == s && d.Inputs[i].Kind == kind {
			return &d.Inputs[i]
		}
	}
	return nil
}

// ErrInput is a connect form's problem with one input, in the user's words.
type ErrInput struct {
	Input   string
	Message string
}

func (e *ErrInput) Error() string { return e.Message }

// Normalize checks inputs against d and returns them with defaults filled
// and unknown keys dropped. A url input must pass CheckURL. Every scope
// with a scope input must have it, unless allowPartial is set (the
// dashboard may connect AWS with only the viewer role).
//
// A problem names the input by its key as well as its label, since the CLI
// takes keys (--input region=...), and a key the kind does not take is
// refused, naming the ones it does (customer review rv-cli P2-4).
func (d *Definition) Normalize(in map[string]string) (map[string]string, error) {
	for k := range in {
		if !d.HasInput(k) {
			return nil, &ErrInput{Input: k, Message: d.Title + " connectors take no " + k + ". They take: " + strings.Join(d.InputNames(), ", ") + "."}
		}
	}
	out := map[string]string{}
	for _, inp := range d.Inputs {
		v := strings.TrimSpace(in[inp.Name])
		if v == "" {
			v = inp.Default
		}
		if v == "" {
			if inp.Required {
				return nil, &ErrInput{Input: inp.Name, Message: inp.Label + " (" + inp.Name + ") is required."}
			}
			continue
		}
		switch inp.Kind {
		case "url":
			u, err := CheckURL(v)
			if err != nil {
				return nil, &ErrInput{Input: inp.Name, Message: withKey(err.Error(), inp.Name)}
			}
			v = u
		case "arn":
			if !strings.HasPrefix(v, "arn:aws") || strings.Count(v, ":") < 5 || !strings.Contains(v, ":role/") {
				return nil, &ErrInput{Input: inp.Name, Message: inp.Label + " (" + inp.Name + ") must be a role ARN, like arn:aws:iam::123456789012:role/repose-viewer."}
			}
		case "id":
			if len(v) > 128 || strings.ContainsAny(v, " \t\r\n/?#") {
				return nil, &ErrInput{Input: inp.Name, Message: inp.Label + " (" + inp.Name + ") is not a valid id."}
			}
		default:
			if len(v) > 256 || strings.ContainsAny(v, "\r\n") {
				return nil, &ErrInput{Input: inp.Name, Message: inp.Label + " (" + inp.Name + ") is too long."}
			}
		}
		if inp.Clean != nil {
			c, err := inp.Clean(v)
			if err != nil {
				return nil, &ErrInput{Input: inp.Name, Message: withKey(err.Error(), inp.Name)}
			}
			v = c
		}
		out[inp.Name] = v
	}
	// At least one scope must be usable.
	usable := false
	for _, s := range d.Scopes {
		if d.ScopeUsable(s.Name, out) {
			usable = true
		}
	}
	// A federated connector may be saved before any role exists: its
	// roles trust its id, which it has only once it is saved.
	if !usable && d.Method != MethodFederate {
		var need []string
		for _, inp := range d.Inputs {
			if inp.Scope != "" {
				need = append(need, inp.Name)
			}
		}
		return nil, &ErrInput{Message: "Fill in at least one of " + strings.Join(need, ", ") + "."}
	}
	return out, nil
}

// HasInput reports whether d takes the input key.
func (d *Definition) HasInput(key string) bool {
	for _, inp := range d.Inputs {
		if inp.Name == key {
			return true
		}
	}
	return false
}

// InputNames are d's input keys, in order.
func (d *Definition) InputNames() []string {
	out := make([]string, len(d.Inputs))
	for i, inp := range d.Inputs {
		out[i] = inp.Name
	}
	return out
}

// withKey adds the input's key to a problem's sentence, before its full
// stop: "The address must start with https:// (url)."
func withKey(msg, key string) string {
	if strings.Contains(msg, "("+key+")") {
		return msg
	}
	return strings.TrimSuffix(msg, ".") + " (" + key + ")."
}

// isPreset reports whether s is one of d's named presets.
func (d *Definition) isPreset(s string) bool {
	for _, x := range d.Scopes {
		if x.Name == s {
			return true
		}
	}
	return false
}

// ScopeUsable reports whether scope s has what it needs in inputs: its
// role ARN or service account id, when the kind has one per scope.
func (d *Definition) ScopeUsable(s string, inputs map[string]string) bool {
	target := s
	if !d.isPreset(s) {
		needs, _, ok := d.Narrow(s)
		if !ok {
			return false
		}
		if d.NarrowBase == nil {
			return true
		}
		target = d.NarrowBase(needs)
		if target == "" {
			return true
		}
	}
	if d.Kind == KindAzure && inputs["tenant_id"] == "" {
		return false
	}
	for _, inp := range d.Inputs {
		if inp.Scope == target && !inp.Auto && inputs[inp.Name] == "" {
			return false
		}
	}
	return true
}

// HasMCP reports whether the kind has an MCP server for the shim: a remote
// one or a local one. A kind with none (GCP until a Google MCP server is
// measured to take federated tokens) is not rendered into any agent.
func (d *Definition) HasMCP() bool { return d.MCPURL != "" || d.MCPPath != "" || d.Local != nil }

// ParentUpstream is the origin a parent of d is sealed with: the fixed
// Upstream, else the url input.
func (d *Definition) ParentUpstream(inputs map[string]string) string {
	if d.Upstream != "" {
		return d.Upstream
	}
	return inputs["url"]
}

// CheckPath fills a check's {input:NAME} from inputs, path-escaped.
func CheckPath(p string, inputs map[string]string) string {
	for k, v := range inputs {
		p = strings.ReplaceAll(p, "{input:"+k+"}", url.PathEscape(v))
	}
	return p
}

// UpstreamOrigin is the origin (scheme://host[:port]) of the url input.
func UpstreamOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// UpstreamMCP is the provider MCP URL for a connector of d with inputs.
func (d *Definition) UpstreamMCP(inputs map[string]string) string {
	if d.MCPURL != "" {
		u := d.MCPURL
		for k, v := range inputs {
			u = strings.ReplaceAll(u, "{input:"+k+"}", v)
		}
		if strings.Contains(u, "{input:") {
			return ""
		}
		return u
	}
	if d.MCPPath == "" {
		return ""
	}
	return strings.TrimSuffix(inputs["url"], "/") + d.MCPPath
}

// repose's own domain, which a self-hosted URL may not name (old §8.3).
var reposeDomains = []string{"repose.run"}

// CheckURL applies old §8.3's rules to a self-hosted URL: https, a host
// name or public address, not a repose domain, no user info, no query or
// fragment. It returns the URL without a trailing slash. Whether the name
// resolves to a public address is checked again at every dial by the
// proxy's public-only dialer (I-1858); this is the form's early answer.
func CheckURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", urlErr("Enter the full address, like https://coolify.example.com.")
	}
	if u.Scheme != "https" {
		return "", urlErr("The address must start with https://.")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", urlErr("Enter the address without a user name, query or fragment.")
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		if !PublicIP(ip) {
			return "", urlErr("The address must be reachable from the internet, not a private one.")
		}
	} else {
		if !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return "", urlErr("The address must be reachable from the internet, not a private one.")
		}
		for _, d := range reposeDomains {
			if host == d || strings.HasSuffix(host, "."+d) {
				return "", urlErr("The address cannot be a repose address.")
			}
		}
	}
	out := u.Scheme + "://" + u.Host + strings.TrimSuffix(u.EscapedPath(), "/")
	return out, nil
}

// urlErr is a url input's problem, in the user's words.
func urlErr(msg string) error { return &ErrInput{Input: "url", Message: msg} }

// PublicIP reports whether ip is a public unicast address: not private,
// loopback, link-local, CGNAT (100.64.0.0/10), Azure's 168.63.129.16,
// multicast or unspecified.
func PublicIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		if v4[0] == 100 && v4[1]&0xc0 == 64 {
			return false
		}
		if v4.Equal(net.IPv4(168, 63, 129, 16)) || v4[0] == 0 || v4[0] >= 240 {
			return false
		}
		if v4[0] == 192 && v4[1] == 0 && v4[2] == 0 {
			return false
		}
	}
	return true
}

// SortedInputNames returns the keys of inputs sorted, for stable output.
func SortedInputNames(inputs map[string]string) []string {
	out := make([]string, 0, len(inputs))
	for k := range inputs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// FederationSub is the `sub` of a federation token for a connector and
// scope (DECISIONS I-1854): repose:connector:<id>:scope:<scope>. Ids only:
// CloudTrail logs it.
func FederationSub(connectorID, scope string) string {
	return "repose:connector:" + connectorID + ":scope:" + scope
}

// MintName is the provider-side name of a grant's n-th mint
// (DECISIONS I-1856): repose-<connector id>-<grant id>-<n>, unique per
// mint. The connector id is in it so that the daily sweep of one
// connector never takes another's tokens: two connectors may share a
// provider's service accounts (critic cr-cn-api finding 3).
func MintName(connectorID, grantID string, n int) string {
	return MintPrefixFor(connectorID) + grantID + "-" + itoa(n)
}

// MintPrefix is what every repose mint's name starts with.
const MintPrefix = "repose-"

// MintPrefixFor is what every mint of one connector starts with; the
// daily sweep lists the provider's children by it.
func MintPrefixFor(connectorID string) string { return MintPrefix + connectorID + "-" }

// ParseMintName reads a mint name of the connector back: its grant id and
// n. ok is false for a name the connector did not make.
func ParseMintName(connectorID, name string) (grantID string, n int, ok bool) {
	rest, found := strings.CutPrefix(name, MintPrefixFor(connectorID))
	if !found {
		return "", 0, false
	}
	i := strings.LastIndexByte(rest, '-')
	if i <= 0 {
		return "", 0, false
	}
	for _, c := range rest[i+1:] {
		if c < '0' || c > '9' {
			return "", 0, false
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		return "", 0, false
	}
	return rest[:i], n, true
}
