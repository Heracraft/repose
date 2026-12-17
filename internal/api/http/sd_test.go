package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/api/store"
)

type sdGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

func TestMetricsHandlerServesMetricsAndSDHosts(t *testing.T) {
	e := newEnv(t)
	ctx := e.h.Ctx
	h := e.srv.MetricsHandler()

	// 1. GET /metrics keeps returning 200 (api -healthcheck and Prometheus scrape).
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want 200", rec.Code)
	}

	// 2. Clear any harness-seeded host to verify empty SD returns [] (not null).
	if _, err := e.h.Pool.Exec(ctx, "update hosts set state = 'retired'"); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sd/hosts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sd/hosts (empty) status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("empty /sd/hosts body = %q, want []", rec.Body.String())
	}

	// 3. Seed fleet hosts across every state plus an owned host and a null-wg_ip host.
	owner := e.h.NewUser("sdowner")
	rows := []struct {
		name     string
		state    string
		wgIP     any
		provider any
		region   any
		sku      any
		ownerID  any
	}{
		{"aws-host-01", "ready", "10.255.0.10", "aws", "us-east-1", "m8i.8xlarge", nil},
		{"azure-host-03", "draining", "10.255.0.11", "azure", "eastus", "Standard_D16s_v7", nil},
		{"metal-host-04", "unreachable", "10.255.0.12", "metal", nil, nil, nil},
		{"joining-host", "registering", "10.255.0.13", "aws", "us-east-1", "m8i.8xlarge", nil},
		{"old-host-01", "retired", "10.255.0.14", "azure", "eastus", "Standard_D16s_v7", nil},
		{"dead-host-02", "lost", "10.255.0.15", "azure", "eastus", "Standard_D16s_v7", nil},
		{"no-wg-host", "ready", nil, "aws", "us-east-1", "m8i.8xlarge", nil},
		{"owned-mac", "ready", "10.255.0.16", "mac", nil, "Mac16,10", owner.ID},
	}
	for _, r := range rows {
		if _, err := e.h.Pool.Exec(ctx,
			`insert into hosts (id, name, state, wg_ip, provider, region, sku, owner_account_id)
			 values ($1, $2, $3, $4, $5, $6, $7, $8)`,
			store.NewID(), r.name, r.state, r.wgIP, r.provider, r.region, r.sku, r.ownerID); err != nil {
			t.Fatal(err)
		}
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sd/hosts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sd/hosts status = %d, want 200", rec.Code)
	}
	var got []sdGroup
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode /sd/hosts JSON: %v (body=%s)", err, rec.Body.String())
	}
	if len(got) != 3 {
		t.Fatalf("got %d target groups, want 3 (ready/draining/unreachable fleet hosts only): %+v", len(got), got)
	}

	// Ordered by name: aws-host-01, azure-host-03, metal-host-04.
	if got[0].Targets[0] != "10.255.0.10" ||
		got[0].Labels["host_id"] != "aws-host-01" ||
		got[0].Labels["provider"] != "aws" ||
		got[0].Labels["region"] != "us-east-1" ||
		got[0].Labels["sku"] != "m8i.8xlarge" {
		t.Fatalf("group[0] = %+v", got[0])
	}
	if got[1].Targets[0] != "10.255.0.11" ||
		got[1].Labels["host_id"] != "azure-host-03" ||
		got[1].Labels["provider"] != "azure" ||
		got[1].Labels["region"] != "eastus" ||
		got[1].Labels["sku"] != "Standard_D16s_v7" {
		t.Fatalf("group[1] = %+v", got[1])
	}
	if got[2].Targets[0] != "10.255.0.12" ||
		got[2].Labels["host_id"] != "metal-host-04" ||
		got[2].Labels["provider"] != "metal" {
		t.Fatalf("group[2] = %+v", got[2])
	}
	if _, ok := got[2].Labels["region"]; ok {
		t.Fatalf("empty region should be omitted, got %+v", got[2].Labels)
	}
	if _, ok := got[2].Labels["sku"]; ok {
		t.Fatalf("empty sku should be omitted, got %+v", got[2].Labels)
	}

	// 4. Non-GET method on /sd/hosts is refused.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sd/hosts", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /sd/hosts status = %d, want 405", rec.Code)
	}
}
