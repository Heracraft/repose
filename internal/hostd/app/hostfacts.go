package app

import (
	"context"
	"sync"
	"time"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/shell"
)

const helloFactsTimeout = 2 * time.Second

// detectFactsFunc is overridable in package tests.
var detectFactsFunc = hostinfo.DetectFacts

var helloFactsCache struct {
	mu    sync.Mutex
	key   hostinfo.FactOverrides
	facts hostinfo.Facts
	valid bool
}

func init() {
	collectHostInfo = func(ctx context.Context, o Options, r shell.Runner, l lvm.LVM) *hostdv1.HostInfo {
		return hostinfo.CollectWithOverrides(ctx, factOverrides(o), r, l)
	}
	enrichHello = enrichHelloFacts
}

func factOverrides(o Options) hostinfo.FactOverrides {
	return hostinfo.FactOverrides{
		Provider: o.Provider,
		Region:   o.Region,
		SKU:      o.SKU,
	}
}

func enrichHelloFacts(h *hostdv1.Hello, o Options) {
	if h == nil {
		return
	}
	ov := factOverrides(o)
	facts := cachedHelloFacts(ov)
	if facts.Provider != "" {
		h.Provider = facts.Provider
	}
	if facts.Region != "" {
		h.Region = facts.Region
	}
	if facts.SKU != "" {
		h.Sku = facts.SKU
	}
	if facts.CPUModel != "" {
		h.CpuModel = facts.CPUModel
	}
}

func cachedHelloFacts(ov hostinfo.FactOverrides) hostinfo.Facts {
	helloFactsCache.mu.Lock()
	if helloFactsCache.valid && helloFactsCache.key == ov {
		f := helloFactsCache.facts
		helloFactsCache.mu.Unlock()
		return f
	}
	helloFactsCache.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), helloFactsTimeout)
	defer cancel()
	f := detectFactsFunc(ctx, ov)

	helloFactsCache.mu.Lock()
	helloFactsCache.key = ov
	helloFactsCache.facts = f
	helloFactsCache.valid = true
	helloFactsCache.mu.Unlock()
	return f
}
