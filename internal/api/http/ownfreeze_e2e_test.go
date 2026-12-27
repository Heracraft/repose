package httpapi_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/store"
	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
)

// TestOwnHostFreezeEndToEnd verifies the full owned-server freeze lifecycle
// against real Postgres, real HTTP API, real ops.Engine, real hostupdate.Service,
// and hostd over gRPC (DECISIONS I-2722):
//   - POST /projects/{id}/freeze reaches hostd on both TPM and non-TPM owned
//     servers (never stopped early with 409 why_not=no_key), returning real
//     no_tpm / no_tools / off refusals.
//   - PUT /hosts/{id}/freeze delivers SetHostFreeze, hostd sends an immediate
//     Heartbeat, and the PUT response immediately reflects the updated state.
//   - POST /projects/{id}/freeze works immediately after PUT /hosts/{id}/freeze
//     {"freeze":"on"} without waiting for hostd to reconnect.
//   - A host advertising host_freeze alone (without freeze) also passes the API gate.
func TestOwnHostFreezeEndToEnd(t *testing.T) {
	runHost := func(t *testing.T, name string, fakeOpts fakehostd.Options) (*env, string) {
		t.Helper()
		e := newEnvOpts(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, nil, apitest.Options{FakeOpts: fakeOpts})
		ctx, cancel := context.WithCancel(e.h.Ctx)
		go e.h.HostUpdates.Run(ctx)
		t.Cleanup(cancel)

		tok := e.signIn(t, "sub-"+name, name)
		uid := e.exempt(t, "sub-"+name)
		if _, err := e.h.Pool.Exec(e.h.Ctx, "update hosts set owner_account_id = $1, name = $2 where id = $3", uid, name, e.h.HostID); err != nil {
			t.Fatal(err)
		}
		return e, tok
	}

	waitFreezeOp := func(t *testing.T, e *env, r resp) *store.Op {
		t.Helper()
		if r.status != http.StatusAccepted {
			t.Fatalf("POST /freeze: %d %s, want 202", r.status, r.raw)
		}
		return e.waitOp(t, r)
	}

	t.Run("non_tpm_refuses_then_enables_without_reconnect", func(t *testing.T) {
		e, tok := runHost(t, "notpm-host", fakehostd.Options{
			OwnFreezeState: "no_tpm",
			OwnFreezeTPM:   false,
		})

		// GET /hosts exposes freeze.state=no_tpm and freeze.tpm=false.
		hr := e.do(t, tok, "GET", "/hosts", nil)
		if hr.status != http.StatusOK || !strings.Contains(string(hr.raw), `"state":"no_tpm"`) || !strings.Contains(string(hr.raw), `"tpm":false`) {
			t.Fatalf("GET /hosts: %d %s", hr.status, hr.raw)
		}

		// Create two running machines on the owned host.
		r1 := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app-one", "class": "small"})
		if r1.status != http.StatusCreated {
			t.Fatalf("create app-one: %d %s", r1.status, r1.raw)
		}
		if op := e.waitOp(t, r1); op.State != "done" {
			t.Fatalf("create app-one op: %+v", op)
		}
		id1 := r1.body["id"].(string)

		r2 := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app-two", "class": "small"})
		if r2.status != http.StatusCreated {
			t.Fatalf("create app-two: %d %s", r2.status, r2.raw)
		}
		if op := e.waitOp(t, r2); op.State != "done" {
			t.Fatalf("create app-two op: %+v", op)
		}
		id2 := r2.body["id"].(string)

		// Explicit freeze reaches hostd and refuses with no_tpm (not 409 no_key).
		fRef := e.do(t, tok, "POST", "/projects/"+id1+"/freeze", nil)
		opRef := waitFreezeOp(t, e, fRef)
		if opRef.State != "error" || opRef.Error["code"] != "freeze_refused" || opRef.Error["message"] != "no_tpm" {
			t.Fatalf("freeze on no_tpm host: op=%+v, want freeze_refused/no_tpm", opRef)
		}
		errObj := e.h.Engine.FreezeOpError(e.h.Ctx, uuid.MustParse(id1), opRef)
		if errObj == nil || !strings.Contains(errObj.Error(), "notpm-host") || !strings.Contains(errObj.Error(), "--freeze on") {
			t.Fatalf("no_tpm refusal message = %v", errObj)
		}

		// PUT /hosts/{id}/freeze {"freeze":"on"} returns fresh state=on immediately.
		putOn := e.do(t, tok, "PUT", "/hosts/"+e.h.HostID.String()+"/freeze", map[string]any{"freeze": "on"})
		if putOn.status != http.StatusOK {
			t.Fatalf("PUT /freeze on: %d %s", putOn.status, putOn.raw)
		}
		frz, _ := putOn.body["freeze"].(map[string]any)
		if frz["state"] != "on" || frz["choice"] != "on" || frz["tpm"] != false {
			t.Fatalf("PUT /freeze on response = %#v, want state=on choice=on tpm=false", frz)
		}

		// POST /projects/{id}/freeze succeeds immediately WITHOUT hostd reconnecting.
		fOn := e.do(t, tok, "POST", "/projects/"+id1+"/freeze", nil)
		if op := waitFreezeOp(t, e, fOn); op.State != "done" {
			t.Fatalf("freeze after PUT on (no reconnect): op=%+v, want done", op)
		}
		var tier *string
		if err := e.h.Pool.QueryRow(e.h.Ctx, "select resting_tier from projects where id = $1", id1).Scan(&tier); err != nil || tier == nil || *tier != "frozen" {
			t.Fatalf("resting_tier after freeze = %v (%v), want frozen", tier, err)
		}

		// PUT /hosts/{id}/freeze {"freeze":"off"} returns fresh state=off immediately
		// and refuses subsequent freezes with off (not no_key).
		putOff := e.do(t, tok, "PUT", "/hosts/"+e.h.HostID.String()+"/freeze", map[string]any{"freeze": "off"})
		if putOff.status != http.StatusOK {
			t.Fatalf("PUT /freeze off: %d %s", putOff.status, putOff.raw)
		}
		frzOff, _ := putOff.body["freeze"].(map[string]any)
		if frzOff["state"] != "off" || frzOff["choice"] != "off" || frzOff["tpm"] != false {
			t.Fatalf("PUT /freeze off response = %#v, want state=off choice=off tpm=false", frzOff)
		}
		fOff := e.do(t, tok, "POST", "/projects/"+id2+"/freeze", nil)
		opOff := waitFreezeOp(t, e, fOff)
		if opOff.State != "error" || opOff.Error["code"] != "freeze_refused" || opOff.Error["message"] != "off" {
			t.Fatalf("freeze while off: op=%+v, want freeze_refused/off", opOff)
		}
	})

	t.Run("no_tools_returns_real_refusal", func(t *testing.T) {
		e, tok := runHost(t, "notools-host", fakehostd.Options{
			OwnFreezeState: "no_tools",
			OwnFreezeTPM:   false,
		})
		r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app-nt", "class": "small"})
		if r.status != http.StatusCreated {
			t.Fatalf("create: %d %s", r.status, r.raw)
		}
		if op := e.waitOp(t, r); op.State != "done" {
			t.Fatalf("create op: %+v", op)
		}
		id := r.body["id"].(string)
		f := e.do(t, tok, "POST", "/projects/"+id+"/freeze", nil)
		op := waitFreezeOp(t, e, f)
		if op.State != "error" || op.Error["code"] != "freeze_refused" || op.Error["message"] != "no_tools" {
			t.Fatalf("freeze on no_tools host: op=%+v, want freeze_refused/no_tools", op)
		}
	})

	t.Run("host_freeze_feature_satisfies_api_gate_without_freeze_feature", func(t *testing.T) {
		e, tok := runHost(t, "gate-host", fakehostd.Options{
			NoFreeze:       true, // Hello carries host_freeze without freeze
			OwnFreezeState: "no_tpm",
			OwnFreezeTPM:   false,
		})
		r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app-gate", "class": "small"})
		if r.status != http.StatusCreated {
			t.Fatalf("create: %d %s", r.status, r.raw)
		}
		if op := e.waitOp(t, r); op.State != "done" {
			t.Fatalf("create op: %+v", op)
		}
		id := r.body["id"].(string)
		// Reaches hostd -> no_tpm refusal (not 409 no_key).
		f := e.do(t, tok, "POST", "/projects/"+id+"/freeze", nil)
		op := waitFreezeOp(t, e, f)
		if op.State != "error" || op.Error["message"] != "no_tpm" {
			t.Fatalf("freeze with host_freeze only: op=%+v, want no_tpm", op)
		}
		// Enable and freeze immediately without reconnect.
		putOn := e.do(t, tok, "PUT", "/hosts/"+e.h.HostID.String()+"/freeze", map[string]any{"freeze": "on"})
		if putOn.status != http.StatusOK {
			t.Fatalf("PUT /freeze on: %d %s", putOn.status, putOn.raw)
		}
		f2 := e.do(t, tok, "POST", "/projects/"+id+"/freeze", nil)
		if op2 := waitFreezeOp(t, e, f2); op2.State != "done" {
			t.Fatalf("freeze after on (host_freeze only): op=%+v, want done", op2)
		}
	})

	t.Run("tpm_server_reports_tpm_true_and_freezes_immediately", func(t *testing.T) {
		e, tok := runHost(t, "tpm-host", fakehostd.Options{
			OwnFreezeState: "on",
			OwnFreezeTPM:   true,
		})
		hr := e.do(t, tok, "GET", "/hosts", nil)
		if hr.status != http.StatusOK || !strings.Contains(string(hr.raw), `"state":"on"`) || !strings.Contains(string(hr.raw), `"tpm":true`) {
			t.Fatalf("GET /hosts on TPM server: %d %s", hr.status, hr.raw)
		}
		r := e.do(t, tok, "POST", "/projects", map[string]any{"name": "app-tpm", "class": "small"})
		if r.status != http.StatusCreated {
			t.Fatalf("create: %d %s", r.status, r.raw)
		}
		if op := e.waitOp(t, r); op.State != "done" {
			t.Fatalf("create op: %+v", op)
		}
		id := r.body["id"].(string)
		f := e.do(t, tok, "POST", "/projects/"+id+"/freeze", nil)
		if op := waitFreezeOp(t, e, f); op.State != "done" {
			t.Fatalf("freeze on TPM server: op=%+v, want done", op)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			var tier *string
			if err := e.h.Pool.QueryRow(e.h.Ctx, "select resting_tier from projects where id = $1", id).Scan(&tier); err == nil && tier != nil && *tier == "frozen" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("project never reached resting_tier=frozen")
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}
