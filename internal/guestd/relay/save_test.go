package relay

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWhatWaitsIsThereForTheNextGuestd(t *testing.T) {
	ids := filepath.Join(t.TempDir(), "relay-ids.json")
	now := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	cfg := Config{IDsFile: ids, Now: func() time.Time { return now }}
	r := New(cfg)
	r.outbox["wid:@1"] = []*queuedSend{{from: "ws:a", to: "wid:@1", toName: "w1", msgID: "m1", text: "hello", idKey: "k", at: now, recipients: []string{"x"}}}
	r.mail["ws:a"] = []*Event{{Kind: KindMessage, From: "b", MsgID: "m2", Text: "back", at: now, fromBroadcast: true, wake: "say-1"}}
	r.subs["wid:@1"] = []sub{{key: "ws:a", msgID: "m1"}}
	r.spawnDepth["ws:a"] = 2
	r.Save()
	if st, err := os.Stat(r.saveFile()); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}

	next := New(cfg)
	q, e := next.outbox["wid:@1"], next.mail["ws:a"]
	if len(q) != 1 || q[0].text != "hello" || q[0].idKey != "k" || !q[0].at.Equal(now) || q[0].to != "wid:@1" {
		t.Fatalf("%+v", q)
	}
	if len(e) != 1 || e[0].Text != "back" || !e[0].fromBroadcast || e[0].wake != "" || len(next.subs["wid:@1"]) != 1 || next.spawnDepth["ws:a"] != 2 {
		t.Fatalf("%+v (spawnDepth=%v)", e, next.spawnDepth)
	}
	if again := New(cfg); len(again.outbox) != 0 || len(again.mail) != 0 {
		t.Fatal("it came back a second time")
	}

	// Legacy relay-waiting.json containing hops from an older guestd loads cleanly and ignores hops.
	legacy := `{"version":1,"at":"2026-12-25T00:00:00Z","hops":{"ws:a":6},"subs":{"wid:@1":[{"Key":"ws:a","MsgID":"m1"}]}}`
	if err := os.WriteFile(r.saveFile(), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	upgraded := New(cfg)
	if len(upgraded.subs["wid:@1"]) != 1 || len(upgraded.spawnDepth) != 0 {
		t.Fatalf("legacy load failed: subs=%+v spawnDepth=%+v", upgraded.subs, upgraded.spawnDepth)
	}

	r.Save()
	now = now.Add(EventTTL + time.Second)
	if late := New(cfg); len(late.outbox) != 0 {
		t.Fatal("too old, and there all the same")
	}
}
