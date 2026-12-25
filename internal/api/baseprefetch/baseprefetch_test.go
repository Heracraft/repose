package baseprefetch_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/baseprefetch"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db/testdb"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

func TestMain(m *testing.M) { os.Exit(testdb.Run(m)) }

type sentCmd struct {
	hostID uuid.UUID
	cmd    *hostdv1.Command
}

type fakeSender struct {
	mu   sync.Mutex
	sent []sentCmd
}

func (s *fakeSender) Send(_ context.Context, hostID uuid.UUID, cmd *hostdv1.Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentCmd{hostID: hostID, cmd: cmd})
	return nil
}

func (s *fakeSender) all() []sentCmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sentCmd(nil), s.sent...)
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func insertErofsBase(t *testing.T, h *apitest.Harness, version string, releasedAt time.Time) {
	t.Helper()
	if _, err := h.Pool.Exec(h.Ctx, `insert into base_versions (
		version, nix_rev, changelog, format, released_at,
		image_amd64_url, image_amd64_sha256, kernel_amd64_url, kernel_amd64_sha256, initramfs_amd64_url, initramfs_amd64_sha256,
		image_arm64_url, image_arm64_sha256, kernel_arm64_url, kernel_arm64_sha256, initramfs_arm64_url, initramfs_arm64_sha256,
		kernel_version, manifest_url
	) values ($1, '', 'test', 'erofs', $2,
		$3, $4, $5, $6, $7, $8,
		$9, $10, $11, $12, $13, $14,
		'6.12.0', 'https://example.com/manifest.json')`,
		version, releasedAt,
		"https://example.com/"+version+"/amd64/rootfs.erofs", sha("amd64-r-"+version),
		"https://example.com/"+version+"/amd64/vmlinuz", sha("amd64-k-"+version),
		"https://example.com/"+version+"/amd64/initramfs.img", sha("amd64-i-"+version),
		"https://example.com/"+version+"/arm64/rootfs.erofs", sha("arm64-r-"+version),
		"https://example.com/"+version+"/arm64/vmlinuz", sha("arm64-k-"+version),
		"https://example.com/"+version+"/arm64/initramfs.img", sha("arm64-i-"+version),
	); err != nil {
		t.Fatalf("insert base_versions %s: %v", version, err)
	}
}

