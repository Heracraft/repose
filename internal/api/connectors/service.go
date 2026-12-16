// Package connectors is the api's side of connectors (DECISIONS I-1834 to
// I-1862; docs/proposals/2026-11-30-connectors.md): the rows, connect and
// its check, grants and the credential each one needs, the set each guest
// gets, the proxy's internal routes, the expiry and re-derive tick, and the
// daily sweep.
//
// The api never holds a relayed credential in clear past the request that
// carried it: a token pasted on the dashboard is sealed to the connector
// proxy's public key at once and only the sealed parent is stored
// (I-1842). It never logs a token, a URL or a connector's name; log lines
// carry ids, kinds, states and codes.
package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/connectors/github"
	"github.com/heracraft/repose/internal/api/oidc"
	"github.com/heracraft/repose/internal/api/secrets"
	"github.com/heracraft/repose/internal/api/store"
	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// Error is a refusal in the user's words, with the api error code and the
// HTTP status the route answers with.
type Error struct {
	Status  int
	Code    string
	Message string
	Detail  map[string]any
}

func (e *Error) Error() string { return e.Message }

// Refusal is the sentence a grant question's asker hears when the grant
// a tap asked for is refused (ENG-388): the refusal's own words, and
// nothing for a failure on repose's side.
func (e *Error) Refusal() string {
	if e.Status >= 500 {
		return ""
	}
	return e.Message
}

func refuse(status int, code, msg string) *Error {
	return &Error{Status: status, Code: code, Message: msg}
}

// The refusals every route shares.
var (
	ErrNotEnabled = refuse(http.StatusForbidden, cn.APIErrNotEnabled, "Connectors are not on for this account yet.")
	ErrNotFound   = refuse(http.StatusNotFound, "not_found", "No connector by that name.")
	errNoProxy    = refuse(http.StatusServiceUnavailable, "unavailable", "Repose could not check the token just now. Try again in a minute.")
	errNoKey      = refuse(http.StatusServiceUnavailable, "unavailable", "Repose cannot store tokens yet. Try again later.")
)

// Service is the api's connectors.
type Service struct {
	Pool   *db.Pool
	Proxy  cpc.API      // nil: relayed connectors cannot connect or grant
	Issuer *oidc.Issuer // nil: federated connectors cannot connect or grant
	STS    STS          // the AWS connect check; nil skips it
	Log    *slog.Logger
	Now    func() time.Time
	// Push queues an UpdateConnectors for a project's running machine. It
	// is the grpc process's job; the http process reaches it through the
	// ops queue, which both share.
	// It returns the op's id, uuid.Nil when none was queued.
	Push func(ctx context.Context, projectID uuid.UUID) (uuid.UUID, error)
	// Notify tells the account's owner once that a connector broke.
	Notify func(ctx context.Context, userID uuid.UUID, connectorID uuid.UUID, kind string)
	// Gate: true refuses every account whose users.connectors_enabled is
	// false with connectors_not_enabled (DECISIONS I-1862). Atomic: the
	// ops engine reads it from OpFinished while a test flips it.
	Gate atomic.Bool
	// Slice D (direct.go, githubapp.go, federate_*.go). Secrets seals a
	// minted child the guest needs in clear (GitHub, Cloudflare) under the
	// account's data key; nil leaves those grants pending. GitHub is
	// repose's GitHub App; nil: GitHub cannot connect or grant. Entra and
	// GoogleSTS are the Azure and GCP connect checks; nil skips them.
	// Provider is the client for providers' own MCP servers, for the
	// cache of a direct connector; nil is a 20 s default.
	Secrets   *secrets.Store
	GitHub    GitHubApp
	Entra     Entra
	GoogleSTS GoogleSTS
	Provider  *http.Client
	// APIBase is the api's own public HTTPS origin (e.g. https://api.repose.run)
	// used to build public Azure ARM template and Cloud Shell callback URLs
	// (DECISIONS I-2357). Empty defaults to https://api.repose.run.
	APIBase string
	// EntraRetryDelays bounds propagation retries on AADSTS70021 / AADSTS700213
	// during Azure Cloud Shell callback verification (DECISIONS I-2357). Nil uses
	// defaultAzurePropagationDelays; an empty non-nil slice disables waiting in tests.
	EntraRetryDelays []time.Duration

	// GitHubRefreshCooldown bounds live refresh=1 frequency per connector
	// (defaults to 15s when zero; negative disables cooldown for tests).
	GitHubRefreshCooldown time.Duration
	ghRefreshMu           sync.Mutex
	ghRefreshFlight       map[uuid.UUID]*ghRefreshCall
	ghRefreshLast         map[uuid.UUID]time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return obs.NewLogger(obs.LogOptions{Component: obs.ComponentAPI, Writer: io.Discard})
}

// Enabled reports whether the account may use connectors.
func (s *Service) Enabled(ctx context.Context, userID uuid.UUID) (bool, error) {
	if !s.Gate.Load() {
		return true, nil
	}
	var on bool
	err := s.Pool.QueryRow(ctx, "select connectors_enabled from users where id = $1", userID).Scan(&on)
	return on, err
}

func (s *Service) gate(ctx context.Context, userID uuid.UUID) error {
	on, err := s.Enabled(ctx, userID)
	if err != nil {
		return err
	}
	if !on {
		return ErrNotEnabled
	}
	return nil
}

