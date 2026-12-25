// Package baseprefetch pushes the latest ready erofs base image to connected
// hosts in the background (DECISIONS I-2108).
//
// On every HostStream Hello, on each `repose-admin base publish --format erofs`
// LISTEN/NOTIFY wake, and on a periodic reconcile tick, api-grpc pushes
// Command.PrefetchBase to ready, non-draining hosts advertising "base_prefetch"
// in Hello.features. Hosts warm the bundle into --images-dir asynchronously so
// the next CreateGuest or StartGuest pays zero base-image download time.
package baseprefetch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/obs"
)

const (
	// NotifyChannel wakes api-grpc's delivery loop right after `base publish --format erofs`.
	NotifyChannel = "repose_base_prefetch"

	// CmdPrefix prefixes PrefetchBase command IDs so OnResult routes them here.
	CmdPrefix = "base-prefetch-"

	// FeatureBasePrefetch is the Hello.features flag advertised by hosts that accept PrefetchBase.
	FeatureBasePrefetch = "base_prefetch"
)

// Sender is hostmgr's Send method.
type Sender interface {
	Send(ctx context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error
}

// Service pushes the latest ready erofs base bundle to connected hosts.
type Service struct {
	Pool     *db.Pool
	Send     Sender
	Log      *slog.Logger
	Interval time.Duration // periodic reconcile tick; 0 defaults to 1 minute

	mu        sync.Mutex
	delivered map[uuid.UUID]string
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return obs.Nop(obs.ComponentAPI)
}

// OnHello immediately pushes the latest erofs base bundle for a connecting host
// when its Hello.features advertises "base_prefetch".
func (s *Service) OnHello(ctx context.Context, hostID uuid.UUID, h *hostdv1.Hello) {
	if s.Send == nil || !slices.Contains(h.GetFeatures(), FeatureBasePrefetch) {
		return
	}
	s.mu.Lock()
	delete(s.delivered, hostID)
	s.mu.Unlock()
	s.deliver(ctx, &hostID)
}

// OnResult handles Command.PrefetchBase results; returns false for other commands.
func (s *Service) OnResult(_ context.Context, hostID uuid.UUID, r *hostdv1.Result) bool {
	if !strings.HasPrefix(r.GetCommandId(), CmdPrefix) {
		return false
	}
	if !r.GetOk() {
		s.log().Warn("host refused PrefetchBase", "event", "base_prefetch",
			"host_id", hostID.String(), "code", r.GetError().GetCode())
		s.mu.Lock()
		delete(s.delivered, hostID)
		s.mu.Unlock()
	}
	return true
}

// Run delivers the latest erofs base on startup, on LISTEN/NOTIFY publish
// wakes, and on a periodic tick until ctx ends.
func (s *Service) Run(ctx context.Context) {
	kicks := make(chan struct{}, 1)
	go s.listen(ctx, kicks)
	every := s.Interval
	if every <= 0 {
		every = time.Minute
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		s.deliver(ctx, nil)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kicks:
		}
	}
}

type archBundle struct {
	img *hostdv1.BaseImage
	key string
}

