package layerrollout_test

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/layerrollout"
)

func TestAgentRolloutLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	r := &layerrollout.AgentRollout{}

	// Refuses publish without first accounts.
	if err := r.Publish("claude", "2.1.358", layerrollout.AgentRelease{AMD64URL: "a", ARM64URL: "b"}, now); err == nil {
		t.Fatal("expected refusal with no first accounts")
	}
	r.First = []uuid.UUID{uuid.New()}

	// Publish claude to canary accounts.
	if err := r.Publish("claude", "2.1.358", layerrollout.AgentRelease{AMD64URL: "a1", ARM64URL: "b1"}, now); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	// Default everyone refuses before 15m AgentBake without --now.
	if err := r.Everyone("claude", false, now.Add(5*time.Minute)); err == nil {
		t.Fatal("expected refusal before 15m bake without --now")
	}
	// --now succeeds immediately for urgent model launches!
	if err := r.Everyone("claude", true, now.Add(5*time.Second)); err != nil {
		t.Fatalf("Everyone --now: %v", err)
	}
	if r.Agents["claude"].Stage != layerrollout.StageEveryone {
		t.Fatalf("stage = %q, want everyone", r.Agents["claude"].Stage)
	}

	// Independent agent (codex) rolls out without interfering with claude.
	if err := r.Publish("codex", "0.180.0", layerrollout.AgentRelease{AMD64URL: "c1", ARM64URL: "c2"}, now.Add(time.Minute)); err != nil {
		t.Fatalf("Publish codex: %v", err)
	}
	if err := r.Everyone("codex", false, now.Add(16*time.Minute)); err != nil {
		t.Fatalf("Everyone codex after 15m bake: %v", err)
	}

	// Revert claude returns to base without touching codex.
	if err := r.Pull("claude", now.Add(20*time.Minute)); err != nil {
		t.Fatalf("Pull claude: %v", err)
	}
	if r.Agents["claude"].Version != layerrollout.None || !r.Agents["claude"].Revert {
		t.Fatalf("claude after pull = %+v", r.Agents["claude"])
	}
	if r.Agents["codex"].Version != "0.180.0" || r.Agents["codex"].Revert {
		t.Fatalf("codex affected by claude pull: %+v", r.Agents["codex"])
	}
	// Pulled version cannot be republished.
	if err := r.Publish("claude", "2.1.358", layerrollout.AgentRelease{AMD64URL: "a1", ARM64URL: "b1"}, now.Add(21*time.Minute)); err == nil {
		t.Fatal("pulled version should be refused on republish")
	}
}