// row is a connectors row.
type row struct {
	ID           uuid.UUID
	UserID       uuid.UUID
	Name         string
	Kind         cn.Kind
	Inputs       map[string]string
	Sealed       []byte
	SealedKeyID  *uuid.UUID
	MCPCache     []byte
	EnvDefault   bool
	Status       string
	StatusReason *string
	StatusAt     time.Time
	CheckedAt    *time.Time
	CreatedAt    time.Time
	MCPOff       bool
	// AutoExtend: an agent's ask for more time on its machine's live
	// grant, at the same scope, is granted without asking (I-2050).
	AutoExtend bool
	// AutoRead: an agent's ask for a safe read-only narrow scope is
	// granted immediately without waking the owner (I-2344).
	AutoRead bool
}

const rowCols = `id, user_id, name, kind, inputs, sealed, sealed_key_id, mcp_cache, env_default, status, status_reason, status_at, checked_at, created_at, mcp_off, auto_extend, auto_read`

func scanRow(r pgx.Row) (*row, error) {
	var x row
	var inputs []byte
	var kind string
	if err := r.Scan(&x.ID, &x.UserID, &x.Name, &kind, &inputs, &x.Sealed, &x.SealedKeyID, &x.MCPCache, &x.EnvDefault, &x.Status, &x.StatusReason, &x.StatusAt, &x.CheckedAt, &x.CreatedAt, &x.MCPOff, &x.AutoExtend, &x.AutoRead); err != nil {
		return nil, err
	}
	x.Kind = cn.Kind(kind)
	x.Inputs = map[string]string{}
	_ = json.Unmarshal(inputs, &x.Inputs)
	return &x, nil
}

func (s *Service) byName(ctx context.Context, q store.Querier, userID uuid.UUID, name string) (*row, error) {
	r, err := scanRow(q.QueryRow(ctx, "select "+rowCols+" from connectors where user_id = $1 and name = $2", userID, name))
	if db.IsNoRows(err) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Service) byID(ctx context.Context, q store.Querier, id uuid.UUID) (*row, error) {
	r, err := scanRow(q.QueryRow(ctx, "select "+rowCols+" from connectors where id = $1", id))
	if db.IsNoRows(err) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Service) list(ctx context.Context, q store.Querier, userID uuid.UUID) ([]*row, error) {
	rows, err := q.Query(ctx, "select "+rowCols+" from connectors where user_id = $1 order by created_at", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// activeKey is the proxy key new parents are sealed to.
func (s *Service) activeKey(ctx context.Context, q store.Querier) (uuid.UUID, []byte, error) {
	var id uuid.UUID
	var pub []byte
	err := q.QueryRow(ctx, `select id, box_public from connector_proxy_keys where active_at is not null and retired_at is null order by active_at desc, created_at desc limit 1`).Scan(&id, &pub)
	if db.IsNoRows(err) {
		return uuid.Nil, nil, errNoKey
	}
	return id, pub, err
}

// sealParent seals token for connector r (its id, kind and inputs).
func (s *Service) sealParent(ctx context.Context, q store.Querier, id, userID uuid.UUID, kind cn.Kind, inputs map[string]string, token string) ([]byte, uuid.UUID, error) {
	def := cn.Lookup(kind)
	keyID, pub, err := s.activeKey(ctx, q)
	if err != nil {
		return nil, uuid.Nil, err
	}
	p := cn.Parent{ConnectorID: id.String(), AccountID: userID.String(), Kind: kind, Upstream: def.ParentUpstream(inputs),
		Inject: cn.InjectSpec{Header: def.Inject.Header, Fmt: def.Inject.Format, Token: token}}
	for _, k := range def.ParentInputs {
		if inputs[k] != "" {
			if p.Mint == nil {
				p.Mint = map[string]string{}
			}
			p.Mint[k] = inputs[k]
		}
	}
	for _, sc := range def.Scopes {
		if in := def.ScopeInput(sc.Name, "id"); in != nil && inputs[in.Name] != "" {
			if p.Mint == nil {
				p.Mint = map[string]string{}
			}
			p.Mint[sc.Name] = inputs[in.Name]
		}
	}
	sealed, err := cn.SealParent(pub, p)
	return sealed, keyID, err
}

func checkMessage(code string, status int, def *cn.Definition, missing string) string {
	switch code {
	case cpc.CodeMissingPermission:
		return def.Title + " accepted the token, but it lacks " + missing + ". Make the token on a service account with the Admin role."
	case cpc.CodeUpstreamAuth:
		return def.Title + " refused the token. Check that it is valid and has the permissions the steps name."
	case cpc.CodeUpstreamUnreachable:
		return def.Title + " did not answer at that address."
	case "aws_denied":
		return "AWS refused the role. Check that its trust policy names https://id.repose.run and this connector's scope."
	}
	if status > 0 {
		return fmt.Sprintf("%s answered %d to the check.", def.Title, status)
	}
	return def.Title + " did not pass the check."
}

// check runs the connect check: through the proxy for a kind with a
// parent, and an AssumeRoleWithWebIdentity per usable scope for AWS.
// It returns the MCP cache when the provider served one.
func (s *Service) check(ctx context.Context, id uuid.UUID, kind cn.Kind, inputs map[string]string, sealed []byte) ([]byte, error) {
	def := cn.Lookup(kind)
	switch def.Method {
	case cn.MethodFederate:
		ready := false
		for _, sc := range def.Scopes {
			if def.ScopeUsable(sc.Name, inputs) {
				ready = true
			}
		}
		if !ready {
			msg := "Make the roles with the template, then paste a role ARN for at least one scope."
			if kind == cn.KindAzure {
				msg = "Deploy the Azure template or run the setup command, then save your tenant and identity ids."
			}
			return nil, &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: msg, Detail: map[string]any{"reason": "no_role"}}
		}
		if kind != cn.KindAWS {
			return nil, s.checkFederated(ctx, id, kind, inputs)
		}
		if s.STS == nil {
			return nil, nil
		}
		if s.Issuer == nil {
			return nil, refuse(http.StatusServiceUnavailable, "unavailable", "Repose's identity provider is not set up yet. Try again later.")
		}
		for _, sc := range def.Scopes {
			in := def.ScopeInput(sc.Name, "arn")
			if in == nil || inputs[in.Name] == "" {
				continue
			}
			tok, _, err := s.Issuer.Token(ctx, oidc.Claims{Sub: cn.FederationSub(id.String(), sc.Name), Aud: inputs["audience"]})
			if err != nil {
				return nil, refuse(http.StatusServiceUnavailable, "unavailable", "Repose could not sign a token. Try again in a minute.")
			}
			if err := s.STS.AssumeRole(ctx, inputs[in.Name], tok, "repose-connect-check"); err != nil {
				e := &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: "AWS refused the " + sc.Name + " role. Check that its trust policy names https://id.repose.run and this connector's " + sc.Name + " scope.", Detail: map[string]any{"scope": sc.Name}}
				var se *STSError
				if errors.As(err, &se) {
					e.Detail["aws_code"] = se.Code
				} else {
					e.Message = "AWS did not answer. Try again in a minute."
				}
				return nil, e
			}
		}
		return nil, nil
	}
	if s.Proxy == nil {
		return nil, errNoProxy
	}
	if !def.HasParent {
		return s.checkDirect(ctx, id, kind, inputs, nil)
	}
	req := cpc.CheckRequest{ConnectorID: id.String(), Kind: string(kind), Parent: sealed, MCPPath: def.MCPPath}
	for _, c := range def.Checks {
		req.Checks = append(req.Checks, cpc.Check{Method: c.Method, Path: cn.CheckPath(c.Path, inputs), Need: def.CheckNeed(c, inputs)})
	}
	res, err := s.Proxy.Check(ctx, req)
	if errors.Is(err, cpc.ErrUnreachable) {
		return nil, errNoProxy
	}
	if err != nil {
		return nil, err
	}
	cr, _ := ctx.Value(checkResultKey{}).(*checkResult)
	if !res.OK && def.MCPPath != "" && res.Failed == def.MCPPath {
		// Every REST check passed and only the MCP server failed. A plain
		// "not here" (404, 405) is a Coolify with MCP off: it works through
		// the relay with no MCP entry (owner ruling 2026-11-30). Anything
		// else (a timeout, a 5xx) changes nothing: the connector stays as
		// the last check left it (critic cr-cn-more P3-b).
		if cr != nil && (res.Status == http.StatusNotFound || res.Status == http.StatusMethodNotAllowed) {
			cr.mcpOff = true
		}
		return nil, nil
	}
	if res.OK && def.MCPPath != "" && cr != nil {
		cr.mcpOff = false
	}
	if !res.OK {
		return nil, &Error{Status: http.StatusUnprocessableEntity, Code: cn.APIErrCheckFailed, Message: checkMessage(res.Code, res.Status, def, res.Missing), Detail: map[string]any{"reason": res.Code, "status": res.Status}}
	}
	if def.Transport == cn.TransportDirect || def.MCPURL != "" {
		// A kind whose MCP server has a fixed address (Cloudflare's,
		// relayed since I-1886) has its tools listed by the api with a
		// short child the proxy makes, never with the parent.
		return s.checkDirect(ctx, id, kind, inputs, sealed)
	}
	return res.MCPCache, nil
}

