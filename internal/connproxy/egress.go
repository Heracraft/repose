package connproxy

import (
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// Egress sums relayed bytes per project per minute and posts them to the
// api as egress events, so a project's connector traffic leaving the
// control VM counts toward its egress as its webhook replies do
// (DECISIONS I-1864). Bytes out are request bodies sent to providers,
// bytes in their answers.
type Egress struct {
	mu   sync.Mutex
	acc  map[egressKey]*cpc.Event
	sink EventsPoster
	log  *slog.Logger
}

type egressKey struct {
	project string
	minute  int64
}

// EventsPoster posts a batch of events (POST /internal/connector-proxy/events).
type EventsPoster interface {
	Events(ctx context.Context, evs []cpc.Event) error
}

// egressKeep bounds how many unposted project-minutes the proxy holds
// while the api does not answer: a day of one minute for a thousand
// projects is far past it, and past it the oldest are dropped (logged)
// rather than grow memory without end.
const egressKeep = 200_000

// NewEgress returns an accumulator that posts to sink.
func NewEgress(sink EventsPoster, log *slog.Logger) *Egress {
	return &Egress{acc: map[egressKey]*cpc.Event{}, sink: sink, log: log}
}

// Add counts one request's bytes for project in the minute of now.
func (e *Egress) Add(project string, in, out int64, now time.Time) {
	if e == nil || (in == 0 && out == 0) {
		return
	}
	m := now.Unix() - now.Unix()%60
	e.mu.Lock()
	defer e.mu.Unlock()
	k := egressKey{project, m}
	ev := e.acc[k]
	if ev == nil {
		if len(e.acc) >= egressKeep {
			return
		}
		ev = &cpc.Event{Kind: cpc.EventEgress, ProjectID: project, At: m}
		e.acc[k] = ev
	}
	ev.BytesIn += in
	ev.BytesOut += out
}

// Flush posts every finished minute (before now's) in one batch of at
// most 10,000 events; what the api did not take stays for the next flush.
func (e *Egress) Flush(ctx context.Context, now time.Time) error {
	cur := now.Unix() - now.Unix()%60
	e.mu.Lock()
	var keys []egressKey
	for k := range e.acc {
		if k.minute < cur {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].minute < keys[j].minute })
	if len(keys) > 10_000 {
		keys = keys[:10_000]
	}
	evs := make([]cpc.Event, 0, len(keys))
	for _, k := range keys {
		evs = append(evs, *e.acc[k])
	}
	e.mu.Unlock()
	if len(evs) == 0 {
		return nil
	}
	if err := e.sink.Events(ctx, evs); err != nil {
		return err
	}
	e.mu.Lock()
	for _, k := range keys {
		delete(e.acc, k)
	}
	e.mu.Unlock()
	return nil
}

// Run flushes every minute until ctx ends, and once more at the end.
func (e *Egress) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = e.Flush(fctx, time.Now().Add(time.Minute)) // the last minute too; lost if the api does not answer now
			cancel()
			return
		case <-t.C:
		}
		fctx, cancel := context.WithTimeout(ctx, apiTimeout)
		err := e.Flush(fctx, time.Now())
		cancel()
		switch {
		case err != nil && !failing:
			e.log.Warn("egress not posted; kept for the next minute", "event", "connector_proxy_event", "outcome", "egress_post_failed", "err", err.Error())
			failing = true
		case err == nil && failing:
			e.log.Info("egress posted again", "event", "connector_proxy_event", "outcome", "egress_posted")
			failing = false
		}
	}
}
