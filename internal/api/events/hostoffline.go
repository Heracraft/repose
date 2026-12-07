package events

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/db"
)

// HostOfflineKind is the owner's notice that a host of theirs stopped
// answering (DECISIONS I-2058): a user notice naming the hosts, and a
// quiet event of the same kind on each machine on them, so `repose events`
// and the machine's page show it on an account with no channel set up.
const HostOfflineKind = "host_offline"

// HostBackKind is the notice that such a host answers again. It goes out
// only for an outage whose host_offline went out, so the two pair.
const HostBackKind = "host_back"

// HostOfflineAfter is the heartbeat silence before host_offline. A Mac
// restart takes one to two minutes and a hostd self-update a few seconds,
// and neither is told (I-2058).
const HostOfflineAfter = 5 * time.Minute

// HostOfflineNoticeEvery is the least time between two host_offline
// notices of one host: a host that drops every few minutes is told once
// an hour, and its outages in between pair with no back notice.
const HostOfflineNoticeEvery = time.Hour

// HostRestartQuiet is how long after a host restart the user asked for
// (`repose host restart`, the dashboard's Restart) the host's silence is
// not told: the restart parks every machine first, which can take
// minutes on a Mac with large machines.
const HostRestartQuiet = 15 * time.Minute

// OfflineHost is one host of a host_offline or host_back notice.
type OfflineHost struct {
	Name string
	// Since is the host's last heartbeat before the outage.
	Since time.Time
	// Running is, offline, the machines that were running on it; back,
	// the machines running now. Machines is every machine on it.
	Running, Machines int
	// Restarted is a host back after a restart: its machines lost their
	// memory, and machines_restarted tells which run again (I-645).
	Restarted bool
}

type hostRow struct {
	id, owner uuid.UUID
	OfflineHost
}

// HostNotices sends host_offline for each owned host silent past
// HostOfflineAfter, and host_back for each such host that answers again.
// It runs after every hostmgr.Sweep on every replica; a host is told by
// one, since the update that marks it is the claim. The state is on the
// hosts row, so an api restart neither resends nor drops a notice.
// started is when this api started: silence the api could not hear, while
// every replica was down, does not count.
func (i *Ingest) HostNotices(ctx context.Context, started time.Time) error {
	if err := i.hostOffline(ctx, started); err != nil {
		return err
	}
	return i.hostBack(ctx)
}