// ConnectInput is POST /v1/me/connectors.
type ConnectInput struct {
	Kind     string            `json:"kind"`
	Name     string            `json:"name"`
	Inputs   map[string]string `json:"inputs"`
	Token    string            `json:"token"`
	AutoRead bool              `json:"auto_read,omitempty"`
}

func (s *Service) checkName(ctx context.Context, q store.Querier, userID uuid.UUID, kind cn.Kind, name string) error {
	if !cn.ValidName(name) {
		return &Error{Status: http.StatusBadRequest, Code: "invalid", Message: "A name is 2 to 32 lower-case letters, digits and dashes, starting with a letter."}
	}
	if cn.Reserved(name) {
		return &Error{Status: http.StatusBadRequest, Code: cn.APIErrNameReserved, Message: name + " is a name repose uses. Choose another."}
	}
	var taken []string
	rows, err := q.Query(ctx, "select name from connectors where user_id = $1", userID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		taken = append(taken, n)
	}
	rows.Close()
	for _, t := range taken {
		if t == name {
			sug := cn.SuggestFrom(name, taken)
			return &Error{Status: http.StatusConflict, Code: cn.APIErrExists, Message: "You already have a connector named " + name + ". Choose another, like " + sug + ".", Detail: map[string]any{"suggest": sug}}
		}
	}
	return nil
}

