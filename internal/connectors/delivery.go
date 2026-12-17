//go:build !desktopd

package connectors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"google.golang.org/protobuf/proto"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Limits of docs/interfaces/vsock-guestd.md "WriteConnectors".
const (
	MaxSealedBytes = 32 << 10
	MaxFileBytes   = 16 << 10
	// MaxConnectors bounds one set; an account has far fewer.
	MaxConnectors = 64
	// MaxEnvValueBytes bounds one env value of a delivery.
	MaxEnvValueBytes = 4096
	// Metadata bounds (DECISIONS I-2097, I-2337).
	MaxKindBytes            = 64
	MaxTitleBytes           = 64
	MaxScopes               = 16
	MaxProducts             = 128
	LegacyMaxProducts       = 32
	MaxResourceLabelBytes   = 64
	MaxResourcePatternBytes = 256
)

// The files guestd writes itself in a connector's directory, beside the
// sealed child, so a delivered file may not take their names.
const (
	EnvFile     = "env.json"
	DirectFile  = "direct.json"
	GhHostsFile = "hosts.yml"
)

var (
	deliveryFileRe    = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
	deliveryEnvRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	deliveryHeaderRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	deliveryScopeRe   = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	deliveryProductRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
)

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// FillDeliveryMetadata populates d's data-driven metadata fields from def
// (DECISIONS I-2097). Products are emitted sorted by name so repeated builds
// produce identical protobufs for hostd's connUnchanged equality check.
func FillDeliveryMetadata(d *hostdv1.ConnectorDelivery, def *Definition) {
	if d == nil || def == nil {
		return
	}
	d.Title = def.Title
	d.Method = string(def.Method)
	d.Relayed = proto.Bool(def.Relayed)
	d.HasMcp = proto.Bool(def.HasMCP())
	d.Scopes = def.ScopeNames()
	if len(def.Products) > 0 {
		names := make([]string, 0, len(def.Products))
		for k := range def.Products {
			names = append(names, k)
		}
		sort.Strings(names)
		prods := make([]*hostdv1.ConnectorProduct, 0, len(names))
		for _, k := range names {
			p := def.Products[k]
			cp := &hostdv1.ConnectorProduct{
				Name:           k,
				Resource:       p.Resource,
				ResourceNeeded: p.ResourceNeeded,
				Fold:           p.Fold,
			}
			if len(p.Access) > 0 {
				cp.Access = append([]string(nil), p.Access...)
			}
			if p.ResourceRe != nil {
				cp.ResourcePattern = p.ResourceRe.String()
			}
			prods = append(prods, cp)
		}
		d.Products = prods
		if def.NarrowBase != nil {
			sample := names[0]
			d.NarrowReadBase = def.NarrowBase([]Need{{Product: sample, Access: "read"}})
			d.NarrowEditBase = def.NarrowBase([]Need{{Product: sample, Access: "edit"}})
		}
	}
}

// TrimDeliveryProducts trims d.Products to at most limit entries (keeping them
// sorted by name) when sending to an older hostd or guestd capped at
// LegacyMaxProducts (DECISIONS I-2337, I-2338). For AWS and Azure it prefers
// each provider's priority list of highest-utility services before alphabetical
// remainder.
func TrimDeliveryProducts(d *hostdv1.ConnectorDelivery, limit int) {
	if d == nil || limit <= 0 || len(d.Products) <= limit {
		return
	}
	var priority []string
	switch Kind(d.GetKind()) {
	case KindAWS:
		priority = awsLegacyPriority
	case KindAzure:
		priority = azureLegacyPriority
	default:
		d.Products = d.Products[:limit]
		return
	}
	byName := make(map[string]*hostdv1.ConnectorProduct, len(d.Products))
	for _, p := range d.Products {
		byName[p.GetName()] = p
	}
	keep := make(map[string]bool, limit)
	for _, name := range priority {
		if len(keep) >= limit {
			break
		}
		if _, ok := byName[name]; ok {
			keep[name] = true
		}
	}
	for _, p := range d.Products {
		if len(keep) >= limit {
			break
		}
		keep[p.GetName()] = true
	}
	trimmed := make([]*hostdv1.ConnectorProduct, 0, len(keep))
	for _, p := range d.Products {
		if keep[p.GetName()] {
			trimmed = append(trimmed, p)
		}
	}
	d.Products = trimmed
}

