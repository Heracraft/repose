package httpapi

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
)

// sinceParam is since= read leniently: a value that is not RFC 3339 is
// no limit. Only the gateway's /internal/revoked reads it this way.
func sinceParam(r *http.Request) time.Time {
	t, _ := sinceQuery(r)
	return t
}

// sinceQuery is since= on events and logs: RFC 3339 (fractional seconds
// allowed), or absent for no limit. Any other value is 400 invalid; it
// used to be read as no limit, so `--since 7d` from an older CLI got
// every line back and exit 0 (DECISIONS I-609).
func sinceQuery(r *http.Request) (time.Time, error) {
	v := r.URL.Query().Get("since")
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, errf("invalid", "since must be an RFC 3339 time, such as 2026-10-01T00:00:00Z")
	}
	return t, nil
}

// eventKindRe is one kind in kind= on events (I-662).
var eventKindRe = regexp.MustCompile(`^[a-z_.]{1,64}$`)

// eventCountHeader carries how many of the project's events match kind=,
// whatever since, before, after and limit say (I-662).
const eventCountHeader = "Repose-Event-Count"

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request) error {
	p, err := s.userProjectAny(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	// limit and before page back through the list (I-414), after pages
	// forward (I-662); with none of them, the newest 50 as before.
	limit := 50
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			return errf("invalid", "limit must be 1 to 200")
		}
		limit = n
	}
	since, err := sinceQuery(r)
	if err != nil {
		return err
	}
	var kinds []string
	if v := q.Get("kind"); v != "" {
		for _, k := range strings.Split(v, ",") {
			if !eventKindRe.MatchString(k) {
				return errf("invalid", "kind must be event kinds separated by commas, such as error,needs_input")
			}
			kinds = append(kinds, k)
		}
	}
	bv, av := q.Get("before"), q.Get("after")
	if bv != "" && av != "" {
		return errf("invalid", "before and after cannot be used together")
	}
	var evs []store.Event
	switch {
	case bv != "":
		before, perr := uuid.Parse(bv)
		if perr != nil {
			return errf("invalid", "before must be an event id")
		}
		evs, err = store.ListEventsBefore(r.Context(), s.d.Pool, p.ID, before, limit, kinds...)
	case av != "":
		after, perr := uuid.Parse(av)
		if perr != nil {
			return errf("invalid", "after must be an event id")
		}
		evs, err = store.ListEventsAfter(r.Context(), s.d.Pool, p.ID, after, limit, kinds...)
	default:
		evs, err = store.ListEvents(r.Context(), s.d.Pool, p.ID, since, limit, kinds...)
	}
	if err != nil {
		return err
	}
	total, err := store.CountEvents(r.Context(), s.d.Pool, p.ID, kinds...)
	if err != nil {
		return err
	}
	out := make([]map[string]any, 0, len(evs))
	for _, e := range evs {
		ev := map[string]any{"id": e.ID, "ts": e.TS, "kind": e.Kind, "agent": e.Agent, "window": e.TmuxWindow, "summary": e.Summary, "source": e.Source, "delivered": e.Delivered}
		if l := store.EventLink(e.LinkURL, e.LinkLabel); l != nil {
			ev["link"] = l
		}
		if e.AgentID != nil {
			// An agent with no terminal's id (I-1784).
			ev["agent_id"] = *e.AgentID
		}
		out = append(out, ev)
	}
	w.Header().Set(eventCountHeader, strconv.Itoa(total))
	writeJSON(w, http.StatusOK, out)
	return nil
}

