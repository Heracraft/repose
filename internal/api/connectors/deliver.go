package connectors

import (
	"context"
	"github.com/heracraft/repose/internal/api/store"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	"github.com/heracraft/repose/internal/api/oidc"
	cn "github.com/heracraft/repose/internal/connectors"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// ForGuest is the project's machine's whole connector set
// (ConnectorDelivery, DECISIONS I-1860): every connector the project may
// use, granted or not, with the stored sealed child of a live relayed
// grant re-pushed as it is (no derive or mint happens here, DECISIONS
// I-1856) and a fresh federation token for a live federated one. nil
// when the account has connectors off or the machine has no guest.
func (s *Service) ForGuest(ctx context.Context, projectID uuid.UUID) ([]*hostdv1.ConnectorDelivery, error) {
	return s.deliveries(ctx, projectID, true)
}

// deliveries is ForGuest; sign false leaves the federation token out (and
// writes nothing), for the project page's view of the same set.
func (s *Service) deliveries(ctx context.Context, projectID uuid.UUID, sign bool) ([]*hostdv1.ConnectorDelivery, error) {
	var userID uuid.UUID
	var gid, hostID *uuid.UUID
	var base *string
	if err := s.Pool.QueryRow(ctx, "select user_id, guest_id, host_id, base_version from projects where id = $1", projectID).Scan(&userID, &gid, &hostID, &base); err != nil {
		return nil, err
	}
	if gid == nil {
		return nil, nil
	}
	if on, err := s.Enabled(ctx, userID); err != nil || !on {
		return nil, err
	}
	forward, hostRelaysGitHub, hostWideProducts := false, false, false
	if hostID != nil {
		var feats []string
		if err := s.Pool.QueryRow(ctx, "select features from hosts where id = $1", *hostID).Scan(&feats); err == nil {
			for _, f := range feats {
				switch f {
				case cn.FeatureForward:
					forward = true
				case cn.FeatureGitHubRelay:
					hostRelaysGitHub = true
				case cn.FeatureWideProducts:
					hostWideProducts = true
				}
			}
		}
	}
	rows, err := s.list(ctx, s.Pool, userID)
	if err != nil {
		return nil, err
	}
	live, err := s.liveGrants(ctx, "g.guest_id = $1", *gid)
	if err != nil {
		return nil, err
	}
	byConn := map[uuid.UUID]*grant{}
	now := s.now()
	for _, g := range live {
		if g.ExpiresAt.After(now) {
			byConn[g.ConnectorID] = g
		}
	}
	out := []*hostdv1.ConnectorDelivery{}
	// GitHub is relayed only where both ends can: a base whose guestd
	// relays it, on a host whose forward reaches the proxy with a push's
	// body (DECISIONS I-1982). Anywhere else the machine gets the token,
	// never not_on_this_host.
	ghRelay := forward && hostRelaysGitHub && s.githubRelays(ctx, projectID, base)
	// Azure is relayed only where both ends can: a base whose guestd serves
	// the loopback MSI endpoint and management.azure.com CONNECT proxy, on a
	// host with connector_forward (DECISIONS I-2338). Older bases keep legacy
	// federation tokens for viewer/editor presets and refuse narrow scopes.
	azRelay := forward && s.azureRelays(ctx, projectID, base)
	appMode := false
	if m, err := githubMode(ctx, s.Pool, userID); err == nil {
		appMode = m == GitHubModeApp
	}
	for _, r := range rows {
		def := cn.Lookup(r.Kind)
		if def == nil {
			continue
		}
		ok, err := s.allowed(ctx, s.Pool, r.ID, projectID, userID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		d := &hostdv1.ConnectorDelivery{Name: r.Name, ConnectorId: r.ID.String(), Kind: string(r.Kind), Transport: string(def.Transport),
			Grant: cn.GrantNone, State: cn.StateOK, UpstreamMcp: def.UpstreamMCP(r.Inputs), McpCache: r.MCPCache, EnvDefault: r.EnvDefault}
		cn.FillDeliveryMetadata(d, def)
		if !hostWideProducts && len(d.Products) > cn.LegacyMaxProducts {
			cn.TrimDeliveryProducts(d, cn.LegacyMaxProducts)
		}
		relayed := def.Relayed
		if r.Kind == cn.KindGitHub && ghRelay {
			// GitHub is relayed to a machine whose base relays it
			// (DECISIONS I-1982); an older base gets the token for one
			// release.
			d.Transport, relayed = string(cn.TransportRelay), true
			d.Relayed = proto.Bool(true)
		} else if r.Kind == cn.KindAzure && !azRelay {
			// Pre-AzureRelayMinBase machine or host without connector_forward:
			// presets use legacy federation tokens and narrow scopes are not
			// advertised or delivered (DECISIONS I-2338).
			relayed = false
			d.Relayed = proto.Bool(false)
			d.Products = nil
			d.NarrowReadBase = ""
			d.NarrowEditBase = ""
		} else {
			directFields(d, def, r)
		}
		d.McpOff = r.MCPOff
		if r.Status == cn.StatusBroken {
			d.State = cn.StateBroken
		}
		if relayed && !forward {
			d.State = cn.StateNotOnThisHost
		}
		g := byConn[r.ID]
		if g != nil && d.State == cn.StateOK {
			d.Scope = g.Scope
			d.GrantExpiresUnix = g.ExpiresAt.Unix()
			d.Grant = cn.GrantPending
			switch def.Method {
			case cn.MethodFederate:
				if r.Kind == cn.KindAWS {
					// AWS: relayed sealed child, never credentials on the machine (DECISIONS I-1936).
					if len(g.SealedChild) > 0 {
						d.Grant = cn.GrantLive
						if sign {
							d.Sealed = g.SealedChild
							region := r.Inputs["region"]
							if region == "" {
								region = "us-east-1"
							}
							d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.AWSConfigFile, Value: cn.AWSConfig(region)})
						}
					}
				} else if r.Kind == cn.KindAzure {
					if azRelay {
						// Azure: relayed sealed child, never tokens on the machine (DECISIONS I-2338).
						if len(g.SealedChild) > 0 {
							d.Grant = cn.GrantLive
							if sign {
								d.Sealed = g.SealedChild
							}
						}
					} else if !def.IsNarrow(g.Scope) {
						// Legacy federation fallback for viewer/editor presets on
						// pre-AzureRelayMinBase machines; narrow scopes never fall
						// back to a raw federation token.
						if !sign {
							if s.Issuer != nil {
								d.Grant = cn.GrantLive
							}
						} else if tok := s.federationToken(ctx, r, g); tok != "" {
							d.Grant = cn.GrantLive
							d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.TokenFile, Value: []byte(tok)})
						}
					}
				} else if !sign {
					if s.Issuer != nil {
						d.Grant = cn.GrantLive
					}
				} else if tok := s.federationToken(ctx, r, g); tok != "" {
					d.Grant = cn.GrantLive
					d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.TokenFile, Value: []byte(tok)})
					d.Files = append(d.Files, federatedFiles(r, g)...)
				}
			case cn.MethodMint:
				if r.Kind == cn.KindGitHub && ghRelay {
					s.deliverGitHubRelay(ctx, d, g, sign)
				} else if !def.Relayed {
					s.deliverDirect(ctx, d, r, g, sign)
				} else if len(g.SealedChild) > 0 {
					d.Grant = cn.GrantLive
					d.Sealed = g.SealedChild
				}
			default:
				if len(g.SealedChild) > 0 {
					d.Grant = cn.GrantLive
					d.Sealed = g.SealedChild
				}
			}
			if d.Grant == cn.GrantLive {
				if r.Kind == cn.KindAzure && !azRelay {
					d.Env = envForVars(def, azureLegacyEnv, r, g, fileValue(d, cn.TokenFile))
				} else {
					d.Env = envFor(def, r, g, fileValue(d, cn.TokenFile))
				}
			}
		}
		// In App mode a GitHub connector with no grant carries the line
		// git's helper and the gh wrapper print (DECISIONS I-1910, I-2088).
		if r.Kind == cn.KindGitHub && appMode && d.Grant == cn.GrantNone && d.State == cn.StateOK {
			d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubAskFile, Value: []byte(cn.MessageFor(r.Kind, cn.ErrNoGrant, r.Name, "") + "\n")})
		}
		out = append(out, d)
	}
	if sign {
		markGhUser(out, rows, byConn)
	}
	return out, nil
}

