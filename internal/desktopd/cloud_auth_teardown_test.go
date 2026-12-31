package desktopd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/cli"
)

type fatalableFakeForwarder struct {
	*fakeDesktopForwarder
	onFatal func(error)
}

func (f *fatalableFakeForwarder) SetOnFatal(fn func(error)) {
	f.mu.Lock()
	f.onFatal = fn
	f.mu.Unlock()
}

func (f *fatalableFakeForwarder) triggerFatal(err error) {
	f.mu.Lock()
	fn := f.onFatal
	f.mu.Unlock()
	if fn != nil {
		fn(err)
	}
}

func writeOIDCCredentialsFile(t *testing.T, configHome, token string) {
	t.Helper()
	dir := filepath.Join(configHome, "repose")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{
		"access_token":    token,
		"refresh_token":   "refresh-" + token,
		"expires_at":      time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"logto_issuer":    "https://auth.example.test/oidc",
		"logto_client_id": "repose-cli",
	}
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// startCloudServerConfigured builds a cloud Server, lets configure mutate
// cloudBackend test hooks before ready is closed (preventing warmStartupAsync
// from racing on hook fields), and starts the server.
func startCloudServerConfigured(t *testing.T, apiURL string, ready chan struct{}, configure func(*cloudBackend)) (*Server, *cloudBackend, EndpointInfo, string) {
	t.Helper()
	srv, err := NewServer(Config{
		Mode:       "cloud",
		APIURL:     apiURL,
		SocketPath: filepath.Join(t.TempDir(), "cloud.sock"),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
	})
	if err != nil {
		t.Fatalf("NewServer(cloud): %v", err)
	}
	cb, ok := srv.backend.(*cloudBackend)
	if !ok {
		t.Fatalf("expected *cloudBackend, got %T", srv.backend)
	}
	if configure != nil {
		configure(cb)
	}
	if ready != nil {
		close(ready)
	}
	info, err := srv.Start()
	if err != nil {
		t.Fatalf("Start(cloud): %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, cb, info, "http://" + info.Addr
}

// TestCloudExternalLogoutTearsDownForwarders verifies that when the control-plane
// API returns 401 (for example after `repose logout` in a terminal), desktopd
// tears down every active runtime and stops all background DesktopForwarders.
func TestCloudExternalLogoutTearsDownForwarders(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("REPOSE_TOKEN", "test-cloud-token")

	ready := make(chan struct{})
	var unauth atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		if unauth.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"not logged in"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"user-main","handle":"main","email":"main@example.test"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(`[{"id":"p-1","slug":"alpha","name":"alpha","state":"running"}]`))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var mu sync.Mutex
	fwds := map[string]*fatalableFakeForwarder{}
	_, cb, info, base := startCloudServerConfigured(t, ts.URL+"/v1", ready, func(cb *cloudBackend) {
		cb.ensureSSHFn = func(_ context.Context, _ *cli.Env, p *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget(p.Slug), nil
		}
		cb.sshMasterPIDFn = func(_ context.Context, _ cli.SSHTarget) int { return 4242 }
		cb.checkSSHMasterFn = func(_ context.Context, _ cli.SSHTarget, _ time.Duration) (int, bool) { return 4242, true }
		cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
			f := &fatalableFakeForwarder{fakeDesktopForwarder: newFakeDesktopForwarder(slug, onChange)}
			mu.Lock()
			fwds[slug] = f
			mu.Unlock()
			return f
		}
	})

	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fleet status = %d, want 200", resp.StatusCode)
	}

	var fwd *fatalableFakeForwarder
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		fwd = fwds["alpha"]
		mu.Unlock()
		if fwd != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if fwd == nil {
		t.Fatal("auto-forwarder for alpha was not created")
	}
	select {
	case <-fwd.startCh:
	case <-time.After(3 * time.Second):
		t.Fatal("forwarder did not start")
	}

	// Simulate external logout: API rejects subsequent calls with 401.
	unauth.Store(true)
	_, err := cb.fetchProjects(context.Background(), true)
	if err == nil {
		t.Fatal("expected unauthenticated error from fetchProjects")
	}

	select {
	case <-fwd.stopCh:
	case <-time.After(3 * time.Second):
		t.Fatal("forwarder was not stopped after external logout")
	}
	cb.mu.RLock()
	rtCount := len(cb.runtimes)
	cb.mu.RUnlock()
	if rtCount != 0 {
		t.Fatalf("runtimes remaining = %d, want 0", rtCount)
	}
}

