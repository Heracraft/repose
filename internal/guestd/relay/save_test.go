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
	r.outbox["wid:@1"] = []*queuedSend{{from: "ws:a", to: "wid:@1", toName: "w1", msgID: "m1", text: "hello", hop: 2, idKey: "k", at: now, recipients: []string{"x"}}}
	r.mail["ws:a"] = []*Event{{Kind: KindMessage, From: "b", MsgID: "m2", Text: "back", at: now, hop: 3, wake: "say-1"}}
	r.subs["wid:@1"] = []sub{{key: "ws:a", msgID: "m1"}}
	r.hops["ws:a"] = 4
	r.Save()
	if st, err := os.Stat(r.saveFile()); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatal(st, err)
	}

	next := New(cfg)
	q, e := next.outbox["wid:@1"], next.mail["ws:a"]
	if len(q) != 1 || q[0].text != "hello" || q[0].hop != 2 || q[0].idKey != "k" || !q[0].at.Equal(now) || q[0].to != "wid:@1" {
		t.Fatalf("%+v", q)
	}
	if len(e) != 1 || e[0].Text != "back" || e[0].hop != 3 || e[0].wake != "" || len(next.subs["wid:@1"]) != 1 || next.hops["ws:a"] != 4 {
		t.Fatalf("%+v", e)
	}
	if again := New(cfg); len(again.outbox) != 0 || len(again.mail) != 0 {
		t.Fatal("it came back a second time")
	}
	r.Save()
	now = now.Add(EventTTL + time.Second)
	if late := New(cfg); len(late.outbox) != 0 {
		t.Fatal("too old, and there all the same")
	}
}
