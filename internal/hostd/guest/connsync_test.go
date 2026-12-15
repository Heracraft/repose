package guest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/heracraft/repose/internal/connectors"
	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// connSet is two valid deliveries, a relayed one and a local one.
func connSet() []*hostdv1.ConnectorDelivery {
	return []*hostdv1.ConnectorDelivery{{
		Name: "coolify", ConnectorId: "0193d000-0000-7000-8000-000000000001", Kind: "coolify", Transport: "relay", Grant: "live",
		GrantExpiresUnix: time.Now().Add(time.Hour).Unix(), Sealed: []byte("sealed-child"), State: "ok",
	}, {
		Name: "grafana", ConnectorId: "0193d000-0000-7000-8000-000000000002", Kind: "grafana", Transport: "local", Grant: "none", State: "ok",
	}}
}

func connRetryHarness(t *testing.T) *harness {
	t.Helper()
	return newHarnessWith(t, func(c *Config) { c.ConnectorRetry = time.Millisecond }, nil)
}

func (h *harness) createWithConnectors(id string, set []*hostdv1.ConnectorDelivery) {
	h.t.Helper()
	req := createReq(id)
	req.SystemClosure = h.closure
	req.Connectors = set
	h.mustOK(cmd(req))
}

// waitConnectors runs sampler ticks until the guest's guestd holds n
// connectors, or fails the test.
func (h *harness) waitConnectors(id string, n int) {
	h.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		h.m.CollectSamples(context.Background())
		if len(h.guestd(id).Connectors()) == n {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("guestd holds %d connectors after 5 s of ticks, want %d (%d writes)", len(h.guestd(id).Connectors()), n, h.guestd(id).ConnectorWrites())
}

// TestBootConnectorWriteRefusedIsWrittenAgain (ENG-374): guestd refuses
// the boot's WriteConnectors once. The machine still reaches running,
// counts as unwritten, and a sampler tick writes the set; once it lands
// the gauge is back to 0. Before I-1950 the set was never written again.
func TestBootConnectorWriteRefusedIsWrittenAgain(t *testing.T) {
	h := connRetryHarness(t)
	h.gopts.FailOnce = map[string]*guestdv1.Error{"WriteConnectors": {Code: "invalid_argument", Message: "refused once"}}
	h.createWithConnectors(gid1, connSet())
	if g := h.guest(gid1); g.State != StateRunning {
		t.Fatalf("a refused connector write failed the boot: state %q", g.State)
	}
	if n := len(h.guestd(gid1).Connectors()); n != 0 {
		t.Fatalf("guestd holds %d connectors after refusing the write", n)
	}
	h.waitConnectors(gid1, 2)
	h.m.CollectSamples(context.Background())
	if n := testutil.ToFloat64(h.metrics.ConnectorsUnwritten); n != 0 {
		t.Fatalf("repose_host_guest_connectors_unwritten = %v after the set landed", n)
	}
	t.Logf("boot write refused, then %d accepted write; guestd holds %d connectors", h.guestd(gid1).ConnectorWrites(), len(h.guestd(gid1).Connectors()))
}

// TestUnwrittenSetCountsUntilItLands: while guestd keeps refusing, the
// gauge counts the guest and the retries back off rather than run every
// tick.
func TestUnwrittenSetCountsUntilItLands(t *testing.T) {
	h := newHarnessWith(t, func(c *Config) { c.ConnectorRetry = time.Hour }, nil)
	h.gopts.FailOnce = map[string]*guestdv1.Error{"WriteConnectors": {Code: "invalid_argument", Message: "refused once"}}
	h.createWithConnectors(gid1, connSet())
	writes := h.guestd(gid1).ConnectorWrites()
	for range 3 {
		h.m.CollectSamples(context.Background())
	}
	if n := testutil.ToFloat64(h.metrics.ConnectorsUnwritten); n != 1 {
		t.Fatalf("repose_host_guest_connectors_unwritten = %v, want 1", n)
	}
	time.Sleep(50 * time.Millisecond)
	if got := h.guestd(gid1).ConnectorWrites(); got != writes {
		t.Fatalf("ticks inside the back-off wrote %d times", got-writes)
	}
	// A stop ends the retry: the next boot writes the set it starts with.
	h.mustOK(cmd(&hostdv1.StopGuest{GuestId: gid1}))
	h.m.CollectSamples(context.Background())
	if n := testutil.ToFloat64(h.metrics.ConnectorsUnwritten); n != 0 {
		t.Fatalf("a stopped guest still counts as unwritten: %v", n)
	}
}

// TestBadConnectorEntryHeldBack: one entry guestd's rule refuses is held
// back and the rest of the set lands. The log names the connector by id
// and the reason, never by name.
func TestBadConnectorEntryHeldBack(t *testing.T) {
	h := connRetryHarness(t)
	set := connSet()
	set = append(set, &hostdv1.ConnectorDelivery{Name: "githubthree", ConnectorId: "0193d000-0000-7000-8000-000000000003", Kind: "github", Transport: "direct", Grant: "none", State: "ok", DirectOrigin: "https://api.example.com/mcp/"})
	h.createWithConnectors(gid1, set)
	got := h.guestd(gid1).Connectors()
	if len(got) != 2 || got[0].Name != "coolify" || got[1].Name != "grafana" {
		t.Fatalf("guestd holds %v, want coolify and grafana", got)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, `"connector_id":"0193d000-0000-7000-8000-000000000003"`) || !strings.Contains(logs, `"reason":"direct_origin"`) {
		t.Fatalf("the hold-back is not logged by id and reason:\n%s", logs)
	}
	if strings.Contains(logs, "githubthree") {
		t.Fatal("a log line names the connector")
	}
	h.m.CollectSamples(context.Background())
	if n := testutil.ToFloat64(h.metrics.ConnectorsUnwritten); n != 0 {
		t.Fatalf("a set written without its bad entry counts as unwritten: %v", n)
	}
}

// TestSamePushNeitherWritesNorWakes: the api pushes every running
// guest's set on each Hello. The set guestd already holds is not written
// again and does not wake a paused machine; after a hostd restart, which
// holds no set, the push to a paused machine waits for it to run and the
// first tick after the wake writes it.
func TestSamePushNeitherWritesNorWakes(t *testing.T) {
	h := connRetryHarness(t)
	h.createWithConnectors(gid1, connSet())
	writes := h.guestd(gid1).ConnectorWrites()
	h.mustOK(updateConnectors(gid1, connSet()))
	if got := h.guestd(gid1).ConnectorWrites(); got != writes {
		t.Fatalf("the same set was written again (%d writes, want %d)", got, writes)
	}
	h.pauseOK(gid1)
	h.mustOK(updateConnectors(gid1, connSet()))
	if !h.m.Resting(gid1) {
		t.Fatal("the same set woke a paused machine")
	}
	h.restart()
	if err := h.m.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.mustOK(updateConnectors(gid1, connSet()))
	if !h.m.Resting(gid1) {
		t.Fatal("a refill after a hostd restart woke a paused machine")
	}
	h.m.CollectSamples(context.Background())
	if n := testutil.ToFloat64(h.metrics.ConnectorsUnwritten); n != 0 {
		t.Fatalf("a paused machine counts as unwritten: %v", n)
	}
	h.mustOK(cmd(&hostdv1.WakeGuest{GuestId: gid1, Reason: "attach"}))
	before := h.guestd(gid1).ConnectorWrites()
	deadline := time.Now().Add(5 * time.Second)
	for h.guestd(gid1).ConnectorWrites() == before && time.Now().Before(deadline) {
		h.m.CollectSamples(context.Background())
		time.Sleep(20 * time.Millisecond)
	}
	if h.guestd(gid1).ConnectorWrites() == before || len(h.guestd(gid1).Connectors()) != 2 {
		t.Fatalf("the deferred set was not written after the wake: %d writes, %d held", h.guestd(gid1).ConnectorWrites()-before, len(h.guestd(gid1).Connectors()))
	}
	// A changed set still wakes a paused machine: a grant must reach the
	// shim within seconds (I-818).
	h.pauseOK(gid1)
	h.mustOK(updateConnectors(gid1, connSet()[:1]))
	if h.m.Resting(gid1) || len(h.guestd(gid1).Connectors()) != 1 {
		t.Fatalf("a changed set: resting %v, guestd holds %d", h.m.Resting(gid1), len(h.guestd(gid1).Connectors()))
	}
}

// TestGuestdWithoutConnectorsIsNotRetried: a guestd that does not take
// WriteConnectors at all (a frozen Nix base) refuses every write the same
// way. hostd stops for that boot: no write every half hour for the
// machine's life, and the guest does not count toward ConnectorsUnwritten.
func TestGuestdWithoutConnectorsIsNotRetried(t *testing.T) {
	for name, refusal := range map[string]*guestdv1.Error{
		"unimplemented":   {Code: "unimplemented", Message: "connectors are not supported"},
		"unknown request": {Code: "invalid_argument", Message: "guestd protocol version 1 does not know this request"},
	} {
		t.Run(name, func(t *testing.T) {
			h := connRetryHarness(t)
			h.gopts.Fail = map[string]*guestdv1.Error{"WriteConnectors": refusal}
			h.createWithConnectors(gid1, connSet())
			if g := h.guest(gid1); g.State != StateRunning {
				t.Fatalf("state %q", g.State)
			}
			for range 5 {
				h.m.CollectSamples(context.Background())
				time.Sleep(10 * time.Millisecond)
			}
			if n := testutil.ToFloat64(h.metrics.ConnectorsUnwritten); n != 0 {
				t.Fatalf("repose_host_guest_connectors_unwritten = %v for a guestd without connectors", n)
			}
			writes := 0
			for _, k := range h.guestd(gid1).Kinds() {
				if k == "WriteConnectors" {
					writes++
				}
			}
			if writes != 1 {
				t.Fatalf("WriteConnectors sent %d times, want 1 (the boot write)", writes)
			}
		})
	}
}

// TestHostdDataDrivenMetadataAndHoldback verifies that hostd forwards unknown
// connector kinds with metadata intact, detects live metadata-only updates via
// proto.Equal, and holds back an entry with malformed metadata without losing
// valid sibling connectors (DECISIONS I-2097).
func TestHostdDataDrivenMetadataAndHoldback(t *testing.T) {
	h := connRetryHarness(t)
	relayed, hasMCP := true, true
	good := &hostdv1.ConnectorDelivery{
		Name:        "linear",
		ConnectorId: "0193d000-0000-7000-8000-000000000099",
		Kind:        "linear",
		Transport:   "relay",
		Grant:       "none",
		State:       "ok",
		Title:       "Linear",
		Method:      "mint",
		Relayed:     &relayed,
		HasMcp:      &hasMCP,
		Scopes:      []string{"viewer", "editor"},
		Products: []*hostdv1.ConnectorProduct{
			{Name: "issues", Access: []string{"read", "edit"}, Resource: "team", ResourcePattern: `^[a-z0-9-]+$`, ResourceNeeded: true, Fold: true},
		},
	}
	bad := &hostdv1.ConnectorDelivery{
		Name:        "broken-meta",
		ConnectorId: "0193d000-0000-7000-8000-000000000098",
		Kind:        "broken-meta",
		Transport:   "relay",
		Grant:       "none",
		State:       "ok",
		Products: []*hostdv1.ConnectorProduct{
			{Name: "evil", Resource: "x", ResourcePattern: `^a{100}{100}$`},
		},
	}
	h.createWithConnectors(gid1, []*hostdv1.ConnectorDelivery{good, bad})
	got := h.guestd(gid1).Connectors()
	if len(got) != 1 || got[0].GetName() != "linear" || got[0].GetTitle() != "Linear" || len(got[0].GetProducts()) != 1 {
		t.Fatalf("expected only valid linear delivery forwarded, got %+v", got)
	}
	// Identical UpdateConnectors is skipped (connUnchanged).
	writesBefore := h.guestd(gid1).ConnectorWrites()
	if res := h.m.Execute(context.Background(), updateConnectors(gid1, []*hostdv1.ConnectorDelivery{good, bad})); !res.Ok {
		t.Fatalf("identical UpdateConnectors failed: %v", res.Error)
	}
	if h.guestd(gid1).ConnectorWrites() != writesBefore {
		t.Fatalf("identical UpdateConnectors should not rewrite guestd")
	}
	// Adding a new product to linear triggers a live WriteConnectors push.
	goodV2 := &hostdv1.ConnectorDelivery{
		Name:        "linear",
		ConnectorId: "0193d000-0000-7000-8000-000000000099",
		Kind:        "linear",
		Transport:   "relay",
		Grant:       "none",
		State:       "ok",
		Title:       "Linear",
		Method:      "mint",
		Relayed:     &relayed,
		HasMcp:      &hasMCP,
		Scopes:      []string{"viewer", "editor"},
		Products: []*hostdv1.ConnectorProduct{
			{Name: "cycles", Access: []string{"read", "edit"}},
			{Name: "issues", Access: []string{"read", "edit"}, Resource: "team", ResourcePattern: `^[a-z0-9-]+$`, ResourceNeeded: true, Fold: true},
		},
	}
	if res := h.m.Execute(context.Background(), updateConnectors(gid1, []*hostdv1.ConnectorDelivery{goodV2})); !res.Ok {
		t.Fatalf("metadata update failed: %v", res.Error)
	}
	if h.guestd(gid1).ConnectorWrites() != writesBefore+1 {
		t.Fatalf("metadata-only update should trigger WriteConnectors")
	}
	if len(h.guestd(gid1).Connectors()[0].GetProducts()) != 2 {
		t.Fatalf("updated products not delivered to guestd")
	}
}

// TestHostdWideProductsAndLegacyGuestdFallback (DECISIONS I-2337): hostd
// forwards the full 50-product AWS delivery to a current guestd, and falls
// back cleanly to LegacyMaxProducts (32) when an older I-2097 guestd refuses
// with "more than 32 products".
func TestHostdWideProductsAndLegacyGuestdFallback(t *testing.T) {
	awsDef := connectors.Lookup(connectors.KindAWS)
	awsDel := &hostdv1.ConnectorDelivery{
		Name:        "aws",
		ConnectorId: "0193d000-0000-7000-8000-0000000000a1",
		Kind:        string(connectors.KindAWS),
		Transport:   string(connectors.TransportRelay),
		Grant:       connectors.GrantNone,
		State:       connectors.StateOK,
	}
	connectors.FillDeliveryMetadata(awsDel, awsDef)

	// 1. Current guestd receives all products.
	h := connRetryHarness(t)
	h.createWithConnectors(gid1, []*hostdv1.ConnectorDelivery{awsDel})
	got := h.guestd(gid1).Connectors()
	if len(got) != 1 || len(got[0].GetProducts()) != len(awsDef.Products) {
		t.Fatalf("current guestd got %d products, want %d", len(got[0].GetProducts()), len(awsDef.Products))
	}

	// 2. Older I-2097 guestd refusing > 32 products gets trimmed retry automatically.
	h2 := connRetryHarness(t)
	h2.gopts.FailOnce = map[string]*guestdv1.Error{
		"WriteConnectors": {Code: CodeInvalidArgument, Message: "write connectors: aws has more than 32 products"},
	}
	h2.createWithConnectors(gid1, []*hostdv1.ConnectorDelivery{awsDel})
	got2 := h2.guestd(gid1).Connectors()
	if len(got2) != 1 || len(got2[0].GetProducts()) != connectors.LegacyMaxProducts {
		t.Fatalf("legacy guestd fallback got %d products, want %d", len(got2[0].GetProducts()), connectors.LegacyMaxProducts)
	}
}
