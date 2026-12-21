package httpapi

import (
	"net/http"
	"slices"
	"strings"

	"github.com/heracraft/repose/internal/api/ops"
	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/multiplexer"
)

// startableAgents are the agents a machine ships and the dashboard may
// start (docs/features/agents.md), hostd's guest.StartAgentAgents.
var startableAgents = []string{"claude", "opencode", "codex", "gemini", "agy", "pi"}

// agentChoice reads `agent` off a body: the agent asked for, else def
// (DECISIONS I-1702).
func agentChoice(asked *string, def string) (string, error) {
	agent := def
	if asked != nil && strings.TrimSpace(*asked) != "" {
		agent = strings.TrimSpace(*asked)
	}
	if agent == "" {
		agent = "claude"
	}
	if !slices.Contains(startableAgents, agent) {
		return "", withDetail(errf("invalid", "agent must be one of %s", strings.Join(startableAgents, ", ")), map[string]any{"reason": "agent"})
	}
	return agent, nil
}

// MsgNoAgyOnNix is the refusal of agy on a machine that runs the NixOS
// base, which never ships it (DECISIONS I-1762): only a machine on the
// Ubuntu base has it.
const MsgNoAgyOnNix = "Antigravity CLI is only on the Ubuntu base, and this machine runs the older NixOS base."

// MsgNoAgyForNewNix is the same refusal for a machine not made yet, on
// an account whose new machines run the NixOS base (review pass 1).
const MsgNoAgyForNewNix = "Antigravity CLI is only on the Ubuntu base, and new machines here run the older NixOS base. Choose another agent."

// agentOnRuntime refuses an agent the machine's runtime does not ship:
// agy on a nix (NixOS) machine. runtime is the project's guest_runtime.
func agentOnRuntime(agent, runtime string) error {
	if agent == "agy" && store.NormalizeRuntime(runtime) != store.RuntimeErofs {
		return withDetail(errf("invalid", MsgNoAgyOnNix), map[string]any{"reason": "agent_not_on_base"})
	}
	return nil
}

// agentOnNewRuntime is agentOnRuntime for a create, worded for a machine
// that does not exist yet.
func agentOnNewRuntime(agent, runtime string) error {
	if agent == "agy" && store.NormalizeRuntime(runtime) != store.RuntimeErofs {
		return withDetail(errf("invalid", MsgNoAgyForNewNix), map[string]any{"reason": "agent_not_on_base"})
	}
	return nil
}

// startAgent is POST /projects/{id}/agents (DECISIONS I-1702): start an
// agent on a running machine, in a window of its own in the machine's
// tmux session, in its checkout, as `repose run` does from a laptop.
// `{agent?}`: agent defaults to the project's agent_default. An agent op
// does it; the 202 names the op, whose result says the window and
// whether it was already open.
//
// `remote_control` is still decoded and does nothing (DECISIONS I-2614):
// the decoder refuses unknown fields, and a dashboard tab loaded before
// Remote Control left still sends it. The field goes next release.
func (s *Server) startAgent(w http.ResponseWriter, r *http.Request) error {
	p, err := s.userProject(r)
	if err != nil {
		return err
	}
	var body struct {
		Agent *string `json:"agent"`
		// RetiredRemoteControl is read and dropped (I-2614).
		RetiredRemoteControl bool `json:"remote_control"`
	}
	if r.ContentLength != 0 {
		if err := decode(r, &body); err != nil {
			return err
		}
	}
	agent, err := agentChoice(body.Agent, p.AgentDefault)
	if err != nil {
		return err
	}
	if err := agentOnRuntime(agent, p.GuestRuntime); err != nil {
		return err
	}
	if multiplexer.Normalize(p.Multiplexer) == multiplexer.Herdr {
		return withDetail(errf("conflict", "%s's terminals are herdr's; start an agent there with `repose run`", p.Slug), map[string]any{"reason": "herdr"})
	}
	if p.State != "running" {
		return withDetail(errf("conflict", "%s is %s; start it first", p.Slug, p.State), map[string]any{"reason": "not_running", "state": p.State})
	}
	pid := p.ID
	id, err := s.enqueue(r.Context(), ops.NewOp{Kind: ops.KindAgent, ProjectID: &pid,
		Params: map[string]any{"agent": agent}, Phases: ops.PlanAgent()}, false)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"op_id": id, "agent": agent})
	return nil
}
