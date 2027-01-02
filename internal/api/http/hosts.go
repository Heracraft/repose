package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/scheduler"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/api/webhooks"
	"github.com/heracraft/repose/internal/billing"
	"github.com/heracraft/repose/internal/db"
	"github.com/heracraft/repose/internal/obs"
)

// The hosts a user owns, of docs/interfaces/api.md "Hosts you own"
// (DECISIONS I-1366). Three routes: list them, add one (which mints the
// single-use join token the machine registers with), remove one. The
// hosts repose runs appear on none of them and are the operator's
// (`repose-admin hosts`).

// hostNameRe is the name a user may give their own host: the same shape
// as a webhook route's or an API token's name, so one rule covers every
// name a user types into the api.
var hostNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// SettingHostInstall is the one line a user runs on their own machine to
// install repose on it, with `%s` where the join token goes
// (`repose-admin hosts install-command`). A setting and not an
// environment variable for the reason `loki_url` is one (DECISIONS
// I-95): it names something outside this deployment -- the installer
// 19f ships -- and moving it must not be a redeploy of the api. Empty
// while nothing has been recorded, and then the api sends no command and
// the client shows the token and the docs page instead of a line it made
// up itself.
const SettingHostInstall = "host_install_command"

// hostJSON is one host as GET /hosts returns it. token is empty except
// on the POST answer, which is the only answer that carries it.
func hostJSON(h *store.Host, projects, running int, token string, expires any, install map[string]any) map[string]any {
	out := map[string]any{
		"id":                 h.ID.String(),
		"name":               h.Name,
		"state":              h.State,
		"mem_bytes":          h.MemBytes,
		"vcpus":              h.VCPUs,
		"cores":              h.Cores,
		"projects":           projects,
		"running_projects":   running,
		"has_remote_storage": h.SnapshotStoreID != nil,
		"created_at":         h.CreatedAt,
	}
	if h.Draining && h.State == "ready" {
		// `repose-admin hosts drain` sets the flag before the state
		// follows; a user reading "ready" about a host that is being
		// removed would be reading the wrong word.
		out["state"] = "draining"
	}
	if h.Provider != nil {
		out["provider"] = *h.Provider
	}
	// The architecture the host reported (`x86_64`, `aarch64`), kept in
	// hosts.arch since I-1448. Before it, this sliced hosts.nixos_system
	// on `-`, assuming a Nix system tuple; hostd actually stores
	// `readlink /run/current-system` there, so owned Macs emitted
	// `/nix/store/<hash>` (ENG-89). A non-path `x86_64-linux` value in
	// nixos_system stays accepted for one release; store paths are never
	// emitted.
	if arch := hostArch(h); arch != "" {
		out["arch"] = arch
	}
	if h.LastHeartbeatAt != nil {
		out["last_heartbeat_at"] = *h.LastHeartbeatAt
	}
	// The disk pool every machine on the host shares, and what of it is
	// free, as the host's last heartbeat said (DECISIONS I-1992): a
	// customer could not see the 100 GiB ceiling until a full pool hit
	// it (ENG-403). Left out before the host reports a size.
	if h.PoolBytes > 0 {
		out["disk_bytes"] = h.PoolBytes
		out["disk_free_bytes"] = min(max(h.PoolFreeBytes, 0), h.PoolBytes)
		if SnapshotAtRisk(h) {
			// Past the mark where LVM refuses a new thin volume: a
			// destroy there may keep no final snapshot (I-1994).
			out["snapshot_at_risk"] = true
		}
	}
	if h.RegisteredAt != nil {
		out["registered_at"] = *h.RegisteredAt
	}
	if len(h.LocalAddrs) > 0 {
		out["local_addrs"] = h.LocalAddrs
	}
	if token != "" {
		out["join_token"] = token
		out["join_token_expires_at"] = expires
		out["install"] = install
	} else if h.RegisteredAt == nil && h.State == "registering" && h.JoinTokenExpiresAt != nil {
		// A host that has not joined says until when it can (ENG-60):
		// past it, the install never finished and the clients say so,
		// where "waiting" alone lasted for ever.
		out["join_token_expires_at"] = *h.JoinTokenExpiresAt
	}
	return out
}

