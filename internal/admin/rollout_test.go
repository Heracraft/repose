package admin_test

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/hostupdate"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/hostrollout"
)

// `repose-admin rollout` signs every change with the channel key, the
// next seq each time, and stores a file hosts verify (DECISIONS I-2064).
func TestRolloutSignsEachStep(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)

	if out, err := run(t, e, "rollout", "start", "2026.12.2"); err == nil {
		t.Fatalf("start before init: %s", out)
	}
	out, err := run(t, e, "rollout", "init")
	if err != nil || !strings.Contains(out, "BEGIN PUBLIC KEY") {
		t.Fatalf("init: %s %v", out, err)
	}
	pub := out[strings.Index(out, "-----BEGIN") : strings.Index(out, "-----END PUBLIC KEY-----")+len("-----END PUBLIC KEY-----")]
	if out, err := run(t, e, "rollout", "init"); err == nil {
		t.Fatalf("a second init replaced the key: %s", out)
	}
	if out, err := run(t, e, "rollout", "start", "2026.12.2"); err == nil || !strings.Contains(err.Error(), "--previous") {
		t.Fatalf("a first start without --previous: %s %v", out, err)
	}

	stored := func() hostrollout.Channel {
		t.Helper()
		v, err := store.Setting(h.Ctx, h.Pool, hostupdate.ChannelSetting)
		if err != nil {
			t.Fatal(err)
		}
		c, err := hostrollout.Parse([]byte(v), pub)
		if err != nil {
			t.Fatalf("the stored channel does not verify against the printed key: %v", err)
		}
		return c
	}
	steps := []struct {
		args  []string
		check func(c hostrollout.Channel) bool
	}{
		{[]string{"start", "2026.12.2", "--previous", "2026.12.1"}, func(c hostrollout.Channel) bool {
			return c.Seq == 1 && c.Target == "2026.12.2" && c.Percent == 5 && c.Previous == "2026.12.1" && c.Floor == "2026.12.1"
		}},
		{[]string{"promote", "--percent", "25"}, func(c hostrollout.Channel) bool { return c.Seq == 2 && c.Percent == 25 }},
		{[]string{"halt"}, func(c hostrollout.Channel) bool { return c.Seq == 3 && c.Halt }},
		{[]string{"resume"}, func(c hostrollout.Channel) bool { return c.Seq == 4 && !c.Halt }},
		{[]string{"promote", "--percent", "100"}, func(c hostrollout.Channel) bool { return c.Percent == 100 }},
		// The next start runs everyone else on the version that reached 100.
		{[]string{"start", "2026.12.3", "--security"}, func(c hostrollout.Channel) bool {
			return c.Target == "2026.12.3" && c.Previous == "2026.12.2" && c.Percent == 5 && c.Security
		}},
		{[]string{"revert"}, func(c hostrollout.Channel) bool {
			return c.Target == "2026.12.2" && c.Percent == 100 && !c.Security
		}},
		{[]string{"floor", "2026.12.2"}, func(c hostrollout.Channel) bool { return c.Floor == "2026.12.2" }},
	}
	for _, s := range steps {
		out, err := run(t, e, append([]string{"rollout"}, s.args...)...)
		if err != nil {
			t.Fatalf("%v: %s %v", s.args, out, err)
		}
		if c := stored(); !s.check(c) {
			t.Fatalf("%v stored %+v", s.args, c)
		}
	}
	if out, err := run(t, e, "rollout", "promote", "--percent", "50"); err == nil {
		t.Fatalf("a promote below the current share: %s", out)
	}
	if out, err := run(t, e, "rollout", "start", "2026.12.4", "--previous", "2026.12.1"); err == nil || !strings.Contains(err.Error(), "below the floor") {
		t.Fatalf("a previous below the floor: %s %v", out, err)
	}
	out, err = run(t, e, "rollout", "show")
	if err != nil || !strings.Contains(out, "target:   2026.12.2") || !strings.Contains(out, "VERSION") {
		t.Fatalf("show: %s %v", out, err)
	}
	var n int
	if err := h.Pool.QueryRow(h.Ctx, "select count(*) from audit_log where action like 'rollout_%'").Scan(&n); err != nil || n != 9 {
		t.Fatalf("audit rows %d (%v), want 9", n, err)
	}
	// Guardrails: cannot lower floor, cannot promote while halted, flags before version work, revert --security sets Security, pubkey prints PEM.
	if out, err := run(t, e, "rollout", "floor", "2026.12.1"); err == nil || !strings.Contains(err.Error(), "cannot lower") {
		t.Fatalf("lowering floor succeeded: %s %v", out, err)
	}
	if out, err := run(t, e, "rollout", "start", "--percent", "10", "2026.12.4"); err != nil {
		t.Fatalf("flags before version: %s %v", out, err)
	}
	if _, err := run(t, e, "rollout", "halt"); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, e, "rollout", "promote", "--percent", "50"); err == nil || !strings.Contains(err.Error(), "halted") {
		t.Fatalf("promote while halted succeeded: %s %v", out, err)
	}
	if _, err := run(t, e, "rollout", "revert", "--security"); err != nil {
		t.Fatal(err)
	}
	if c := stored(); !c.Security || c.Target != "2026.12.2" || c.Percent != 100 {
		t.Fatalf("revert --security stored %+v", c)
	}
	if out, err := run(t, e, "rollout", "pubkey"); err != nil || !strings.Contains(out, "BEGIN PUBLIC KEY") {
		t.Fatalf("pubkey: %s %v", out, err)
	}
}