// ProductSpecsFromDelivery converts c.Products to JSON-serializable ProductSpec
// entries for GuestEntry (DECISIONS I-2097).
func ProductSpecsFromDelivery(c *hostdv1.ConnectorDelivery) []ProductSpec {
	ps := c.GetProducts()
	if len(ps) == 0 {
		return nil
	}
	out := make([]ProductSpec, 0, len(ps))
	for _, p := range ps {
		sp := ProductSpec{
			Name:            p.GetName(),
			Resource:        p.GetResource(),
			ResourcePattern: p.GetResourcePattern(),
			ResourceNeeded:  p.GetResourceNeeded(),
			Fold:            p.GetFold(),
		}
		if len(p.GetAccess()) > 0 {
			sp.Access = append([]string(nil), p.GetAccess()...)
		}
		out = append(out, sp)
	}
	return out
}

// ShellNames are env names a connector never sets: they run the BASH_ENV
// loader (DECISIONS I-475) or the shell itself.
var ShellNames = map[string]bool{"BASH_ENV": true, "ENV": true, "REPOSE_ENV_GEN": true, "PATH": true, "HOME": true, "USER": true, "SHELL": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true}

// ValidEnvName reports whether name may be a connector's env name.
func ValidEnvName(name string) bool { return deliveryEnvRe.MatchString(name) && !ShellNames[name] }

// DeliveryError is why guestd refuses a ConnectorDelivery. Reason is a
// fixed word hostd may log; Detail may name the connector, the user's
// word, and goes only to guestd's answer, never to a log line.
type DeliveryError struct {
	Reason string
	Detail string
}

func (e *DeliveryError) Error() string { return e.Detail }

