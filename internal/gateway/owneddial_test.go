package gateway

import (
	"strings"
	"testing"
	"time"

	fakeapi "github.com/heracraft/repose/internal/fakes/api"
)

// counterByName is the value of an unlabelled counter the gateway's
// registry serves, and whether it serves one by that name at all.
func (h *harness) counterByName(name string) (float64, bool) {
	h.t.Helper()
	families, err := h.reg.Registry().Gather()
	if err != nil {
		h.t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == name && len(f.GetMetric()) == 1 {
			return f.GetMetric()[0].GetCounter().GetValue(), true
		}
	}
	return 0, false
}

// ENG-391 (DECISIONS I-2046): a dial that fails because a customer's own
// host is off, asleep or off the network is not repose's incident, and
// GatewayDialFailing paged for 14 of them during the 2026-12-06 review
// while host-03 and the edge were healthy. A dial to a host repose runs
// still counts in repose_gateway_dial_fail_total, which the page reads;
// a dial to an owned host counts in repose_gateway_owned_dial_fail_total,
// which nothing pages on.
func TestOwnedHostDialFailureDoesNotCountTowardThePage(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	_, key := genKey(t)
	cert := h.userCert(t, key, []string{h.project.ID}, time.Hour)
	failDial := func() {
		t.Helper()
		h.mu.Lock()
		delete(h.dials, h.project.GuestIP+":22") // the host went silent
		h.mu.Unlock()
		c, _, err := h.dial(h.login, cert)
		if err != nil {
			t.Fatalf("auth should succeed before the dial: %v", err)
		}
		if _, errb, _ := run(t, c, "true"); errb == "" {
			t.Fatal("the dial to a silent host succeeded")
		}
		_ = c.Close()
	}

	// The project's host is the customer's own.
	h.api.SetHostOwner(h.project.ID, fakeapi.CannedUser.ID)
	failDial()
	if v, _ := h.counterByName("repose_gateway_dial_fail_total"); v != 0 {
		t.Fatalf("repose_gateway_dial_fail_total %v after an owned host's dial failed, want 0: it pages", v)
	}
	if v, ok := h.counterByName("repose_gateway_owned_dial_fail_total"); !ok || v != 1 {
		t.Fatalf("repose_gateway_owned_dial_fail_total %v (served %v), want 1", v, ok)
	}
	if !strings.Contains(h.logs.String(), `"host_owned":true`) {
		t.Fatalf("the dial_fail line does not say the host is owned:\n%s", h.logs.String())
	}

	// A host repose runs: the page's counter, as before.
	h.api.SetHostOwner(h.project.ID, "")
	h.offset.Add(6) // past the route cache
	failDial()
	if v, _ := h.counterByName("repose_gateway_dial_fail_total"); v != 1 {
		t.Fatalf("repose_gateway_dial_fail_total %v after a hosted dial failed, want 1", v)
	}
	if v, _ := h.counterByName("repose_gateway_owned_dial_fail_total"); v != 1 {
		t.Fatalf("repose_gateway_owned_dial_fail_total %v, want still 1", v)
	}
}