func (s *Service) deliver(ctx context.Context, only *uuid.UUID) {
	if s.Send == nil || s.Pool == nil {
		return
	}
	rows, err := s.Pool.Query(ctx, `select id, coalesce(arch, ''), owner_account_id is not null from hosts
		where state = 'ready' and not draining and $1 = any(features)
		and ($2::uuid is null or id = $2)`,
		FeatureBasePrefetch, only)
	if err != nil {
		s.log().Error("base prefetch hosts not read", "event", "base_prefetch", "err", err.Error())
		return
	}
	type targetHost struct {
		id    uuid.UUID
		arch  string
		owned bool
	}
	var targets []targetHost
	for rows.Next() {
		var th targetHost
		if rows.Scan(&th.id, &th.arch, &th.owned) == nil {
			if imgArch := store.ImageArch(th.arch); imgArch != "" {
				th.arch = imgArch
				targets = append(targets, th)
			}
		}
	}
	rows.Close()
	if len(targets) == 0 {
		return
	}

	// Only a host its user owns hears of the block list, while the switch is
	// on (I-2693).
	parts, err := store.BaseInParts(ctx, s.Pool)
	if err != nil {
		s.log().Error("base prefetch setting not read", "event", "base_prefetch", "err", err.Error())
		return
	}
	type want struct {
		arch  string
		parts bool
	}
	byArch := map[want]*archBundle{}
	for _, th := range targets {
		w := want{th.arch, parts && th.owned}
		ab, cached := byArch[w]
		if !cached {
			ab = s.loadLatestForArch(ctx, w.arch, w.parts)
			byArch[w] = ab
		}
		if ab == nil {
			continue
		}
		s.mu.Lock()
		already := s.delivered[th.id] == ab.key
		s.mu.Unlock()
		if already {
			continue
		}
		cmd := &hostdv1.Command{
			CommandId: CmdPrefix + uuid.NewString(),
			Cmd: &hostdv1.Command_PrefetchBase{
				PrefetchBase: &hostdv1.PrefetchBase{
					BaseImage: ab.img,
				},
			},
		}
		if err := s.Send.Send(ctx, th.id, cmd); err != nil {
			continue // host not connected to this replica; next Hello or tick delivers it
		}
		s.mu.Lock()
		if s.delivered == nil {
			s.delivered = map[uuid.UUID]string{}
		}
		s.delivered[th.id] = ab.key
		s.mu.Unlock()
		s.log().Info("base prefetch sent to host", "event", "base_prefetch",
			"host_id", th.id.String(), "base_version", ab.img.GetVersion(), "arch", th.arch)
	}
}

func (s *Service) loadLatestForArch(ctx context.Context, arch string, parts bool) *archBundle {
	b, err := store.LatestErofsBase(ctx, s.Pool, arch)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}
	if err != nil {
		s.log().Error("latest erofs base not read", "event", "base_prefetch", "arch", arch, "err", err.Error())
		return nil
	}
	img, ok := baseImage(b, arch)
	if !ok {
		return nil
	}
	if !parts {
		img.BlocksUrl, img.BlocksSha256 = "", ""
	}
	return &archBundle{
		img: img,
		key: fmt.Sprintf("%s|%s|%s|%s", img.GetVersion(), arch, img.GetSha256(), img.GetBlocksSha256()),
	}
}

func baseImage(b *store.BaseVersion, arch string) (*hostdv1.BaseImage, bool) {
	if b == nil || b.Format != store.RuntimeErofs {
		return nil, false
	}
	f, ok := b.Files(arch)
	if !ok {
		return nil, false
	}
	kv := ""
	if b.KernelVersion != nil {
		kv = *b.KernelVersion
	}
	return &hostdv1.BaseImage{
		Version:         b.Version,
		Url:             f.RootfsURL,
		Sha256:          f.RootfsSHA256,
		KernelVersion:   kv,
		InitramfsUrl:    f.InitramfsURL,
		InitramfsSha256: f.InitramfsSHA256,
		KernelUrl:       f.KernelURL,
		KernelSha256:    f.KernelSHA256,
		BlocksUrl:       f.BlocksURL,
		BlocksSha256:    f.BlocksSHA256,
	}, true
}

func (s *Service) listen(ctx context.Context, kicks chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := s.Pool.Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log().Warn("base prefetch listener could not acquire db conn", "event", "base_prefetch", "err", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				continue
			}
		}
		if _, err := conn.Exec(ctx, "listen "+NotifyChannel); err == nil {
			for {
				if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
					break
				}
				select {
				case kicks <- struct{}{}:
				default:
				}
			}
		}
		_ = conn.Conn().Close(context.Background())
		conn.Release()
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