// Connect makes a connector: the inputs checked, the token sealed to the
// proxy and checked through it, then the row. Nothing is stored when the
// check fails.
func (s *Service) Connect(ctx context.Context, userID uuid.UUID, in ConnectInput) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	kind := cn.Kind(in.Kind)
	def := cn.Lookup(kind)
	if def == nil {
		return nil, refuse(http.StatusBadRequest, "invalid", "Repose cannot connect "+in.Kind+" yet.")
	}
	if def.SetupOnly {
		return nil, refuse(http.StatusBadRequest, "invalid", "Connect "+def.Title+" from its page under Connectors.")
	}
	if in.AutoRead && !def.HasNarrow() {
		return nil, refuse(http.StatusBadRequest, "invalid", def.Title+" does not support narrow scopes.")
	}
	if in.Name == "" {
		in.Name = string(kind)
	}
	if err := s.checkName(ctx, s.Pool, userID, kind, in.Name); err != nil {
		return nil, err
	}
	inputs, err := def.Normalize(in.Inputs)
	if err != nil {
		var ie *cn.ErrInput
		if errors.As(err, &ie) {
			return nil, &Error{Status: http.StatusBadRequest, Code: "invalid", Message: ie.Message, Detail: map[string]any{"input": ie.Input}}
		}
		return nil, err
	}
	id := store.NewID()
	var sealed []byte
	var keyID *uuid.UUID
	if def.HasParent {
		tok := strings.TrimSpace(in.Token)
		if tok == "" || len(tok) > 4096 || strings.ContainsAny(tok, "\r\n") {
			return nil, refuse(http.StatusBadRequest, "invalid", "Paste the token.")
		}
		var k uuid.UUID
		sealed, k, err = s.sealParent(ctx, s.Pool, id, userID, kind, inputs, tok)
		if err != nil {
			return nil, err
		}
		keyID = &k
	}
	cctx, cres := withCheckResult(withCheckUser(ctx, userID), false)
	cache, err := s.check(cctx, id, kind, inputs, sealed)
	status, reason := cn.StatusOK, ""
	if err != nil {
		// A federated connector is kept when its check fails: the trust
		// at the provider names this connector's id, which exists only
		// once it is saved. It is broken until the check passes.
		var ce *Error
		if def.Method != cn.MethodFederate || !errors.As(err, &ce) || ce.Code != cn.APIErrCheckFailed {
			return nil, err
		}
		status, reason = cn.StatusBroken, ReasonSetup
	}
	ij, _ := json.Marshal(inputs)
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		if err := s.checkName(ctx, tx, userID, kind, in.Name); err != nil {
			return err
		}
		var others int
		if err := tx.QueryRow(ctx, "select count(*) from connectors where user_id = $1 and kind = $2 and env_default", userID, string(kind)).Scan(&others); err != nil {
			return err
		}
		now := s.now()
		if _, err := tx.Exec(ctx, `insert into connectors (id, user_id, name, kind, inputs, sealed, sealed_key_id, mcp_cache, env_default, status, status_reason, status_at, checked_at, mcp_off, auto_read)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, nullif($11, ''), $12, $12, $13, $14)`, id, userID, in.Name, string(kind), ij, sealed, keyID, nullJSON(cache), others == 0, status, reason, now, cres.mcpOff, in.AutoRead); err != nil {
			return err
		}
		_, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_connect", id.String(), map[string]any{"kind": string(kind)})
		return err
	})
	if err != nil {
		return nil, err
	}
	s.log().Info("connector connected", "event", "connector_connect", "connector_id", id.String(), "kind", string(kind))
	s.pushUser(ctx, userID)
	return s.Get(ctx, userID, in.Name)
}

func nullJSON(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

// Check runs the connect check again and records the result: ok clears a
// broken status, a failure sets it.
func (s *Service) Check(ctx context.Context, userID uuid.UUID, name string) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	cctx, cres := withCheckResult(withCheckUser(ctx, userID), r.MCPOff)
	cache, cerr := s.check(cctx, r.ID, r.Kind, r.Inputs, r.Sealed)
	var e *Error
	switch {
	case cerr == nil:
		if _, err := s.Pool.Exec(ctx, `update connectors set status = 'ok', status_reason = null, status_at = case when status <> 'ok' then now() else status_at end, notified_at = null, checked_at = now(), mcp_cache = coalesce($2, mcp_cache), mcp_off = $3 where id = $1`, r.ID, nullJSON(cache), cres.mcpOff); err != nil {
			return nil, err
		}
		retriedReady := false
		if pend, err := s.liveGrants(ctx, "g.connector_id = $1 and g.pending_reason is not null", r.ID); err == nil {
			for _, g := range pend {
				s.makeCredential(ctx, g)
				if g.Pending == nil {
					retriedReady = true
				}
			}
		}
		if cres.mcpOff != r.MCPOff || r.Status == cn.StatusBroken || retriedReady {
			// MCP turned on or off at the provider: machines gain or lose
			// the entry. A broken connector that works again, or a pending
			// grant that just succeeded after a refresh (DECISIONS I-2088),
			// reaches machines now, not at the next 30-minute push (ENG-334).
			s.pushUser(ctx, userID)
		}
	case errors.As(cerr, &e) && e.Code == cn.APIErrCheckFailed:
		// A connector that has never passed its check is being set up:
		// it stays in setup and the owner is not told it broke.
		if r.StatusReason != nil && *r.StatusReason == ReasonSetup {
			if _, err := s.Pool.Exec(ctx, "update connectors set checked_at = now() where id = $1", r.ID); err != nil {
				return nil, err
			}
		} else if err := s.markBroken(ctx, r.ID, "check_failed"); err != nil {
			return nil, err
		}
		v, err := s.Get(ctx, userID, name)
		if err != nil {
			return nil, err
		}
		return v, cerr
	default:
		return nil, cerr
	}
	return s.Get(ctx, userID, name)
}

// PatchInput is PATCH /v1/me/connectors/{name}: any of a new name, the env
// default, new inputs, a new token, the auto-extend switch (I-2050), or the
// auto-read switch (I-2344).
type PatchInput struct {
	Name       *string           `json:"name,omitempty"`
	EnvDefault *bool             `json:"env_default,omitempty"`
	Inputs     map[string]string `json:"inputs,omitempty"`
	Token      *string           `json:"token,omitempty"`
	AutoExtend *bool             `json:"auto_extend,omitempty"`
	AutoRead   *bool             `json:"auto_read,omitempty"`
}

