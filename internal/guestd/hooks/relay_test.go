package hooks

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/guestd/relay"
)

type fakeRelay struct {
	pids []int
	sent relay.SendRequest
}

func (f *fakeRelay) List(pid int) ([]relay.Agent, error) {
	f.pids = append(f.pids, pid)
	return []relay.Agent{{ID: "a1", Agent: "codex", Name: "w2"}}, nil
}

func (f *fakeRelay) Send(_ context.Context, pid int, req relay.SendRequest) (relay.SendResult, error) {
	f.pids = append(f.pids, pid)
	f.sent = req
	if req.To == "nobody" {
		return relay.SendResult{}, &relay.Refusal{Code: "not_found", Message: "no agent nobody on this machine"}
	}
	return relay.SendResult{MsgID: "m1", To: "a1", State: "delivered"}, nil
}

func (f *fakeRelay) Wait(_ context.Context, pid int, _ relay.WaitRequest) (relay.Event, error) {
	f.pids = append(f.pids, pid)
	return relay.Event{Kind: relay.KindTimeout}, nil
}

// I-1786: the relay's routes are named from the caller's peer
// credentials, and a refusal is a 409 with its code and sentence.
func TestRelayRoutesNameTheCallerByItsCredentials(t *testing.T) {
	s, _, c := newHookServer(t, nil)
	resp, err := c.Get("http://guestd/relay/agents")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("without a relay the route answered 200")
	}

	f := &fakeRelay{}
	s.SetRelay(f)
	resp, err = c.Get("http://guestd/relay/agents")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Agents []relay.Agent `json:"agents"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(list.Agents) != 1 || list.Agents[0].ID != "a1" {
		t.Fatalf("list: %d %+v", resp.StatusCode, list)
	}

	resp, err = c.Post("http://guestd/relay/send", "application/json", strings.NewReader(`{"to":"nobody","text":"hi"}`))
	if err != nil {
		t.Fatal(err)
	}
	var ref relay.Refusal
	_ = json.NewDecoder(resp.Body).Decode(&ref)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || ref.Code != "not_found" || ref.Message != "no agent nobody on this machine" {
		t.Fatalf("refusal: %d %+v", resp.StatusCode, ref)
	}

	resp, err = c.Post("http://guestd/relay/wait", "application/json", strings.NewReader(`{"timeout_s":1}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("wait: %d", resp.StatusCode)
	}
	for _, pid := range f.pids {
		if pid != os.Getpid() {
			t.Fatalf("caller pid %d, want this process %d (SO_PEERCRED)", pid, os.Getpid())
		}
	}
	if f.sent.Text != "hi" {
		t.Fatalf("sent = %+v", f.sent)
	}
}