var hostArchRe = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// hostArch returns the host's CPU architecture ("x86_64", "aarch64") or
// "" when unknown. Prefers hosts.arch (I-1448); falls back to the first
// half of a Nix system tuple ("aarch64-linux") in nixos_system only when
// it is not a store path and matches a plain architecture token (ENG-89).
func hostArch(h *store.Host) string {
	if h.Arch != nil {
		if a := strings.TrimSpace(*h.Arch); hostArchRe.MatchString(a) {
			return a
		}
	}
	if h.NixosSystem != nil && !strings.HasPrefix(*h.NixosSystem, "/") {
		if arch, _, ok := strings.Cut(*h.NixosSystem, "-"); ok && hostArchRe.MatchString(arch) {
			return arch
		}
	}
	return ""
}

// hostCounts is the account's live projects on the host and those of
// them in a state that holds memory, which is what the list shows.
func (s *Server) hostCounts(r *http.Request, hostID uuid.UUID) (projects, running int, err error) {
	err = s.d.Pool.QueryRow(r.Context(), `select count(*),
		    count(*) filter (where state in ('creating','building','starting','running','stopping','restoring'))
		  from projects where host_id = $1 and destroyed_at is null`, hostID).Scan(&projects, &running)
	return projects, running, err
}

// hostSnapshots counts the live snapshots kept on the host's disk, which
// removing the host deletes (DECISIONS I-1542): the host rm question
// names the number. Snapshots stored in a BYO S3 bucket survive host removal
// (DECISIONS I-3048) and are excluded here.
func (s *Server) hostSnapshots(r *http.Request, hostID uuid.UUID) (n int, err error) {
	err = s.d.Pool.QueryRow(r.Context(), `select count(*) from snapshots s
		  where s.host_id = $1 and s.snapshot_store_id is null and s.gone_with_host is null and `+store.RestorableSnapshotWhere, hostID).Scan(&n)
	return n, err
}

// hostRoom adds what a host whose hostd shares it has room for
// (DECISIONS I-1654): `free_mem_bytes`, the memory its hostd last said
// was free, against which a machine starts at 1 GiB (I-1630); and on a
// Mac, an aarch64 host, which runs its guests nested, `running_limit`,
// the machines its cores run at once: two vCPUs each and two of the
// host's left over, never under one (I-1640). hostd does not report the
// bound, so it is computed here from the rule it applies, and left out
// where the api cannot tell (an x86 host, nested or not). A Mac without
// the appliance (design 2, its hostd names `restart`) runs each machine
// as a VM of its own and sizes each start to what the running machines
// leave, never refusing one for cores (I-1666, I-1680), so it has no
// count to give and `running_limit` is left out (I-1692).
func (s *Server) hostRoom(r *http.Request, h *store.Host, row map[string]any) error {
	var shares, own bool
	err := s.d.Pool.QueryRow(r.Context(), "select $2 = any(features), $3 = any(features) from hosts where id = $1", h.ID, scheduler.SharedFeature, RestartFeature).Scan(&shares, &own)
	if err != nil || !shares || h.State != "ready" {
		return err
	}
	row["free_mem_bytes"] = max(h.FreeMemBytes, 0)
	// A Mac logged in with its screen locked (I-1726): resting machines
	// keep their memory until the unlock, and the clients say so.
	var locked bool
	if err := s.d.Pool.QueryRow(r.Context(), "select session_locked from hosts where id = $1", h.ID).Scan(&locked); err == nil && locked {
		row["locked"] = true
	}
	if err := s.hostMemoryShort(r, h.ID, row); err != nil {
		return err
	}
	if hostArch(h) == "aarch64" && h.VCPUs > 0 && !own {
		row["running_limit"] = max((h.VCPUs-2)/nestedOwnedVCPUs, 1)
	}
	if own && h.MemBytes > 0 {
		// A Mac without the appliance starts a machine against what its
		// running machines were started with, not macOS's free memory
		// (I-1666's commit guard, I-1712): its memory less macOS's 4 GiB
		// less the VM size of each machine there that holds a VM (a
		// machine resting as a save holds none). review pass 2: the form
		// said "12.4 GB free" while 8 + 8 + 4 GB filled the 20 GB.
		var held int64
		if err := s.d.Pool.QueryRow(r.Context(), `select coalesce(sum((p.vm_size->>'mem_mib')::bigint), 0)::bigint << 20
			  from projects p
			  left join lateral (select resting, mem_rss from meter_samples m where m.project_id = p.id order by ts desc limit 1) l on true
			 where p.host_id = $1 and p.destroyed_at is null and p.state in ('running', 'starting') and p.vm_size is not null
			   and not (coalesce(l.resting, false) and coalesce(l.mem_rss, 0) = 0)`, h.ID).Scan(&held); err != nil {
			return err
		}
		row["room_bytes"] = max(h.MemBytes-macReserveBytes-held, 0)
	}
	return nil
}

