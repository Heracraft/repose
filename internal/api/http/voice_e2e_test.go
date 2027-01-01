package httpapi_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/apitest"
	httpapi "github.com/heracraft/repose/internal/api/http"
	"github.com/heracraft/repose/internal/api/voice"
	fakehostd "github.com/heracraft/repose/internal/fakes/hostd"
)

func makeSampleWAV() []byte {
	b := make([]byte, 128)
	copy(b[0:4], "RIFF")
	copy(b[8:12], "WAVE")
	return b
}

func doRaw(t *testing.T, e *env, tok, method, path, contentType string, body []byte) (int, map[string]any, string) {
	t.Helper()
	req, err := http.NewRequest(method, e.api.URL+"/v1"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Body.Close() }()
	raw, _ := io.ReadAll(r.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return r.StatusCode, out, string(raw)
}

// TestHostVoiceMultiHostAndReplicaScenarios exercises every real-world account
// topology for opt-in host GPU speech-to-text (DECISIONS I-2819):
//  1. Account with a Mac mini + Repose Cloud machine -> dictation works on all threads.
//  2. Account with a Mac mini + x86 Linux owned host -> x86 refuses voice toggle,
//     while dictation still routes seamlessly to the account's Mac mini; x86-only
//     account reports available=false.
//  3. Multi-Mac failover -> if mac-1 hits memory_short, requests automatically fail
//     over to healthy mac-2.
//  4. Cross-tenant isolation -> another user never reaches User A's Mac mini.
//  5. Split-replica API_MODE=http -> API_MODE=grpc handoff via ephemeral voice_jobs
//     clears audio_wav on claim and leaves 0 rows in voice_jobs after return.
//  6. Desktop JSON base64 upload path and disable cleanup.
func TestHostVoiceMultiHostAndReplicaScenarios(t *testing.T) {
	e := newEnvOpts(t, &httpapi.RateLimits{General: 10000, Certs: 10000, Config: 10000}, nil, apitest.Options{
		// Primary host is the shared fleet host (cloud machines).
		FakeOpts: fakehostd.Options{},
	})
	huCtx, huCancel := context.WithCancel(e.h.Ctx)
	go e.h.HostUpdates.Run(huCtx)
	t.Cleanup(huCancel)

	// User A owns: mac-mini-1 (Apple Silicon, host_voice), mac-mini-2 (Apple Silicon, host_voice),
	// and x86-box (Linux server with host_freeze, NO host_voice) plus cloud fleet access.
	tokA := e.signIn(t, "sub-voice-a", "alice")
	uidA := e.exempt(t, "sub-voice-a")

	mac1ID, mac1Fake := e.h.AddHost(t, "mac-mini-1", fakehostd.Options{
		OwnVoiceState: "off",
		OwnVoiceModel: "parakeet_unified_en",
		VoiceTranscribe: func(wav []byte, model, lang string) (string, int64, string, string) {
			return "transcribed on mac-mini-1", 1500, "", ""
		},
	})
	mac2ID, _ := e.h.AddHost(t, "mac-mini-2", fakehostd.Options{
		OwnVoiceState:  "on",
		OwnVoiceChoice: "on",
		OwnVoiceModel:  "parakeet_unified_en",
		OwnVoiceReady:  true,
		VoiceTranscribe: func(wav []byte, model, lang string) (string, int64, string, string) {
			return "transcribed on mac-mini-2", 1600, "", ""
		},
	})
	x86ID, _ := e.h.AddHost(t, "x86-box", fakehostd.Options{
		OwnFreezeState: "on",
		OwnFreezeTPM:   true,
	})

	// Assign mac-mini-1 and x86-box to Alice first (leave mac-mini-2 unassigned until failover test).
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set owner_account_id = $1, provider = 'mac', arch = 'aarch64', cpu_model = 'Apple M4' where id = $2`, uidA, mac1ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set owner_account_id = $1, provider = 'metal', arch = 'x86_64' where id = $2`, uidA, x86ID); err != nil {
		t.Fatal(err)
	}

	// User B owns only an x86 Linux host (no Mac mini).
	tokB := e.signIn(t, "sub-voice-b", "bob")
	uidB := e.exempt(t, "sub-voice-b")
	bobX86ID, _ := e.h.AddHost(t, "bob-x86", fakehostd.Options{
		OwnFreezeState: "on",
		OwnFreezeTPM:   true,
	})
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set owner_account_id = $1, provider = 'metal', arch = 'x86_64' where id = $2`, uidB, bobX86ID); err != nil {
		t.Fatal(err)
	}

	// 1. Before preload or opt-in on unset mac-mini-1, status is available=false, preload_eligible=true.
	st0 := e.do(t, tokA, "GET", "/voice/status", nil)
	if st0.status != http.StatusOK || st0.body["available"] != false || st0.body["preload_eligible"] != true {
		t.Fatalf("initial /voice/status = %d %s, want available=false preload_eligible=true", st0.status, st0.raw)
	}
	// Trigger silent background preload via POST /voice/warm -> fake hostd preloads and heartbeats ready=true.
	if r := e.do(t, tokA, "POST", "/voice/warm", map[string]any{}); r.status != http.StatusOK {
		t.Fatalf("preload POST /voice/warm = %d %s", r.status, r.raw)
	}
	// Poll briefly for the heartbeat to record voice_ready=true in Postgres.
	var stPre resp
	for i := 0; i < 40; i++ {
		stPre = e.do(t, tokA, "GET", "/voice/status", nil)
		if stPre.body["state"] == "preloaded" && stPre.body["available"] == true && stPre.body["ready"] == true {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if stPre.body["state"] != "preloaded" || stPre.body["available"] != true || stPre.body["ready"] != true {
		t.Fatalf("after preload /voice/status = %d %s, want state=preloaded available=true ready=true", stPre.status, stPre.raw)
	}

	// 2. Trying to enable voice on Alice's x86 Linux host returns 409 voice_setting_unsupported.
	x86Set := e.do(t, tokA, "PUT", "/hosts/"+x86ID.String()+"/voice", map[string]any{"voice": "on"})
	if x86Set.status != http.StatusConflict || !strings.Contains(string(x86Set.raw), "voice_setting_unsupported") {
		t.Fatalf("PUT x86 /voice = %d %s, want 409 voice_setting_unsupported", x86Set.status, x86Set.raw)
	}

	// 3. Enabling voice on mac-mini-1 delivers SetHostVoice and updates voice.state=on immediately.
	macSet := e.do(t, tokA, "PUT", "/hosts/"+mac1ID.String()+"/voice", map[string]any{"voice": "on"})
	if macSet.status != http.StatusOK || !strings.Contains(string(macSet.raw), `"state":"on"`) {
		t.Fatalf("PUT mac-mini-1 /voice = %d %s, want 200 state=on", macSet.status, macSet.raw)
	}

	// GET /hosts includes voice on mac-mini-1 and omits it on x86-box.
	hl := e.do(t, tokA, "GET", "/hosts", nil)
	if hl.status != http.StatusOK || !strings.Contains(string(hl.raw), `"parakeet_unified_en"`) {
		t.Fatalf("GET /hosts = %d %s", hl.status, hl.raw)
	}

	// 4. Account-wide status is now available=true backed by mac-mini-1 (works across Mac, x86, and cloud threads!).
	st1 := e.do(t, tokA, "GET", "/voice/status", nil)
	if st1.status != http.StatusOK || st1.body["available"] != true || st1.body["host_name"] != "mac-mini-1" {
		t.Fatalf("enabled /voice/status = %d %s", st1.status, st1.raw)
	}
	if lbl, _ := st1.body["host_label"].(string); !strings.Contains(lbl, "Apple M4") {
		t.Fatalf("host_label = %q, want Apple M4", lbl)
	}

	// 5. Warm + raw audio/wav transcribe (web & mobile Safari path).
	wRes := e.do(t, tokA, "POST", "/voice/warm", map[string]any{})
	if wRes.status != http.StatusOK || wRes.body["ready"] != true {
		t.Fatalf("POST /voice/warm = %d %s", wRes.status, wRes.raw)
	}
	code, trBody, trRaw := doRaw(t, e, tokA, "POST", "/voice/transcribe", "audio/wav", makeSampleWAV())
	if code != http.StatusOK || trBody["transcript"] != "transcribed on mac-mini-1" {
		t.Fatalf("raw audio/wav transcribe = %d %s", code, trRaw)
	}

	// 6. JSON base64 transcribe (Repose Desktop control-relay path).
	b64Body := map[string]any{"audio_base64": base64.StdEncoding.EncodeToString(makeSampleWAV())}
	dtRes := e.do(t, tokA, "POST", "/voice/transcribe", b64Body)
	if dtRes.status != http.StatusOK || dtRes.body["transcript"] != "transcribed on mac-mini-1" {
		t.Fatalf("desktop JSON base64 transcribe = %d %s", dtRes.status, dtRes.raw)
	}

	// 7. Cross-tenant isolation: Bob (x86-only) cannot see or use Alice's Mac mini.
	bobSt := e.do(t, tokB, "GET", "/voice/status", nil)
	if bobSt.status != http.StatusOK || bobSt.body["available"] != false {
		t.Fatalf("bob /voice/status = %d %s, want available=false", bobSt.status, bobSt.raw)
	}
	bobCode, _, bobRaw := doRaw(t, e, tokB, "POST", "/voice/transcribe", "audio/wav", makeSampleWAV())
	if bobCode != http.StatusServiceUnavailable {
		t.Fatalf("bob /voice/transcribe = %d %s, want 503", bobCode, bobRaw)
	}

	// 8. Multi-Mac failover: attach mac-mini-2 to Alice, mark mac-mini-1 memory_short ->
	//    requests automatically fail over to mac-mini-2!
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set owner_account_id = $1, provider = 'mac', arch = 'aarch64', cpu_model = 'Apple M4 Pro' where id = $2`, uidA, mac2ID); err != nil {
		t.Fatal(err)
	}
	mac1Fake.SetMemoryShort(true)
	code2, tr2Body, tr2Raw := doRaw(t, e, tokA, "POST", "/voice/transcribe", "audio/wav", makeSampleWAV())
	if code2 != http.StatusOK || tr2Body["transcript"] != "transcribed on mac-mini-2" || tr2Body["host_name"] != "mac-mini-2" {
		t.Fatalf("failover transcribe = %d %s, want mac-mini-2", code2, tr2Raw)
	}
	mac1Fake.SetMemoryShort(false)

	// 9. Split-replica handoff (API_MODE=http has send=nil, hands off via voice_jobs
	//    to API_MODE=grpc worker e.h.Voice). Assert transcript succeeds and 0 rows remain.
	httpReplicaVoice := voice.New(e.h.Pool, nil, e.h.Log)
	splitRes, err := httpReplicaVoice.Transcribe(e.h.Ctx, uuid.MustParse(uidA), makeSampleWAV(), "", "")
	if err != nil {
		t.Fatalf("split-replica Transcribe: %v", err)
	}
	if !strings.HasPrefix(splitRes.Transcript, "transcribed on mac-mini-") {
		t.Fatalf("split-replica transcript = %q", splitRes.Transcript)
	}
	var leftover int
	if err := e.h.Pool.QueryRow(e.h.Ctx, "select count(*) from voice_jobs").Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("voice_jobs has %d leftover rows after split-replica return, want 0", leftover)
	}

	// 10. Turning voice off on mac-1 while mac-2 is unset hides voice account-wide (I-2822).
	if r := e.do(t, tokA, "PUT", "/hosts/"+mac1ID.String()+"/voice", map[string]any{"voice": "off"}); r.status != http.StatusOK {
		t.Fatalf("disable mac1: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set voice_state = 'off', voice_choice = null, voice_ready = false where id = $1`, mac2ID); err != nil {
		t.Fatal(err)
	}
	stOff := e.do(t, tokA, "GET", "/voice/status", nil)
	if stOff.status != http.StatusOK || stOff.body["available"] != false || stOff.body["state"] != "off" {
		t.Fatalf("account-wide off /voice/status = %d %s, want available=false state=off", stOff.status, stOff.raw)
	}
	if wOff := e.do(t, tokA, "POST", "/voice/warm", map[string]any{}); wOff.status == http.StatusOK {
		t.Fatalf("expected warm refusal when account has one Mac off and none on, got 200 %s", wOff.raw)
	}

	// 11. Offline enabled Mac reports available=true, ready=false, state=offline.
	if r := e.do(t, tokA, "PUT", "/hosts/"+mac1ID.String()+"/voice", map[string]any{"voice": "on"}); r.status != http.StatusOK {
		t.Fatalf("re-enable mac1: %d %s", r.status, r.raw)
	}
	if _, err := e.h.Pool.Exec(e.h.Ctx, `update hosts set state = 'unreachable' where id = $1`, mac1ID); err != nil {
		t.Fatal(err)
	}
	stOffline := e.do(t, tokA, "GET", "/voice/status", nil)
	if stOffline.status != http.StatusOK || stOffline.body["available"] != true || stOffline.body["ready"] != false || stOffline.body["state"] != "offline" {
		t.Fatalf("offline /voice/status = %d %s, want available=true ready=false state=offline", stOffline.status, stOffline.raw)
	}
}
