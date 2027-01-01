package api

import (
	"encoding/json"
	"net/http"
	"time"
)

// HostUpdateReport is OwnedHost.last_update (I-2065).
type HostUpdateReport struct {
	Outcome string    `json:"outcome"`
	Version string    `json:"version,omitempty"`
	From    string    `json:"from,omitempty"`
	At      time.Time `json:"at"`
}

// SetOwnedHostNoHold makes the account's host called name one whose hostd
// cannot hold updates (no update_hold Hello feature, I-2066).
func (f *Fake) SetOwnedHostNoHold(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name {
			h.noHold = true
		}
	}
}

// SetOwnedHostVersion sets the host's reported hostd version (I-2065).
func (f *Fake) SetOwnedHostVersion(name, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name {
			h.HostdVersion = version
		}
	}
}

// SetOwnedHostLastUpdate sets the host's reported last update (I-2065).
func (f *Fake) SetOwnedHostLastUpdate(name string, r *HostUpdateReport) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name {
			h.LastUpdate = r
		}
	}
}

// setUpdateHold is PUT /v1/hosts/{id}/update-hold (I-2066).
func (f *Fake) setUpdateHold(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	h := f.accountOwnedHost(u.ID, r.PathValue("id"))
	if h == nil || h.State == "retired" || h.State == "lost" {
		return notFound("host " + r.PathValue("id"))
	}
	var body struct {
		Hours int `json:"hours"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return invalid("malformed body: %v", err)
	}
	if body.Hours < 1 || body.Hours > 168 {
		return invalid("a hold is 1 to 168 hours").withDetail(map[string]any{"reason": "hours"})
	}
	if h.State == "registering" {
		return errf("conflict", "%s has not registered yet.", h.Name).
			withDetail(map[string]any{"reason": "host_not_registered"})
	}
	if h.noHold {
		return errf("conflict", "%s runs a hostd that cannot hold updates; it takes this hold after its next update.", h.Name).
			withDetail(map[string]any{"reason": "update_hold_unsupported"})
	}
	until := f.now().Add(time.Duration(body.Hours) * time.Hour).UTC().Truncate(time.Second)
	h.UpdateHoldUntil = &until
	writeJSON(w, http.StatusOK, map[string]any{"update_hold_until": until})
	return nil
}

// clearUpdateHold is DELETE /v1/hosts/{id}/update-hold.
func (f *Fake) clearUpdateHold(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	h := f.accountOwnedHost(u.ID, r.PathValue("id"))
	if h == nil || h.State == "retired" || h.State == "lost" {
		return notFound("host " + r.PathValue("id"))
	}
	h.UpdateHoldUntil = nil
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// HostFreeze is OwnedHost.freeze (I-2722).
type HostFreeze struct {
	State  string `json:"state"`
	Choice string `json:"choice,omitempty"`
	TPM    bool   `json:"tpm"`
}

// SetOwnedHostFreeze sets what the host says about saving memory.
func (f *Fake) SetOwnedHostFreeze(name, state string) {
	f.SetOwnedHostFreezeTPM(name, state, state == "on")
}

// SetOwnedHostFreezeTPM sets the host's freeze state and whether its key is
// sealed to a TPM 2.0 (I-2722).
func (f *Fake) SetOwnedHostFreezeTPM(name, state string, tpm bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name {
			h.Freeze = &HostFreeze{State: state, TPM: tpm}
		}
	}
}

// setHostFreeze is PUT /v1/hosts/{id}/freeze (I-2722).
func (f *Fake) setHostFreeze(w http.ResponseWriter, r *http.Request) *apiError {
	h := f.accountOwnedHost(userFrom(r).ID, r.PathValue("id"))
	if h == nil || h.State == "retired" || h.State == "lost" {
		return notFound("host " + r.PathValue("id"))
	}
	var body struct {
		Freeze string `json:"freeze"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return invalid("malformed body: %v", err)
	}
	if body.Freeze != "on" && body.Freeze != "off" {
		return invalid("freeze is on or off").withDetail(map[string]any{"reason": "freeze"})
	}
	if h.State == "registering" {
		return errf("conflict", "%s has not joined yet.", h.Name).withDetail(map[string]any{"reason": "host_not_registered"})
	}
	if h.Freeze == nil {
		return errf("conflict", "%s has no freeze setting; a Linux host has one after its next update.", h.Name).
			withDetail(map[string]any{"reason": "freeze_setting_unsupported"})
	}
	h.Freeze.Choice = body.Freeze
	if body.Freeze == "off" || h.Freeze.State == "off" || h.Freeze.State == "no_tpm" {
		h.Freeze.State = body.Freeze
	}
	writeJSON(w, http.StatusOK, map[string]any{"freeze": h.Freeze})
	return nil
}

