package admin

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	apiws "github.com/heracraft/repose/internal/api/workspaceupdate"
	wsmanifest "github.com/heracraft/repose/internal/workspaceupdate"
)

const maxWorkspaceManifestBytes = 64 << 10

// workspaceCmd implements `repose-admin workspace` (DECISIONS I-2096):
//
//	workspace publish --manifest-url URL [--percent 100] [--security] [--allow-downgrade]
//	workspace status
func (e *Env) workspaceCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return ErrUsage
	}
	if err := e.connect(ctx); err != nil {
		return err
	}
	switch args[0] {
	case "publish":
		return e.workspacePublish(ctx, args[1:])
	case "status":
		if len(args) != 1 {
			return fmt.Errorf("%w: workspace status", ErrUsage)
		}
		return e.workspaceStatus(ctx)
	default:
		return fmt.Errorf("%w: workspace publish | status", ErrUsage)
	}
}

func (e *Env) workspacePublish(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("workspace publish", flag.ContinueOnError)
	fs.SetOutput(e.Stderr)
	manifestURL := fs.String("manifest-url", "", "URL of signed manifest-workspace.json")
	percent := fs.Int("percent", 100, "percentage of owned hosts to roll out to (0 to 100)")
	security := fs.Bool("security", false, "bypass owner update holds on owned hosts")
	allowDowngrade := fs.Bool("allow-downgrade", false, "allow rolling back guests to an older workspace version")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || strings.TrimSpace(*manifestURL) == "" || *percent < 0 || *percent > 100 {
		return fmt.Errorf("%w: workspace publish --manifest-url URL [--percent 0..100] [--security] [--allow-downgrade]", ErrUsage)
	}

	raw, err := e.fetchManifest(ctx, strings.TrimSpace(*manifestURL))
	if err != nil {
		return err
	}
	// Verify signature before touching Postgres or notifying connected hosts.
	m, err := wsmanifest.ParseManifest(raw, e.WorkspacePubKeyPEM)
	if err != nil {
		return fmt.Errorf("verify manifest: %w", err)
	}

	saved, err := apiws.Save(ctx, e.pool, apiws.Rollout{
		Version:        m.Version,
		ManifestJSON:   json.RawMessage(raw),
		Percent:        *percent,
		Security:       *security,
		AllowDowngrade: *allowDowngrade,
		UpdatedAt:      time.Now().UTC(),
	}, e.WorkspacePubKeyPEM)
	if err != nil {
		return err
	}
	detail := map[string]any{
		"version":         saved.Version,
		"percent":         saved.Percent,
		"security":        saved.Security,
		"allow_downgrade": saved.AllowDowngrade,
	}
	if _, err := e.audited(ctx, "workspace_publish", "workspace_rollout", detail); err != nil {
		return err
	}
	e.printWorkspaceRollout(saved)
	return nil
}

func (e *Env) workspaceStatus(ctx context.Context) error {
	r, err := apiws.Load(ctx, e.pool)
	if err != nil {
		return err
	}
	if r == nil {
		_, _ = fmt.Fprintln(e.Stdout, "workspace rollout: none")
	} else {
		e.printWorkspaceRollout(r)
	}
	var totalHosts, capableHosts int64
	if err := e.pool.QueryRow(ctx, `select count(*), count(*) filter (where $1 = any(features))
		from hosts where state in ('ready', 'draining')`, apiws.FeatureWorkspaceSwap).Scan(&totalHosts, &capableHosts); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(e.Stdout, "hosts:    %d/%d ready hosts support workspace_swap\n", capableHosts, totalHosts)
	return nil
}

func (e *Env) printWorkspaceRollout(r *apiws.Rollout) {
	var flags []string
	if r.Security {
		flags = append(flags, "security")
	}
	if r.AllowDowngrade {
		flags = append(flags, "allow-downgrade")
	}
	extra := ""
	if len(flags) > 0 {
		extra = " (" + strings.Join(flags, ", ") + ")"
	}
	_, _ = fmt.Fprintf(e.Stdout, "version:  %s%s\npercent:  %d%%\nupdated:  %s\n",
		r.Version, extra, r.Percent, r.UpdatedAt.UTC().Format(time.RFC3339))
}

func (e *Env) fetchManifest(ctx context.Context, rawURL string) ([]byte, error) {
	if !strings.HasPrefix(rawURL, "https://") && !strings.HasPrefix(rawURL, "http://") {
		return nil, errors.New("manifest-url must be https:// or http://")
	}
	client := e.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("manifest request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch manifest: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch manifest: HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkspaceManifestBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	if len(b) > maxWorkspaceManifestBytes {
		return nil, fmt.Errorf("manifest exceeds %d bytes", maxWorkspaceManifestBytes)
	}
	return b, nil
}
