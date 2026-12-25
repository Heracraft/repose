package basefetch

import (
	"context"
	"sync"
	"sync/atomic"
)

// Hold runs do while may says yes, for Fetcher.Hold: do's context ends when
// may says no, and do runs again once it says yes. may also gives the channel
// that is closed when its answer may have changed.
func Hold(ctx context.Context, may func() (bool, <-chan struct{}), do func(context.Context) error) error {
	for {
		ok, changed := may()
		if !ok {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		rctx, stop := context.WithCancel(ctx)
		var gaveWay atomic.Bool
		go func() {
			for {
				select {
				case <-rctx.Done():
					return
				case <-changed:
				}
				var ok bool
				if ok, changed = may(); !ok {
					gaveWay.Store(true)
					stop()
					return
				}
			}
		}()
		err := do(rctx)
		stop()
		if err != nil && gaveWay.Load() && ctx.Err() == nil {
			continue
		}
		return err
	}
}

// Gate is Hold for one who opens and shuts it. The zero Gate is open.
type Gate struct {
	mu      sync.Mutex
	shut    bool
	changed chan struct{}
}

// Set opens or shuts the gate.
func (g *Gate) Set(open bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shut = !open
	if g.changed != nil {
		close(g.changed)
		g.changed = nil
	}
}

// Hold is Fetcher.Hold behind the gate.
func (g *Gate) Hold(ctx context.Context, do func(context.Context) error) error {
	return Hold(ctx, func() (bool, <-chan struct{}) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.changed == nil {
			g.changed = make(chan struct{})
		}
		return !g.shut, g.changed
	}, do)
}
