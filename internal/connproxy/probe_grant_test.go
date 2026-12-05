package connproxy

import (
	"strings"
	"testing"
	"time"

	"github.com/heracraft/repose/internal/connectors"
	cpc "github.com/heracraft/repose/internal/connproxyclient"
)

// TestProbeOtherGrantsOKMasksDeadChild (cr-cn-proxy round 2): the
// "401 within 2 min of a 2xx" rule is keyed by connector, not by the
// credential. For a minted kind each grant's child carries its own token.
// One grant's live token keeps every other grant's dead token reading as
// "the path refused this request": no connector_broken, no auth_failed.
func TestProbeOtherGrantsOKMasksDeadChild(t *testing.T) {
	h := &hostile{}
	r := newRig(t, h)
	good := r.child(nil)
	if w := r.do("POST", "/r/"+conn1+"/mcp", good, nil); w.Code != 200 {
		t.Fatalf("good: %d %s", w.Code, w.Body)
	}
	dead, err := r.ring.MakeChild(cpc.Binding{AccountID: acct, ProjectID: proj, GuestID: guest1, ConnectorID: conn1, GrantID: "0193e000-0000-7000-8000-0000000000ff"}, 0,
		r.up.URL, connectors.InjectSpec{Header: "Authorization", Fmt: "Bearer %s", Token: "deleted-minted-token"}, r.clock())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		r.advance(90 * time.Second)
		r.setState(cpc.State{Placements: []cpc.Placement{{GuestID: guest1, HostID: hostA}}})
		_ = r.do("POST", "/r/"+conn1+"/mcp", good, nil) // another session keeps working
		w := r.do("POST", "/r/"+conn1+"/mcp", dead.Child, nil)
		t.Logf("after %ds: dead child -> %d %s", (i+1)*90, w.Code, strings.TrimSpace(w.Body.String()))
		if strings.Contains(w.Body.String(), "connector_broken") {
			return
		}
	}
	time.Sleep(100 * time.Millisecond)
	t.Fatalf("a dead child token read as a path refusal for 7.5 min while another grant worked; auth_failed events: %d", len(r.ev.all()))
}
