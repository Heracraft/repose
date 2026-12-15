package connectors

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	cn "github.com/heracraft/repose/internal/connectors"
)

// View is a connector as the api answers it (docs/interfaces/api.md
// "Connectors"). It carries no token, sealed or not.
type View struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Kind         string            `json:"kind"`
	Title        string            `json:"title"`
	Method       string            `json:"method"`
	Inputs       map[string]string `json:"inputs"`
	HasToken     bool              `json:"has_token"`
	Status       string            `json:"status"`
	StatusReason string            `json:"status_reason,omitempty"`
	StatusAt     time.Time         `json:"status_at"`
	CheckedAt    *time.Time        `json:"checked_at,omitempty"`
	EnvDefault   bool              `json:"env_default"`
	Projects     []string          `json:"projects"`
	Standing     []Standing        `json:"standing"`
	Scopes       []ScopeView       `json:"scopes"`
	UpstreamMCP  string            `json:"upstream_mcp,omitempty"`
	Tools        []string          `json:"tools"`
	LiveGrants   int               `json:"live_grants"`
	// Repositories are a GitHub connector's repositories, as its
	// installation reaches them (customer review rv-web P3-7).
	Repositories []RepoView `json:"repositories,omitempty"`
	// HasEnv: the kind sets environment variables for command-line tools,
	// so the env default means something (customer review rv-web P3-1).
	HasEnv bool `json:"has_env"`
	// Next is what the owner does next when the connector is not working
	// yet, in a sentence; empty when it works (customer review rv-cli
	// P2-3).
	Next string `json:"next,omitempty"`
	// MCPOff: the provider's MCP server did not answer at the last check
	// (a Coolify with MCP off); machines get no MCP entry for it.
	MCPOff bool `json:"mcp_off,omitempty"`
	// AutoExtend: an agent's ask for more time on its machine's live
	// grant, at the same scope and up to 24 hours, is granted without
	// asking, and the owner is told (I-2050).
	AutoExtend bool `json:"auto_extend"`
	// AutoRead: an agent's ask for a safe read-only narrow scope is
	// granted immediately without waking the owner (I-2344).
	AutoRead bool `json:"auto_read"`
	// HasNarrow: the kind accepts narrow scopes, so AutoRead applies.
	HasNarrow bool      `json:"has_narrow,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ScopeView is one scope and whether the connector has what it needs.
type ScopeView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Ready       bool   `json:"ready"`
	// Sub is a federated scope's `sub`, which the provider's trust names.
	Sub string `json:"sub,omitempty"`
}

func (s *Service) view(ctx context.Context, r *row) (*View, error) {
	def := cn.Lookup(r.Kind)
	v := &View{ID: r.ID.String(), Name: r.Name, Kind: string(r.Kind), Inputs: r.Inputs, HasToken: len(r.Sealed) > 0,
		Status: r.Status, StatusAt: r.StatusAt, CheckedAt: r.CheckedAt, EnvDefault: r.EnvDefault, CreatedAt: r.CreatedAt, MCPOff: r.MCPOff, AutoExtend: r.AutoExtend, AutoRead: r.AutoRead,
		Projects: []string{}, Standing: []Standing{}, Scopes: []ScopeView{}, Tools: []string{}}
	if r.StatusReason != nil {
		v.StatusReason = *r.StatusReason
	}
	if def != nil {
		v.Title, v.Method, v.UpstreamMCP = def.Title, string(def.Method), def.UpstreamMCP(r.Inputs)
		for _, sc := range def.Scopes {
			sv := ScopeView{Name: sc.Name, Description: sc.Description, Ready: def.ScopeUsable(sc.Name, r.Inputs)}
			if def.Method == cn.MethodFederate {
				sv.Sub = cn.FederationSub(r.ID.String(), sc.Name)
			}
			v.Scopes = append(v.Scopes, sv)
		}
	}
	if len(r.MCPCache) > 0 {
		var c cn.MCPCache
		if json.Unmarshal(r.MCPCache, &c) == nil {
			for _, t := range c.Tools {
				var x struct {
					Name string `json:"name"`
				}
				if json.Unmarshal(t, &x) == nil && x.Name != "" {
					v.Tools = append(v.Tools, x.Name)
				}
			}
		}
	}
	rows, err := s.Pool.Query(ctx, "select project_id from connector_projects where connector_id = $1 order by project_id", r.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p uuid.UUID
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return nil, err
		}
		v.Projects = append(v.Projects, p.String())
	}
	rows.Close()
	// A destroyed project's standing grant never applies again: it is left
	// out, and the next save drops it (DECISIONS I-1884).
	rows, err = s.Pool.Query(ctx, `select st.project_id, st.scope, st.max_duration_s,
		exists (select 1 from connector_projects cp where cp.connector_id = st.connector_id)
		and not exists (select 1 from connector_projects cp where cp.connector_id = st.connector_id and cp.project_id = st.project_id)
		from connector_standing st join projects p on p.id = st.project_id
		where st.connector_id = $1 and p.destroyed_at is null order by st.project_id`, r.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var st Standing
		if err := rows.Scan(&st.ProjectID, &st.Scope, &st.MaxDurationS, &st.Paused); err != nil {
			rows.Close()
			return nil, err
		}
		v.Standing = append(v.Standing, st)
	}
	rows.Close()
	if def != nil {
		v.HasEnv = len(def.Env) > 0
		v.HasNarrow = def.HasNarrow()
		v.Next = nextStep(def, r)
	}
	if r.Kind == cn.KindGitHub {
		const maxViewRepositories = 500
		repos := s.githubRepos(ctx, r.ID)
		if len(repos) > maxViewRepositories {
			repos = repos[:maxViewRepositories]
		}
		for _, rp := range repos {
			v.Repositories = append(v.Repositories, RepoView{Name: rp.Name, Push: rp.Push, Private: rp.Private})
		}
	}
	if err := s.Pool.QueryRow(ctx, "select count(*) from connector_grants where connector_id = $1 and ended_at is null", r.ID).Scan(&v.LiveGrants); err != nil {
		return nil, err
	}
	return v, nil
}

// Get is one connector.
func (s *Service) Get(ctx context.Context, userID uuid.UUID, name string) (*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	return s.view(ctx, r)
}

// List is every connector of the account, oldest first.
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]*View, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	rs, err := s.list(ctx, s.Pool, userID)
	if err != nil {
		return nil, err
	}
	out := []*View{}
	for _, r := range rs {
		v, err := s.view(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// Kinds describes every kind repose can connect, for the connect pages.
func Kinds() []KindView {
	var out []KindView
	for _, k := range cn.Built() {
		d := cn.Lookup(k)
		kv := KindView{Kind: string(k), Title: d.Title, Method: string(d.Method), HasToken: d.HasParent, HasNarrow: d.HasNarrow(), Warning: d.Warning, Steps: d.Steps}
		for _, in := range d.Inputs {
			kv.Inputs = append(kv.Inputs, InputView{Name: in.Name, Label: in.Label, Required: in.Required, Kind: in.Kind, Scope: in.Scope, Default: in.Default, Auto: in.Auto})
		}
		for _, sc := range d.Scopes {
			kv.Scopes = append(kv.Scopes, ScopeView{Name: sc.Name, Description: sc.Description})
		}
		out = append(out, kv)
	}
	return out
}

// KindView is one kind for the dashboard.
type KindView struct {
	Kind      string      `json:"kind"`
	Title     string      `json:"title"`
	Method    string      `json:"method"`
	HasToken  bool        `json:"has_token"`
	HasNarrow bool        `json:"has_narrow,omitempty"`
	Inputs    []InputView `json:"inputs"`
	Scopes    []ScopeView `json:"scopes"`
	Warning   string      `json:"warning,omitempty"`
	Steps     []string    `json:"steps"`
}

// InputView is one input of a connect form.
type InputView struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	Kind     string `json:"kind"`
	Scope    string `json:"scope,omitempty"`
	Default  string `json:"default,omitempty"`
	Auto     bool   `json:"auto,omitempty"`
}

// nextStep is the one thing to do for a connector that is not working, in
// the owner's words, naming where; "" for one that works.
func nextStep(def *cn.Definition, r *row) string {
	if r.Status != cn.StatusBroken {
		return ""
	}
	page := cn.SettingsURL + "/" + r.Name
	reason := ""
	if r.StatusReason != nil {
		reason = *r.StatusReason
	}
	switch {
	case reason == ReasonSetup:
		return "Not set up yet. Make the setup in " + def.Title + " from " + page + ", add what it gives you there (or with --input), and check again."
	case def.Method == cn.MethodFederate:
		return def.Title + " refused its roles. Check them at " + page + ", then check again."
	case def.HasParent:
		return def.Title + " refused its token. Replace it at " + page + ", or check again."
	}
	return "It stopped working. Connect it again at " + cn.SettingsURL + "."
}

// RepoView is one repository a GitHub connector reaches; Push says the
// installation may push to it.
type RepoView struct {
	Name    string `json:"name"`
	Push    bool   `json:"push"`
	Private bool   `json:"private,omitempty"`
}