// Patch renames, sets the env default, or replaces inputs or the token
// (checked before it is stored). A new token re-derives every live
// relayed grant's child from it.
func (s *Service) Patch(ctx context.Context, userID uuid.UUID, name string, in PatchInput) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	def := cn.Lookup(r.Kind)
	if def == nil {
		return nil, refuse(http.StatusBadRequest, "invalid", "Repose cannot change this connector yet.")
	}
	if in.AutoRead != nil && *in.AutoRead && !def.HasNarrow() {
		return nil, refuse(http.StatusBadRequest, "invalid", def.Title+" does not support narrow scopes.")
	}
	inputs := r.Inputs
	sealed, keyID := r.Sealed, r.SealedKeyID
	recheck := false
	if in.Inputs != nil && def.SetupOnly {
		return nil, refuse(http.StatusBadRequest, "invalid", def.Title+" sets this connector's details itself. Install the app again to change them.")
	}
	if in.Inputs != nil {
		merged := map[string]string{}
		for k, v := range r.Inputs {
			merged[k] = v
		}
		for k, v := range in.Inputs {
			merged[k] = v
		}
		inputs, err = def.Normalize(merged)
		if err != nil {
			var ie *cn.ErrInput
			if errors.As(err, &ie) {
				return nil, &Error{Status: http.StatusBadRequest, Code: "invalid", Message: ie.Message, Detail: map[string]any{"input": ie.Input}}
			}
			return nil, err
		}
		recheck = true
	}
	replaced := false
	if in.Token != nil {
		if !def.HasParent {
			return nil, refuse(http.StatusBadRequest, "invalid", def.Title+" connectors have no token.")
		}
		tok := strings.TrimSpace(*in.Token)
		if tok == "" || len(tok) > 4096 || strings.ContainsAny(tok, "\r\n") {
			return nil, refuse(http.StatusBadRequest, "invalid", "Paste the token.")
		}
		var k uuid.UUID
		sealed, k, err = s.sealParent(ctx, s.Pool, r.ID, userID, r.Kind, inputs, tok)
		if err != nil {
			return nil, err
		}
		keyID = &k
		recheck, replaced = true, true
	} else if in.Inputs != nil && def.HasParent && inputs["url"] != r.Inputs["url"] {
		return nil, refuse(http.StatusBadRequest, "invalid", "Paste the token again with a new address.")
	} else if in.Inputs != nil && def.HasParent && parentInputsChanged(def, r.Inputs, inputs) {
		return nil, refuse(http.StatusBadRequest, "invalid", "Paste the token again with the new details.")
	}
	var cache []byte
	cres := &checkResult{mcpOff: r.MCPOff}
	if recheck {
		var cctx context.Context
		cctx, cres = withCheckResult(withCheckUser(ctx, userID), r.MCPOff)
		cache, err = s.check(cctx, r.ID, r.Kind, inputs, sealed)
		var ce *Error
		if err != nil && def.Method == cn.MethodFederate && !replaced && errors.As(err, &ce) && ce.Code == cn.APIErrCheckFailed && ce.Detail["reason"] != "provider_shared" {
			// New roles are often refused for a few seconds after they
			// are made: the ARNs are kept, shown as not working yet, and
			// Check again tries them (customer review rv-web P2-5).
			reason := "check_failed"
			if r.StatusReason != nil && *r.StatusReason == ReasonSetup {
				reason = ReasonSetup
			}
			ij, _ := json.Marshal(inputs)
			if _, xerr := s.Pool.Exec(ctx, `update connectors set inputs = $2, status = 'broken', status_reason = $3, status_at = case when status <> 'broken' then now() else status_at end, checked_at = now() where id = $1`, r.ID, ij, reason); xerr != nil {
				return nil, xerr
			}
			s.pushUser(ctx, userID)
			return nil, err
		}
		if err != nil {
			return nil, err
		}
	}
	newName := r.Name
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		if in.Name != nil && *in.Name != r.Name {
			if err := s.checkName(ctx, tx, userID, r.Kind, *in.Name); err != nil {
				return err
			}
			newName = *in.Name
			if _, err := tx.Exec(ctx, "update connectors set name = $2 where id = $1", r.ID, newName); err != nil {
				return err
			}
			if _, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_rename", r.ID.String(), map[string]any{"kind": string(r.Kind)}); err != nil {
				return err
			}
		}
		if in.EnvDefault != nil {
			if *in.EnvDefault {
				if _, err := tx.Exec(ctx, "update connectors set env_default = false where user_id = $1 and kind = $2 and id <> $3", userID, string(r.Kind), r.ID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, "update connectors set env_default = $2 where id = $1", r.ID, *in.EnvDefault); err != nil {
				return err
			}
			if !*in.EnvDefault {
				// The kind keeps a default while it has a connector: the
				// oldest other one takes it (customer review rv-web P3-1).
				if _, err := tx.Exec(ctx, `update connectors set env_default = true where id = (select id from connectors where user_id = $1 and kind = $2 and id <> $3 order by created_at limit 1)`, userID, string(r.Kind), r.ID); err != nil {
					return err
				}
			}
		}
		if in.AutoExtend != nil && *in.AutoExtend != r.AutoExtend {
			if _, err := tx.Exec(ctx, "update connectors set auto_extend = $2 where id = $1", r.ID, *in.AutoExtend); err != nil {
				return err
			}
			if _, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_auto_extend", r.ID.String(), map[string]any{"kind": string(r.Kind), "on": *in.AutoExtend}); err != nil {
				return err
			}
		}
		if in.AutoRead != nil && *in.AutoRead != r.AutoRead {
			if _, err := tx.Exec(ctx, "update connectors set auto_read = $2 where id = $1", r.ID, *in.AutoRead); err != nil {
				return err
			}
			if _, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_auto_read", r.ID.String(), map[string]any{"kind": string(r.Kind), "on": *in.AutoRead}); err != nil {
				return err
			}
		}
		if recheck {
			ij, _ := json.Marshal(inputs)
			if _, err := tx.Exec(ctx, `update connectors set inputs = $2, sealed = $3, sealed_key_id = $4, mcp_cache = coalesce($5, mcp_cache), status = 'ok', status_reason = null, notified_at = null, status_at = now(), checked_at = now(), mcp_off = $6 where id = $1`, r.ID, ij, sealed, keyID, nullJSON(cache), cres.mcpOff); err != nil {
				return err
			}
		}
		if replaced {
			if _, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_replace", r.ID.String(), map[string]any{"kind": string(r.Kind)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replaced && def.Method == cn.MethodRelay {
		// A new parent: every live grant gets a child derived from it,
		// as UpdateSecrets pushes a changed secret (proposal §5.4).
		gs, err := s.liveGrants(ctx, "g.connector_id = $1", r.ID)
		if err != nil {
			return nil, err
		}
		for _, g := range gs {
			s.makeCredential(ctx, g)
		}
	}
	s.pushUser(ctx, userID)
	return s.Get(ctx, userID, newName)
}