// TestCloudAccountSwitchTearsDownPreviousAccountRuntimes verifies switching
// accounts (e.g. Main -> Smurf-1) tears down the previous account's forwarders
// and clears its cached projects.
func TestCloudAccountSwitchTearsDownPreviousAccountRuntimes(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("REPOSE_TOKEN", "test-cloud-token")

	ready := make(chan struct{})
	var activeUser atomic.Value
	activeUser.Store("user-main")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		uid := activeUser.Load().(string)
		switch r.URL.Path {
		case "/v1/me":
			_, _ = fmt.Fprintf(w, `{"id":%q,"handle":%q,"email":"%s@example.test"}`, uid, uid, uid)
		case "/v1/projects":
			if uid == "user-main" {
				_, _ = w.Write([]byte(`[{"id":"p-main","slug":"main-box","name":"main-box","state":"running"}]`))
			} else {
				_, _ = w.Write([]byte(`[{"id":"p-smurf","slug":"smurf-box","name":"smurf-box","state":"running"}]`))
			}
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var mu sync.Mutex
	fwds := map[string]*fatalableFakeForwarder{}
	_, cb, info, base := startCloudServerConfigured(t, ts.URL+"/v1", ready, func(cb *cloudBackend) {
		cb.ensureSSHFn = func(_ context.Context, _ *cli.Env, p *cli.Project) (cli.SSHTarget, error) {
			return cli.HostSSHTarget(p.Slug), nil
		}
		cb.sshMasterPIDFn = func(_ context.Context, _ cli.SSHTarget) int { return 5151 }
		cb.checkSSHMasterFn = func(_ context.Context, _ cli.SSHTarget, _ time.Duration) (int, bool) { return 5151, true }
		cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
			f := &fatalableFakeForwarder{fakeDesktopForwarder: newFakeDesktopForwarder(slug, onChange)}
			mu.Lock()
			fwds[slug] = f
			mu.Unlock()
			return f
		}
	})

	// Ensure /v1/me is cached for user-main and main-box forwarder starts.
	resp := authedReq(t, http.MethodGet, base+"/desktop/v1/fleet", info.Token, nil)
	_ = resp.Body.Close()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cb.cacheMu.RLock()
		me := cb.cachedMe
		cb.cacheMu.RUnlock()
		mu.Lock()
		f := fwds["main-box"]
		mu.Unlock()
		if me != nil && me.ID == "user-main" && f != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	mainFwd := fwds["main-box"]
	mu.Unlock()
	if mainFwd == nil {
		t.Fatal("main-box forwarder did not start")
	}

	// Account switches to Smurf-1.
	activeUser.Store("user-smurf1")
	cb.refreshMeAsync()

	select {
	case <-mainFwd.stopCh:
	case <-time.After(3 * time.Second):
		t.Fatal("main-box forwarder was not stopped on account switch")
	}
	cb.mu.RLock()
	rtCount := len(cb.runtimes)
	cb.mu.RUnlock()
	if rtCount != 0 {
		t.Fatalf("runtimes remaining after account switch = %d, want 0", rtCount)
	}
}

