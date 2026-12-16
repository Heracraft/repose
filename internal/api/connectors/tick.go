package connectors

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	cn "github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Tick runs once a minute in the grpc process: grants past their end
// expire, pending credentials are tried again, a sealed child within 2 h
// of its exp is derived again, and a machine with a live federated grant
// whose token is near 30 minutes old gets a fresh one. Each step touches
// only what is due; a push carries the stored children as they are.
func (s *Service) Tick(ctx context.Context) error {
	now := s.now()
	// Standing grants of running machines are renewed before they end,
	// first, so the expiry below never leaves a gap (rv-cli P1-1).
	if err := s.renewStanding(ctx); err != nil {
		return err
	}
	if err := s.endGrants(ctx, cn.EndExpired, "g.expires_at <= $1", now); err != nil {
		return err
	}
	push := map[uuid.UUID]bool{}
	pend, err := s.liveGrants(ctx, "g.pending_reason is not null and (g.next_try_at is null or g.next_try_at <= $1)", now)
	if err != nil {
		return err
	}
	for _, g := range pend {
		s.makeCredential(ctx, g)
		if g.Pending == nil {
			push[g.ProjectID] = true
		}
	}
	// AWS, Azure, and GitHub children are made again with their credential
	// (makeAWSCredential, makeAzureCredential, tickDirect), never derived from
	// the old child.
	due, err := s.liveGrants(ctx, "c.kind not in ('aws', 'azure', 'github') and g.sealed_child is not null and g.sealed_child_exp <= $1 and g.expires_at > g.sealed_child_exp", now.Add(cn.RederiveBeforeSeconds*time.Second))
	if err != nil {
		return err
	}
	for _, g := range due {
		s.rederive(ctx, g)
		if g.Pending == nil {
			push[g.ProjectID] = true
		}
	}
	awsDue, err := s.liveGrants(ctx, "c.kind = 'aws' and g.pending_reason is null and g.sealed_child is not null and g.sealed_child_exp <= $1 and g.expires_at > g.sealed_child_exp", now.Add(awsRefreshBefore))
	if err != nil {
		return err
	}
	for _, g := range awsDue {
		s.makeAWSCredential(ctx, g)
		if g.Pending == nil {
			push[g.ProjectID] = true
		}
	}
	// Azure: refresh expiring sealed children AND migrate pre-upgrade live
	// grants (sealed_child is null, pending_reason is null) once their
	// machine's base supports Azure relay (DECISIONS I-2338).
	azureDue, err := s.liveGrants(ctx, "c.kind = 'azure' and g.pending_reason is null and (g.sealed_child is null or (g.sealed_child_exp <= $1 and g.expires_at > g.sealed_child_exp))", now.Add(azureRefreshBefore))
	if err != nil {
		return err
	}
	for _, g := range azureDue {
		if !s.projectAzureRelays(ctx, g.ProjectID) {
			continue
		}
		s.makeAzureCredential(ctx, g)
		if g.Pending == nil {
			push[g.ProjectID] = true
		}
	}
	s.tickDirect(ctx, push)
	rows, err := s.Pool.Query(ctx, `select distinct g.project_id from connector_grants g join connectors c on c.id = g.connector_id join projects p on p.id = g.project_id
		where g.ended_at is null and c.kind = any($1) and g.sealed_child is null and p.state = 'running' and p.resting_since is null
		and (g.token_pushed_at is null or g.token_pushed_at <= $2)`, federatedKinds(), now.Add(-tokenStale))
	if err != nil {
		return err
	}
	for rows.Next() {
		var id uuid.UUID
		if rows.Scan(&id) == nil {
			push[id] = true
		}
	}
	rows.Close()
	for p := range push {
		s.push(ctx, p)
	}
	return nil
}

func federatedKinds() []string {
	var out []string
	for _, k := range cn.Built() {
		d := cn.Lookup(k)
		if d.Method == cn.MethodFederate && (!d.Relayed || k == cn.KindAzure) {
			out = append(out, string(k))
		}
	}
	return out
}

