package connectors

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
	"github.com/heracraft/repose/internal/db"
)

// State is GET /internal/connector-proxy/state: the revoked seal ids whose
// child has not expired, and every running guest's host. Read from
// Postgres at each call, so an api restart serves it at once (F9).
func (s *Service) State(ctx context.Context) (cpc.State, error) {
	st := cpc.State{At: s.now().UnixMilli(), RevokedSID: []string{}, Placements: []cpc.Placement{}, Hosts: []cpc.HostCert{}}
	rows, err := s.Pool.Query(ctx, "select sid from connector_seals where revoked_at is not null and expires_at > $1 order by sid", s.now())
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var sid uuid.UUID
		if err := rows.Scan(&sid); err != nil {
			rows.Close()
			return st, err
		}
		st.RevokedSID = append(st.RevokedSID, sid.String())
	}
	rows.Close()
	rows, err = s.Pool.Query(ctx, `select id, coalesce(cert_serial, ''), coalesce(prev_cert_serial, '') from hosts
		where state not in ('lost', 'retired') and cert_serial is not null order by id`)
	if err != nil {
		return st, err
	}
	for rows.Next() {
		var id uuid.UUID
		var cur, prev string
		if err := rows.Scan(&id, &cur, &prev); err != nil {
			rows.Close()
			return st, err
		}
		h := cpc.HostCert{HostID: id.String(), CertSerials: []string{cur}}
		if prev != "" && prev != cur {
			h.CertSerials = append(h.CertSerials, prev)
		}
		st.Hosts = append(st.Hosts, h)
	}
	rows.Close()
	rows, err = s.Pool.Query(ctx, `select p.guest_id, p.host_id from projects p join hosts h on h.id = p.host_id
		where p.state = 'running' and p.guest_id is not null and p.destroyed_at is null
		and h.state not in ('lost', 'retired') and h.cert_serial is not null order by p.guest_id`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var g, h uuid.UUID
		if err := rows.Scan(&g, &h); err != nil {
			return st, err
		}
		st.Placements = append(st.Placements, cpc.Placement{GuestID: g.String(), HostID: h.String()})
	}
	return st, rows.Err()
}

// Keys is GET /internal/connector-proxy/keys, newest first.
func (s *Service) Keys(ctx context.Context) (cpc.KeysResponse, error) {
	out := cpc.KeysResponse{Keys: []cpc.KeyRow{}}
	rows, err := s.Pool.Query(ctx, `select id, box_public, wrapped_seed, chain_mac, kv_key_version, created_at, active_at, retired_at from connector_proxy_keys order by created_at desc`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var k cpc.KeyRow
		var id uuid.UUID
		var created time.Time
		var active, retired *time.Time
		if err := rows.Scan(&id, &k.BoxPublic, &k.WrappedSeed, &k.ChainMAC, &k.KVKeyVersion, &created, &active, &retired); err != nil {
			return out, err
		}
		k.ID, k.CreatedAt = id.String(), created.Unix()
		if active != nil {
			k.ActiveAt = active.Unix()
		}
		if retired != nil {
			k.RetiredAt = retired.Unix()
		}
		out.Keys = append(out.Keys, k)
	}
	return out, rows.Err()
}

func unixOrNil(v int64) any {
	if v == 0 {
		return nil
	}
	return time.Unix(v, 0)
}

// PostKey is POST /internal/connector-proxy/keys: a new row stored as
// given; for an id that exists, only active_at and retired_at change, and
// a retired row loses its wrapped seed. The api cannot open any of it.
func (s *Service) PostKey(ctx context.Context, k cpc.KeyRow) error {
	id, err := uuid.Parse(k.ID)
	if err != nil || len(k.BoxPublic) != 32 || k.CreatedAt == 0 {
		return refuse(http.StatusBadRequest, "invalid", "A key row needs an id, a 32-byte public key and a creation time.")
	}
	return db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		var pub []byte
		err := tx.QueryRow(ctx, "select box_public from connector_proxy_keys where id = $1 for update", id).Scan(&pub)
		switch {
		case db.IsNoRows(err):
			if _, err := tx.Exec(ctx, `insert into connector_proxy_keys (id, box_public, wrapped_seed, chain_mac, kv_key_version, created_at, active_at, retired_at)
				values ($1, $2, $3, $4, $5, $6, $7, $8)`, id, k.BoxPublic, k.WrappedSeed, k.ChainMAC, k.KVKeyVersion, time.Unix(k.CreatedAt, 0), unixOrNil(k.ActiveAt), unixOrNil(k.RetiredAt)); err != nil {
				return err
			}
			_, err = store.Audit(ctx, tx, "connector-proxy", "connector_proxy_key_rotate", id.String(), map[string]any{"active": k.ActiveAt != 0})
			return err
		case err != nil:
			return err
		}
		if string(pub) != string(k.BoxPublic) {
			return refuse(http.StatusConflict, "conflict", "That key id holds another public key.")
		}
		_, err = tx.Exec(ctx, `update connector_proxy_keys set active_at = coalesce($2, active_at), retired_at = coalesce($3, retired_at),
			wrapped_seed = case when $3::timestamptz is not null then null else wrapped_seed end where id = $1`, id, unixOrNil(k.ActiveAt), unixOrNil(k.RetiredAt))
		return err
	})
}

