package app

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/hostinfo"
)

// firstBase starts the first base of an owned host that has none, while the
// host still joins (DECISIONS I-2676): the public api names it, and what
// `repose host add` had downloaded is its start. The api names the base
// again once the host has joined, over the host's own connection, and the
// cache compares: a wrong answer here costs a download and never boots.
func firstBase(ctx context.Context, o Options, images *baseimg.Cache, log *slog.Logger) {
	if !o.OwnedHost || o.PublicAPI == "" || images.Newest() != "" {
		basefetch.DropSeed(o.StateDir) // of no use to a host with a base
		return
	}
	var mu sync.Mutex
	var seed map[string]*os.File
	images.Seed = func(sha string) *os.File {
		mu.Lock()
		defer mu.Unlock()
		f := seed[sha]
		delete(seed, sha) // whoever has it closes it
		return f
	}
	go func() {
		// Beside the start and not in it: the folder is a user's, and one on
		// a dead network mount would hold hostd up. The CLI keeps it until
		// the host has joined.
		opened := basefetch.OpenSeed(o.StateDir)
		mu.Lock()
		seed = opened
		mu.Unlock()
		log.Info("first base image starts before the join", "event", "base_image_fetch", "seed_files", len(opened))
		pause := func(d time.Duration) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
				return true
			}
		}
		for wait := 2 * time.Second; images.Newest() == ""; wait = min(2*wait, time.Minute) {
			b, err := basefetch.Public(ctx, nil, o.PublicAPI, hostinfo.Arch())
			if err == nil {
				var spec baseimg.Spec
				if spec, err = baseimg.FromProto(&hostdv1.BaseImage{Version: b.Version, KernelVersion: b.KernelVersion, Url: b.URL, Sha256: b.SHA256,
					KernelUrl: b.KernelURL, KernelSha256: b.KernelSHA256, InitramfsUrl: b.InitramfsURL, InitramfsSha256: b.InitramfsSHA256,
					BlocksUrl: b.BlocksURL, BlocksSha256: b.BlocksSHA256}); err == nil {
					// nil too when the api named the same base meanwhile.
					err = images.Prefetch(ctx, spec)
				}
			}
			if err != nil && ctx.Err() == nil {
				log.Warn("first base image not started from the public api; the join names it too", "event", "base_image_fetch", "reason", basefetch.Reason(err))
			}
			if !pause(wait) {
				return
			}
		}
		// A file that is open keeps its blocks after its owner deleted it.
		mu.Lock()
		defer mu.Unlock()
		for sha, f := range seed {
			_ = f.Close() // read only
			delete(seed, sha)
		}
		basefetch.DropSeed(o.StateDir)
	}()
}
