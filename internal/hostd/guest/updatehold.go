package guest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// FeatureUpdateHold is the Hello feature of a hostd kept current by
// repose-hostd-update (owned hosts and unified --fleet hosts) that takes
// SetUpdateHold and reports its updater's last install (DECISIONS I-2065,
// I-2066, I-2595).
const FeatureUpdateHold = "update_hold"

// UpdateHoldFile and UpdateResultFile are what repose-hostd-update reads
// and writes in its state directory (DECISIONS I-2063, I-2066).
const (
	UpdateHoldFile   = "hold"
	UpdateResultFile = "last-result.json"
)

// updates reports whether this host is one repose-hostd-update keeps
// current: any host with the updater's state directory set (owned hosts
// and unified --fleet hosts; NixOS fleet hosts leave UpdateStateDir empty,
// DECISIONS I-2595).
func (m *Manager) updates() bool { return m.cfg.UpdateStateDir != "" }

// readLastUpdate reads repose-hostd-update's last-result.json; nil when
// absent, unreadable or malformed.
func (m *Manager) readLastUpdate() *hostdv1.UpdateReport {
	if !m.updates() {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(m.cfg.UpdateStateDir, UpdateResultFile))
	if err != nil {
		return nil
	}
	var r struct {
		Outcome string `json:"outcome"`
		Version string `json:"version"`
		From    string `json:"from"`
		At      int64  `json:"at"`
	}
	if json.Unmarshal(b, &r) != nil || r.Outcome == "" || r.At <= 0 {
		return nil
	}
	return &hostdv1.UpdateReport{Outcome: r.Outcome, Version: r.Version, From: r.From, At: r.At}
}

// updateHello fills Hello's version, the updater's last install and the
// owner's hold. A file that is missing or unreadable is left out: the api
// keeps what it last heard.
func (m *Manager) updateHello(h *hostdv1.Hello) {
	h.HostdVersion = m.cfg.Version
	if !m.updates() {
		return
	}
	h.Features = append(h.Features, FeatureUpdateHold)
	h.LastUpdate = m.readLastUpdate()
	if b, err := os.ReadFile(filepath.Join(m.cfg.UpdateStateDir, UpdateHoldFile)); err == nil {
		if n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && n > 0 {
			h.UpdateHoldUntil = n
		}
	}
}

// setUpdateHold writes the owner's hold where repose-hostd-update reads it
// (DECISIONS I-2066); 0 removes it. A host repose runs has no updater.
func (m *Manager) setUpdateHold(_ context.Context, c *hostdv1.SetUpdateHold) *Error {
	if !m.updates() {
		return errf(CodeInvalidArgument, "this host is not kept current by repose-hostd-update")
	}
	p := filepath.Join(m.cfg.UpdateStateDir, UpdateHoldFile)
	if c.GetUntilUnix() <= 0 {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return errf(CodeInternal, "clear the update hold: %v", err)
		}
		m.d.Log.Info("update hold cleared", "event", "update_hold", "until", 0)
		m.onUpdateHoldCleared()
		return nil
	}
	if err := os.MkdirAll(m.cfg.UpdateStateDir, 0o700); err != nil {
		return errf(CodeInternal, "update state: %v", err)
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(strconv.FormatInt(c.GetUntilUnix(), 10)+"\n"), 0o600); err != nil {
		return errf(CodeInternal, "write the update hold: %v", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return errf(CodeInternal, "write the update hold: %v", err)
	}
	m.d.Log.Info("update hold set", "event", "update_hold", "until", c.GetUntilUnix())
	return nil
}
