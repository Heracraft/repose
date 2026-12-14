package workspace

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeJSONReturns413OnOversizedBodyAnd400OnMalformedOrTrailingJSON(t *testing.T) {
	srv := NewServer(Config{
		RepoRoot:      t.TempDir(),
		HomeDir:       t.TempDir(),
		AttachmentDir: t.TempDir(),
		ThreadsDir:    t.TempDir(),
		PrefsPath:     t.TempDir() + "/workspace-prefs.json",
		Demo:          false,
	})
	srv.runner.simulateLocal = true
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// Seed one thread so /messages and /rerun endpoints are exercised too.
	createResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", CreateThreadRequest{
		Agent:  AgentClaude,
		Prompt: "initial",
	})
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("seed thread status = %d", createResp.StatusCode)
	}
	var seeded struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.NewDecoder(createResp.Body).Decode(&seeded); err != nil {
		t.Fatalf("decode seed thread: %v", err)
	}
	_ = createResp.Body.Close()

	oversized := `{"prompt":"` + strings.Repeat("x", (256<<10)+1024) + `"}`
	chunkedTrailingOversized := `{"prompt":"hi"}` + strings.Repeat(" ", (256<<10)+1024) + `{}`
	endpoints := []string{
		ts.URL + "/api/v1/machines/" + local + "/threads",
		ts.URL + "/api/v1/machines/" + local + "/threads/" + seeded.Thread.ID + "/messages?view=delta",
		ts.URL + "/api/v1/machines/" + local + "/threads/" + seeded.Thread.ID + "/turns/0/rerun",
	}

	for _, url := range endpoints {
		// 1. Known Content-Length exceeding 256 KiB returns 413 payload_too_large (never 400 invalid json).
		req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(oversized))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s (known len): status = %d body = %s, want 413", url, resp.StatusCode, string(raw))
		}
		if !strings.Contains(string(raw), `"payload_too_large"`) || !strings.Contains(string(raw), "request body too large") {
			t.Fatalf("%s (known len): expected payload_too_large, got %s", url, string(raw))
		}

		// 2. Streaming/chunked body (ContentLength == -1) exceeding 256 KiB also returns 413.
		chunkedReq, err := http.NewRequest(http.MethodPost, url, io.NopCloser(bytes.NewReader([]byte(oversized))))
		if err != nil {
			t.Fatal(err)
		}
		chunkedReq.ContentLength = -1
		chunkedReq.Header.Set("Content-Type", "application/json")
		chunkedResp, err := http.DefaultClient.Do(chunkedReq)
		if err != nil {
			t.Fatal(err)
		}
		chunkedRaw, _ := io.ReadAll(chunkedResp.Body)
		_ = chunkedResp.Body.Close()
		if chunkedResp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s (chunked): status = %d body = %s, want 413", url, chunkedResp.StatusCode, string(chunkedRaw))
		}

		// 3. Chunked valid JSON followed by >256 KiB trailing bytes returns 413.
		trailBigReq, err := http.NewRequest(http.MethodPost, url, io.NopCloser(bytes.NewReader([]byte(chunkedTrailingOversized))))
		if err != nil {
			t.Fatal(err)
		}
		trailBigReq.ContentLength = -1
		trailBigReq.Header.Set("Content-Type", "application/json")
		trailBigResp, err := http.DefaultClient.Do(trailBigReq)
		if err != nil {
			t.Fatal(err)
		}
		trailBigRaw, _ := io.ReadAll(trailBigResp.Body)
		_ = trailBigResp.Body.Close()
		if trailBigResp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s (chunked trailing): status = %d body = %s, want 413", url, trailBigResp.StatusCode, string(trailBigRaw))
		}

		// 4. Genuine malformed JSON and trailing JSON garbage return 400 invalid json.
		for _, badBody := range []string{`{"prompt":`, `{"prompt":"hi"}{"b":2}`, `{"prompt":"hi"}garbage`} {
			badReq, err := http.NewRequest(http.MethodPost, url, strings.NewReader(badBody))
			if err != nil {
				t.Fatal(err)
			}
			badReq.Header.Set("Content-Type", "application/json")
			badResp, err := http.DefaultClient.Do(badReq)
			if err != nil {
				t.Fatal(err)
			}
			badRaw, _ := io.ReadAll(badResp.Body)
			_ = badResp.Body.Close()
			if badResp.StatusCode != http.StatusBadRequest || !strings.Contains(string(badRaw), "invalid json") {
				t.Fatalf("%s (bad=%q): status = %d body = %s, want 400 invalid json", url, badBody, badResp.StatusCode, string(badRaw))
			}
		}
	}

	// 5. Optional-body endpoints accept empty body and reject >4 KiB body with 413.
	emptySnapReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/snapshots", nil)
	emptySnapResp, err := http.DefaultClient.Do(emptySnapReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = emptySnapResp.Body.Close()
	if emptySnapResp.StatusCode == http.StatusRequestEntityTooLarge || emptySnapResp.StatusCode == http.StatusBadRequest {
		t.Fatalf("empty snapshot body rejected unexpectedly: status=%d", emptySnapResp.StatusCode)
	}

	bigSnapReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/snapshots", strings.NewReader(`{"label":"`+strings.Repeat("a", 8192)+`"}`))
	bigSnapReq.Header.Set("Content-Type", "application/json")
	bigSnapResp, err := http.DefaultClient.Do(bigSnapReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = bigSnapResp.Body.Close()
	if bigSnapResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized optional snapshot body status = %d, want 413", bigSnapResp.StatusCode)
	}

	// 6. Aside endpoint rejects >32 KiB body with 413.
	bigAsideReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/aside", strings.NewReader(`{"question":"`+strings.Repeat("q", (32<<10)+1024)+`"}`))
	bigAsideReq.Header.Set("Content-Type", "application/json")
	bigAsideResp, err := http.DefaultClient.Do(bigAsideReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = bigAsideResp.Body.Close()
	if bigAsideResp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized aside body status = %d, want 413", bigAsideResp.StatusCode)
	}
}