// Disconnect ends every grant of the connector (revoking each minted
// handle) and removes it.
//
// When a token it minted cannot be revoked (the usual case is a parent the
// owner already deleted at the provider), it refuses with
// connector_tokens_live naming them, unless anyway is set: then it goes,
// and the owner deletes those tokens at the provider (critic cr-cn-api N2).
func (s *Service) Disconnect(ctx context.Context, userID uuid.UUID, name string, anyway bool) error {
	if err := s.gate(ctx, userID); err != nil {
		return err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return err
	}
	if err := s.endGrants(ctx, cn.EndDisconnected, "g.connector_id = $1", r.ID); err != nil {
		return err
	}
	// Revoke what the grants left (a handle an earlier end could not
	// revoke), then refuse while any stays live at the provider: the row
	// holds the parent, and without it nothing could ever revoke them
	// (critic cr-cn-api finding 8). The grants have ended either way.
	s.revokeHandles(ctx, r.ID, r.Kind, r.Sealed, "connector_id = $1", r.ID)
	var left []string
	rows, err := s.Pool.Query(ctx, "select name from connector_children where connector_id = $1 and revoked_at is null and expires_at > now() order by name", r.ID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			left = append(left, n)
		}
	}
	rows.Close()
	title := cn.Lookup(r.Kind).Title
	if len(left) > 0 && !anyway {
		msg := fmt.Sprintf("Its grants have ended, but %d %s it made at %s could not be revoked: %s. ", len(left), plural(len(left), "token", "tokens"), title, strings.Join(left, ", "))
		if r.Status == cn.StatusBroken {
			msg += "Replace its token and disconnect again, or disconnect anyway and delete those tokens in " + title + "."
		} else {
			msg += title + " did not answer. Disconnect again, or disconnect anyway and delete those tokens in " + title + "."
		}
		return &Error{Status: http.StatusConflict, Code: "connector_tokens_live", Message: msg, Detail: map[string]any{"tokens": left}}
	}
	var userTok *github.UserToken
	if r.Kind == cn.KindGitHub {
		userTok, _ = s.openGitHubUser(ctx, s.Pool, r.ID, false)
	}
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		// An open grant question for it closes as no_connector (repose-ask
		// exits 8): there is nothing left to grant (customer review rv-web
		// P3-3).
		if _, err := tx.Exec(ctx, `update questions set state = 'no_connector', answered_at = now(), deliver_next_at = now()
			where grant_connector_id = $1 and state = 'pending'`, r.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "delete from connectors where id = $1", r.ID); err != nil {
			return err
		}
		// The last GitHub connector gone leaves App mode for none, never
		// for the gh login: a broad login is never turned on by a side
		// effect (DECISIONS I-1872).
		if r.Kind == cn.KindGitHub {
			if _, err := tx.Exec(ctx, `update users set github_mode = 'none' where id = $1 and github_mode = 'app'
				and not exists (select 1 from connectors where user_id = $1 and kind = 'github')`, userID); err != nil {
				return err
			}
		}
		_, err := store.Audit(ctx, tx, "user:"+userID.String(), "connector_disconnect", r.ID.String(), map[string]any{"kind": string(r.Kind), "tokens_left": left})
		return err
	})
	if err != nil {
		return err
	}
	if userTok != nil && s.GitHub != nil {
		_ = s.GitHub.Revoke(context.WithoutCancel(ctx), userTok.Access)
	}
	s.log().Info("connector disconnected", "event", "connector_disconnect", "connector_id", r.ID.String(), "kind", string(r.Kind))
	s.pushUser(ctx, userID)
	return nil
}