// RewrapKey is POST /internal/connector-proxy/keys/rewrap: atomic
// compare-and-swap updating (wrapped_seed, kv_key_version) on an existing
// non-retired connector_proxy_keys row where id = $1 and kv_key_version = $2.
// Never alters box_public or chain_mac, preserving CONNECTOR_PROXY_ROOT_KEY.
func (s *Service) RewrapKey(ctx context.Context, req cpc.RewrapKeyRequest) error {
	id, err := uuid.Parse(req.ID)
	if err != nil || len(req.WrappedSeed) == 0 || req.KVKeyVersion == "" {
		return refuse(http.StatusBadRequest, "invalid", "A key rewrap needs an id, wrapped_seed, and kv_key_version.")
	}
	return db.InTx(ctx, s.Pool, func(tx db.Tx) error {
		var curVer string
		var retiredAt *time.Time
		var wrappedSeed []byte
		err := tx.QueryRow(ctx, `select kv_key_version, retired_at, wrapped_seed
			from connector_proxy_keys where id = $1 for update`, id).Scan(&curVer, &retiredAt, &wrappedSeed)
		if db.IsNoRows(err) {
			return refuse(http.StatusNotFound, "not_found", "Key row not found.")
		}
		if err != nil {
			return err
		}
		if retiredAt != nil || len(wrappedSeed) == 0 {
			return refuse(http.StatusConflict, "conflict", "That key row is retired and holds no seed.")
		}
		if curVer != req.ExpectedKVKeyVersion {
			return refuse(http.StatusConflict, "conflict", "That key row's wrapping key version changed.")
		}
		tag, err := tx.Exec(ctx, `update connector_proxy_keys
			set wrapped_seed = $2, kv_key_version = $3
			where id = $1 and kv_key_version = $4 and retired_at is null`,
			id, req.WrappedSeed, req.KVKeyVersion, req.ExpectedKVKeyVersion)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return refuse(http.StatusConflict, "conflict", "That key row changed concurrently.")
		}
		_, err = store.Audit(ctx, tx, "connector-proxy", "connector_proxy_key_rewrap", id.String(), map[string]any{
			"from_version": req.ExpectedKVKeyVersion,
			"to_version":   req.KVKeyVersion,
		})
		return err
	})
}

// Events is POST /internal/connector-proxy/events: one event or a batch.
func (s *Service) Events(ctx context.Context, req cpc.EventsRequest) error {
	evs := req.Events
	if req.Kind != "" {
		evs = append([]cpc.Event{req.Event}, evs...)
	}
	if len(evs) > 10000 {
		return refuse(http.StatusBadRequest, "invalid", "Too many events.")
	}
	for _, ev := range evs {
		if err := s.Event(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

// Event is one event of POST /internal/connector-proxy/events.
func (s *Service) Event(ctx context.Context, ev cpc.Event) error {
	if ev.Kind == cpc.EventEgress {
		pid, err := uuid.Parse(ev.ProjectID)
		if err != nil || ev.BytesIn < 0 || ev.BytesOut < 0 || ev.At == 0 {
			return refuse(http.StatusBadRequest, "invalid", "An egress event needs a project, its bytes and a time.")
		}
		minute := time.Unix(ev.At, 0).UTC().Truncate(time.Minute)
		// A project destroyed since is dropped, not refused: the batch
		// carries other projects' minutes.
		_, err = s.Pool.Exec(ctx, `insert into connector_egress (project_id, minute, bytes_in, bytes_out)
			select $1, $2, $3, $4 where exists (select 1 from projects where id = $1)
			on conflict (project_id, minute) do update set bytes_in = connector_egress.bytes_in + excluded.bytes_in, bytes_out = connector_egress.bytes_out + excluded.bytes_out`,
			pid, minute, ev.BytesIn, ev.BytesOut)
		return err
	}
	if ev.Kind != cpc.EventAuthFailed {
		return refuse(http.StatusBadRequest, "invalid", "Unknown event.")
	}
	id, err := uuid.Parse(ev.ConnectorID)
	if err != nil {
		return refuse(http.StatusBadRequest, "invalid", "Unknown connector.")
	}
	// The child that failed, by its seal id: its grant is re-minted when
	// the parent still works (critic cr-cn-proxy P3-B).
	var grantID *uuid.UUID
	if sid, err := uuid.Parse(ev.SID); err == nil {
		var g uuid.UUID
		if s.Pool.QueryRow(ctx, "select s.grant_id from connector_seals s join connector_grants g on g.id = s.grant_id where s.sid = $1 and g.connector_id = $2", sid, id).Scan(&g) == nil {
			grantID = &g
		}
	}
	return s.authFailed(ctx, id, grantID)
}