// rederive makes a new child for a live grant before its exp: from the
// parent for a static token, around the same minted token otherwise.
func (s *Service) rederive(ctx context.Context, g *grant) {
	if s.Proxy == nil {
		return
	}
	def := cn.Lookup(g.Kind)
	req := cpc.DeriveRequest{Binding: s.binding(g), Exp: s.childExp(g)}
	if def.Method == cn.MethodRelay {
		req.Parent = g.Parent
	} else {
		req.Child = g.SealedChild
	}
	res, err := s.Proxy.Derive(ctx, req)
	if err != nil {
		s.log().Warn("connector child not derived again", "event", "connector_rederive", "grant_id", g.ID.String(), "err", err.Error())
		return
	}
	s.storeChild(ctx, g, res.Child, res.SID, res.Exp)
	s.log().Info("connector child derived again", "event", "connector_rederive", "grant_id", g.ID.String(), "connector_id", g.ConnectorID.String())
}

// Sweep runs daily: it revokes every handle of an ended grant the
// provider did not revoke before, and lists each minting connector's
// repose-* children at the provider to revoke any with no live row (a
// crash between the mint and its row, proposal §5.4). It also drops what
// the retention table keeps no longer: relayed bytes per minute after 90
// days, as metering samples (privacy.md, OBSERVABILITY.md), and a seal id
// a week after its child expired, when the proxy refuses the child on its
// exp whatever the list says (DECISIONS I-1982).
func (s *Service) Sweep(ctx context.Context) error {
	if err := s.reap(ctx); err != nil {
		return err
	}
	if s.Proxy == nil {
		return nil
	}
	rows, err := s.Pool.Query(ctx, "select id, kind, sealed from connectors where sealed is not null and kind = any($1)", mintKinds())
	if err != nil {
		return err
	}
	type c struct {
		id     uuid.UUID
		kind   cn.Kind
		parent []byte
	}
	var cs []c
	for rows.Next() {
		var x c
		var k string
		if rows.Scan(&x.id, &k, &x.parent) == nil {
			x.kind = cn.Kind(k)
			cs = append(cs, x)
		}
	}
	rows.Close()
	for _, x := range cs {
		s.revokeHandles(ctx, x.id, x.kind, x.parent, "connector_id = $1 and grant_id in (select id from connector_grants where ended_at is not null)", x.id)
		// Only this connector's children: another connector may mint on
		// the same service accounts (critic cr-cn-api finding 3).
		res, err := s.Proxy.Sweep(ctx, cpc.SweepRequest{Parent: x.parent, Kind: string(x.kind), Prefix: cn.MintPrefixFor(x.id.String())})
		if err != nil {
			s.log().Warn("connector sweep failed", "event", "connector_sweep", "connector_id", x.id.String(), "err", err.Error())
			continue
		}
		var orphans []string
		for _, ch := range res.Children {
			if s.mintInFlight(ctx, x.id, ch.Name) {
				continue
			}
			var live bool
			if err := s.Pool.QueryRow(ctx, `select exists (select 1 from connector_children cc join connector_grants g on g.id = cc.grant_id
				where cc.connector_id = $1 and cc.handle = $2 and cc.revoked_at is null and g.ended_at is null)`, x.id, ch.Handle).Scan(&live); err != nil {
				return err
			}
			if !live {
				orphans = append(orphans, ch.Handle)
			}
		}
		if len(orphans) > 0 {
			rr, err := s.Proxy.Revoke(ctx, cpc.RevokeRequest{Parent: x.parent, Kind: string(x.kind), Handles: orphans})
			if err != nil {
				s.log().Warn("connector orphans not revoked", "event", "connector_sweep", "connector_id", x.id.String(), "count", len(orphans), "err", err.Error())
				continue
			}
			for _, h := range rr.Revoked {
				_, _ = s.Pool.Exec(ctx, "update connector_children set revoked_at = now() where connector_id = $1 and handle = $2 and revoked_at is null", x.id, h)
			}
			s.log().Info("connector orphans revoked", "event", "connector_sweep", "connector_id", x.id.String(), "count", len(rr.Revoked))
		}
	}
	return nil
}

