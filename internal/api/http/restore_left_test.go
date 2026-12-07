package httpapi_test

import (
	"fmt"
	"testing"
)

// TestRestoreNamesWhatStaysBehind is ENG-411: a project destroyed and
// restored came back without its secrets and triggers, and nothing said
// so. Both restores as a new project name what the source keeps: its
// secrets and triggers by name, never a value.
func TestRestoreNamesWhatStaysBehind(t *testing.T) {
	e := newEnv(t)
	tok := e.signIn(t, "sub-left", "left")
	if _, err := e.h.Pool.Exec(e.h.Ctx, "update users set has_card = true where logto_sub = 'sub-left'"); err != nil {
		t.Fatal(err)
	}
	r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "age", "class": "large"})
	if r.status != 201 {
		t.Fatalf("create: %d %s", r.status, r.raw)
	}
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("create op: %+v", op.Error)
	}
	pid := r.body["id"].(string)
	for _, n := range []string{"REVIEW_S", "REVIEW_A"} {
		if r := e.do(t, tok, "PUT", "/projects/"+pid+"/secrets/"+n, map[string]any{"value": "dg=="}); r.status != 200 {
			t.Fatalf("secret %s: %d %s", n, r.status, r.raw)
		}
	}
	if r := e.do(t, tok, "POST", "/projects/"+pid+"/triggers", map[string]any{"name": "nightly", "kind": "schedule", "spec": "daily 02:00", "zone": "UTC", "prompt_path": "PROMPT.md"}); r.status != 201 {
		t.Fatalf("trigger: %d %s", r.status, r.raw)
	}
	e.h.WaitFor("secret ops", func() bool {
		var n int
		err := e.h.Pool.QueryRow(e.h.Ctx, "select count(*) from ops where project_id = $1 and state in ('pending', 'running')", pid).Scan(&n)
		return err == nil && n == 0
	})
	want := "map[secrets:[REVIEW_A REVIEW_S] triggers:[nightly]]"

	snaps := e.do(t, tok, "POST", "/projects/"+pid+"/snapshots", nil)
	if op := e.waitOp(t, snaps); op.State != "done" {
		t.Fatalf("snapshot: %+v", op.Error)
	}
	list := e.do(t, tok, "GET", "/projects/"+pid+"/snapshots", nil)
	sid := list.list[0].(map[string]any)["id"].(string)
	r = e.do(t, tok, "POST", "/projects/"+pid+"/snapshots/"+sid+"/restore", map[string]any{"as_new_project": "age-copy"})
	if r.status != 202 || fmt.Sprint(r.body["not_restored"]) != want {
		t.Fatalf("restore as new: %d %s, want not_restored %s", r.status, r.raw, want)
	}
	e.waitOp(t, r)

	r = e.do(t, tok, "DELETE", "/projects/"+pid, nil)
	if op := e.waitOp(t, r); op.State != "done" {
		t.Fatalf("destroy: %+v", op.Error)
	}
	r = e.do(t, tok, "POST", "/projects/restore", map[string]any{"slug": "age"})
	if r.status != 202 || fmt.Sprint(r.body["not_restored"]) != want {
		t.Fatalf("restore: %d %s, want not_restored %s", r.status, r.raw, want)
	}
	e.waitOp(t, r)
	if s := e.do(t, tok, "GET", "/projects/"+r.body["project_id"].(string)+"/secrets", nil); s.status != 200 || len(s.list) != 0 {
		t.Fatalf("restored project's secrets: %d %s", s.status, s.raw)
	}
}
