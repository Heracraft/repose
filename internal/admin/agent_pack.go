package admin

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/layerrollout"
	"github.com/heracraft/repose/internal/layer"
)

const agentPackUsage = "agent-pack first HANDLE... | publish AGENT VERSION [--base-url URL] | everyone AGENT [--now] | revert AGENT | status"

// agentPackURL is where agent-pack-release.yml publishes signed per-agent packs.
const agentPackURL = "https://github.com/Heracraft/repose/releases/download/agent-%s-%s"

// agentPackCmd implements `repose-admin agent-pack` (DECISIONS I-2777):
// per-agent live CLI rollouts decoupled from the 24-hour core-layer wait.
func (e *Env) agentPackCmd(ctx context.Context, args []string) error {
	bad := fmt.Errorf("%w: %s", ErrUsage, agentPackUsage)
	if len(args) == 0 {
		return bad
	}
	if err := e.connect(ctx); err != nil {
		return err
	}
	now := time.Now().UTC()
	fs := flag.NewFlagSet("agent-pack "+args[0], flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	base := fs.String("base-url", "", "where the packs are, instead of the agent-AGENT-VERSION release")
	skip := fs.Bool("now", false, "skip the 15-minute canary soak")
	var words []string
	rest := args[1:]
	for len(rest) > 0 {
		if err := fs.Parse(rest); err != nil {
			return bad
		}
		if rest = fs.Args(); len(rest) > 0 {
			words, rest = append(words, rest[0]), rest[1:]
		}
	}
	var change func(*layerrollout.AgentRollout) error
	auditFields := map[string]any{}
	switch cmd := args[0]; {
	case cmd == "status" && len(words) == 0:
		r, err := layerrollout.LoadAgents(ctx, e.pool)
		if err != nil {
			return err
		}
		return e.agentPackStatus(r)
	case cmd == "first" && len(words) > 0:
		var ids []uuid.UUID
		for _, h := range words {
			var id uuid.UUID
			if err := e.pool.QueryRow(ctx, "select id from users where handle = $1", strings.TrimPrefix(h, "@")).Scan(&id); err != nil {
				return fmt.Errorf("user %s: %w", h, err)
			}
			ids = append(ids, id)
		}
		change = func(r *layerrollout.AgentRollout) error { r.First = ids; return nil }
		auditFields["first_count"] = len(ids)
	case cmd == "publish" && len(words) == 2:
		agent, version := words[0], words[1]
		u := *base
		if u == "" {
			u = fmt.Sprintf(agentPackURL, agent, version)
		}
		rel := layerrollout.AgentRelease{
			AMD64URL: fmt.Sprintf("%s/%s-amd64.pack", u, agent),
			ARM64URL: fmt.Sprintf("%s/%s-arm64.pack", u, agent),
		}
		for arch, url := range map[string]string{"amd64": rel.AMD64URL, "arm64": rel.ARM64URL} {
			if err := e.checkAgentPack(ctx, url, agent, version, arch); err != nil {
				return err
			}
		}
		change = func(r *layerrollout.AgentRollout) error { return r.Publish(agent, version, rel, now) }
		auditFields["agent"], auditFields["version"] = agent, version
	case cmd == "everyone" && len(words) == 1:
		agent := words[0]
		change = func(r *layerrollout.AgentRollout) error { return r.Everyone(agent, *skip, now) }
		auditFields["agent"], auditFields["now"] = agent, *skip
	case cmd == "revert" && len(words) == 1:
		agent := words[0]
		change = func(r *layerrollout.AgentRollout) error { return r.Pull(agent, now) }
		auditFields["agent"] = agent
	default:
		return bad
	}
	r, err := layerrollout.ChangeAgents(ctx, e.pool, change)
	if err != nil {
		return err
	}
	if _, err := e.audited(ctx, "agent_pack_"+args[0], "agent_pack_rollout", auditFields); err != nil {
		return err
	}
	return e.agentPackStatus(r)
}

func (e *Env) checkAgentPack(ctx context.Context, url, agent, version, arch string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	c := e.HTTPClient
	if c == nil {
		// Bounds fetching the signed manifest header of a published agent pack.
		c = &http.Client{Timeout: time.Minute}
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answers %d", url, res.StatusCode)
	}
	keys := e.LayerKeys
	if keys == nil {
		keys = layer.TrustedKeys()
	}
	p, err := layer.OpenAgentPack(res.Body, keys)
	if err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	defer p.Close()
	if p.Manifest.Agent != agent || p.Manifest.Version != version || p.Manifest.Arch != arch {
		return fmt.Errorf("%s holds %s %s for %s", url, p.Manifest.Agent, p.Manifest.Version, p.Manifest.Arch)
	}
	return nil
}

func (e *Env) agentPackStatus(r *layerrollout.AgentRollout) error {
	out := func(f string, a ...any) { _, _ = fmt.Fprintf(e.Stdout, f, a...) }
	out("first:    %d accounts\n", len(r.First))
	if len(r.Agents) == 0 {
		out("agents:   none published\n")
		return nil
	}
	names := make([]string, 0, len(r.Agents))
	for name := range r.Agents {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t := r.Agents[name]
		if t == nil {
			continue
		}
		state := t.Stage + " since " + t.StageAt.UTC().Format(time.RFC3339)
		if t.Revert && t.Stage == layerrollout.StageEveryone {
			state = "revert, " + state
		}
		out("%-10s %s (%s)  history: %s\n", name+":", t.Version, state, strings.Join(append([]string{"-"}, t.History...), " "))
	}
	return nil
}