func mintKinds() []string {
	var out []string
	for _, k := range cn.Built() {
		if cn.Lookup(k).Method == cn.MethodMint {
			out = append(out, string(k))
		}
	}
	return out
}

// mintFresh is how long a grant's latest mint is left alone by the sweep:
// the row is written right after the provider answers, and a sweep in that
// gap would revoke a token about to be recorded.
const mintFresh = 10 * time.Minute

// mintInFlight reports whether name is the latest mint of a live grant
// that started within mintFresh: possibly made and not yet recorded.
func (s *Service) mintInFlight(ctx context.Context, connectorID uuid.UUID, name string) bool {
	grantID, n, ok := cn.ParseMintName(connectorID.String(), name)
	if !ok {
		return false
	}
	gid, err := uuid.Parse(grantID)
	if err != nil {
		return false
	}
	var fresh bool
	err = s.Pool.QueryRow(ctx, `select exists (select 1 from connector_grants where id = $1 and connector_id = $2 and ended_at is null
		and mint_count = $3 and minted_at > now() - $4::interval)`, gid, connectorID, n, fmt.Sprintf("%d seconds", int(mintFresh.Seconds()))).Scan(&fresh)
	return err == nil && fresh
}

// renewStanding keeps every standing grant live on a running machine (App
// mode's automatic GitHub grant is the start's alone, DECISIONS I-1910): one within
// standingRenewBefore of its end, or gone, is issued again. A resting
// machine counts as running: its memory is there and its next wake should
// find the grant.
func (s *Service) renewStanding(ctx context.Context) error {
	rows, err := s.Pool.Query(ctx, `select p.id, p.user_id, p.guest_id from projects p join users u on u.id = p.user_id
		where p.state = 'running' and p.guest_id is not null and p.destroyed_at is null and (u.connectors_enabled or not $1)
		and exists (select 1 from connector_standing st where st.project_id = p.id)`, s.Gate.Load())
	if err != nil {
		return err
	}
	type proj struct{ id, user, guest uuid.UUID }
	var ps []proj
	for rows.Next() {
		var p proj
		if rows.Scan(&p.id, &p.user, &p.guest) == nil {
			ps = append(ps, p)
		}
	}
	rows.Close()
	for _, p := range ps {
		if err := s.issueStanding(ctx, p.user, p.id, p.guest, standingRenewBefore); err != nil {
			return err
		}
	}
	return nil
}

// EgressRetention and SealRetention are how long Sweep keeps a
// connector_egress minute and an expired connector_seals row.
const (
	EgressRetention = 90 * 24 * time.Hour
	SealRetention   = 7 * 24 * time.Hour
)

func (s *Service) reap(ctx context.Context) error {
	now := s.now()
	eg, err := s.Pool.Exec(ctx, "delete from connector_egress where minute < $1", now.Add(-EgressRetention))
	if err != nil {
		return err
	}
	se, err := s.Pool.Exec(ctx, "delete from connector_seals where expires_at < $1", now.Add(-SealRetention))
	if err != nil {
		return err
	}
	st, err := s.Pool.Exec(ctx, "delete from connector_setup_tokens where expires_at < $1 or used_at is not null", now)
	if err != nil {
		return err
	}
	if eg.RowsAffected()+se.RowsAffected()+st.RowsAffected() > 0 {
		s.log().Info("connector rows past retention dropped", "event", "connector_reap", "egress_rows", eg.RowsAffected(), "seal_rows", se.RowsAffected(), "setup_token_rows", st.RowsAffected())
	}
	return nil
}
