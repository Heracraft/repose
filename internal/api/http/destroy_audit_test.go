package httpapi_test

import (
	"encoding/json"
	"testing"
)

// TestDestroyIsAudited (ENG-133): every DELETE /projects/:id writes a
// project_destroy row naming the account and, when an API token made the
// call, the token, so a destroy one agent ran is told apart from the
// owner's. Ids only: no handle, no email, no project name.
func TestDestroyIsAudited(t *testing.T) {
	e := newEnv(t)
	login := e.signIn(t, "sub-rm", "rmuser")
	var ids []string
	for _, name := range []string{"pa", "pb"} {
		r := e.do(t, login, "POST", "/projects", map[string]any{"name": name, "class": "small"})
		ids = append(ids, r.body["id"].(string))
		e.waitOp(t, r)
	}
	r := e.do(t, login, "POST", "/me/tokens", map[string]any{"name": "agent", "scopes": []string{"projects"}})
	if r.status != 201 {
		t.Fatalf("mint: %d %s", r.status, r.raw)
	}
	secret, tokenID := r.body["token"].(string), r.body["id"].(string)
	me := e.do(t, login, "GET", "/me", nil)
	userID := me.body["id"].(string)

	for i, who := range []string{login, secret} {
		r := e.do(t, who, "DELETE", "/projects/"+ids[i], nil)
		if r.status != 202 {
			t.Fatalf("destroy %d: %d %s", i, r.status, r.raw)
		}
		opID := r.body["op_id"].(string)
		var actor string
		var raw []byte
		if err := e.h.Pool.QueryRow(t.Context(), "select actor, detail::text from audit_log where action = 'project_destroy' and target = $1", ids[i]).Scan(&actor, &raw); err != nil {
			t.Fatalf("no project_destroy row for %s: %v", ids[i], err)
		}
		var d map[string]any
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		if actor != "user:"+userID || d["op_id"] != opID || d["state"] == nil {
			t.Fatalf("row %d: actor %q detail %s", i, actor, raw)
		}
		wantVia, wantToken := "login", any(nil)
		if who == secret {
			wantVia, wantToken = "token", tokenID
		}
		if d["via"] != wantVia || d["token_id"] != wantToken {
			t.Fatalf("row %d: via %v token_id %v, want %v %v", i, d["via"], d["token_id"], wantVia, wantToken)
		}
		for _, v := range d {
			if s, ok := v.(string); ok && (s == "rmuser" || s == "pa" || s == "pb") {
				t.Fatalf("detail carries a name: %s", raw)
			}
		}
		t.Logf("destroy by %s: actor %s detail %s", wantVia, actor, raw)
	}
}
