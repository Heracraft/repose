package sample

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestTmuxCallsCarryAUTF8Locale (customer review P3-4): tmux prints the
// tab between list-windows fields as `_` in the POSIX locale, so every
// read guestd makes would fail to split on a guest whose LANG is not set
// in guestd's environment. guestd sets the locale for its tmux calls
// itself.
func TestTmuxCallsCarryAUTF8Locale(t *testing.T) {
	w, run, _, _, _ := newWatcherFixture(t, nil)
	t.Setenv("LANG", "")
	run.Match["list-windows"] = tmuxOutput()
	w.Refresh(context.Background())
	seen := 0
	for _, c := range run.Calls() {
		if len(c.Argv) == 0 || c.Argv[0] != "tmux" {
			continue
		}
		seen++
		if !slices.Contains(c.Env, "LC_ALL=C.UTF-8") {
			t.Errorf("%s ran without a UTF-8 locale: env %v", strings.Join(c.Argv[:2], " "), c.Env)
		}
	}
	if seen == 0 {
		t.Fatal("the refresh made no tmux call")
	}
}
