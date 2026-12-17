package app

import (
	"context"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
	"github.com/heracraft/repose/internal/hostd/shell"
)

func TestCollectHostInfoAndEnrichHello(t *testing.T) {
	o := Options{
		Provider: "aws",
		Region:   "us-east-1",
		SKU:      "m8i.8xlarge",
	}
	info := CollectHostInfo(context.Background(), o, &shell.Fake{}, nil)
	if info.Provider != "aws" || info.Region != "us-east-1" || info.Sku != "m8i.8xlarge" {
		t.Fatalf("CollectHostInfo: provider=%q region=%q sku=%q", info.Provider, info.Region, info.Sku)
	}

	orig := detectFactsFunc
	t.Cleanup(func() {
		detectFactsFunc = orig
		helloFactsCache.mu.Lock()
		helloFactsCache.valid = false
		helloFactsCache.mu.Unlock()
	})

	calls := 0
	detectFactsFunc = func(_ context.Context, ov hostinfo.FactOverrides) hostinfo.Facts {
		calls++
		return hostinfo.Facts{
			Provider: ov.Provider,
			Region:   ov.Region,
			SKU:      ov.SKU,
			CPUModel: "Intel(R) Xeon(R) Platinum 8488C",
		}
	}
	helloFactsCache.mu.Lock()
	helloFactsCache.valid = false
	helloFactsCache.mu.Unlock()

	h1 := &hostdv1.Hello{}
	enrichHello(h1, o)
	if h1.Provider != "aws" || h1.Region != "us-east-1" || h1.Sku != "m8i.8xlarge" || h1.CpuModel != "Intel(R) Xeon(R) Platinum 8488C" {
		t.Fatalf("enrichHello h1: %+v", h1)
	}

	// Second Hello with the same overrides uses the cached facts.
	h2 := &hostdv1.Hello{}
	enrichHello(h2, o)
	if calls != 1 {
		t.Fatalf("detectFactsFunc called %d times for identical overrides, want 1", calls)
	}
	if h2.Provider != "aws" || h2.CpuModel != "Intel(R) Xeon(R) Platinum 8488C" {
		t.Fatalf("enrichHello h2: %+v", h2)
	}

	// Different overrides recompute facts.
	o2 := Options{Provider: "hetzner", Region: "fsn1", SKU: "AX102"}
	h3 := &hostdv1.Hello{}
	enrichHello(h3, o2)
	if calls != 2 || h3.Provider != "hetzner" || h3.Region != "fsn1" || h3.Sku != "AX102" {
		t.Fatalf("enrichHello h3: calls=%d hello=%+v", calls, h3)
	}
}
