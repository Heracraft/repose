package admin

import (
	"context"
	"errors"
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

const layerUsage = "layer first HANDLE... | publish VERSION [--security] [--force-after 24h] [--base-url URL] | everyone [--now] | revert | halt REASON | resume | floor VERSION | status"

// layerPackURL is where layer-release.yml puts a version's packs.
const layerPackURL = "https://github.com/Heracraft/repose/releases/download/layer-%s"

// layerCmd implements `repose-admin layer` (DECISIONS I-2689): what repose
// ships into machines that run.
func (e *Env) layerCmd(ctx context.Context, args []string) error {
	bad := fmt.Errorf("%w: %s", ErrUsage, layerUsage)
	if len(args) == 0 {
		return bad
	}
	if err := e.connect(ctx); err != nil {
		return err
	}
	now := time.Now().UTC()
	fs := flag.NewFlagSet("layer "+args[0], flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	security := fs.Bool("security", false, "a security release: passes an owner's hold, and may skip the wait with everyone --now")
	force := fs.Duration("force-after", 0, "end a turn that keeps the Workspace daemon busy after this long (security releases only)")
	base := fs.String("base-url", "", "where the packs are, instead of the layer-VERSION release")
	skip := fs.Bool("now", false, "do not wait for the 24 hours (security releases only)")
	var words []string
	rest := args[1:]
	for len(rest) > 0 { // flags and words in any order
		if err := fs.Parse(rest); err != nil {
			return bad
		}
		if rest = fs.Args(); len(rest) > 0 {
			words, rest = append(words, rest[0]), rest[1:]
		}
	}
	var change func(*layerrollout.Rollout) error
	switch cmd := args[0]; {
	case cmd == "status" && len(words) == 0:
		r, err := layerrollout.Load(ctx, e.pool)
		if err != nil {
			return err
		}
		return e.layerStatus(ctx, r)
	case cmd == "first" && len(words) > 0:
		var ids []uuid.UUID
		for _, h := range words {
			var id uuid.UUID
			if err := e.pool.QueryRow(ctx, "select id from users where handle = $1", strings.TrimPrefix(h, "@")).Scan(&id); err != nil {
				return fmt.Errorf("user %s: %w", h, err)
			}
			ids = append(ids, id)
		}
		change = func(r *layerrollout.Rollout) error { r.First = ids; return nil }
	case cmd == "publish" && len(words) == 1:
		if *force != 0 && (!*security || *force < time.Hour) {
			return errors.New("--force-after is for a security release, and at least 1h")
		}
		u := *base
		if u == "" {
			u = fmt.Sprintf(layerPackURL, words[0])
		}
		rel := layerrollout.Release{AMD64URL: u + "/layer-amd64.pack", ARM64URL: u + "/layer-arm64.pack", Security: *security, ForceAfterS: int(force.Seconds())}
		for arch, url := range map[string]string{"amd64": rel.AMD64URL, "arm64": rel.ARM64URL} {
			if err := e.checkPack(ctx, url, words[0], arch); err != nil {
				return err
			}
		}
		change = func(r *layerrollout.Rollout) error { return r.Publish(words[0], rel, now) }
	case cmd == "everyone" && len(words) == 0:
		change = func(r *layerrollout.Rollout) error {
			var ran int
			if err := e.pool.QueryRow(ctx, "select count(*) from projects where state = 'running' and user_id = any($2) and layer_version = $1", r.Version, r.First).Scan(&ran); err != nil {
				return err
			}
			return r.Everyone(ran, *skip, now)
		}
	case cmd == "revert" && len(words) == 0:
		change = func(r *layerrollout.Rollout) error { return r.Pull(now) }
	case cmd == "halt" && len(words) > 0:
		change = func(r *layerrollout.Rollout) error {
			if r.Version == "" || r.Reverting() {
				return errors.New("nothing is on its way")
			}
			r.Halted = strings.Join(words, " ")
			return nil
		}
	case cmd == "resume" && len(words) == 0:
		change = func(r *layerrollout.Rollout) error { r.Resume(); return nil }
	case cmd == "floor" && len(words) == 1:
		change = func(r *layerrollout.Rollout) error { return r.RaiseFloor(words[0]) }
	default:
		return bad
	}
	r, err := layerrollout.Change(ctx, e.pool, change)
	if err != nil {
		return err
	}
	if _, err := e.audited(ctx, "layer_"+args[0], "layer_rollout", map[string]any{"version": r.Version, "stage": r.Stage, "revert": r.Revert, "halted": r.Halted != "", "floor": r.Floor}); err != nil {
		return err
	}
	return e.layerStatus(ctx, r)
}

// checkPack reads the signed manifest at the head of a pack.
func (e *Env) checkPack(ctx context.Context, url, version, arch string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	c := e.HTTPClient
	if c == nil {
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
	p, err := layer.OpenPack(res.Body, keys)
	if err != nil {
		return fmt.Errorf("%s: %w", url, err)
	}
	defer p.Close()
	if p.Manifest.Version != version || p.Manifest.Arch != arch {
		return fmt.Errorf("%s holds %s for %s", url, p.Manifest.Version, p.Manifest.Arch)
	}
	return nil
}

func (e *Env) layerStatus(ctx context.Context, r *layerrollout.Rollout) error {
	out := func(f string, a ...any) { _, _ = fmt.Fprintf(e.Stdout, f, a...) }
	if r.Version == "" {
		out("layer:    none published\n")
	} else {
		state := r.Stage + " since " + r.StageAt.UTC().Format(time.RFC3339)
		if r.Reverting() {
			state = "revert, " + state
		}
		if r.Halted != "" {
			state = "halted: " + r.Halted
		}
		out("layer:    %s (%s)\n", r.Version, state)
	}
	out("before:   %s\nfloor:    %s\nfirst:    %d accounts\n", strings.Join(append([]string{"-"}, r.History...), " "), r.Floor, len(r.First))
	c, err := layerrollout.Count(ctx, e.pool)
	if err != nil {
		return err
	}
	var vs []string
	for v := range c.On {
		vs = append(vs, v)
	}
	slices.Sort(vs)
	for _, v := range vs {
		name := v
		if name == "" {
			name = "not looked at"
		}
		out("machines: %4d  %s\n", c.On[v], name)
	}
	out("behind:   %d\nfailed:   %d\n", c.Behind, c.Failed)
	return nil
}