func TestCreateThreadAcceptsLargePromptUpTo256KiBAndMinimalAttachmentRef(t *testing.T) {
	srv := NewServer(Config{
		RepoRoot:      t.TempDir(),
		HomeDir:       t.TempDir(),
		AttachmentDir: t.TempDir(),
		ThreadsDir:    t.TempDir(),
		PrefsPath:     t.TempDir() + "/workspace-prefs.json",
		Demo:          false,
	})
	srv.runner.simulateLocal = true
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	local := srv.fleet.LocalSlug()

	// Upload a PNG attachment first.
	upResp := doMultipartUpload(t, ts.URL+"/api/v1/machines/"+local+"/attachments", "file", "shot.png", makeTestPNG(t, 16, 16))
	if upResp.StatusCode != http.StatusCreated && upResp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(upResp.Body)
		_ = upResp.Body.Close()
		t.Fatalf("upload status = %d body = %s", upResp.StatusCode, string(raw))
	}
	var upRes struct {
		Attachment AttachmentRef `json:"attachment"`
	}
	if err := json.NewDecoder(upResp.Body).Decode(&upRes); err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	_ = upResp.Body.Close()

	// Send > 64 KiB prompt (100 KiB, previously rejected by 64 KiB cap on handleCreateThread)
	// with a minimal wire attachment ref carrying only ID and Name.
	largePrompt := strings.Repeat("stack line\n", 9500) // ~104.5 KiB
	createResp := doJSONRequest(t, http.MethodPost, ts.URL+"/api/v1/machines/"+local+"/threads", map[string]any{
		"agent":  "claude",
		"prompt": largePrompt,
		"attachments": []map[string]any{
			{"id": upRes.Attachment.ID, "name": "shot.png"},
		},
	})
	rawCreate, _ := io.ReadAll(createResp.Body)
	_ = createResp.Body.Close()
	if createResp.StatusCode != http.StatusOK {
		t.Fatalf("create thread with 100KiB prompt + minimal attachment ref failed: status=%d body=%s", createResp.StatusCode, string(rawCreate))
	}
	var created struct {
		Thread ThreadDetail `json:"thread"`
	}
	if err := json.Unmarshal(rawCreate, &created); err != nil {
		t.Fatalf("decode created thread: %v", err)
	}
	if len(created.Thread.Turns) != 1 || len(created.Thread.Turns[0].Attachments) != 1 {
		t.Fatalf("unexpected created turns/attachments: %+v", created.Thread.Turns)
	}
	gotAtt := created.Thread.Turns[0].Attachments[0]
	if gotAtt.ID != upRes.Attachment.ID || !strings.HasPrefix(gotAtt.Path, srv.attachments.BaseDir()) || !gotAtt.IsImage {
		t.Fatalf("server failed to hydrate minimal attachment ref: %+v", gotAtt)
	}
}
