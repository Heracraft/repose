package desktopd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// sizeAPI is an api with one machine, kanali, as far as a size change goes: a
// size changes only while the machine is stopped, and every call that changes
// something is noted in order.
type sizeAPI struct {
	mu    sync.Mutex
	calls []string
	state string
	class string
	sized bool

	refuseSize bool          // the size change answers 402
	refuseBoot bool          // the start answers 503
	failOp     string        // this op ("stop" or "start") ends in error
	blip       bool          // one op read answers a proxy's 502
	stopping   chan struct{} // closed when the stop arrives
	holdStop   chan struct{} // the stop runs until this closes
}

func newSizeAPI(state, class string) *sizeAPI {
	held := make(chan struct{})
	close(held)
	return &sizeAPI{state: state, class: class, sized: true, stopping: make(chan struct{}), holdStop: held}
}

func (a *sizeAPI) noted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *sizeAPI) machine() (state, class string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state, a.class
}

func (a *sizeAPI) projectLocked() map[string]any {
	return map[string]any{
		"id": "p-kanali", "slug": "kanali", "name": "kanali", "state": a.state, "class": a.class,
		"sized": a.sized, "created_at": time.Now().UTC().Format(time.RFC3339),
	}
}

func (a *sizeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	refuse := func(status int, code, msg string, detail map[string]any) {
		answer(status, map[string]any{"error": map[string]any{"code": code, "message": msg, "detail": detail}})
	}
	body, _ := io.ReadAll(r.Body)
	const project = "/v1/projects/p-kanali"
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/me":
		answer(http.StatusOK, map[string]any{"id": "u1", "handle": "dev", "email": "dev@example.com"})
	case "GET /v1/projects":
		answer(http.StatusOK, []any{a.projectLocked()})
	case "GET " + project:
		answer(http.StatusOK, a.projectLocked())
	case "POST " + project + "/stop":
		a.calls = append(a.calls, "stop "+strings.TrimSpace(string(body)))
		a.state = "stopping"
		close(a.stopping)
		answer(http.StatusAccepted, map[string]any{"op_id": "stop"})
	case "PATCH " + project:
		a.calls = append(a.calls, "size "+strings.TrimSpace(string(body)))
		switch {
		case a.state != "stopped":
			refuse(http.StatusConflict, "conflict", "changing the class requires the project to be stopped", nil)
		case a.refuseSize:
			refuse(http.StatusPaymentRequired, "payment_required", "Your Solo plan runs 8 GB at once.", map[string]any{"reason": "plan_limit"})
		default:
			var req struct{ Class string }
			_ = json.Unmarshal(body, &req)
			a.class = req.Class
			answer(http.StatusOK, a.projectLocked())
		}
	case "POST " + project + "/start":
		a.calls = append(a.calls, "start")
		if a.refuseBoot {
			refuse(http.StatusServiceUnavailable, "capacity", "No host has room for it.", nil)
			return
		}
		a.state = "starting"
		answer(http.StatusAccepted, map[string]any{"op_id": "start"})
	case "GET " + project + "/ops/stop", "GET " + project + "/ops/start":
		if a.blip {
			a.blip = false
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, "<html>bad gateway</html>")
			return
		}
		op := strings.TrimPrefix(r.URL.Path, project+"/ops/")
		if op == "stop" {
			select {
			case <-a.holdStop:
			default:
				answer(http.StatusOK, map[string]any{"state": "running"})
				return
			}
		}
		if a.failOp == op {
			a.state = "error"
			answer(http.StatusOK, map[string]any{"state": "error", "error": map[string]any{"code": "internal", "message": "The host did not answer."}})
			return
		}
		a.state = map[string]string{"stop": "stopped", "start": "running"}[op]
		answer(http.StatusOK, map[string]any{"state": "done"})
	case "GET /v1/questions":
		answer(http.StatusOK, []any{})
	default:
		answer(http.StatusOK, map[string]any{})
	}
}

// changeSize asks the daemon for a size as Repose Desktop does.
func changeSize(t *testing.T, api *sizeAPI, size string) (int, MachineActionResponse, ErrorBody) {
	t.Helper()
	ts := httptest.NewServer(api)
	t.Cleanup(ts.Close)
	_, _, info, base := newHookedCloudServer(t, ts.URL+"/v1", nil)
	resp := authedReq(t, http.MethodPost, base+"/desktop/v1/machines/kanali/size", info.Token, MachineActionRequest{Size: size})
	var out struct {
		MachineActionResponse
		Error ErrorBody `json:"error"`
	}
	decodeResp(t, resp, &out)
	return resp.StatusCode, out.MachineActionResponse, out.Error
}

const stopCall = `stop {"snapshot":false}`

func TestChangeSizeOfARunningMachine(t *testing.T) {
	api := newSizeAPI("running", "small")
	api.blip = true // the api is away for a moment while the machine stops
	status, out, refusal := changeSize(t, api, "large")
	if status != http.StatusOK {
		t.Fatalf("status = %d, error = %+v", status, refusal)
	}
	want := []string{stopCall, `size {"class":"large"}`, "start"}
	if got := api.noted(); !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	if m := out.Machine; m.Size != "large" || m.MemoryMB != 8192 || m.State != "running" || out.OpID != "start" {
		t.Fatalf("answer = size %q, %d MB, state %q, op %q", m.Size, m.MemoryMB, m.State, out.OpID)
	}
}