// hostMemoryShort adds `memory_short` to a Mac that is swapping for want
// of memory (DECISIONS I-2698), with the machine that holds the most of it
// by its newest sample: what a user can stop to get the Mac back. One
// frozen since that sample holds nothing and is left out. When the Mac's
// other programs hold more than any machine, it says that instead:
// stopping a machine is then not the way out.
func (s *Server) hostMemoryShort(r *http.Request, hostID uuid.UUID, row map[string]any) error {
	var short bool
	var slug *string
	var held *int64
	var others int64
	err := s.d.Pool.QueryRow(r.Context(), `select h.memory_short, h.other_programs_bytes, m.slug, m.held from hosts h
		  left join lateral (select p.slug, least(l.mem_rss, (p.vm_size->>'mem_mib')::bigint << 20) held from projects p
		    join lateral (select mem_rss from meter_samples where project_id = p.id order by ts desc limit 1) l on true
		   where p.host_id = h.id and p.destroyed_at is null and p.state = 'running' and l.mem_rss > 0
		     and not (p.resting_since is not null and coalesce(p.resting_tier, '') = 'frozen' and p.resting_tier_at >= p.resting_since)
		   order by 2 desc, 1 limit 1) m on true
		 where h.id = $1`, hostID).Scan(&short, &others, &slug, &held)
	if err != nil || !short {
		return err
	}
	v := map[string]any{}
	switch {
	case held != nil && slug != nil && *held >= others:
		v["most_held_by"], v["most_held_bytes"] = *slug, *held
	case others > 0:
		v["other_programs_bytes"] = others
	}
	row["memory_short"] = v
	return nil
}

// macReserveBytes is what hostd on a Mac keeps for macOS (hostd's
// app.macReserveBytes, I-1666); the api does not import hostd.
const macReserveBytes = 4 << 30

