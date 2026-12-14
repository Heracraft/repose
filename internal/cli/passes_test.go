package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLoginStatusAndHasPlanWithHostedPass(t *testing.T) {
	ends := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/me" {
			_, _ = io.WriteString(w, `{"id":"u","handle":"tim","email":"tim@example.com","billing":{"status":"none","plan":null,"pass":{"plan":"plus","seats":2,"starts_at":"2026-12-13T14:00:00Z","ends_at":"`+ends.Format(time.RFC3339)+`","active":true}},"limits":{"projects":100,"xl":1,"memory_gb":16,"disk_gb":250,"egress_gb":500,"hosts":2147483647}}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	var out bytes.Buffer
	e := &Env{
		Out:    &out,
		ErrOut: &bytes.Buffer{},
		Cfg:    Config{APIURL: srv.URL + "/v1"},
		Client: newClient(srv.URL+"/v1", staticToken("tok")),
	}
	if err := loginStatus(context.Background(), e); err != nil {
		t.Fatalf("loginStatus: %v", err)
	}
	if !strings.Contains(out.String(), "Plus pass until 27 December") {
		t.Fatalf("loginStatus output = %q, want Plus pass until 27 December", out.String())
	}

	me, err := e.Client.GetMe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !hasPlan(me) {
		t.Fatal("hasPlan(me) should be true for an active hosted pass")
	}
}
