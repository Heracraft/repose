package connproxy

import (
	"context"
	"log/slog"
	"sync"
	"time"

	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Freshness (proposal §4.4 item 2, F9): the proxy pulls the api's
// revocation and placement lists every PullEvery and refuses every
// relayed request once its copy is older than StaleAfter, rather than
// honour a seal id that may have been revoked meanwhile. 5 s is the
// edge's webhook-table pull; 30 s is six missed pulls, so one slow
// answer from the api never fails a request.
const (
	PullEvery  = 5 * time.Second
	StaleAfter = 30 * time.Second
)

// StateSource is the api's GET /internal/connector-proxy/state.
type StateSource interface {
	State(ctx context.Context) (cpc.State, error)
}

// Lists is the proxy's copy of the api's lists.
type Lists struct {
	mu        sync.RWMutex
	revoked   map[string]bool
	placement map[string]string          // guest id -> host id
	hosts     map[string]map[string]bool // host id -> its admitted certificate serials
	fetched   time.Time                  // the proxy's clock at the last good pull
	now       func() time.Time
	// Every is the pull interval; zero is PullEvery. Tests shorten it.
	Every time.Duration
}

// NewLists is an empty copy, stale until the first pull.
func NewLists(now func() time.Time) *Lists {
	if now == nil {
		now = time.Now
	}
	return &Lists{now: now}
}

// Set replaces the copy with s, as of now.
func (l *Lists) Set(s cpc.State) {
	rev := make(map[string]bool, len(s.RevokedSID))
	for _, sid := range s.RevokedSID {
		rev[sid] = true
	}
	pl := make(map[string]string, len(s.Placements))
	for _, p := range s.Placements {
		pl[p.GuestID] = p.HostID
	}
	hosts := make(map[string]map[string]bool, len(s.Hosts))
	for _, h := range s.Hosts {
		set := map[string]bool{}
		for _, sn := range h.CertSerials {
			if sn != "" {
				set[sn] = true
			}
		}
		hosts[h.HostID] = set
	}
	l.mu.Lock()
	l.revoked, l.placement, l.hosts, l.fetched = rev, pl, hosts, l.now()
	l.mu.Unlock()
}

// Age is how old the copy is; a copy never pulled is as old as can be.
func (l *Lists) Age() time.Duration {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.fetched.IsZero() {
		return 1<<63 - 1
	}
	return l.now().Sub(l.fetched)
}

// Fresh reports whether the copy is younger than StaleAfter.
func (l *Lists) Fresh() bool { return l.Age() < StaleAfter }

// Placed reports whether guest runs on host by the copy.
func (l *Lists) Placed(guest, host string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	h, ok := l.placement[guest]
	return ok && h == host
}

// HostAdmitted reports whether host is neither lost nor retired and
// serial is its current certificate's or the one that replaced it, as
// hostmgr's admit decides (critic cr-cn-proxy P3-5).
func (l *Lists) HostAdmitted(host, serial string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return serial != "" && l.hosts[host][serial]
}

// Revoked reports whether sid is on the revocation list.
func (l *Lists) Revoked(sid string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.revoked[sid]
}

// Pull keeps the copy fresh until ctx ends: a pull now, then every
// PullEvery. A failed pull leaves the copy as it was, ageing; the log
// says so once when it starts failing and once when it recovers.
func (l *Lists) Pull(ctx context.Context, src StateSource, log *slog.Logger) {
	failing := false
	every := l.Every
	if every == 0 {
		every = PullEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		pctx, cancel := context.WithTimeout(ctx, every)
		s, err := src.State(pctx)
		cancel()
		switch {
		case err == nil:
			l.Set(s)
			if failing {
				log.Info("api lists pulled again", "event", "connector_proxy_state", "outcome", "fresh")
				failing = false
			}
		case ctx.Err() != nil:
			return
		case !failing:
			log.Warn("api lists not pulled; relayed requests stop after 30 s", "event", "connector_proxy_state", "outcome", "pull_failed", "err", err.Error())
			failing = true
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