func TestDeliveryOnHelloNotifyAndFailureRetry(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	t0 := time.Now().UTC().Add(-time.Minute)
	insertErofsBase(t, h, "2026.12.11.2", t0)

	// Mark default host ready + advertising base_prefetch on x86_64.
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set arch = 'x86_64', state = 'ready', draining = false, features = $1 where id = $2",
		[]string{"erofs", baseprefetch.FeatureBasePrefetch}, h.HostID); err != nil {
		t.Fatal(err)
	}

	snd := &fakeSender{}
	svc := &baseprefetch.Service{
		Pool:     h.Pool,
		Send:     snd,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Interval: 200 * time.Millisecond,
	}

	// Host without base_prefetch feature must NOT receive PrefetchBase on Hello.
	svc.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{"erofs"}})
	if got := snd.all(); len(got) != 0 {
		t.Fatalf("expected 0 sends without feature, got %d", len(got))
	}

	// Host with base_prefetch feature receives latest x86_64 base immediately on Hello.
	svc.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{"erofs", baseprefetch.FeatureBasePrefetch}})
	got := snd.all()
	if len(got) != 1 {
		t.Fatalf("expected 1 send on Hello, got %d", len(got))
	}
	pb := got[0].cmd.GetPrefetchBase().GetBaseImage()
	if pb == nil || pb.GetVersion() != "2026.12.11.2" || pb.GetUrl() != "https://example.com/2026.12.11.2/amd64/rootfs.erofs" {
		t.Fatalf("unexpected PrefetchBase payload: %+v", pb)
	}

	// Start Run() loop: already-delivered version should NOT be re-sent on startup tick.
	ctx, cancel := context.WithCancel(h.Ctx)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.Run(ctx)
	}()

	// Wait briefly to make sure the listener is subscribed.
	time.Sleep(100 * time.Millisecond)
	if len(snd.all()) != 1 {
		t.Fatalf("expected no duplicate send for already-delivered base, got %d", len(snd.all()))
	}

	// Simulate a new erofs base publish + pg_notify: Run() must deliver immediately.
	insertErofsBase(t, h, "2026.12.12.1", t0.Add(30*time.Second))
	if _, err := h.Pool.Exec(h.Ctx, "select pg_notify($1, '')", baseprefetch.NotifyChannel); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for len(snd.all()) < 2 && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	got = snd.all()
	if len(got) < 2 {
		t.Fatalf("expected notify to push new base version, got %d sends", len(got))
	}
	last := got[len(got)-1]
	if last.cmd.GetPrefetchBase().GetBaseImage().GetVersion() != "2026.12.12.1" {
		t.Fatalf("expected 2026.12.12.1, got %+v", last.cmd.GetPrefetchBase())
	}

	// Simulate host refusing the command: OnResult clears delivered state so next tick retries.
	if !svc.OnResult(h.Ctx, h.HostID, &hostdv1.Result{
		CommandId: last.cmd.CommandId,
		Ok:        false,
		Error:     &hostdv1.Error{Code: "internal", Message: "transient"},
	}) {
		t.Fatal("expected OnResult to claim base-prefetch- command")
	}
	beforeRetry := len(snd.all())
	deadline = time.Now().Add(3 * time.Second)
	for len(snd.all()) <= beforeRetry && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if len(snd.all()) <= beforeRetry {
		t.Fatal("expected failed PrefetchBase result to trigger retry on next tick")
	}

	// Draining host must be skipped on Hello.
	if _, err := h.Pool.Exec(h.Ctx, "update hosts set draining = true where id = $1", h.HostID); err != nil {
		t.Fatal(err)
	}
	beforeDrain := len(snd.all())
	svc.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{"erofs", baseprefetch.FeatureBasePrefetch}})
	if len(snd.all()) != beforeDrain {
		t.Fatalf("expected draining host to be skipped, got %d sends (was %d)", len(snd.all()), beforeDrain)
	}

	cancel()
	<-done
}

// Only a host its user owns hears of an image's block list, and only while
// the switch is on; turning it off reaches a host that has heard of it.
func TestBlockListOnlyForOwnedHostsWhileOn(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	insertErofsBase(t, h, "2026.12.25.1", time.Now().UTC().Add(-time.Minute))
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.Pool.Exec(h.Ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("update base_versions set blocks_amd64_url = 'https://example.com/rootfs.blocks', blocks_amd64_sha256 = $1", sha("list"))
	exec("update hosts set arch = 'x86_64', state = 'ready', draining = false, features = $1 where id = $2", []string{"erofs", baseprefetch.FeatureBasePrefetch}, h.HostID)
	for _, c := range []struct {
		setting string
		owned   bool
		want    string
	}{{"", true, ""}, {"on", false, ""}, {"on", true, sha("list")}, {"off", true, ""}} {
		if c.setting != "" {
			if err := store.SetSetting(h.Ctx, h.Pool, store.SettingBaseInParts, c.setting); err != nil {
				t.Fatal(err)
			}
		}
		exec("update hosts set owner_account_id = case when $1 then (select id from users limit 1) end where id = $2", c.owned, h.HostID)
		snd := &fakeSender{}
		svc := &baseprefetch.Service{Pool: h.Pool, Send: snd, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		svc.OnHello(h.Ctx, h.HostID, &hostdv1.Hello{Features: []string{baseprefetch.FeatureBasePrefetch}})
		sent := snd.all()
		if len(sent) != 1 || sent[0].cmd.GetPrefetchBase().GetBaseImage().GetBlocksSha256() != c.want {
			t.Errorf("setting %q, owned %v: %+v", c.setting, c.owned, sent)
		}
	}
}