// SetProjects narrows the connector to projects (empty: every project).
// A live grant on a project no longer listed ends, revoked.
func (s *Service) SetProjects(ctx context.Context, userID uuid.UUID, name string, projects []uuid.UUID) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		for _, p := range projects {
			var owner uuid.UUID
			if err := tx.QueryRow(ctx, "select user_id from projects where id = $1 and destroyed_at is null", p).Scan(&owner); err != nil || owner != userID {
				return refuse(http.StatusBadRequest, "invalid", "One of those projects is not yours.")
			}
		}
		if _, err := tx.Exec(ctx, "delete from connector_projects where connector_id = $1", r.ID); err != nil {
			return err
		}
		for _, p := range projects {
			if _, err := tx.Exec(ctx, "insert into connector_projects (connector_id, project_id) values ($1, $2) on conflict do nothing", r.ID, p); err != nil {
				return err
			}
		}
		// Standing grants of a project left off are kept, paused: they
		// apply again when it is ticked back (customer review rv-web
		// P2-1). Its open grant questions close as no_connector.
		if len(projects) > 0 {
			if _, err := tx.Exec(ctx, `update questions set state = 'no_connector', answered_at = now(), deliver_next_at = now()
				where grant_connector_id = $1 and state = 'pending' and not (project_id = any($2))`, r.ID, projects); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(projects) > 0 {
		if err := s.endGrants(ctx, cn.EndRevoked, "g.connector_id = $1 and not (g.project_id = any($2))", r.ID, projects); err != nil {
			return nil, err
		}
	}
	s.pushUser(ctx, userID)
	return s.Get(ctx, userID, name)
}

// Standing is one standing grant: issued at every start of the project.
type Standing struct {
	ProjectID    uuid.UUID `json:"project_id"`
	Scope        string    `json:"scope"`
	MaxDurationS int       `json:"max_duration_s"`
	// Paused: the project is off the connector's list, so the grant is
	// not given until it is ticked back (answers only).
	Paused bool `json:"paused,omitempty"`
}

// SetStanding replaces the connector's standing grants. Set only on the
// dashboard (proposal §9).
func (s *Service) SetStanding(ctx context.Context, userID uuid.UUID, name string, set []Standing) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	if r.Kind == cn.KindGitHub && len(set) > 0 {
		if err := s.githubModeOn(ctx, userID); err != nil {
			return nil, err
		}
	}
	def := cn.Lookup(r.Kind)
	err = db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		if _, err := tx.Exec(ctx, "delete from connector_standing where connector_id = $1", r.ID); err != nil {
			return err
		}
		for _, st := range set {
			if !def.ScopeUsable(st.Scope, r.Inputs) {
				return refuse(http.StatusBadRequest, "invalid", "This connector has no "+st.Scope+" scope set up.")
			}
			st.Scope = def.CanonicalScope(st.Scope)
			if st.MaxDurationS == 0 {
				st.MaxDurationS = 8 * 3600
			}
			if st.MaxDurationS < 60 || st.MaxDurationS > cn.MaxGrantSeconds {
				return refuse(http.StatusBadRequest, "invalid", "A standing grant lasts between a minute and 24 hours.")
			}
			// A project off the connector's list may keep a standing
			// grant, paused until it is ticked back; it must be the
			// account's.
			var owner uuid.UUID
			if err := tx.QueryRow(ctx, "select user_id from projects where id = $1 and destroyed_at is null", st.ProjectID).Scan(&owner); err != nil || owner != userID {
				return refuse(http.StatusBadRequest, "invalid", "That project is not yours.")
			}
			if _, err := tx.Exec(ctx, "insert into connector_standing (connector_id, project_id, scope, max_duration_s) values ($1, $2, $3, $4)", r.ID, st.ProjectID, st.Scope, st.MaxDurationS); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, userID, name)
}

// allowed reports whether project may use connector: the project is the
// account's and the connector has no project list or lists it.
func (s *Service) allowed(ctx context.Context, q store.Querier, connectorID, projectID, userID uuid.UUID) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `select exists (select 1 from projects p join connectors c on c.user_id = p.user_id
		where p.id = $2 and c.id = $1 and p.user_id = $3 and p.destroyed_at is null
		and (not exists (select 1 from connector_projects cp where cp.connector_id = c.id)
		     or exists (select 1 from connector_projects cp where cp.connector_id = c.id and cp.project_id = p.id)))`, connectorID, projectID, userID).Scan(&ok)
	return ok, err
}

// pushUser queues UpdateConnectors for every running machine of the
// account. A failure to queue is logged: the next start delivers the set.
func (s *Service) pushUser(ctx context.Context, userID uuid.UUID) {
	if s.Push == nil {
		return
	}
	rows, err := s.Pool.Query(ctx, "select id from projects where user_id = $1 and state = 'running' and guest_id is not null and destroyed_at is null", userID)
	if err != nil {
		s.log().Warn("connector push not queued", "event", "connector_push_failed", "user_id", userID.String(), "err", err.Error())
		return
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		s.push(ctx, id)
	}
}

func (s *Service) push(ctx context.Context, projectID uuid.UUID) uuid.UUID {
	if s.Push == nil {
		return uuid.Nil
	}
	id, err := s.Push(ctx, projectID)
	if err != nil {
		s.log().Warn("connector push not queued", "event", "connector_push_failed", "project_id", projectID.String(), "err", err.Error())
		return uuid.Nil
	}
	return id
}

// ReasonSetup is the status_reason of a connector that has never passed its
// check (a federated one saved before its trust exists): broken to a
// machine, never notified as broken (critic cr-cn-api finding 5).
const ReasonSetup = "setup"

