package desktopd

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// relayLocalVoice bridges /desktop/v1/control/voice/* to local repose-workspace
// in local Desktop mode so voice dictation works identically whether Desktop
// runs against cloud/own-hardware or a local daemon (DECISIONS I-2819).
func (l *localBackend) relayLocalVoice(w http.ResponseWriter, r *http.Request, rt controlRoute, rest string) {
	targetPath := "/api/v1/" + rest
	var reqBody io.Reader
	contentType := r.Header.Get("Content-Type")

	if rt.body {
		maxBytes := rt.maxBody
		if maxBytes <= 0 {
			maxBytes = controlRelayMaxBody
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_argument", "The request body is too large.", nil)
			return
		}
		if rest == "voice/transcribe" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(contentType)), "application/json") {
			var payload struct {
				AudioBase64 string `json:"audio_base64"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				writeError(w, http.StatusBadRequest, "invalid_argument", "Invalid voice transcription request.", nil)
				return
			}
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(payload.AudioBase64))
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_argument", "Audio payload must be valid base64 WAV.", nil)
				return
			}
			reqBody = bytes.NewReader(decoded)
			contentType = "audio/wav"
		} else if len(raw) > 0 {
			reqBody = bytes.NewReader(raw)
		}
	}

	if l.wsHandler != nil {
		sub, err := http.NewRequestWithContext(r.Context(), r.Method, "http://localhost"+targetPath, reqBody)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal", "Could not build local voice request.", nil)
			return
		}
		if contentType != "" {
			sub.Header.Set("Content-Type", contentType)
		}
		sub.Header.Set("Accept", "application/json")
		l.wsHandler.ServeHTTP(w, sub)
		return
	}

	if l.upstream == nil {
		writeError(w, http.StatusServiceUnavailable, "voice_unavailable", "Local workspace is not running.", nil)
		return
	}
	targetURL := "http://localhost" + targetPath
	if l.upstream.Scheme == "http" || l.upstream.Scheme == "https" {
		targetURL = strings.TrimRight(l.upstream.String(), "/") + targetPath
	}
	sub, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, reqBody)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "Could not build local voice request.", nil)
		return
	}
	if contentType != "" {
		sub.Header.Set("Content-Type", contentType)
	}
	sub.Header.Set("Accept", "application/json")
	client := &http.Client{Transport: l.transport, Timeout: rt.timeout}
	resp, err := client.Do(sub)
	if err != nil {
		writeError(w, http.StatusBadGateway, "upstream_unreachable", "Could not reach local workspace.", nil)
		return
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, controlRelayMaxReply))
	if len(body) > 0 {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}
