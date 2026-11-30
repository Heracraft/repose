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
	// MCPOff: the provider's MCP server did not answer at the last check
	// (a Coolify with MCP off); machines get no MCP entry for it.
	MCPOff    bool      `json:"mcp_off,omitempty"`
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
		Status: r.Status, StatusAt: r.StatusAt, CheckedAt: r.CheckedAt, EnvDefault: r.EnvDefault, CreatedAt: r.CreatedAt, MCPOff: r.MCPOff,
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
	rows, err = s.Pool.Query(ctx, "select project_id, scope, max_duration_s from connector_standing where connector_id = $1 order by project_id", r.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var st Standing
		if err := rows.Scan(&st.ProjectID, &st.Scope, &st.MaxDurationS); err != nil {
			rows.Close()
			return nil, err
		}
		v.Standing = append(v.Standing, st)
	}
	rows.Close()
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
		kv := KindView{Kind: string(k), Title: d.Title, Method: string(d.Method), HasToken: d.HasParent, Warning: d.Warning, Steps: d.Steps}
		for _, in := range d.Inputs {
			kv.Inputs = append(kv.Inputs, InputView{Name: in.Name, Label: in.Label, Required: in.Required, Kind: in.Kind, Scope: in.Scope, Default: in.Default})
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
	Kind     string      `json:"kind"`
	Title    string      `json:"title"`
	Method   string      `json:"method"`
	HasToken bool        `json:"has_token"`
	Inputs   []InputView `json:"inputs"`
	Scopes   []ScopeView `json:"scopes"`
	Warning  string      `json:"warning,omitempty"`
	Steps    []string    `json:"steps"`
}

// InputView is one input of a connect form.
type InputView struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Required bool   `json:"required"`
	Kind     string `json:"kind"`
	Scope    string `json:"scope,omitempty"`
	Default  string `json:"default,omitempty"`
}