// markBroken sets a connector broken and tells the owner once. A connector
// still in setup stays in setup and nobody is told.
func (s *Service) markBroken(ctx context.Context, id uuid.UUID, reason string) error {
	var userID uuid.UUID
	var kind string
	var notify bool
	err := s.Pool.QueryRow(ctx, `update connectors set status = 'broken', status_reason = $2,
		status_at = case when status <> 'broken' then now() else status_at end,
		notified_at = coalesce(notified_at, now()), checked_at = now()
		where id = $1 and status_reason is distinct from 'setup' returning user_id, kind, notified_at = now()`, id, reason).Scan(&userID, &kind, &notify)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	s.log().Info("connector broken", "event", "connector_broken", "connector_id", id.String(), "kind", kind, "reason", reason)
	if notify && s.Notify != nil {
		s.Notify(ctx, userID, id, kind)
	}
	s.pushUser(ctx, userID)
	return nil
}

// AuthFailed is the proxy's auth_failed event or a guest's
// connector_auth_failed: the provider refused the credential (DECISIONS
// I-1850). A connector with a sealed parent is checked first, through the
// proxy, and is marked broken only when the check fails too: a 401 on one
// path (a route the token's permissions do not open) is not a dead token
// (critic cr-cn-proxy P2-4). An inconclusive check (the proxy or the
// provider did not answer) marks nothing; the next refusal asks again.
func (s *Service) AuthFailed(ctx context.Context, connectorID uuid.UUID) error {
	return s.authFailed(ctx, connectorID, nil)
}

// authFailed is AuthFailed naming, when known, the grant whose child the
// provider refused: when the connector's check passes, that grant's
// minted child is dead on its own (deleted at the provider, or past its
// time), so it is revoked and minted again (slice D, critic cr-cn-proxy
// P3-B).
func (s *Service) authFailed(ctx context.Context, connectorID uuid.UUID, grantID *uuid.UUID) error {
	r, err := s.byID(ctx, s.Pool, connectorID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	def := cn.Lookup(r.Kind)
	// GitHub and Azure (no parent) are checked too, with fresh tokens:
	// a 401 from a machine may be an expired token or a path-level refusal
	// rather than a broken connector (critic cr-cn-more P1-2, DECISIONS I-2338).
	checkable := def != nil && (def.HasParent && len(r.Sealed) > 0 && s.Proxy != nil ||
		r.Kind == cn.KindGitHub && s.GitHub != nil ||
		r.Kind == cn.KindAzure && s.Entra != nil && s.Issuer != nil)
	if !checkable {
		return s.markBroken(ctx, connectorID, "auth_failed")
	}
	if (r.Kind == cn.KindGitHub || r.Kind == cn.KindAzure) && r.CheckedAt != nil && s.now().Sub(*r.CheckedAt) < authCheckEvery {
		// Checked a moment ago: one check per connector a minute, however many
		// machines report (critic cr-cn-more P2-A). A parent kind's check is
		// one proxy call and is not limited; the re-mint window bounds what it
		// may lead to.
		return nil
	}
	_, cerr := s.check(withCheckUser(ctx, r.UserID), r.ID, r.Kind, r.Inputs, r.Sealed)
	var ce *Error
	switch {
	case cerr == nil:
		s.log().Info("connector refusal not confirmed by its check", "event", "connector_auth_check", "connector_id", connectorID.String(), "kind", string(r.Kind), "outcome", "ok")
		if _, err := s.Pool.Exec(ctx, "update connectors set checked_at = $2 where id = $1", connectorID, s.now()); err != nil {
			return err
		}
		if grantID != nil && r.Kind == cn.KindAzure {
			s.refreshAzureGrant(ctx, *grantID)
		}
		if grantID != nil && def.Method == cn.MethodMint {
			// A narrow grant's refusal is its scope's own: a provider may
			// answer 401 for a product the token does not hold, and the
			// token is alive (DECISIONS I-1916).
			var scope string
			if s.Pool.QueryRow(ctx, "select scope from connector_grants where id = $1", *grantID).Scan(&scope) == nil && def.IsNarrow(scope) {
				s.log().Info("narrow grant refused outside its scope", "event", "connector_auth_check", "connector_id", connectorID.String(), "kind", string(r.Kind), "outcome", "narrow")
				return nil
			}
			if r.Kind == cn.KindGitHub && s.githubChildAlive(ctx, *grantID) {
				// GitHub took the grant's tokens a moment ago: the 401
				// was one repository's or one tool's (a private
				// repository outside the grant, a call the scope does not
				// open), and a new token would get the same answer
				// (DECISIONS I-1982).
				s.log().Info("github refusal is the request's own", "event", "connector_auth_check", "connector_id", connectorID.String(), "kind", string(r.Kind), "outcome", "path")
				return nil
			}
			s.remintGrant(ctx, *grantID)
		}
		return nil
	case errors.As(cerr, &ce) && ce.Code == cn.APIErrCheckFailed && ce.Detail["reason"] == cpc.CodeUpstreamAuth:
		return s.markBroken(ctx, connectorID, "auth_failed")
	default:
		s.log().Info("connector refusal check inconclusive", "event", "connector_auth_check", "connector_id", connectorID.String(), "kind", string(r.Kind), "outcome", "inconclusive")
		return nil
	}
}

// BrokenNotice is the owner's one notice that a connector broke, in the
// kind's own words: a federated one has no token to replace (critic
// cr-cn-api finding 5).
func BrokenNotice(kind cn.Kind, name string) string {
	def := cn.Lookup(kind)
	if def != nil && def.Method == cn.MethodFederate {
		return "The " + name + " connector stopped working: " + def.Title + " refused its roles. Check them at " + cn.SettingsURL + "."
	}
	return cn.Message(cn.ErrConnectorBroken, name, "")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