func (s *Server) hostHasFeature(ctx context.Context, hostID uuid.UUID, feature string) (bool, error) {
	var ok bool
	err := s.d.Pool.QueryRow(ctx, "select $2 = any(features) from hosts where id = $1", hostID, feature).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

func (s *Server) listHosts(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	hosts, err := store.ListAccountHosts(r.Context(), s.d.Pool, u.ID)
	if err != nil {
		return err
	}
	out := make([]map[string]any, 0, len(hosts))
	for i := range hosts {
		projects, running, err := s.hostCounts(r, hosts[i].ID)
		if err != nil {
			return err
		}
		snaps, err := s.hostSnapshots(r, hosts[i].ID)
		if err != nil {
			return err
		}
		row := hostJSON(&hosts[i], projects, running, "", nil, nil)
		row["snapshots"] = snaps
		// A host that parks its machines before a restart says so, and
		// the dashboard offers its Restart (I-1690).
		if restarts, err := s.hostRestarts(r, hosts[i].ID); err != nil {
			return err
		} else if restarts {
			row["can_restart"] = true
			// Between a restart through repose and the machines' return
			// (I-1690 amendment).
			since, err := s.hostRestartingSince(r.Context(), hosts[i].ID)
			if err != nil {
				return err
			}
			if since != nil {
				row["restarting_since"] = since.UTC()
			}
		}
		if hasGPU, err := s.hostHasFeature(r.Context(), hosts[i].ID, scheduler.GPUFeature); err != nil {
			return err
		} else if hasGPU {
			row["gpu"] = true
		}
		if err := s.hostRoom(r, &hosts[i], row); err != nil {
			return err
		}
		if err := s.hostUpdateFields(r, hosts[i].ID, row); err != nil {
			return err
		}
		if f, err := s.hostFreeze(r, hosts[i].ID); err != nil {
			return err
		} else if f != nil {
			row["freeze"] = f
		}
		if v, err := s.hostVoice(r, hosts[i].ID); err != nil {
			return err
		} else if v != nil {
			row["voice"] = v
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// createHost is POST /hosts: it mints the single-use join token the
// machine trades for its identity, and the row that makes every
// placement of this account prefer it. The plan says how many hosts the
// account may have, and the count and the insert run in one transaction:
// two requests at once must not both see room for the last host.
func (s *Server) createHost(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	// `{name?, provider?}`: no body at all is how the dashboard's Add and
	// `repose host add` without a name ask for one. provider is what the
	// caller knows the machine is before it registers (`mac` from the CLI
	// that installs on that Mac, I-1700), so a create waiting for it can
	// say "your Mac"; registration writes what the host says it is.
	var body struct {
		Name     string `json:"name"`
		Provider string `json:"provider"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &body); err != nil {
			return err
		}
	}
	provider := "metal"
	switch body.Provider {
	case "", "metal":
	case "mac":
		provider = "mac"
	default:
		return withDetail(errf("invalid", "provider is mac or metal"), map[string]any{"reason": "provider"})
	}
	name := strings.TrimSpace(body.Name)
	if name != "" && !hostNameRe.MatchString(name) {
		return withDetail(errf("invalid", "a host name is lower-case letters, digits and dashes, at most 32 characters, like home-server"),
			map[string]any{"reason": "name"})
	}
	allowed, err := s.hostsAllowed(r, u)
	if err != nil {
		return err
	}
	if allowed <= 0 {
		return withDetail(errf("payment_required", "%s", billing.OwnHardwareRequiredMessage(s.billingURL())),
			map[string]any{"reason": "own_hardware_plan_required", "limit": 0})
	}
	token, hostID, reissued := "", uuid.Nil, false
	var hub *hostmgr.HubBootstrap
	err = db.InTx(r.Context(), s.d.Pool, func(tx db.Tx) error {
		// The name before the count: an account at its plan's limit
		// asking for the name it already uses is told about the name,
		// which is the mistake it made, and not about the limit. No plan
		// sold today has a limit the count reaches (I-1594), but the
		// check stays: Plan.Hosts is the one place a limit is written.
		reissue := false
		if name == "" {
			// The api names it rather than the caller inventing one, so
			// `repose host add` and the dashboard's button agree.
			var err error
			if name, err = nextHostName(r.Context(), tx, u.ID); err != nil {
				return err
			}
		} else if h, err := store.GetAccountHostByName(r.Context(), tx, u.ID, name); err == nil && h != nil {
			if h.State != "retired" && h.State != "lost" {
				return withDetail(errf("conflict", "you already have a host called %s", name),
					map[string]any{"reason": "name_taken"})
			}
			// A removed host's name is free again, and the row it kept
			// for the history is the row that takes it: the name is
			// unique per account whatever a host's state, so a new row
			// could not have it, and telling a user the name of the
			// machine they just removed is taken would be a refusal they
			// cannot act on.
			reissue = true
		} else if err != nil && !errors.Is(err, db.ErrNotFound) {
			return err
		}
		var have int
		if err := tx.QueryRow(r.Context(), "select count(*) from hosts where owner_account_id = $1 and state not in ('retired', 'lost')", u.ID).Scan(&have); err != nil {
			return err
		}
		if have >= allowed {
			// The trial's three hosts: a plan is the way past them, so
			// it is payment_required and names the hosts and the price
			// (I-1814). A plan's own finite figure keeps 409.
			if trial, err := s.inOwnTrial(r, tx, u); err != nil {
				return err
			} else if trial {
				hosts, err := billing.LiveOwnHosts(r.Context(), tx, u.ID)
				if err != nil {
					return err
				}
				names := make([]string, 0, len(hosts))
				for _, h := range hosts {
					names = append(names, h.Name)
				}
				return withDetail(errf("payment_required", "%s", billing.TrialHostLimitMessage(names, s.billingURL())),
					map[string]any{"reason": billing.ReasonHostLimit, "limit": allowed, "hosts": names})
			}
			return withDetail(errf("conflict", "your plan includes %s; remove one before you add another", plural(allowed, "host")),
				map[string]any{"reason": "host_limit", "limit": allowed})
		}
		// Hosts that have not joined yet are capped per account, whatever
		// the plan: each holds one of the thousand host addresses every
		// account shares until its token expires, so an account adding
		// them without limit could leave none for anyone (ENG-211). An
		// account that pays nothing may have one (ENG-215, I-1754). The
		// address lock is taken before the count, so two adds at once
		// from one account cannot both pass it.
		if _, err := tx.Exec(r.Context(), "select pg_advisory_xact_lock($1)", db.LockHostAddress); err != nil {
			return err
		}
		limit, err := waitingAllowed(r.Context(), tx, u)
		if err != nil {
			return err
		}
		rows, err := tx.Query(r.Context(), `select name from hosts where owner_account_id = $1 and state = 'registering'
			and registered_at is null and join_token_hash is not null and join_token_expires_at > now() order by created_at`, u.ID)
		if err != nil {
			return err
		}
		waiting, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		if len(waiting) >= limit {
			return withDetail(errf("conflict", "%s", waitingRefusal(waiting, limit)),
				map[string]any{"reason": "waiting_limit", "limit": limit, "hosts": waiting})
		}
		owner := u.ID
		reissued = reissue
		token, hostID, err = hostmgr.MintJoinTokenIn(r.Context(), tx,
			hostmgr.JoinTokenRequest{Name: name, Provider: provider, Owner: &owner, Reissue: reissue})
		if err != nil {
			return err
		}
		// A machine of the user's has no route to the api's VNet address,
		// so it gets its place on the hub now and reaches the api over
		// WireGuard from its first boot (DECISIONS I-1380).
		hub, err = hostmgr.PrepareHub(r.Context(), tx, hostID)
		if err != nil {
			return err
		}
		// Automatically attach the account's BYO S3 snapshot store (if
		// configured) so replacement hosts immediately inherit off-host
		// backups (DECISIONS I-3048).
		_, err = tx.Exec(r.Context(), `update hosts
			set snapshot_store_id = (select id from snapshot_stores where account_id = $2)
			where id = $1`, hostID, u.ID)
		return err
	})
	if errors.Is(err, hostmgr.ErrNoSlot) {
		// Every host address in the deployment is held. It is no fault
		// of this account's and nothing it can fix, so it is an answer
		// and not a 500 (ENG-215, I-1754); the error line is the
		// operator's signal to free or widen the pool.
		obs.Logger(r.Context(), s.d.Log).Error("host add refused: every host address is in use", "event", "host_add", "error_code", "host_address_exhausted")
		return withDetail(errf("unavailable", "Repose has no room for another host right now. Try again later"),
			map[string]any{"reason": "host_address_exhausted"})
	}
	if err != nil {
		return err
	}
	h, err := store.GetHost(r.Context(), s.d.Pool, hostID)
	if err != nil {
		return err
	}
	if _, err := store.Audit(r.Context(), s.d.Pool, "user:"+u.ID.String(), "host_add", h.Name, map[string]any{"host_id": h.ID.String(), "reissue": reissued}); err != nil {
		return err
	}
	// The token is never logged: it is a credential that takes over a
	// machine (CLAUDE.md "Never log what a tenant typed").
	obs.Logger(r.Context(), s.d.Log).Info("host added", "event", "host_add", "host_id", h.ID.String())
	install, err := s.hostInstall(r, token, hub)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, hostJSON(h, 0, 0, token, h.JoinTokenExpiresAt, install))
	return nil
}

// deleteHost is DELETE /hosts/{id}: drain and retire. Without `force=true`,
// an answering host still holding machines is refused (`host_has_projects`)
// rather than retired under them; with `force=true` (DECISIONS I-2773), or
// when the host has stopped answering (`unreachable` or `lost`, I-1420,
// I-2010), the host is retired and its machines are destroyed in the same
// transaction.
func (s *Server) deleteHost(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	h, err := s.accountHost(r, u)
	if err != nil {
		return err
	}
	if h.State == "retired" {
		// Already gone. A repeated remove is not an error: the client
		// that lost the first answer must be able to ask again.
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	force := r.URL.Query().Get("force") == "true" || r.URL.Query().Get("force") == "1"
	projects, err := store.ListProjectsOnHost(r.Context(), s.d.Pool, h.ID)
	if err != nil {
		return err
	}
	// A host that is answering keeps the refusal by default so callers that
	// did not ask to destroy live machines cannot lose them by accident.
	//
	// A host that is NOT answering (`unreachable` or `lost`, ENG-119,
	// I-1420, I-2010) or a caller passing `force=true` (I-2773) retires the
	// host and destroys its machines in the same transaction. Clearing
	// `cert_serial`, `prev_cert_serial` and `join_token_hash` guarantees the
	// retired host cannot reconnect under those credentials, and each
	// machine's destroy drains to no phases once the host is retired (I-924).
	if len(projects) > 0 && !force && h.State != "unreachable" && h.State != "lost" {
		slugs := make([]string, 0, len(projects))
		for _, p := range projects {
			slugs = append(slugs, p.Slug)
		}
		return withDetail(errf("conflict", "%s still holds %s (%s). Remove them first, or pass force=true to destroy them with the host.",
			h.Name, plural(len(slugs), "machine"), strings.Join(slugs, ", ")),
			map[string]any{"reason": "host_has_projects", "projects": slugs})
	}
	// The serials go with the state, so a machine that is still dialling
	// is refused whatever certificate it holds (I-432), and the join
	// token with them, so a token minted and never used cannot register
	// a retired host.
	// The snapshots kept on its disk go with it (I-1542): marked in the
	// same transaction as the retire, by name, so a host of the same
	// name added later never brings them back.
	if err := db.InTx(r.Context(), s.d.Pool, func(tx db.Tx) error {
		if _, err := tx.Exec(r.Context(), `update hosts set state = 'retired', draining = true,
		    cert_serial = null, prev_cert_serial = null, join_token_hash = null, running_guests = 0
		  where id = $1`, h.ID); err != nil {
			return err
		}
		if err := hostmgr.NotifyPeers(r.Context(), tx); err != nil {
			return err
		}
		// Wake api-grpc localedge immediately so a retired owned host disables
		// its LAN/VPN listener without waiting for the next heartbeat (I-3041).
		if _, err := tx.Exec(r.Context(), "select pg_notify('cert_revoked', $1)", u.ID.String()); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), `update snapshots set gone_with_host = $2
		  where host_id = $1 and snapshot_store_id is null and gone_with_host is null and deleted_at is null`, h.ID, h.Name); err != nil {
			return err
		}
		return s.destroyWithHost(r.Context(), tx, "user:"+u.ID.String(), projects)
	}); err != nil {
		return err
	}
	s.d.Engine.Kick()
	// What the host's absence wrote on the account's machines goes with
	// it (ENG-33, the customer review). A placement that found no host
	// of the account's own frees the project and leaves its sentence on
	// the row (ops/phases.go), so "your host host-1 has not registered
	// yet" outlived host-1: Settings → Hosts said the customer had no
	// hardware while five rows named it, and the only control offered
	// was a Start that could not succeed. The op keeps the history; the
	// row stops asserting something false, and the next start says
	// what is true now. Only the capacity class, which is the one a
	// host's absence causes, and `capacity:` is the api's own prefix
	// rather than anything a tenant typed.
	cleared, err := s.d.Pool.Exec(r.Context(), `update projects set last_error = null
		  where user_id = $1 and host_id is null and state = 'error'
		    and last_error like 'capacity:%' and destroyed_at is null`, u.ID)
	if err != nil {
		return err
	}
	auditMeta := map[string]any{"host_id": h.ID.String()}
	if force {
		auditMeta["force"] = true
	}
	if _, err := store.Audit(r.Context(), s.d.Pool, "user:"+u.ID.String(), "host_rm", h.Name, auditMeta); err != nil {
		return err
	}
	obs.Logger(r.Context(), s.d.Log).Info("host removed", "event", "host_rm",
		"host_id", h.ID.String(), "cleared", cleared.RowsAffected(), "machines", len(projects))
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// destroyWithHost enqueues the destroy `repose rm` makes for each machine
// of a host being retired, in the retire's transaction, so no machine
// outlives its host on the account (I-2010). One already being destroyed
// keeps its op; one with another op open gets the destroy queued behind
// it, which a retired host lets drain (I-924).
func (s *Server) destroyWithHost(ctx context.Context, tx db.Tx, actor string, projects []store.Project) error {
	for i := range projects {
		p := &projects[i]
		open, err := store.OpenOpsForProject(ctx, tx, p.ID)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(open, func(o store.Op) bool { return o.Kind == ops.KindDestroy }) {
			continue
		}
		if _, err := s.d.Engine.CancelRegistrationWait(ctx, tx, p.ID); err != nil {
			return err
		}
		pid := p.ID
		id, err := s.d.Engine.Enqueue(ctx, tx, ops.NewOp{Kind: ops.KindDestroy, ProjectID: &pid, Phases: ops.PlanDestroy(p)}, true)
		if err != nil {
			return err
		}
		// Who asked, as a `repose rm` records it, with the host's
		// removal as the way. Ids only.
		if _, err := store.Audit(ctx, tx, actor, "project_destroy", pid.String(), map[string]any{"state": p.State, "op_id": id.String(), "via": "host_rm"}); err != nil {
			return err
		}
		if err := webhooks.TombstoneProject(ctx, tx, pid); err != nil {
			return err
		}
		if err := store.SetProjectState(ctx, tx, pid, "destroying"); err != nil {
			return err
		}
	}
	return nil
}

// accountHost resolves the {id} of a host route against the caller's own
// hosts. A host that is not theirs is not found, so the route says
// nothing about another account's machines.
func (s *Server) accountHost(r *http.Request, u *store.User) (*store.Host, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return nil, errf("not_found", "no host %s", r.PathValue("id"))
	}
	h, err := store.GetHost(r.Context(), s.d.Pool, id)
	if err != nil || h.OwnerAccountID == nil || *h.OwnerAccountID != u.ID {
		return nil, errf("not_found", "no host %s", id)
	}
	return h, nil
}

// hostsAllowed is how many hosts of their own the account may have: the
// plan's figure for the Own hardware plan (I-1366), which lives in
// internal/billing and
// nowhere else. An api built without a gate allows one, as it lets every
// other compute gate through.
func (s *Server) hostsAllowed(r *http.Request, u *store.User) (int, error) {
	if s.d.Gate == nil {
		return 1, nil
	}
	return s.d.Gate.HostsAllowed(r.Context(), s.d.Pool, u)
}

// inOwnTrial is whether u has no live plan and its Own hardware trial is
// to come or running, which is what caps its hosts at
// billing.OwnTrialHosts (I-1814).
func (s *Server) inOwnTrial(r *http.Request, q store.Querier, u *store.User) (bool, error) {
	if s.d.Gate == nil {
		return false, nil
	}
	if u.BillingStatus == "exempt" || !s.d.Gate.Enforce {
		return false, nil
	}
	sub, err := billing.LiveSubscription(r.Context(), q, u.ID)
	if err != nil || (sub != nil && s.d.Gate.Enabled) {
		return false, err
	}
	if pass, err := billing.ActivePass(r.Context(), q, u.ID, s.d.Gate.Now()); err != nil || pass != nil {
		return false, err
	}
	return !billing.OwnTrialOf(u).Ended(s.d.Gate.Now()), nil
}

// waitingRefusal is the waiting_limit sentence, from the hosts waiting
// (oldest first) and the account's limit: how many wait, and how many
// must go before another may be added (ENG-215, I-1754). With a limit of
// one, removing is the way out, because the install step is shown once,
// at add; with ten, finishing one install is too.
func waitingRefusal(names []string, limit int) string {
	n := len(names)
	drop := n - limit + 1
	switch {
	case n == 1:
		return fmt.Sprintf("%s has not joined yet. Remove it before you add another", names[0])
	case drop >= n:
		return fmt.Sprintf("%s have not joined yet. Remove them before you add another", joinAnd(names))
	case drop == 1:
		return fmt.Sprintf("%d hosts have not joined yet. Finish installing one, or remove one, before you add another", n)
	}
	return fmt.Sprintf("%d hosts have not joined yet. Remove %d of them before you add another", n, drop)
}

// joinAnd is "a", "a and b", "a, b and c".
func joinAnd(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// waitingAllowed is how many hosts the account may have that have not
// joined yet: hostmgr.MaxWaitingHosts for a billing-exempt account and
// for one whose live plan has a price, and hostmgr.MaxWaitingHostsUnpaid
// for every other account, which pays nothing (ENG-215, I-1754). It is
// read from the subscription whatever the gate enforces: the cap guards
// the addresses every account shares, not money, so an api with billing
// enforcement off keeps it too.
func waitingAllowed(ctx context.Context, q store.Querier, u *store.User) (int, error) {
	if u.BillingStatus == "exempt" {
		return hostmgr.MaxWaitingHosts, nil
	}
	sub, err := billing.LiveSubscription(ctx, q, u.ID)
	if err != nil {
		return 0, err
	}
	if sub.Live() && sub.PlanOrSolo().PriceCents > 0 {
		return hostmgr.MaxWaitingHosts, nil
	}
	return hostmgr.MaxWaitingHostsUnpaid, nil
}

// hostInstall is the `install` object of the POST answer: the one line to
// run on the machine with its argument already in it, the argument on its
// own, and the page that explains it. The argument is the join bundle
// (hostmgr.JoinBundle): the token and, where the deployment has a hub,
// the WireGuard material the machine needs before it can reach the api
// at all (DECISIONS I-1380). `command` is empty while no installer line
// has been recorded, and a client then shows the argument and the page.
func (s *Server) hostInstall(r *http.Request, token string, hub *hostmgr.HubBootstrap) (map[string]any, error) {
	tmpl, err := store.Setting(r.Context(), s.d.Pool, SettingHostInstall)
	if err != nil {
		return nil, err
	}
	arg, err := hostmgr.EncodeJoinBundle(hostmgr.JoinBundle{Token: token, WG: hub})
	if err != nil {
		return nil, err
	}
	command := ""
	if strings.Contains(tmpl, "%s") {
		command = strings.Replace(tmpl, "%s", arg, 1)
	}
	return map[string]any{"command": command, "argument": arg, "url": s.docsURL("own-hardware")}, nil
}

// nextHostName names a host the caller did not name: `host-1`, then the
// first number that account has not used.
func nextHostName(ctx context.Context, tx db.Tx, owner uuid.UUID) (string, error) {
	for i := 1; ; i++ {
		name := fmt.Sprintf("host-%d", i)
		var n int
		if err := tx.QueryRow(ctx, "select count(*) from hosts where owner_account_id = $1 and name = $2", owner, name).Scan(&n); err != nil {
			return "", err
		}
		if n == 0 {
			return name, nil
		}
	}
}

// plural is "1 host" and "2 hosts".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// billingURL and docsURL are the two addresses a host refusal names.
// Deps.DashboardURL is the deployment's own origin; the default is the
// one billing.Config falls back to.
func (s *Server) billingURL() string { return s.dashboard() + "/billing" }

func (s *Server) docsURL(page string) string { return s.dashboard() + "/docs/" + page }

func (s *Server) dashboard() string {
	if s.d.DashboardURL != "" {
		return strings.TrimRight(s.d.DashboardURL, "/")
	}
	return billing.DefaultDashboardURL
}

// checkHostedAllowed refuses a project that asked for the hosted fleet
// when the account's plan sells no memory there (DECISIONS I-1366).
// `own` is never refused: an account with no host of its own
// goes to the fleet as every account always has.
func (s *Server) checkHostedAllowed(r *http.Request, u *store.User, placement string) error {
	if placement != store.PlacementHosted || s.d.Gate == nil {
		return nil
	}
	ok, err := s.d.Gate.FleetAllowed(r.Context(), s.d.Pool, u.ID)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return withDetail(errf("payment_required", "Your plan runs machines on your own host. Choose a plan at %s to run one on repose's servers.", s.billingURL()),
		map[string]any{"reason": billing.ReasonHostedPlanRequired})
}
