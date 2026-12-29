package workspace

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetBrowserStatusPassive(t *testing.T) {
	home := t.TempDir()
	srv := NewServer(Config{
		HomeDir:  home,
		RepoRoot: home,
		Demo:     true,
		Mode:     "local",
	})
	t.Cleanup(func() { srv.Close() })

	// Spin up a loopback TCP listener standing in for Chromium's backend CDP port.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.cdpPort = ln.Addr().(*net.TCPAddr).Port

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	local := srv.fleet.LocalSlug()

	fetchStatus := func(machine string) (int, BrowserStatusResponse) {
		t.Helper()
		resp, err := http.Get(ts.URL + "/api/v1/machines/" + machine + "/browser/status")
		if err != nil {
			t.Fatalf("GET browser/status(%s): %v", machine, err)
		}
		defer func() { _ = resp.Body.Close() }()
		var out BrowserStatusResponse
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				t.Fatalf("decode browser/status(%s): %v", machine, err)
			}
		}
		return resp.StatusCode, out
	}

	// While backend listener is open, status reports available: true, running: true.
	code, st := fetchStatus(local)
	if code != http.StatusOK || !st.Available || !st.Running {
		t.Fatalf("running browser status = (%d, %+v), want (200, available=true running=true)", code, st)
	}

	// Once Chromium closes its last window and releases the backend port,
	// status reports available: true, running: false without activating anything.
	_ = ln.Close()
	code, st = fetchStatus(local)
	if code != http.StatusOK || !st.Available || st.Running {
		t.Fatalf("stopped browser status = (%d, %+v), want (200, available=true running=false)", code, st)
	}

	// Hook override works deterministically.
	srv.browserRunningFn = func(context.Context) bool { return true }
	code, st = fetchStatus(local)
	if code != http.StatusOK || !st.Running {
		t.Fatalf("hooked browser status = (%d, %+v), want running=true", code, st)
	}

	// Remote demo machine reports available: false, running: false.
	code, st = fetchStatus("billing-api")
	if code != http.StatusOK || st.Available || st.Running || st.Reason == "" {
		t.Fatalf("remote browser status = (%d, %+v), want available=false running=false with reason", code, st)
	}

	// Unknown machine returns 404.
	code, _ = fetchStatus("does-not-exist")
	if code != http.StatusNotFound {
		t.Fatalf("unknown machine status code = %d, want 404", code)
	}
}
