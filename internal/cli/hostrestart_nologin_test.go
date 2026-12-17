//go:build !desktopd

package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// With nobody logged in at the Mac and one machine parked already, the
// refused restart cannot run the saved machine again until someone logs
// in, and the answer said "once this Mac's screen is unlocked", which a
// user with no session cannot act on (day-2 review of I-2006).
func TestHostRestartWithNobodyLoggedInSaysWhenTheSavedMachinesRun(t *testing.T) {
	sock, _ := fakeHostd(t, []map[string]any{
		{"guest_id": "g-a", "project": "e2e-a", "outcome": "skipped", "reason": "guest already parked"},
		{"guest_id": "g-b", "project": "e2e-b", "outcome": "skipped", "reason": "nobody is logged in at this Mac"},
	}, []map[string]any{{"guest_id": "g-a", "outcome": "held"}})
	restarted := restartWith(t, sock)
	err := HostRestartCmd(context.Background(), &Env{ErrOut: &bytes.Buffer{}}, false)
	if err == nil || *restarted {
		t.Fatalf("err %v restarted %v", err, *restarted)
	}
	t.Logf("answer: %s", err)
	if strings.Contains(err.Error(), "unlocked") || !strings.Contains(err.Error(), "logs in") {
		t.Fatalf("answer %q", err.Error())
	}
}