// markGhUser picks the one GitHub delivery gh on the machine uses, in App
// mode the only mode with GitHub grants (DECISIONS I-1872): the one
// narrowed to the project's repository, else the env default, else the
// first by name. It carries the login gh's hosts.yml names.
func markGhUser(out []*hostdv1.ConnectorDelivery, rows []*row, byConn map[uuid.UUID]*grant) {
	byName := map[string]*row{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	var pick *hostdv1.ConnectorDelivery
	rank := func(d *hostdv1.ConnectorDelivery) int {
		r := byName[d.GetName()]
		if g := byConn[r.ID]; g != nil && g.GitHubRepo != "" {
			return 0
		}
		if d.GetEnvDefault() {
			return 1
		}
		return 2
	}
	for _, d := range out {
		r := byName[d.GetName()]
		if r == nil || r.Kind != cn.KindGitHub || d.GetGrant() != cn.GrantLive || (fileValue(d, cn.TokenFile) == "" && len(d.GetSealed()) == 0) || r.Inputs["owner"] == "" {
			continue
		}
		if pick == nil || rank(d) < rank(pick) || rank(d) == rank(pick) && d.GetName() < pick.GetName() {
			pick = d
		}
	}
	if pick != nil {
		pick.Files = append(pick.Files, &hostdv1.ConnectorFile{Name: cn.GitHubGhUserFile, Value: []byte(byName[pick.GetName()].Inputs["owner"])})
	}
}

func (s *Service) federationToken(ctx context.Context, r *row, g *grant) string {
	return s.federationTokenFor(ctx, r, g, g.Scope)
}

// federationTokenFor signs g's federation token as scope: a narrow AWS
// grant signs as the preset it rides on (DECISIONS I-1914).
func (s *Service) federationTokenFor(ctx context.Context, r *row, g *grant, scope string) string {
	if s.Issuer == nil {
		return ""
	}
	aud := r.Inputs["audience"]
	if aud == "" {
		if r.Kind == cn.KindAzure || g.Kind == cn.KindAzure {
			aud = cn.AzureAudience
		} else {
			aud = "sts.amazonaws.com"
		}
	}
	tok, _, err := s.Issuer.Token(ctx, oidc.Claims{Sub: cn.FederationSub(r.ID.String(), scope), Aud: aud, Project: g.ProjectID.String(), Guest: g.GuestID.String(), NotAfter: g.ExpiresAt})
	if err != nil {
		s.log().Warn("federation token not signed", "event", "connector_token_signed", "grant_id", g.ID.String(), "err", err.Error())
		return ""
	}
	if _, err := s.Pool.Exec(ctx, "update connector_grants set token_pushed_at = $2 where id = $1", g.ID, s.now()); err != nil {
		s.log().Warn("connector grant not updated", "event", "connector_token_signed", "grant_id", g.ID.String(), "err", err.Error())
	}
	return tok
}

// azureLegacyEnv is the environment exported to pre-AzureRelayMinBase
// machines for preset (viewer/editor) Azure grants (DECISIONS I-1854, I-2338).
var azureLegacyEnv = []cn.EnvVar{
	{Name: "AZURE_CLIENT_ID", Value: "{scope_id}"},
	{Name: "AZURE_TENANT_ID", Value: "{input:tenant_id}"},
	{Name: "AZURE_FEDERATED_TOKEN_FILE", Value: "{file}"},
}

// envFor fills the kind's env templates: stable values only (DECISIONS
// I-1860).
// A minted direct child's value fills {token}: Cloudflare's, which
// changes once per grant (slice D).
func envFor(def *cn.Definition, r *row, g *grant, token string) []*hostdv1.ConnectorEnv {
	return envForVars(def, def.Env, r, g, token)
}

func envForVars(def *cn.Definition, vars []cn.EnvVar, r *row, g *grant, token string) []*hostdv1.ConnectorEnv {
	var out []*hostdv1.ConnectorEnv
	for _, e := range vars {
		v := e.Value
		if strings.Contains(v, "{token}") {
			if def.Method != cn.MethodMint || def.Relayed || token == "" {
				continue
			}
			v = strings.ReplaceAll(v, "{token}", token)
		}
		v = strings.ReplaceAll(v, "{file}", path.Join(cn.GuestDir, r.Name, cn.TokenFile))
		v = strings.ReplaceAll(v, "{dir}", path.Join(cn.GuestDir, r.Name))
		v = strings.ReplaceAll(v, "{name}", r.Name)
		scopeForInput := g.Scope
		if base := def.NarrowBaseOf(g.Scope); base != "" {
			scopeForInput = base
		}
		if in := def.ScopeInput(scopeForInput, "id"); in != nil {
			v = strings.ReplaceAll(v, "{scope_id}", r.Inputs[in.Name])
		}
		v = strings.ReplaceAll(v, "{session}", cn.SessionName(g.GuestID.String()))
		if in := def.ScopeInput(scopeForInput, "arn"); in != nil {
			v = strings.ReplaceAll(v, "{role_arn}", r.Inputs[in.Name])
		}
		for k, iv := range r.Inputs {
			v = strings.ReplaceAll(v, "{input:"+k+"}", iv)
		}
		if v == "" || strings.Contains(v, "{") {
			continue
		}
		out = append(out, &hostdv1.ConnectorEnv{Name: e.Name, Value: v})
	}
	return out
}

// tokenStale is how old a pushed federation token may get before the tick
// pushes a fresh one: the push is every 30 minutes (DECISIONS I-1854).
const tokenStale = time.Duration(cn.FederationRefreshSeconds-300) * time.Second

// ProjectConnector is one connector as a project's page shows it: what
// the machine has of it now.
type ProjectConnector struct {
	Name      string     `json:"name"`
	Kind      string     `json:"kind"`
	Title     string     `json:"title"`
	State     string     `json:"state"` // ok|broken|not_on_this_host
	Grant     string     `json:"grant"` // none|pending|live
	Scope     string     `json:"scope,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Scopes    []string   `json:"scopes"`
	// StatusReason says why a broken connector is broken: setup (a
	// federated one not set up yet), auth_failed, check_failed. The
	// dashboard words it by this and the method (customer review rv-web
	// P2-3).
	StatusReason string `json:"status_reason,omitempty"`
	Method       string `json:"method"`
}

// ProjectConnectors is GET /v1/projects/{id}/connectors: every connector
// the project may use and what its machine has of it. A machine with no
// guest has every connector at grant none.
func (s *Service) ProjectConnectors(ctx context.Context, userID, projectID uuid.UUID) ([]ProjectConnector, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	var owner uuid.UUID
	if err := s.Pool.QueryRow(ctx, "select user_id from projects where id = $1 and destroyed_at is null", projectID).Scan(&owner); err != nil || owner != userID {
		return nil, refuse(404, "not_found", "No project by that id.")
	}
	ds, err := s.deliveries(ctx, projectID, false)
	if err != nil {
		return nil, err
	}
	out := []ProjectConnector{}
	if ds == nil {
		rows, err := s.list(ctx, s.Pool, userID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			def := cn.Lookup(r.Kind)
			ok, err := s.allowed(ctx, s.Pool, r.ID, projectID, userID)
			if err != nil {
				return nil, err
			}
			if def == nil || !ok {
				continue
			}
			st := cn.StateOK
			if r.Status == cn.StatusBroken {
				st = cn.StateBroken
			}
			pc := ProjectConnector{Name: r.Name, Kind: string(r.Kind), Title: def.Title, State: st, Grant: cn.GrantNone, Scopes: readyScopes(def, r.Inputs), Method: string(def.Method)}
			if r.StatusReason != nil {
				pc.StatusReason = *r.StatusReason
			}
			out = append(out, pc)
		}
		return out, nil
	}
	rows, err := s.list(ctx, s.Pool, userID)
	if err != nil {
		return nil, err
	}
	byName := map[string]*row{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	for _, d := range ds {
		pc := ProjectConnector{Name: d.Name, Kind: d.Kind, State: d.State, Grant: d.Grant, Scope: d.Scope}
		if def := cn.Lookup(cn.Kind(d.Kind)); def != nil {
			pc.Title, pc.Method = def.Title, string(def.Method)
			if r := byName[d.Name]; r != nil {
				pc.Scopes = readyScopes(def, r.Inputs)
				if r.StatusReason != nil {
					pc.StatusReason = *r.StatusReason
				}
			}
		}
		if d.GrantExpiresUnix > 0 {
			t := time.Unix(d.GrantExpiresUnix, 0).UTC()
			pc.ExpiresAt = &t
		}
		out = append(out, pc)
	}
	return out, nil
}

func readyScopes(def *cn.Definition, inputs map[string]string) []string {
	out := []string{}
	for _, sc := range def.Scopes {
		if def.ScopeUsable(sc.Name, inputs) {
			out = append(out, sc.Name)
		}
	}
	return out
}

// GitHubRelayMinBase is the first base whose guestd relays GitHub grants
// through the connector proxy (DECISIONS I-1982): a machine on it, or a
// newer one, gets a sealed child and never a token. A machine on an older
// base gets the token as before, for one release. Empty, or a version
// with no base_versions row, means no base relays yet; the conductor sets
// it in the release that ships the guest side.
const GitHubRelayMinBase = ""

// githubRelayMin holds GitHubRelayMinBase, replaceable by tests.
var githubRelayMin atomic.Pointer[string]

// AzureRelayMinBase is the first base whose guestd serves the loopback MSI
// endpoint and management.azure.com CONNECT proxy for relayed Azure grants
// (DECISIONS I-2338): a machine on it, or a newer one, gets a sealed child
// and never a federation token, and may use narrow Azure scopes. A machine
// on an older base keeps legacy federation tokens for viewer/editor presets
// and refuses narrow Azure scopes. Empty, or a version with no base_versions
// row, means no base relays Azure yet; the conductor sets it in the release
// that ships the guest side (after connector-proxy and api deploy).
const AzureRelayMinBase = ""

// azureRelayMin holds AzureRelayMinBase, replaceable by tests.
var azureRelayMin atomic.Pointer[string]

func init() {
	v := GitHubRelayMinBase
	githubRelayMin.Store(&v)
	av := AzureRelayMinBase
	azureRelayMin.Store(&av)
}

// SetAzureRelayMinBase replaces AzureRelayMinBase for a test and returns a
// func that puts it back.
func SetAzureRelayMinBase(v string) func() {
	old := azureRelayMin.Load()
	azureRelayMin.Store(&v)
	return func() { azureRelayMin.Store(old) }
}

// layerHas reports whether the machine's core layer names the word
// (DECISIONS I-2689); without a layer the base's version decides.
func (s *Service) layerHas(ctx context.Context, projectID uuid.UUID, word string) bool {
	has, _, err := store.LayerHas(ctx, s.Pool, projectID, word)
	return err == nil && has
}

// azureRelays reports whether a machine on base relays Azure: its base was
// released no earlier than AzureRelayMinBase. No base, or one with no row,
// is older.
func (s *Service) azureRelays(ctx context.Context, projectID uuid.UUID, base *string) bool {
	needs := *azureRelayMin.Load()
	if needs != "" && s.layerHas(ctx, projectID, "azure_relay") {
		return true
	}
	if needs == "" || base == nil || *base == "" {
		return false
	}
	var ok bool
	err := s.Pool.QueryRow(ctx, `select h.released_at >= m.released_at from base_versions h, base_versions m
		where h.version = $1 and m.version = $2`, *base, needs).Scan(&ok)
	return err == nil && ok
}

// projectAzureRelays reports whether projectID's current host and guest base
// support relayed Azure grants and narrow Azure scopes.
func (s *Service) projectAzureRelays(ctx context.Context, projectID uuid.UUID) bool {
	if *azureRelayMin.Load() == "" {
		return false
	}
	var hostID *uuid.UUID
	var base *string
	if err := s.Pool.QueryRow(ctx, "select host_id, base_version from projects where id = $1", projectID).Scan(&hostID, &base); err != nil || hostID == nil {
		return false
	}
	var feats []string
	if err := s.Pool.QueryRow(ctx, "select features from hosts where id = $1", *hostID).Scan(&feats); err != nil {
		return false
	}
	forward := false
	for _, f := range feats {
		if f == cn.FeatureForward {
			forward = true
			break
		}
	}
	return forward && s.azureRelays(ctx, projectID, base)
}

// SetGitHubRelayMinBase replaces GitHubRelayMinBase for a test and
// returns a func that puts it back.
func SetGitHubRelayMinBase(v string) func() {
	old := githubRelayMin.Load()
	githubRelayMin.Store(&v)
	return func() { githubRelayMin.Store(old) }
}

// githubRelayOn reports whether some base relays GitHub, so every GitHub
// grant needs a sealed child.
func githubRelayOn() bool { return *githubRelayMin.Load() != "" }

// githubRelays reports whether a machine on base relays GitHub: its base
// was released no earlier than GitHubRelayMinBase. No base, or one with no
// row, is older.
func (s *Service) githubRelays(ctx context.Context, projectID uuid.UUID, base *string) bool {
	needs := *githubRelayMin.Load()
	if needs != "" && s.layerHas(ctx, projectID, "github_relay") {
		return true
	}
	if needs == "" || base == nil || *base == "" {
		return false
	}
	var ok bool
	err := s.Pool.QueryRow(ctx, `select h.released_at >= m.released_at from base_versions h, base_versions m
		where h.version = $1 and m.version = $2`, *base, needs).Scan(&ok)
	return err == nil && ok
}

// deliverGitHubRelay fills a relayed GitHub delivery (DECISIONS I-1982):
// live with the grant's sealed child, and the owners it covers in
// github-owners, so guestd knows which requests to relay. No token goes.
// sign false (the project page) opens nothing.
func (s *Service) deliverGitHubRelay(ctx context.Context, d *hostdv1.ConnectorDelivery, g *grant, sign bool) {
	if len(g.SealedChild) == 0 || g.ChildExp == nil || !g.ChildExp.After(s.now()) {
		return
	}
	d.Grant = cn.GrantLive
	if !sign {
		return
	}
	d.Sealed = g.SealedChild
	val, ok := s.currentChild(ctx, g)
	if !ok {
		return
	}
	var owners strings.Builder
	seen := map[string]bool{}
	for _, t := range val.Targets {
		o := strings.ToLower(t.Target)
		if cn.ValidGitHubOwner(o) && !seen[o] {
			seen[o] = true
			owners.WriteString(o + "\n")
		}
	}
	if owners.Len() == 0 {
		for _, repo := range val.Repositories {
			if o, _, ok := strings.Cut(strings.ToLower(repo), "/"); ok && cn.ValidGitHubOwner(o) && !seen[o] {
				seen[o] = true
				owners.WriteString(o + "\n")
			}
		}
	}
	if owners.Len() > 0 {
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubOwnersFile, Value: []byte(owners.String())})
	}
	if len(val.Repositories) > 0 {
		var b strings.Builder
		for _, repo := range val.Repositories {
			b.WriteString(repo + "\n")
		}
		d.Files = append(d.Files, &hostdv1.ConnectorFile{Name: cn.GitHubRepositoriesFile, Value: []byte(b.String())})
	}
}
