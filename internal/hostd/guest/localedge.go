package guest

import (
	"context"
	"strings"

	guestdv1 "github.com/heracraft/repose/internal/gen/guestd/v1"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/localedge"
)

// FeatureLocalEdge is advertised in Hello.features on owned hosts running
// hostd's direct LAN/VPN SSH edge (DECISIONS I-3041).
const FeatureLocalEdge = "local_edge"

// LookupLocalGuest implements localedge.GuestBackend.
func (m *Manager) LookupLocalGuest(slug string) (*localedge.GuestInfo, bool) {
	gs, err := m.d.State.ListGuests()
	if err != nil {
		return nil, false
	}
	for _, g := range gs {
		if g.ProjectSlug == slug && g.State != StateDestroyed {
			return &localedge.GuestInfo{
				GuestID:    g.GuestID,
				ProjectID:  g.ProjectID,
				UserID:     g.UserID,
				Slug:       g.ProjectSlug,
				State:      g.State,
				IP:         g.IP,
				Resting:    g.Resting != nil,
				Principals: append([]string(nil), g.Principals...),
			}, true
		}
	}
	return nil, false
}

// WakeLocal wakes a paused or frozen local guest without an api round trip and
// lets wakeByID emit Event_GuestResting so api updates promptly (DECISIONS I-3041).
func (m *Manager) WakeLocal(ctx context.Context, guestID string) error {
	_, err := m.wakeByID(ctx, guestID, WakeReasonCommand)
	if err != nil {
		return err
	}
	return nil
}

// EnsureLocalUserCA makes sure a running guest booted before hostd upgraded to
// localedge has this host's local Guest CA appended to /run/repose/user_ca.pub
// without disturbing any named secrets or requiring a VM reboot.
func (m *Manager) EnsureLocalUserCA(ctx context.Context, guestID string) error {
	localPub := strings.TrimSpace(m.cfg.LocalUserCAPub)
	if localPub == "" {
		return nil
	}
	m.mu.Lock()
	already := m.localCAPushed != nil && m.localCAPushed[guestID]
	m.mu.Unlock()
	if already {
		return nil
	}
	g, gerr := m.getGuest(guestID)
	if gerr != nil || g.State != StateRunning {
		return nil
	}
	sess, serr := m.session(guestID)
	if serr != nil {
		return serr
	}
	// If hostd restarted over a running guest, read existing named secrets and
	// sshd material back from the guest first (DECISIONS I-2682) so WriteSecrets
	// preserves every named secret.
	if !m.cachedHostKey(guestID) {
		m.readBack(ctx, guestID, sess)
	}
	cached := m.cachedSecrets(guestID)
	baseCA := strings.TrimSpace(g.SSHCAPub)
	for _, s := range cached {
		if s.Name == SecretUserCA {
			if strings.Contains(string(s.Value), localPub) {
				m.mu.Lock()
				if m.localCAPushed == nil {
					m.localCAPushed = make(map[string]bool)
				}
				m.localCAPushed[guestID] = true
				m.mu.Unlock()
				return nil
			}
			if baseCA == "" {
				baseCA = string(s.Value)
			}
			break
		}
	}
	if baseCA == "" {
		return nil
	}
	combined := localedge.AppendUserCA(baseCA, localPub)
	out := make([]*guestdv1.Secret, 0, len(cached)+1)
	wroteCA := false
	for _, s := range cached {
		if s.Name == SecretUserCA {
			out = append(out, &guestdv1.Secret{Name: SecretUserCA, Value: []byte(combined)})
			wroteCA = true
		} else {
			out = append(out, s)
		}
	}
	if !wroteCA {
		out = append(out, &guestdv1.Secret{Name: SecretUserCA, Value: []byte(combined)})
	}
	if err := sess.WriteSecrets(ctx, out); err != nil {
		return err
	}
	m.mu.Lock()
	if m.localCAPushed == nil {
		m.localCAPushed = make(map[string]bool)
	}
	m.localCAPushed[guestID] = true
	m.secrets[guestID] = out
	m.mu.Unlock()
	return nil
}

// LocalSessionDelta tracks open direct LAN/VPN SSH sessions per guest so
// hostd's idle rest never pauses an active local session even if api is away.
func (m *Manager) LocalSessionDelta(guestID string, delta int) {
	m.mu.Lock()
	if m.localSessions == nil {
		m.localSessions = make(map[string]int)
	}
	n := m.localSessions[guestID] + delta
	if n <= 0 {
		delete(m.localSessions, guestID)
	} else {
		m.localSessions[guestID] = n
	}
	m.mu.Unlock()
}

func (m *Manager) hasLocalSessions(guestID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.localSessions != nil && m.localSessions[guestID] > 0
}

func (m *Manager) syncLocalEdge(c *hostdv1.SyncLocalEdge) *Error {
	if m.d.SyncLocalEdge == nil {
		return nil
	}
	if err := m.d.SyncLocalEdge(c); err != nil {
		return errf(CodeInvalidArgument, "sync local edge: %v", err)
	}
	return nil
}