func TestChangeSizeOfAStoppedMachineLeavesItStopped(t *testing.T) {
	api := newSizeAPI("stopped", "large")
	status, out, refusal := changeSize(t, api, "tiny")
	if status != http.StatusOK {
		t.Fatalf("status = %d, error = %+v", status, refusal)
	}
	if got, want := api.noted(), []string{`size {"class":"tiny"}`}; !slices.Equal(got, want) {
		t.Fatalf("calls = %q, want %q", got, want)
	}
	if m := out.Machine; m.Size != "tiny" || m.State != "stopped" {
		t.Fatalf("answer = size %q, state %q", m.Size, m.State)
	}
}

// Nothing is stopped for a size that cannot be had, or that it has already.
func TestChangeSizeStopsNothingItCannotChange(t *testing.T) {
	owned := newSizeAPI("running", "large")
	owned.sized = false
	for name, tc := range map[string]struct {
		api    *sizeAPI
		size   string
		status int
		says   string
	}{
		"no such size":   {newSizeAPI("running", "small"), "huge", http.StatusBadRequest, "Size must be"},
		"no size":        {newSizeAPI("running", "small"), "", http.StatusBadRequest, "Size must be"},
		"its own size":   {newSizeAPI("running", "small"), "small", http.StatusOK, ""},
		"still starting": {newSizeAPI("starting", "small"), "large", http.StatusConflict, "kanali is starting."},
		"on an own host": {owned, "small", http.StatusConflict, "host of your own"},
	} {
		t.Run(name, func(t *testing.T) {
			status, _, refusal := changeSize(t, tc.api, tc.size)
			if status != tc.status || !strings.Contains(refusal.Message, tc.says) {
				t.Errorf("status = %d, message = %q, want %d and %q", status, refusal.Message, tc.status, tc.says)
			}
			if got := tc.api.noted(); len(got) != 0 {
				t.Errorf("calls = %q, want none", got)
			}
		})
	}
}

// A size the api refuses after the stop puts the machine back as it was.
func TestChangeSizeRefusedStartsTheMachineAgain(t *testing.T) {
	api := newSizeAPI("running", "small")
	api.refuseSize = true
	status, _, refusal := changeSize(t, api, "xl")
	if status != http.StatusPaymentRequired || refusal.Code != "payment_required" || refusal.Detail["reason"] != "plan_limit" {
		t.Fatalf("status = %d, error = %+v, want the api's refusal", status, refusal)
	}
	if refusal.Message != "Your Solo plan runs 8 GB at once." {
		t.Errorf("message = %q", refusal.Message)
	}
	if state, class := api.machine(); state != "running" || class != "small" {
		t.Errorf("machine is %s and %s, want running and small", state, class)
	}
}

// A change that fails part way says where it left the machine.
func TestChangeSizeSaysWhereItStopped(t *testing.T) {
	t.Run("the stop failed", func(t *testing.T) {
		api := newSizeAPI("running", "small")
		api.failOp = "stop"
		status, _, refusal := changeSize(t, api, "large")
		if want := "kanali did not finish stopping, so it is still small. The host did not answer."; status < 500 || refusal.Message != want {
			t.Errorf("status = %d, message = %q, want %q", status, refusal.Message, want)
		}
		if got, want := api.noted(), []string{stopCall}; !slices.Equal(got, want) {
			t.Errorf("calls = %q, want %q", got, want)
		}
	})
	t.Run("the start failed", func(t *testing.T) {
		api := newSizeAPI("running", "small")
		api.failOp = "start"
		status, _, refusal := changeSize(t, api, "large")
		if want := "kanali is large now, but it did not finish starting. The host did not answer."; status < 500 || refusal.Message != want {
			t.Errorf("status = %d, message = %q, want %q", status, refusal.Message, want)
		}
	})
	t.Run("refused, and the start too", func(t *testing.T) {
		api := newSizeAPI("running", "small")
		api.refuseSize, api.refuseBoot = true, true
		status, _, refusal := changeSize(t, api, "xl")
		if want := "kanali is still small, and it did not start again. Your Solo plan runs 8 GB at once."; status != http.StatusPaymentRequired || refusal.Message != want {
			t.Errorf("status = %d, message = %q, want %q", status, refusal.Message, want)
		}
	})
}

// A request that goes away after the stop does not leave the machine off.
func TestChangeSizeFinishesWithoutItsRequest(t *testing.T) {
	api := newSizeAPI("running", "small")
	hold := make(chan struct{})
	api.holdStop = hold
	ts := httptest.NewServer(api)
	defer ts.Close()
	_, _, info, base := newHookedCloudServer(t, ts.URL+"/v1", nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/desktop/v1/machines/kanali/size", strings.NewReader(`{"size":"large"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Content-Type", "application/json")
	gone := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		gone <- err
	}()
	select {
	case <-api.stopping:
	case <-time.After(5 * time.Second):
		t.Fatal("the machine was never stopped")
	}
	cancel()
	if err := <-gone; err == nil {
		t.Fatal("the request was answered before it went away")
	}
	close(hold)

	deadline := time.Now().Add(10 * time.Second)
	for {
		state, class := api.machine()
		if state == "running" && class == "large" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("machine is %s and %s after its request went away, want running and large", state, class)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestDemoChangeSize(t *testing.T) {
	d := newDemoBackend("test", NewEventHub())
	defer d.Close()
	res, err := d.MachineAction(context.Background(), "kanali", "size", MachineActionRequest{Size: "xl"})
	if err != nil {
		t.Fatal(err)
	}
	if m := res.Machine; m.Size != "xl" || m.MemoryMB != 16384 {
		t.Errorf("size = %q, %d MB", m.Size, m.MemoryMB)
	}
	if _, err := d.MachineAction(context.Background(), "kanali", "size", MachineActionRequest{Size: "huge"}); err == nil {
		t.Error("a size no machine has was taken")
	}
}
