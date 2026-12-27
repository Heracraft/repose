package resting

// Why a machine past the freeze line stays paused (ENG-402, DECISIONS
// I-2022). Two of the owner's machines rested paused for eleven hours,
// holding their memory, and nothing said why: hostd's reasons were a log
// line, a counter, or nothing. hostd now puts the reason in each sample
// (GuestSample.freeze_held, meter_samples.freeze_held); the api shows it
// as resting.not_frozen and, once per rest, as a not_frozen event, so
// the user and the operator read the same word.

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/events"
	"github.com/heracraft/repose/internal/db"
)

// HeldKind is the event a rest held paused past the freeze line raises,
// once per rest. It notifies nobody: the machine is safe, it only holds
// its memory.
const HeldKind = "not_frozen"

// HeldSummary is the event's text for a machine, its host's name and
// hostd's word.
func HeldSummary(slug, host, why string) string {
	switch why {
	case "webhook":
		return fmt.Sprintf("repose keeps %s paused, not frozen, because it has a webhook URL.", slug)
	case "no_key":
		return fmt.Sprintf("repose keeps %s paused, not frozen: your host has no key to encrypt its memory with.", slug)
	case "no_tpm":
		return fmt.Sprintf("repose keeps %[1]s paused, not frozen: %[2]s has no TPM chip, so anyone with its disk could read what the machine had in memory, secrets included. `repose host set %[2]s --freeze on` freezes it anyway.", slug, host)
	case "no_tools":
		return fmt.Sprintf("repose keeps %s paused, not frozen: %s lacks a package it needs. Run repose's installer on it again.", slug, host)
	case "off":
		return fmt.Sprintf("repose keeps %s paused, not frozen: you turned freezing off on %s.", slug, host)
	case "too_large":
		return fmt.Sprintf("repose keeps %s paused, not frozen: its memory takes over a minute to save on this host.", slug)
	case "no_room":
		return fmt.Sprintf("repose keeps %s paused, not frozen: its host's disk has no room for the save.", slug)
	default:
		return fmt.Sprintf("repose could not freeze %s and keeps it paused. repose tries again every 10 minutes.", slug)
	}
}

// heldForGood are the reasons that hold every rest of a machine until
// its setup changes: a webhook URL, a host with no key. Each is said once
// per machine until the reason changes, not at every rest (several a day
// on an idle machine, the day-2 review of I-2022); the others, which a
// wake or a retry can clear, once per rest.
var heldForGood = map[string]bool{"webhook": true, "no_key": true, "no_tpm": true, "no_tools": true, "off": true}

// HeldWarner raises HeldKind for a machine whose newest sample of its
// rest says why it is not frozen: once per rest, and for heldForGood
// reasons only when the machine's newest HeldKind event said otherwise.
type HeldWarner struct {
	Pool   *db.Pool
	Events *events.Ingest
}

// Run checks every resting machine once and returns how many it raised.
// The caller holds the lock that keeps it to one replica.
func (w *HeldWarner) Run(ctx context.Context, now time.Time) (int, error) {
	rows, err := w.Pool.Query(ctx, `select p.id, p.slug, h.name, s.freeze_held,
		  coalesce((select e.summary from events e where e.project_id = p.id and e.kind = $1 order by e.ts desc limit 1), '')
		from projects p
		join hosts h on h.id = p.host_id
		join lateral (select ts, resting, freeze_held from meter_samples m where m.project_id = p.id order by m.ts desc limit 1) s on true
		where p.state = 'running' and p.resting_since is not null
		  and s.resting and s.freeze_held is not null and s.ts >= p.resting_since
		  and not exists (select 1 from events e where e.project_id = p.id and e.kind = $1 and e.ts >= p.resting_since)`, HeldKind)
	if err != nil {
		return 0, err
	}
	type cand struct {
		id              uuid.UUID
		slug, host, why, last string
	}
	var cs []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.slug, &c.host, &c.why, &c.last); err != nil {
			rows.Close()
			return 0, err
		}
		cs = append(cs, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, c := range cs {
		if heldForGood[c.why] && c.last == HeldSummary(c.slug, c.host, c.why) {
			continue // said already, and nothing the user can change by waiting
		}
		if _, _, err := w.Events.Insert(ctx, events.Incoming{ProjectID: c.id, TS: now, Kind: HeldKind, Summary: HeldSummary(c.slug, c.host, c.why), Source: "api"}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