// TestCloudForwarderFatalAuthLossRechecksDiskAndTearsDown tests both post-logout
// and fast account-switch recovery when a DesktopForwarder reports ErrSSHAuthMissing.
func TestCloudForwarderFatalAuthLossRechecksDiskAndTearsDown(t *testing.T) {
	t.Run("credentials_removed_on_disk", func(t *testing.T) {
		cfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("REPOSE_TOKEN", "")
		writeOIDCCredentialsFile(t, cfgHome, "tok-main")

		ready := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-ready:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/me":
				_, _ = w.Write([]byte(`{"id":"user-main","handle":"main"}`))
			case "/v1/projects":
				_, _ = w.Write([]byte(`[{"id":"p-1","slug":"alpha","name":"alpha","state":"running"},{"id":"p-2","slug":"beta","name":"beta","state":"running"}]`))
			case "/v1/questions":
				_, _ = w.Write([]byte(`[]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer ts.Close()

		var mu sync.Mutex
		fwds := map[string]*fatalableFakeForwarder{}
		_, cb, _, _ := startCloudServerConfigured(t, ts.URL+"/v1", ready, func(cb *cloudBackend) {
			cb.ensureSSHFn = func(_ context.Context, _ *cli.Env, p *cli.Project) (cli.SSHTarget, error) {
				return cli.HostSSHTarget(p.Slug), nil
			}
			cb.sshMasterPIDFn = func(_ context.Context, _ cli.SSHTarget) int { return 6161 }
			cb.checkSSHMasterFn = func(_ context.Context, _ cli.SSHTarget, _ time.Duration) (int, bool) { return 6161, true }
			cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
				f := &fatalableFakeForwarder{fakeDesktopForwarder: newFakeDesktopForwarder(slug, onChange)}
				mu.Lock()
				fwds[slug] = f
				mu.Unlock()
				return f
			}
		})

		_, err := cb.fetchProjects(context.Background(), true)
		if err != nil {
			t.Fatalf("fetchProjects: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			n := len(fwds)
			mu.Unlock()
			if n == 2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		mu.Lock()
		alphaFwd := fwds["alpha"]
		betaFwd := fwds["beta"]
		mu.Unlock()
		if alphaFwd == nil || betaFwd == nil {
			t.Fatalf("expected both forwarders started, got alpha=%v beta=%v", alphaFwd, betaFwd)
		}

		// Simulate `repose logout` removing credentials.json on disk, then alpha
		// forwarder reporting ErrSSHAuthMissing.
		if err := os.Remove(filepath.Join(cfgHome, "repose", "credentials.json")); err != nil {
			t.Fatal(err)
		}
		alphaFwd.triggerFatal(fmt.Errorf("cert removed: %w", cli.ErrSSHAuthMissing))

		// Beta's forwarder must also be torn down and auth source must become "none".
		select {
		case <-betaFwd.stopCh:
		case <-time.After(3 * time.Second):
			t.Fatal("sibling forwarder beta was not torn down after credentials disappeared")
		}
		if _, src := cb.getEnv(); src != "none" {
			t.Fatalf("auth source = %q, want \"none\"", src)
		}
	})

	t.Run("credentials_replaced_by_another_account_on_disk", func(t *testing.T) {
		cfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("REPOSE_TOKEN", "")
		writeOIDCCredentialsFile(t, cfgHome, "tok-main")

		ready := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-ready:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			auth := r.Header.Get("Authorization")
			switch r.URL.Path {
			case "/v1/me":
				if auth == "Bearer tok-smurf1" {
					_, _ = w.Write([]byte(`{"id":"user-smurf1","handle":"smurf1"}`))
				} else {
					_, _ = w.Write([]byte(`{"id":"user-main","handle":"main"}`))
				}
			case "/v1/projects":
				_, _ = w.Write([]byte(`[{"id":"p-1","slug":"alpha","name":"alpha","state":"running"},{"id":"p-2","slug":"beta","name":"beta","state":"running"}]`))
			case "/v1/questions":
				_, _ = w.Write([]byte(`[]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer ts.Close()

		var mu sync.Mutex
		fwds := map[string]*fatalableFakeForwarder{}
		_, cb, _, _ := startCloudServerConfigured(t, ts.URL+"/v1", ready, func(cb *cloudBackend) {
			cb.ensureSSHFn = func(_ context.Context, _ *cli.Env, p *cli.Project) (cli.SSHTarget, error) {
				return cli.HostSSHTarget(p.Slug), nil
			}
			cb.sshMasterPIDFn = func(_ context.Context, _ cli.SSHTarget) int { return 7171 }
			cb.checkSSHMasterFn = func(_ context.Context, _ cli.SSHTarget, _ time.Duration) (int, bool) { return 7171, true }
			cb.newForwarderFn = func(_ cli.SSHTarget, slug string, onChange func([]cli.DesktopForwardEntry, int)) desktopForwarder {
				f := &fatalableFakeForwarder{fakeDesktopForwarder: newFakeDesktopForwarder(slug, onChange)}
				mu.Lock()
				fwds[slug] = f
				mu.Unlock()
				return f
			}
		})

		// Wait for initial cachedMe == user-main and both forwarders started.
		_, err := cb.fetchProjects(context.Background(), true)
		if err != nil {
			t.Fatalf("fetchProjects: %v", err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			cb.cacheMu.RLock()
			me := cb.cachedMe
			cb.cacheMu.RUnlock()
			mu.Lock()
			n := len(fwds)
			mu.Unlock()
			if me != nil && me.ID == "user-main" && n == 2 {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		mu.Lock()
		alphaFwd := fwds["alpha"]
		betaFwd := fwds["beta"]
		mu.Unlock()
		if alphaFwd == nil || betaFwd == nil {
			t.Fatalf("expected both forwarders started, got alpha=%v beta=%v", alphaFwd, betaFwd)
		}

		// Simulate `repose logout && repose login` as Smurf-1 in a terminal, then
		// alpha forwarder hits ErrSSHAuthMissing (wrong principal for main's project).
		writeOIDCCredentialsFile(t, cfgHome, "tok-smurf1")
		alphaFwd.triggerFatal(fmt.Errorf("wrong principal: %w", cli.ErrSSHAuthMissing))

		select {
		case <-betaFwd.stopCh:
		case <-time.After(3 * time.Second):
			t.Fatal("sibling forwarder beta was not torn down after terminal account switch")
		}
	})
}

// TestCloudSSHRateLimitCooldownBlocksAllBackgroundDialsAndMaps429 verifies that
// hitting a gateway rate limit enters a shared cooldown across all machines,
// suppresses auto-forward and workspace SSH dials, and maps to HTTP 429.
func TestCloudSSHRateLimitCooldownBlocksAllBackgroundDialsAndMaps429(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("REPOSE_TOKEN", "test-cloud-token")

	mapped := mapCLIError(fmt.Errorf("Too many authentication attempts: %w", cli.ErrGatewayRateLimited))
	var he *httpError
	if !errors.As(mapped, &he) {
		t.Fatalf("mapped = %T, want *httpError", mapped)
	}
	if he.Status != http.StatusTooManyRequests || he.Code != "rate_limited" {
		t.Fatalf("httpError = %d/%s, want 429/rate_limited", he.Status, he.Code)
	}
	if !cli.IsGatewayRateLimited(mapped) {
		t.Fatal("mapped error lost ErrGatewayRateLimited unwrap chain")
	}

	ready := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/me":
			_, _ = w.Write([]byte(`{"id":"user-1","handle":"me"}`))
		case "/v1/projects":
			_, _ = w.Write([]byte(`[{"id":"p-1","slug":"alpha","name":"alpha","state":"running"},{"id":"p-2","slug":"beta","name":"beta","state":"running"}]`))
		case "/v1/questions":
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	var sshCalls atomic.Int32
	_, cb, _, _ := startCloudServerConfigured(t, ts.URL+"/v1", ready, func(cb *cloudBackend) {
		cb.sshRateLimitCooldown = 5 * time.Second
		cb.autoFwdBackoffMin = 20 * time.Millisecond
		cb.ensureSSHFn = func(_ context.Context, _ *cli.Env, _ *cli.Project) (cli.SSHTarget, error) {
			sshCalls.Add(1)
			return cli.SSHTarget{}, fmt.Errorf("too many auth attempts: %w", cli.ErrGatewayRateLimited)
		}
	})

	// One machine hits gateway rate limit via ensureSSHForProject.
	_, err := cb.ensureSSHForProject(context.Background(), &cli.Project{ID: "p-1", Slug: "alpha", State: "running"})
	if !cli.IsGatewayRateLimited(err) {
		t.Fatalf("ensureSSHForProject err = %v, want rate limited", err)
	}
	if !cb.inSSHRateLimitCooldown() {
		t.Fatal("cloudBackend did not enter sshRateLimitCooldown")
	}

	before := sshCalls.Load()
	// Subsequent fleet reconciles and workspace tunnel warm-ups must NOT dial SSH
	// for any machine while cooldown is active.
	cb.reconcileAutoForward([]cli.Project{
		{ID: "p-1", Slug: "alpha", State: "running"},
		{ID: "p-2", Slug: "beta", State: "running"},
	})
	_, wsErr := cb.startOrJoinWorkspaceTunnelFlight(&cli.Project{ID: "p-2", Slug: "beta", State: "running"})
	if !errors.Is(wsErr, errWorkspaceSSHBackoff) {
		t.Fatalf("workspace tunnel flight during rate-limit cooldown = %v, want errWorkspaceSSHBackoff", wsErr)
	}
	time.Sleep(100 * time.Millisecond)
	if after := sshCalls.Load(); after != before {
		t.Fatalf("background SSH dials fired during rate-limit cooldown: before=%d after=%d", before, after)
	}
}