// HostVoice is OwnedHost.voice (I-2819).
type HostVoice struct {
	State  string `json:"state"`
	Choice string `json:"choice,omitempty"`
	Model  string `json:"model,omitempty"`
	Ready  bool   `json:"ready"`
}

// SetOwnedHostVoice sets what an owned Mac host reports for voice dictation.
func (f *Fake) SetOwnedHostVoice(name, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.ownedHosts {
		if h.Name == name {
			h.Voice = &HostVoice{State: state, Model: "parakeet_unified_en", Ready: state == "on"}
		}
	}
}

// setHostVoice is PUT /v1/hosts/{id}/voice (I-2819).
func (f *Fake) setHostVoice(w http.ResponseWriter, r *http.Request) *apiError {
	h := f.accountOwnedHost(userFrom(r).ID, r.PathValue("id"))
	if h == nil || h.State == "retired" || h.State == "lost" {
		return notFound("host " + r.PathValue("id"))
	}
	var body struct {
		Voice string `json:"voice"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		return invalid("malformed body: %v", err)
	}
	if body.Voice != "on" && body.Voice != "off" {
		return invalid("voice is on or off").withDetail(map[string]any{"reason": "voice"})
	}
	if h.State == "registering" {
		return errf("conflict", "%s has not joined yet.", h.Name).withDetail(map[string]any{"reason": "host_not_registered"})
	}
	if h.Voice == nil {
		return errf("conflict", "%s does not support host GPU voice dictation; enable it on an Apple Silicon Mac host.", h.Name).
			withDetail(map[string]any{"reason": "voice_setting_unsupported"})
	}
	h.Voice.Choice = body.Voice
	if body.Voice == "off" {
		h.Voice.State = "off"
		h.Voice.Ready = false
	} else if h.Voice.State != "no_room" {
		h.Voice.State = "on"
		h.Voice.Ready = true
	}
	writeJSON(w, http.StatusOK, map[string]any{"voice": h.Voice})
	return nil
}

func (f *Fake) activeVoiceHost(userID string) *ownedHostRec {
	for _, h := range f.ownedHosts {
		if h.owner != userID || h.State != "ready" || h.Voice == nil {
			continue
		}
		if h.Voice.State == "on" || h.Voice.State == "preloaded" {
			return h
		}
	}
	return nil
}

// voiceStatus is GET /v1/voice/status (I-2819, I-2822).
func (f *Fake) voiceStatus(w http.ResponseWriter, r *http.Request) *apiError {
	if h := f.activeVoiceHost(userFrom(r).ID); h != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"available":  true,
			"ready":      h.Voice.Ready,
			"state":      h.Voice.State,
			"backend":    "hex",
			"model":      h.Voice.Model,
			"language":   "en",
			"host_id":    h.ID,
			"host_name":  h.Name,
			"host_label": h.Name,
		})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"available": false, "ready": false})
	return nil
}

// voiceWarm is POST /v1/voice/warm (I-2819, I-2822).
func (f *Fake) voiceWarm(w http.ResponseWriter, r *http.Request) *apiError {
	h := f.activeVoiceHost(userFrom(r).ID)
	if h == nil {
		return errf("unavailable", "No owned Mac host has voice dictation enabled.")
	}
	h.Voice.Ready = true
	writeJSON(w, http.StatusOK, map[string]any{
		"ready":      true,
		"model":      h.Voice.Model,
		"warm_ms":    1,
		"host_id":    h.ID,
		"host_name":  h.Name,
		"host_label": h.Name,
	})
	return nil
}

// voiceTranscribe is POST /v1/voice/transcribe (I-2819, I-2822).
func (f *Fake) voiceTranscribe(w http.ResponseWriter, r *http.Request) *apiError {
	h := f.activeVoiceHost(userFrom(r).ID)
	if h == nil {
		return errf("unavailable", "No owned Mac host has voice dictation enabled.")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"transcript":   "",
		"duration_ms":  0,
		"inference_ms": 1,
		"backend":      "hex",
		"model":        h.Voice.Model,
		"host_id":      h.ID,
		"host_name":    h.Name,
		"host_label":   h.Name,
	})
	return nil
}

// hostdChannel is GET /v1/public/hostd-channel (I-2064): the fake
// publishes no channel.
func (f *Fake) hostdChannel(w http.ResponseWriter, r *http.Request) *apiError {
	return notFound("hostd rollout channel")
}

// publicBase is GET /v1/public/base (I-2676): the fake publishes no image.
func (f *Fake) publicBase(w http.ResponseWriter, r *http.Request) *apiError {
	return notFound("base image")
}
