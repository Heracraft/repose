package ops_test

import (
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/ops"
)

// The newest line of the running create's log says how much of the base is
// there; any other line, and 100%, say that nothing waits for it (I-2677).
func TestBaseDownloadIsTheNewestLogLine(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	u := h.NewUser("bd")
	p := h.NewProject(u, "bd", "large")
	pid := p.ID
	op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindCreate, ProjectID: &pid, Phases: ops.PlanCreate()}))
	if _, err := h.Pool.Exec(h.Ctx, "update ops set state = 'running' where id = $1", op.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Pool.Exec(h.Ctx, "delete from build_logs where op_id = $1", op.ID); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		line string
		pct  int
		ok   bool
	}{{"downloading the base 7%", 7, true}, {"downloading the base 62%", 62, true}, {"downloading the base 100%", 0, false}, {"installing go", 0, false}} {
		if _, err := h.Pool.Exec(h.Ctx, "insert into build_logs (op_id, seq, line) values ($1, $2, $3)", op.ID, i+1, c.line); err != nil {
			t.Fatal(err)
		}
		pct, ok, err := ops.BaseDownload(h.Ctx, h.Pool, pid)
		if err != nil || ok != c.ok || ok && pct != c.pct {
			t.Errorf("%q: %d %v %v", c.line, pct, ok, err)
		}
	}
}

// A base that did not reach the user's own host names it and the one thing
// to do, from this hostd's codes and an older one's text (I-2677).
func TestABaseThatDidNotArriveNamesTheHost(t *testing.T) {
	for _, c := range []struct{ code, msg, want string }{
		{"base_download_failed", "x", "internet connection"},
		{"base_no_room", "x", "disk space"},
		{"internal", "base image fetch failed: Get \"https://github.com/x\": EOF", "internet connection"},
		{"internal", "base image fetch failed: base image v, rootfs.erofs: the server answered 404", ""},
	} {
		h := apitest.New(t, apitest.Options{})
		u := h.NewUser("bf")
		p := h.NewProject(u, "bf", "large")
		pid := p.ID
		if _, err := h.Pool.Exec(h.Ctx, "update hosts set owner_account_id = $1, name = 'mini' where id = $2", u.ID, h.HostID); err != nil {
			t.Fatal(err)
		}
		h.Fake.SetFail("CreateGuest", c.code)
		h.Fake.SetFailMessage("CreateGuest", c.msg)
		op := h.WaitOp(h.Enqueue(ops.NewOp{Kind: ops.KindCreate, ProjectID: &pid, Phases: ops.PlanCreate()}))
		if op.State != "error" {
			t.Fatalf("%s: %s", c.code, op.State)
		}
		m, _ := op.Error["message"].(string)
		if strings.Contains(m, "mini") != (c.want != "") || !strings.Contains(m, c.want) || strings.Contains(m, "github.com") || strings.Contains(m, "404") {
			t.Errorf("%s: %q", c.code, m)
		}
	}
}