func refuse(reason, format string, args ...any) *DeliveryError {
	return &DeliveryError{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// CheckSet checks what only the whole set can break: its size and a
// name given twice. CheckDelivery checks each entry.
func CheckSet(list []*hostdv1.ConnectorDelivery) *DeliveryError {
	if len(list) > MaxConnectors {
		return refuse("too_many", "write connectors: more than %d connectors", MaxConnectors)
	}
	seen := map[string]bool{}
	for _, c := range list {
		if name := c.GetName(); ValidName(name) {
			if seen[name] {
				return refuse("name_twice", "write connectors: %s appears twice", name)
			}
			seen[name] = true
		}
	}
	return nil
}

// CheckDelivery is guestd's rule for one ConnectorDelivery (DECISIONS
// I-1860), shared so hostd can hold back an entry guestd would refuse
// rather than lose the whole set to it (DECISIONS I-1950).
func CheckDelivery(c *hostdv1.ConnectorDelivery) *DeliveryError {
	name := c.GetName()
	switch {
	case !ValidName(name):
		return refuse("name", "write connectors: a connector name does not match ^[a-z][a-z0-9-]{1,31}$")
	case c.GetConnectorId() == "" || len(c.GetConnectorId()) > 64 || strings.ContainsAny(c.GetConnectorId(), "/ \r\n"):
		return refuse("connector_id", "write connectors: %s has no valid connector id", name)
	}
	switch Transport(c.GetTransport()) {
	case TransportRelay, TransportDirect, TransportLocal:
	default:
		return refuse("transport", "write connectors: %s has an unknown transport", name)
	}
	switch c.GetGrant() {
	case GrantNone, GrantPending, GrantLive:
	default:
		return refuse("grant", "write connectors: %s has an unknown grant state", name)
	}
	switch c.GetState() {
	case StateOK, StateBroken, StateNotOnThisHost:
	default:
		return refuse("state", "write connectors: %s has an unknown state", name)
	}
	if len(c.GetSealed()) > MaxSealedBytes {
		return refuse("sealed_size", "write connectors: the sealed value of %s is larger than %d bytes", name, MaxSealedBytes)
	}
	if bytes.ContainsAny(c.GetSealed(), "\r\n\x00") {
		return refuse("sealed_lines", "write connectors: the sealed value of %s is not one line", name)
	}
	files := map[string]bool{}
	for _, f := range c.GetFiles() {
		fn := f.GetName()
		if !deliveryFileRe.MatchString(fn) || fn == "." || fn == ".." || fn == SealedFile || fn == EnvFile || fn == DirectFile || fn == GhHostsFile || strings.HasPrefix(fn, ".") {
			return refuse("file_name", "write connectors: %s has a file with a name outside [a-z0-9_.-]{1,64}", name)
		}
		if files[fn] {
			return refuse("file_twice", "write connectors: %s has the file %s twice", name, fn)
		}
		files[fn] = true
		if len(f.GetValue()) > MaxFileBytes {
			return refuse("file_size", "write connectors: a file of %s is larger than %d bytes", name, MaxFileBytes)
		}
	}
	for _, e := range c.GetEnv() {
		n := e.GetName()
		if !ValidEnvName(n) {
			return refuse("env_name", "write connectors: %s has an env name outside [A-Z][A-Z0-9_]{0,63}", name)
		}
		if strings.ContainsRune(e.GetValue(), 0) || len(e.GetValue()) > MaxEnvValueBytes {
			return refuse("env_value", "write connectors: the env value %s of %s is not valid", n, name)
		}
	}
	if len(c.GetMcpCache()) > 0 && !json.Valid(c.GetMcpCache()) {
		return refuse("mcp_cache", "write connectors: the MCP cache of %s does not parse", name)
	}
	if c.GetTransport() == string(TransportDirect) {
		if !strings.HasPrefix(c.GetDirectOrigin(), "https://") || strings.Count(strings.TrimPrefix(c.GetDirectOrigin(), "https://"), "/") > 0 {
			return refuse("direct_origin", "write connectors: %s is direct without an https origin", name)
		}
		if !deliveryHeaderRe.MatchString(c.GetDirectHeader()) || strings.Count(c.GetDirectFormat(), "%") != 1 || !strings.Contains(c.GetDirectFormat(), "%s") {
			return refuse("direct_header", "write connectors: %s is direct without a header and a format with one %%s", name)
		}
	}
	if kind := c.GetKind(); len(kind) > MaxKindBytes || hasControlChars(kind) {
		return refuse("kind", "write connectors: %s has an invalid kind", name)
	}
	if title := c.GetTitle(); len(title) > MaxTitleBytes || hasControlChars(title) {
		return refuse("title", "write connectors: %s has an invalid title", name)
	}
	if method := c.GetMethod(); method != "" {
		switch Method(method) {
		case MethodRelay, MethodMint, MethodFederate:
		default:
			return refuse("method", "write connectors: %s has an unknown method", name)
		}
	}
	if len(c.GetScopes()) > MaxScopes {
		return refuse("scopes_count", "write connectors: %s has more than %d scopes", name, MaxScopes)
	}
	seenScopes := map[string]bool{}
	for _, sc := range c.GetScopes() {
		if !deliveryScopeRe.MatchString(sc) {
			return refuse("scope_name", "write connectors: %s has an invalid scope name", name)
		}
		if seenScopes[sc] {
			return refuse("scope_twice", "write connectors: %s lists scope %s twice", name, sc)
		}
		seenScopes[sc] = true
	}
	if len(c.GetProducts()) > MaxProducts {
		return refuse("products_count", "write connectors: %s has more than %d products", name, MaxProducts)
	}
	seenProducts := map[string]bool{}
	for _, p := range c.GetProducts() {
		pn := p.GetName()
		if !deliveryProductRe.MatchString(pn) {
			return refuse("product_name", "write connectors: %s has an invalid product name", name)
		}
		if seenProducts[pn] {
			return refuse("product_twice", "write connectors: %s lists product %s twice", name, pn)
		}
		seenProducts[pn] = true
		if len(p.GetAccess()) > 2 {
			return refuse("product_access", "write connectors: %s product %s has too many access levels", name, pn)
		}
		seenAcc := map[string]bool{}
		for _, a := range p.GetAccess() {
			if (a != "read" && a != "edit") || seenAcc[a] {
				return refuse("product_access", "write connectors: %s product %s has an invalid access level", name, pn)
			}
			seenAcc[a] = true
		}
		res := p.GetResource()
		pat := p.GetResourcePattern()
		if len(res) > MaxResourceLabelBytes || hasControlChars(res) || strings.ContainsAny(res, "<>") {
			return refuse("product_resource", "write connectors: %s product %s has an invalid resource label", name, pn)
		}
		if res == "" && (pat != "" || p.GetResourceNeeded()) {
			return refuse("product_resource", "write connectors: %s product %s names a resource rule without a label", name, pn)
		}
		if res != "" && pat == "" {
			return refuse("product_pattern", "write connectors: %s product %s has a resource label without a pattern", name, pn)
		}
		if pat != "" {
			if _, err := SafeCompilePattern(pat); err != nil {
				return refuse("product_pattern", "write connectors: %s product %s has an invalid resource pattern", name, pn)
			}
		}
	}
	if b := c.GetNarrowReadBase(); b != "" && !deliveryScopeRe.MatchString(b) {
		return refuse("narrow_base", "write connectors: %s has an invalid narrow_read_base", name)
	}
	if b := c.GetNarrowEditBase(); b != "" && !deliveryScopeRe.MatchString(b) {
		return refuse("narrow_base", "write connectors: %s has an invalid narrow_edit_base", name)
	}
	return nil
}