// projectLogs serves JSON lines: build (the newest build's log), ops (one
// line per operation), console (the console hostd captured from boots
// that never reached Ready, which it attaches to the op's result (I-592);
// the full console goes to Loki, docs/ops/OBSERVABILITY.md).
func (s *Server) projectLogs(w http.ResponseWriter, r *http.Request) error {
	p, err := s.userProjectAny(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	kind := r.URL.Query().Get("kind")
	if kind == "" {
		kind = "console"
	}
	since, err := sinceQuery(r)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w)
	switch kind {
	case "build":
		var opID *store.Op
		opsList, err := store.ListProjectOps(ctx, s.d.Pool, p.ID, 50)
		if err != nil {
			return err
		}
		for i := range opsList {
			if opsList[i].Kind == "build" || opsList[i].Kind == "create" {
				opID = &opsList[i]
				break
			}
		}
		if opID == nil {
			return nil
		}
		lines, err := s.d.Logs.Read(ctx, opID.ID, 0, 10000)
		if err != nil {
			return err
		}
		// ts and kind since DECISIONS I-322; since= is then a cursor, as
		// for ops: only lines that arrived after it.
		var seq int64
		for _, l := range lines {
			if l.Seq > seq {
				seq = l.Seq
			}
			if !since.IsZero() && !l.TS.After(since) {
				continue
			}
			if err := enc.Encode(map[string]any{"ts": l.TS, "kind": "build", "op_id": opID.ID, "seq": l.Seq, "line": l.Line}); err != nil {
				return nil
			}
		}
		// A build that failed while evaluating prints nothing hostd can
		// stream: the whole error, trace and all, is the op's. config.md
		// and troubleshooting.md send a user here for "the full log", so
		// it is served here, one record per line, rather than standing in
		// for a console it has nothing to do with (I-769).
		msg, _ := opID.Error["message"].(string)
		if msg == "" {
			return nil
		}
		// Nothing is repeated: a failure hostd did stream is already above.
		for _, l := range lines {
			if strings.Contains(l.Line, firstLine(msg)) {
				return nil
			}
		}
		ts := opID.FinishedAt
		if ts == nil {
			ts = &opID.UpdatedAt
		}
		if !since.IsZero() && !ts.After(since) {
			return nil
		}
		for _, l := range strings.Split(strings.TrimRight(msg, "\n"), "\n") {
			seq++
			if err := enc.Encode(map[string]any{"ts": ts, "kind": "build", "op_id": opID.ID, "seq": seq, "line": l}); err != nil {
				return nil
			}
		}
	case "ops":
		opsList, err := store.ListProjectOps(ctx, s.d.Pool, p.ID, 10000)
		if err != nil {
			return err
		}
		for i := len(opsList) - 1; i >= 0; i-- {
			op := opsList[i]
			if op.CreatedAt.Before(since) {
				continue
			}
			if err := enc.Encode(opsLogLine(op)); err != nil {
				return nil
			}
		}
	case "console":
		// Each boot hostd captured: its console's lines, each with the
		// time its op finished (one boot, one time), oldest boot first.
		// An op from before I-592 carries no console; its error's
		// sentence stands in, as it did.
		opsList, err := store.ListProjectOps(ctx, s.d.Pool, p.ID, 20)
		if err != nil {
			return err
		}
		for i := len(opsList) - 1; i >= 0; i-- {
			op := opsList[i]
			ts := op.FinishedAt
			if ts == nil {
				ts = &op.UpdatedAt
			}
			if !since.IsZero() && !ts.After(since) {
				continue
			}
			if tail, _ := op.Result["console"].(string); tail != "" {
				for _, l := range strings.Split(tail, "\n") {
					if err := enc.Encode(map[string]any{"ts": ts, "op_id": op.ID, "kind": "console", "line": l}); err != nil {
						return nil
					}
				}
				continue
			}
			// The stand-in is for a boot from before I-592, which
			// captured no console. Only an op that boots the guest
			// can have one, so only those stand in: a failed build
			// or config apply belongs in `--kind build`, not here
			// (I-769). Its sentence is the message's first line;
			// a nix error's message runs to hundreds of lines and
			// this stream is one line per line of console.
			if op.Error == nil || !bootsGuest(op.Kind) {
				continue
			}
			msg, _ := op.Error["message"].(string)
			if msg = strings.TrimSpace(firstLine(msg)); msg == "" {
				continue
			}
			if err := enc.Encode(map[string]any{"ts": ts, "op_id": op.ID, "kind": op.Kind, "line": msg}); err != nil {
				return nil
			}
		}
	default:
		return errf("invalid", "kind must be console, build or ops")
	}
	return nil
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request) error {
	u := userFrom(r.Context())
	from, to := sinceParamNamed(r, "from"), sinceParamNamed(r, "to")
	if to.IsZero() {
		to = time.Now().UTC()
	}
	if from.IsZero() {
		from = to.AddDate(0, -1, 0)
	}
	rows, err := s.d.Pool.Query(r.Context(), `select u.project_id, p.slug, date_trunc('day', u.hour) as day, u.class, sum(u.running_seconds), sum(u.gb_alloc), sum(u.egress_bytes), sum(u.cost_cents), sum(u.credit_cents)
		from usage_hours u join projects p on p.id = u.project_id where p.user_id = $1 and u.hour >= $2 and u.hour < $3 group by u.project_id, p.slug, day, u.class order by day, p.slug`, u.ID, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var pid, slug, class string
		var day time.Time
		var running, gb, egress, cost, credit int64
		if err := rows.Scan(&pid, &slug, &day, &class, &running, &gb, &egress, &cost, &credit); err != nil {
			return err
		}
		hours := map[string]float64{"tiny": 0, "small": 0, "large": 0, "xl": 0}
		hours[class] = float64(running) / 3600
		// cost_cents is the egress overage share and credit_cents 0 from
		// price_version plan-v1; both stay one release (api.md).
		out = append(out, map[string]any{"project_id": pid, "slug": slug, "day": day.Format("2006-01-02"), "guest_hours": hours,
			"gb_months": float64(gb) / 720, "egress_gb": float64(egress) / (1 << 30), "cost_cents": cost, "credit_cents": credit})
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": from, "to": to, "days": out})
	return rows.Err()
}

func sinceParamNamed(r *http.Request, name string) time.Time {
	v := r.URL.Query().Get(name)
	if v == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t
	}
	return time.Time{}
}

// opsLogLine is one line of logs?kind=ops: the op's kind, state, finish
// time, duration once finished and error. TestOpsLogLineDecodes holds
// the CLI's decoding to this shape (I-609).
// bootsGuest is whether an op of this kind starts the guest, and so
// whether a console could have been captured for it (I-592). `build`
// and `apply_config` switch a running machine without booting it, and
// `stop`, `snapshot` and `destroy` boot nothing, so none of them can
// have a console and none stands in for one (I-769).
func bootsGuest(kind string) bool {
	switch kind {
	case "create", "start", "restart", "restore", "resize":
		return true
	}
	return false
}

// firstLine is s up to its first newline. A nix evaluation error's
// message carries its whole trace; the console stream is one record
// per line, so only the sentence stands in (I-769).
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func opsLogLine(op store.Op) map[string]any {
	line := map[string]any{"ts": op.CreatedAt, "op_id": op.ID, "kind": op.Kind, "state": op.State, "finished_at": op.FinishedAt}
	if op.FinishedAt != nil {
		line["duration_ms"] = op.FinishedAt.Sub(op.CreatedAt).Milliseconds()
	}
	if op.Error != nil {
		line["error"] = op.Error
	}
	return line
}