func (i *Ingest) hostOffline(ctx context.Context, started time.Time) error {
	now := i.now()
	return db.InTx(ctx, i.pool, func(tx db.Tx) error {
		// Not told: a host repose runs (repose pages itself), a host being
		// removed (draining), one still registering or already retired
		// (Sweep marks only ready and draining hosts unreachable), and one
		// whose owner asked for a restart in the last HostRestartQuiet.
		rows, err := tx.Query(ctx, `update hosts h set offline_since = h.last_heartbeat_at, offline_notice_at = $1
			where h.owner_account_id is not null and h.state = 'unreachable' and not h.draining
			  and h.offline_since is null and h.last_heartbeat_at is not null
			  and greatest(h.last_heartbeat_at, $2::timestamptz) < $1::timestamptz - $3::interval
			  and (h.offline_notice_at is null or h.offline_notice_at < $1::timestamptz - $4::interval)
			  and not exists (select 1 from ops o where o.host_id = h.id and o.kind = $5 and o.state <> 'error'
			      and coalesce(o.finished_at, o.created_at) > $1::timestamptz - $6::interval)
			returning h.id, h.owner_account_id, h.name, h.last_heartbeat_at,
			  (select count(*) from projects p where p.host_id = h.id and p.destroyed_at is null and p.state = 'running'),
			  (select count(*) from projects p where p.host_id = h.id and p.destroyed_at is null)`,
			now, started, HostOfflineAfter.String(), HostOfflineNoticeEvery.String(), ops.KindHostRestart, HostRestartQuiet.String())
		if err != nil {
			return err
		}
		var hosts []hostRow
		for rows.Next() {
			var h hostRow
			if err := rows.Scan(&h.id, &h.owner, &h.Name, &h.Since, &h.Running, &h.Machines); err != nil {
				rows.Close()
				return err
			}
			hosts = append(hosts, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return i.hostNotice(ctx, tx, now, HostOfflineKind, hosts)
	})
}

func (i *Ingest) hostBack(ctx context.Context) error {
	now := i.now()
	return db.InTx(ctx, i.pool, func(tx db.Tx) error {
		// A host retired or lost while offline is cleared with no notice:
		// its owner removed it, or it is not coming back.
		rows, err := tx.Query(ctx, `update hosts h set offline_since = null
			from (select id, offline_since from hosts where offline_since is not null and state in ('ready','draining','retired','lost') for update) prev
			where h.id = prev.id
			returning h.id, h.owner_account_id, h.name, h.state, prev.offline_since,
			  (select count(*) from projects p where p.host_id = h.id and p.destroyed_at is null and p.state = 'running'),
			  (select count(*) from projects p where p.host_id = h.id and p.destroyed_at is null),
			  exists (select 1 from guest_resumes g where g.host_id = h.id and g.created_at >= prev.offline_since)`)
		if err != nil {
			return err
		}
		var hosts []hostRow
		for rows.Next() {
			var h hostRow
			var owner *uuid.UUID
			var state string
			if err := rows.Scan(&h.id, &owner, &h.Name, &state, &h.Since, &h.Running, &h.Machines, &h.Restarted); err != nil {
				rows.Close()
				return err
			}
			if owner == nil || state == "retired" || state == "lost" {
				i.log.Info("host offline cleared without a notice", "event", "host_back", "host_id", h.id.String(), "state", state)
				continue
			}
			h.owner = *owner
			hosts = append(hosts, h)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		return i.hostNotice(ctx, tx, now, HostBackKind, hosts)
	})
}

// hostNotice writes one notice per owner for the hosts of one sweep, and
// a quiet event of the same kind on each machine on those hosts.
func (i *Ingest) hostNotice(ctx context.Context, tx db.Tx, now time.Time, kind string, hosts []hostRow) error {
	byOwner := map[uuid.UUID][]OfflineHost{}
	var owners []uuid.UUID
	for _, h := range hosts {
		if _, ok := byOwner[h.owner]; !ok {
			owners = append(owners, h.owner)
		}
		byOwner[h.owner] = append(byOwner[h.owner], h.OfflineHost)
		machine := HostMachineSummary(kind, h.OfflineHost, now)
		prow, err := tx.Query(ctx, "select id from projects where host_id = $1 and destroyed_at is null", h.id)
		if err != nil {
			return err
		}
		var pids []uuid.UUID
		for prow.Next() {
			var id uuid.UUID
			if err := prow.Scan(&id); err != nil {
				prow.Close()
				return err
			}
			pids = append(pids, id)
		}
		prow.Close()
		if err := prow.Err(); err != nil {
			return err
		}
		for _, pid := range pids {
			if err := InsertProjectQuiet(ctx, tx, pid, now, kind, machine); err != nil {
				return err
			}
		}
		i.log.Warn("owned host notice", "event", kind, "host_id", h.id.String(),
			"offline_s", int64(now.Sub(h.Since).Seconds()), "running", h.Running, "machines", h.Machines, "restarted", h.Restarted)
	}
	for _, o := range owners {
		text := HostOfflineMessage(byOwner[o], now)
		if kind == HostBackKind {
			text = HostBackMessage(byOwner[o], now)
		}
		if _, err := InsertUserNotice(ctx, tx, o, now, kind, text); err != nil {
			return err
		}
		i.m.EventsTotal.WithLabelValues(kind).Inc()
	}
	return nil
}

// HostOfflineMessage is the host_offline text: each host, since when,
// and how many of its machines are not answering, then the one thing to
// check.
func HostOfflineMessage(hosts []OfflineHost, now time.Time) string {
	var b strings.Builder
	if len(hosts) == 1 {
		h := hosts[0]
		fmt.Fprintf(&b, "Your host %s went offline at %s.", h.Name, clock(h.Since, now))
		if h.Running > 0 {
			fmt.Fprintf(&b, " %s on it %s not answering.", machines(h.Running), pick(h.Running == 1, "is", "are"))
		}
		b.WriteString(" Check that it is on and connected to the network.")
		return b.String()
	}
	fmt.Fprintf(&b, "%d of your hosts went offline:", len(hosts))
	for _, h := range hosts {
		fmt.Fprintf(&b, "\n%s: offline since %s", h.Name, clock(h.Since, now))
		if h.Running > 0 {
			fmt.Fprintf(&b, ", %s not answering", machines(h.Running))
		}
		b.WriteString(".")
	}
	b.WriteString("\nCheck that they are on and connected to the network.")
	return b.String()
}

// HostBackMessage is the host_back text: each host, how long it was
// offline, and its machines now.
func HostBackMessage(hosts []OfflineHost, now time.Time) string {
	if len(hosts) == 1 {
		h := hosts[0]
		return fmt.Sprintf("Your host %s is back online after %s offline.%s", h.Name, offlineFor(now.Sub(h.Since)), backMachines(h, " "))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d of your hosts are back online:", len(hosts))
	for _, h := range hosts {
		fmt.Fprintf(&b, "\n%s: back after %s offline.%s", h.Name, offlineFor(now.Sub(h.Since)), backMachines(h, " "))
	}
	return b.String()
}

// HostMachineSummary is the quiet event on each machine of the host.
func HostMachineSummary(kind string, h OfflineHost, now time.Time) string {
	if kind == HostOfflineKind {
		return "your host " + h.Name + " went offline at " + clock(h.Since, now)
	}
	return "your host " + h.Name + " is back online after " + offlineFor(now.Sub(h.Since)) + " offline"
}

// backMachines is what a back notice says of a host's machines: nothing
// for a host with none; after a restart, that their memory is lost, since
// machines_restarted follows with each one (I-645); else how many run.
func backMachines(h OfflineHost, sep string) string {
	switch {
	case h.Machines == 0:
		return ""
	case h.Restarted:
		return sep + "It restarted, so its machines lost what they held in memory."
	case h.Machines == 1 && h.Running == 1:
		return sep + "Its machine is running."
	case h.Machines == 1:
		return sep + "Its machine is not running."
	}
	return fmt.Sprintf("%s%d of its %d machines are running.", sep, h.Running, h.Machines)
}

func machines(n int) string { return fmt.Sprintf("%d %s", n, pick(n == 1, "machine", "machines")) }

func pick(one bool, a, b string) string {
	if one {
		return a
	}
	return b
}

// clock is a time in UTC, with its date when it is not today's.
func clock(t, now time.Time) string {
	t, now = t.UTC(), now.UTC()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04") + " UTC"
	}
	return t.Format("Jan 2 15:04") + " UTC"
}

// offlineFor is a duration in the shortest true unit: "6m", "2h", "3d",
// as not_answering says it (answering.Duration).
func offlineFor(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", max(int(d/time.Minute), 1))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}
