package desktopd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/cli"
)

type quietSpyForwarder struct {
	*fakeDesktopForwarder
	quietStops atomic.Int32
}

func (f *quietSpyForwarder) StopQuiet() {
	f.quietStops.Add(1)
	f.Stop()
}

func TestSSEChunkHasEvent(t *testing.T) {
	atStart, inComment := true, false
	if sseChunkHasEvent([]byte(": keepalive\n\n"), &atStart, &inComment) {
		t.Fatal("keepalive comment must not count as an SSE event")
	}
	if sseChunkHasEvent([]byte(": split"), &atStart, &inComment) {
		t.Fatal("split comment start must not count as an SSE event")
	}
	if sseChunkHasEvent([]byte(" comment\r\n\r\n"), &atStart, &inComment) {
		t.Fatal("split comment tail must not count as an SSE event")
	}
	if !sseChunkHasEvent([]byte("event: thread.updated\ndata: {}\n\n"), &atStart, &inComment) {
		t.Fatal("real SSE event must count as activity")
	}
	if sseChunkHasEvent([]byte(": keepalive\n\n"), &atStart, &inComment) {
		t.Fatal("trailing keepalive after event must not count as an SSE event")
	}
}

func TestCloudDesktopIdleSSHReleaseAndRestingTeardown(t *testing.T) {
	var (
		mu         sync.Mutex
		kanaliRest bool
		working    bool
	)
	now := time.Now().UTC().Format(time.RFC3339)

	apiTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/me":
			_, _ = w.Write([]byte(`{"id":"u1","handle":"dev","email":"dev@example.com"}`))
		case r.URL.Path == "/v1/projects":
			mu.Lock()
			rest, work := kanaliRest, working
			mu.Unlock()
			restJSON := "null"
			if rest {
				restJSON = `{"since":"` + now + `","tier":"paused"}`
			}
			agentsJSON := `[{"agent":"claude","window":"claude","state":"idle"}]`
			if work {
				agentsJSON = `[{"agent":"claude","window":"claude","state":"working"}]`
			}
			_, _ = w.Write([]byte(`[{"id":"p-kanali","slug":"kanali","name":"kanali","state":"running","resting":` + restJSON + `,"class":"large","created_at":"` + now + `","signals":{"agents":` + agentsJSON + `}}]`))
		case r.URL.Path == "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		case strings.HasPrefix(r.URL.Path, "/v1/projects/p-kanali/workspace/"):
			_, _ = w.Write([]byte(`{"ok":true,"via":"api"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer apiTS.Close()

	var (
		sshCalls     atomic.Int32
		closeMasters atomic.Int32
		forwardCalls atomic.Int32
		fwdMu        sync.Mutex
		lastFwd      *quietSpyForwarder
	)
	_, cb, info, base := newHookedCloudServer(t, apiTS.URL+"/v1", func(cb *cloudBackend) {
		cb.wsIdleTTL = 10 * time.Minute
		cb.wsIdleTTLNoAutoFwd = 50 * time.Millisecond
		cb.ensureSSHFn = func(context.Context, *cli.Env, *cli.Project) (cli.SSHTarget, error) {
			sshCalls.Add(1)
			return cli.HostSSHTarget("kanali"), nil
		}
		cb.sshMasterPIDFn = func(context.Context, cli.SSHTarget) int { return 7711 }
		cb.checkSSHMasterFn = func(context.Context, cli.SSHTarget, time.Duration) (int, bool) { return 7711, true }
		cb.closeSSHMasterFn = func(context.Context, *cli.Env, string) {
			closeMasters.Add(1)
		}
		cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
			f := &quietSpyForwarder{fakeDesktopForwarder: newFakeDesktopForwarder(slug, onChange)}
			fwdMu.Lock()
			lastFwd = f
			fwdMu.Unlock()
			return f
		}
		cb.forwardUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			forwardCalls.Add(1)
			startMockUnixWorkspaceServer(t, localSock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true,"via":"ssh"}`)
			}))
			return nil
		}
		cb.cancelUnixSockFn = func(_ context.Context, _ cli.SSHTarget, localSock, _ string) error {
			_ = os.Remove(localSock)
			return nil
		}
	})

	// 1. Initial fleet connects forwarder and establishes SSH ControlMaster.
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fwdMu.Lock()
		f := lastFwd
		fwdMu.Unlock()
		if f != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fwdMu.Lock()
	firstFwd := lastFwd
	fwdMu.Unlock()
	if firstFwd == nil {
		t.Fatal("expected initial auto-forwarder to start")
	}

	// Open a wsTunnel with an idle keepalive-only SSE stream (activeSSE=1).
	p, err := cb.resolveProject(context.Background(), "kanali")
	if err != nil {
		t.Fatalf("resolveProject: %v", err)
	}
	tun, err := cb.acquireWorkspaceTunnel(context.Background(), p)
	if err != nil {
		t.Fatalf("acquireWorkspaceTunnel: %v", err)
	}
	tun.activeSSE.Store(1)

	// 2. After wsIdleTTL of zero non-keepalive activity, zero forwards, and zero
	// working agents, the reaper closes the idle SSE tunnel, quietly stops the
	// forwarder, closes the SSH ControlMaster, and marks idleSuspended=true.
	cb.reapIdleWorkspaceTunnels(time.Now().Add(15 * time.Minute))
	if !tun.closed.Load() {
		t.Fatal("expected idle keepalive-only SSE wsTunnel to be reaped past wsIdleTTL")
	}
	if firstFwd.quietStops.Load() != 1 {
		t.Fatalf("expected forwarder.StopQuiet() once on idle release, got %d", firstFwd.quietStops.Load())
	}
	if closeMasters.Load() != 1 {
		t.Fatalf("expected closeSSHMasterFn once on idle release, got %d", closeMasters.Load())
	}
	if !cb.isMachineIdleSuspended("kanali") {
		t.Fatal("expected kanali to be marked idleSuspended after idle release")
	}

	// 3. Subsequent fleet polls and passive GET /threads must NOT reconnect SSH
	// while idleSuspended and idle.
	sshBefore := sshCalls.Load()
	fwdBefore := forwardCalls.Load()
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce while idleSuspended: %v", err)
	}
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/threads", info.Token, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("passive threads while idleSuspended status = %d", resp.StatusCode)
	}
	time.Sleep(100 * time.Millisecond)
	if sshCalls.Load() != sshBefore || forwardCalls.Load() != fwdBefore {
		t.Fatalf("idleSuspended machine must not reconnect SSH on fleet poll or passive GET /threads (ssh %d->%d, fwd %d->%d)",
			sshBefore, sshCalls.Load(), fwdBefore, forwardCalls.Load())
	}

	// 4. Stale project cache (5s..20s window where cacheFresh==false, even when
	// cached Resting==nil and not idleSuspended) must NEVER warm a new SSH
	// ControlMaster (avoids auto-waking a freshly-paused VM).
	cb.mu.Lock()
	cb.runtimes["kanali"].idleSuspended = false
	cb.mu.Unlock()
	cb.cacheMu.Lock()
	cb.projectsFetchedAt = time.Now().Add(-10 * time.Second)
	cb.cacheMu.Unlock()
	respStale := authedReq(t, http.MethodGet, base+"/desktop/v1/machines/kanali/workspace/api/v1/machines/kanali/fs", info.Token, nil)
	_ = respStale.Body.Close()
	time.Sleep(100 * time.Millisecond)
	if sshCalls.Load() != sshBefore || forwardCalls.Load() != fwdBefore {
		t.Fatalf("stale-cache ProxyWorkspace must not warm SSH (ssh %d->%d, fwd %d->%d)",
			sshBefore, sshCalls.Load(), fwdBefore, forwardCalls.Load())
	}

	// 5. Working agent reported by control plane clears idleSuspended and reconnects,
	// then transitioning to resting quietly stops forwarder AND closes ControlMaster.
	cb.mu.Lock()
	cb.runtimes["kanali"].idleSuspended = true
	cb.mu.Unlock()
	mu.Lock()
	working = true
	mu.Unlock()
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce(working): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fwdMu.Lock()
		f := lastFwd
		fwdMu.Unlock()
		if f != nil && f != firstFwd {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fwdMu.Lock()
	secondFwd := lastFwd
	fwdMu.Unlock()
	if secondFwd == nil || secondFwd == firstFwd {
		t.Fatal("expected working agent in fleet to resume auto-forwarder")
	}

	closeBeforeRest := closeMasters.Load()
	mu.Lock()
	working = false
	kanaliRest = true
	mu.Unlock()
	if _, err := cb.fleetWithForce(context.Background(), true); err != nil {
		t.Fatalf("fleetWithForce(resting): %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if closeMasters.Load() > closeBeforeRest && secondFwd.quietStops.Load() > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if secondFwd.quietStops.Load() != 1 {
		t.Fatalf("expected resting transition to call StopQuiet(), got %d", secondFwd.quietStops.Load())
	}
	if closeMasters.Load() <= closeBeforeRest {
		t.Fatalf("expected resting transition to close SSH ControlMaster (before=%d after=%d)", closeBeforeRest, closeMasters.Load())
	}
}
