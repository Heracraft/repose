package workspace

import (
	"bytes"
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/heracraft/repose/internal/mcpreg"
)

// MCPServerItem describes one MCP server configured on a machine without ever
// exposing raw secret values (credentials stay as ${SECRET_NAME} references).
type MCPServerItem struct {
	Name            string            `json:"name"`
	Source          string            `json:"source"` // "connector" | "platform" | "user" | "laptop" | "forward" | "project" | "machine"
	Transport       string            `json:"transport"` // "http" | "sse" | "stdio" | "connector"
	Status          string            `json:"status"` // "ready" | "needs_grant" | "needs_secret" | "disabled" | "error"
	Enabled         bool              `json:"enabled"`
	Managed         bool              `json:"managed"`  // true for Repose connectors & built-in platform servers
	Editable        bool              `json:"editable"` // true for user-configured MCPs in ~/.repose/mcp/user.json
	Connector       string            `json:"connector,omitempty"`
	Checkout        string            `json:"checkout,omitempty"`
	URL             string            `json:"url,omitempty"`
	Headers         map[string]string `json:"headers,omitempty"`
	Command         string            `json:"command,omitempty"`
	Args            []string          `json:"args,omitempty"`
	Env             map[string]string `json:"env,omitempty"`
	Agents          []AgentKind       `json:"agents"`
	Skipped         map[string]string `json:"skipped,omitempty"`
	MissingSecrets  []string          `json:"missing_secrets,omitempty"`
	MissingCommands []string          `json:"missing_commands,omitempty"`
	State           string            `json:"state,omitempty"`
}

// MCPListResponse is returned by GET /api/v1/machines/{m}/mcps.
type MCPListResponse struct {
	Machine          string          `json:"machine"`
	Agents           []AgentKind     `json:"agents"`
	Servers          []MCPServerItem `json:"servers"`
	AvailableSecrets []string        `json:"available_secrets"`
	Problems         []string        `json:"problems,omitempty"`
}

// MCPUpsertRequest is the payload for POST /api/v1/machines/{m}/mcps.
type MCPUpsertRequest struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"` // "http" | "sse" | "stdio"
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
}

// MCPMutationResponse is returned by POST and DELETE /api/v1/machines/{m}/mcps.
type MCPMutationResponse struct {
	OK               bool            `json:"ok"`
	Server           *MCPServerItem  `json:"server,omitempty"`
	Servers          []MCPServerItem `json:"servers"`
	AvailableSecrets []string        `json:"available_secrets"`
	Warnings         []string        `json:"warnings,omitempty"`
}

func (s *Server) mcpPaths() mcpreg.Paths {
	if s.mcpPathsOverride != nil {
		return *s.mcpPathsOverride
	}
	return mcpreg.DefaultPaths(s.homeDir)
}

func (s *Server) handleListMCPs(w http.ResponseWriter, r *http.Request) {
	machine := r.PathValue("m")
	if !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if s.cfg.Demo && machine != s.fleet.LocalSlug() {
		writeJSON(w, http.StatusOK, s.buildDemoMCPList(machine))
		return
	}
	resp, err := s.buildLocalMCPList(machine)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not read MCP configuration")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpsertMCP(w http.ResponseWriter, r *http.Request) {
	machine := r.PathValue("m")
	if !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	var req MCPUpsertRequest
	if err := decodeJSON(w, r, &req, 32<<10); err != nil {
		writeDecodeJSONError(w, err)
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	spec := mcpreg.UserServerSpec{
		Name:      req.Name,
		Transport: req.Transport,
		URL:       req.URL,
		Headers:   req.Headers,
		Command:   req.Command,
		Args:      req.Args,
		Env:       req.Env,
		Enabled:   enabled,
	}
	clean, err := mcpreg.ValidateUserServerSpec(spec)
	if err != nil {
		if errors.Is(err, mcpreg.ErrRawSecret) {
			writeJSONErrorWithCode(w, http.StatusBadRequest, "raw_secret_rejected", err.Error())
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.cfg.Demo && machine != s.fleet.LocalSlug() {
		if err := s.upsertDemoMCP(machine, clean); err != nil {
			if errors.Is(err, mcpreg.ErrProtectedServer) {
				writeJSONErrorWithCode(w, http.StatusConflict, "protected_server", err.Error())
				return
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		list := s.buildDemoMCPList(machine)
		s.notifyMCPUpdated(machine)
		writeJSON(w, http.StatusOK, MCPMutationResponse{
			OK:               true,
			Server:           findMCPItem(list.Servers, clean.Name),
			Servers:          list.Servers,
			AvailableSecrets: list.AvailableSecrets,
		})
		return
	}

	var warnBuf bytes.Buffer
	if err := mcpreg.UpsertUserServer(s.mcpPaths(), clean, &warnBuf); err != nil {
		switch {
		case errors.Is(err, mcpreg.ErrProtectedServer):
			writeJSONErrorWithCode(w, http.StatusConflict, "protected_server", err.Error())
		case errors.Is(err, mcpreg.ErrRawSecret):
			writeJSONErrorWithCode(w, http.StatusBadRequest, "raw_secret_rejected", err.Error())
		case errors.Is(err, mcpreg.ErrInvalidSpec):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, "could not save MCP server")
		}
		return
	}

	list, err := s.buildLocalMCPList(machine)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not read MCP configuration")
		return
	}
	item := findMCPItem(list.Servers, clean.Name)
	syncedCount := 0
	if item != nil {
		syncedCount = len(item.Agents)
	}
	s.log.Info("mcp_upsert",
		"event", "mcp_upsert",
		"transport", clean.Transport,
		"enabled", clean.Enabled,
		"synced_agents", syncedCount,
	)
	s.notifyMCPUpdated(machine)
	writeJSON(w, http.StatusOK, MCPMutationResponse{
		OK:               true,
		Server:           item,
		Servers:          list.Servers,
		AvailableSecrets: list.AvailableSecrets,
		Warnings:         parseWarningLines(warnBuf.String()),
	})
}

func (s *Server) handleDeleteMCP(w http.ResponseWriter, r *http.Request) {
	machine := r.PathValue("m")
	name := strings.TrimSpace(r.PathValue("name"))
	if !s.fleet.Exists(machine) {
		writeJSONError(w, http.StatusNotFound, "unknown machine")
		return
	}
	if !mcpreg.ValidName(name) {
		writeJSONError(w, http.StatusBadRequest, "invalid MCP server name")
		return
	}

	if s.cfg.Demo && machine != s.fleet.LocalSlug() {
		if err := s.deleteDemoMCP(machine, name); err != nil {
			switch {
			case errors.Is(err, mcpreg.ErrProtectedServer):
				writeJSONErrorWithCode(w, http.StatusForbidden, "protected_server", err.Error())
			case errors.Is(err, mcpreg.ErrNotFound):
				writeJSONError(w, http.StatusNotFound, "user MCP server not found")
			default:
				writeJSONError(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		list := s.buildDemoMCPList(machine)
		s.notifyMCPUpdated(machine)
		writeJSON(w, http.StatusOK, MCPMutationResponse{
			OK:               true,
			Servers:          list.Servers,
			AvailableSecrets: list.AvailableSecrets,
		})
		return
	}

	var warnBuf bytes.Buffer
	if err := mcpreg.RemoveUserServer(s.mcpPaths(), name, &warnBuf); err != nil {
		switch {
		case errors.Is(err, mcpreg.ErrProtectedServer):
			writeJSONErrorWithCode(w, http.StatusForbidden, "protected_server", err.Error())
		case errors.Is(err, mcpreg.ErrNotFound):
			writeJSONError(w, http.StatusNotFound, "user MCP server not found")
		case errors.Is(err, mcpreg.ErrInvalidSpec):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, "could not remove MCP server")
		}
		return
	}

	list, err := s.buildLocalMCPList(machine)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not read MCP configuration")
		return
	}
	s.log.Info("mcp_remove", "event", "mcp_remove")
	s.notifyMCPUpdated(machine)
	writeJSON(w, http.StatusOK, MCPMutationResponse{
		OK:               true,
		Servers:          list.Servers,
		AvailableSecrets: list.AvailableSecrets,
		Warnings:         parseWarningLines(warnBuf.String()),
	})
}

func (s *Server) notifyMCPUpdated(machine string) {
	if s.broker == nil {
		return
	}
	s.broker.Publish(WorkspaceEvent{
		Type:    "mcps.updated",
		Machine: machine,
	})
	s.broker.Publish(WorkspaceEvent{
		Type:    "governance.updated",
		Machine: machine,
	})
}

func (s *Server) buildLocalMCPList(machine string) (MCPListResponse, error) {
	paths := s.mcpPaths()
	st, err := mcpreg.ReadStatus(paths)
	if err != nil {
		return MCPListResponse{}, err
	}
	reg := mcpreg.Load(paths)
	userSpecs, _ := mcpreg.ListUserServers(paths)
	byUser := make(map[string]mcpreg.UserServerSpec, len(userSpecs))
	for _, spec := range userSpecs {
		byUser[spec.Name] = spec
	}

	agents := make([]AgentKind, 0, len(mcpreg.Agents))
	for _, a := range mcpreg.Agents {
		if k := matchAgentKind(a); k != "" {
			agents = append(agents, k)
		}
	}

	items := make([]MCPServerItem, 0, len(st.Servers))
	for _, srv := range st.Servers {
		synced := make([]AgentKind, 0, len(srv.Agents))
		for _, a := range srv.Agents {
			if k := matchAgentKind(a); k != "" {
				synced = append(synced, k)
			}
		}

		source := srv.From
		managed := false
		editable := false
		transport := "stdio"

		switch {
		case srv.Connector != "":
			source = "connector"
			transport = "connector"
			managed = true
		case srv.From == mcpreg.FromRepose:
			source = "platform"
			managed = true
			if ps := reg.Platform.MCPServers[srv.Name]; ps != nil {
				transport = inferRegistryTransport(ps)
			}
		case srv.From == mcpreg.FromUser:
			source = "user"
			editable = true
		case srv.From == mcpreg.FromLaptop:
			if ls, ok := reg.LaptopServerIn(srv.Name, srv.Checkout); ok && ls != nil {
				transport = inferRegistryTransport(ls)
			}
		}

		status := "ready"
		enabled := !srv.Disabled
		switch {
		case srv.Disabled:
			status = "disabled"
		case len(srv.Needs) > 0:
			status = "needs_secret"
		case strings.Contains(srv.State, "broken") || len(srv.Missing) > 0 || strings.Contains(srv.State, "not on this host"):
			status = "error"
		case strings.Contains(srv.State, "no grant") || strings.Contains(srv.State, "grant pending"):
			status = "needs_grant"
		}

		item := MCPServerItem{
			Name:            srv.Name,
			Source:          source,
			Transport:       transport,
			Status:          status,
			Enabled:         enabled,
			Managed:         managed,
			Editable:        editable,
			Connector:       srv.Connector,
			Checkout:        srv.Checkout,
			Agents:          synced,
			Skipped:         cloneStringMap(srv.Skipped),
			MissingSecrets:  cloneSlice(srv.Needs),
			MissingCommands: cloneSlice(srv.Missing),
			State:           srv.State,
		}

		if spec, ok := byUser[srv.Name]; ok && source == "user" {
			item.Transport = spec.Transport
			item.Enabled = spec.Enabled
			item.URL = spec.URL
			item.Headers = cloneStringMap(spec.Headers)
			item.Command = spec.Command
			item.Args = cloneSlice(spec.Args)
			item.Env = cloneStringMap(spec.Env)
		}

		items = append(items, item)
	}

	sortMCPItems(items)
	avail := mcpreg.AvailableSecrets(paths.SecretsDir)
	if avail == nil {
		avail = []string{}
	}
	return MCPListResponse{
		Machine:          machine,
		Agents:           agents,
		Servers:          items,
		AvailableSecrets: avail,
		Problems:         cloneSlice(st.Problems),
	}, nil
}

func (s *Server) buildDemoMCPList(machine string) MCPListResponse {
	gov := s.gov.Get(machine)
	agents := []AgentKind{AgentClaude, AgentCodex, AgentGemini, AgentAgy, AgentOpenCode, AgentPi}
	items := make([]MCPServerItem, 0, len(gov.Connectors)+4)

	for _, c := range gov.Connectors {
		status := "needs_grant"
		state := "no grant"
		switch {
		case c.Health == "broken":
			status = "error"
			state = "broken"
		case c.Health == "not_on_this_host":
			status = "error"
			state = "not on this host"
		case c.Status == "live" || c.Standing:
			status = "ready"
			state = "grant live"
		case c.Status == "pending":
			status = "needs_grant"
			state = "grant pending"
		}
		items = append(items, MCPServerItem{
			Name:      c.Connector,
			Source:    "connector",
			Transport: "connector",
			Status:    status,
			Enabled:   true,
			Managed:   true,
			Editable:  false,
			Connector: c.Connector,
			Agents:    cloneSlice(agents),
			State:     state,
		})
	}

	s.demoMCPMu.Lock()
	userMap := s.demoMCPs[machine]
	userSpecs := make([]mcpreg.UserServerSpec, 0, len(userMap))
	for _, spec := range userMap {
		userSpecs = append(userSpecs, spec)
	}
	s.demoMCPMu.Unlock()

	demoSecrets := []string{"CONTEXT7_API_KEY", "LINEAR_API_KEY"}
	secretSet := map[string]bool{"CONTEXT7_API_KEY": true}

	for _, spec := range userSpecs {
		needs := missingDemoSecrets(spec, secretSet)
		synced := demoSyncedAgents(spec, needs)
		status := "ready"
		state := ""
		if !spec.Enabled {
			status = "disabled"
			state = "disabled"
			synced = []AgentKind{}
		} else if len(needs) > 0 {
			status = "needs_secret"
			state = "needs " + strings.Join(needs, ", ")
		}
		items = append(items, MCPServerItem{
			Name:           spec.Name,
			Source:         "user",
			Transport:      spec.Transport,
			Status:         status,
			Enabled:        spec.Enabled,
			Managed:        false,
			Editable:       true,
			URL:            spec.URL,
			Headers:        cloneStringMap(spec.Headers),
			Command:        spec.Command,
			Args:           cloneSlice(spec.Args),
			Env:            cloneStringMap(spec.Env),
			Agents:         synced,
			MissingSecrets: needs,
			State:          state,
		})
	}

	sortMCPItems(items)
	return MCPListResponse{
		Machine:          machine,
		Agents:           agents,
		Servers:          items,
		AvailableSecrets: demoSecrets,
	}
}

func (s *Server) upsertDemoMCP(machine string, spec mcpreg.UserServerSpec) error {
	gov := s.gov.Get(machine)
	for _, c := range gov.Connectors {
		if c.Connector == spec.Name {
			return mcpreg.ErrProtectedServer
		}
	}
	s.demoMCPMu.Lock()
	defer s.demoMCPMu.Unlock()
	if s.demoMCPs == nil {
		s.demoMCPs = make(map[string]map[string]mcpreg.UserServerSpec)
	}
	if s.demoMCPs[machine] == nil {
		s.demoMCPs[machine] = make(map[string]mcpreg.UserServerSpec)
	}
	s.demoMCPs[machine][spec.Name] = spec
	return nil
}

func (s *Server) deleteDemoMCP(machine, name string) error {
	gov := s.gov.Get(machine)
	for _, c := range gov.Connectors {
		if c.Connector == name {
			return mcpreg.ErrProtectedServer
		}
	}
	s.demoMCPMu.Lock()
	defer s.demoMCPMu.Unlock()
	if s.demoMCPs[machine] == nil {
		return mcpreg.ErrNotFound
	}
	if _, ok := s.demoMCPs[machine][name]; !ok {
		return mcpreg.ErrNotFound
	}
	delete(s.demoMCPs[machine], name)
	return nil
}

func missingDemoSecrets(spec mcpreg.UserServerSpec, have map[string]bool) []string {
	need := map[string]bool{}
	scan := func(v string) {
		for n, hasDef := range mcpreg.Refs(v) {
			if !hasDef && !have[n] {
				need[n] = true
			}
		}
	}
	scan(spec.URL)
	scan(spec.Command)
	for _, a := range spec.Args {
		scan(a)
	}
	for _, v := range spec.Headers {
		scan(v)
	}
	for _, v := range spec.Env {
		scan(v)
	}
	if len(need) == 0 {
		return nil
	}
	out := make([]string, 0, len(need))
	for k := range need {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func demoSyncedAgents(spec mcpreg.UserServerSpec, missing []string) []AgentKind {
	if !spec.Enabled {
		return []AgentKind{}
	}
	if spec.Transport != "stdio" && len(missing) > 0 {
		return []AgentKind{}
	}
	if spec.Transport == "sse" {
		return []AgentKind{AgentClaude, AgentGemini, AgentOpenCode, AgentPi}
	}
	if spec.Transport == "http" {
		hasRef := strings.Contains(spec.URL, "${")
		for _, v := range spec.Headers {
			if strings.Contains(v, "${") {
				hasRef = true
			}
		}
		if hasRef {
			return []AgentKind{AgentClaude, AgentCodex, AgentGemini, AgentOpenCode, AgentPi}
		}
	}
	return []AgentKind{AgentClaude, AgentCodex, AgentGemini, AgentAgy, AgentOpenCode, AgentPi}
}

func inferRegistryTransport(srv mcpreg.Server) string {
	if t, _ := srv["type"].(string); t != "" {
		return t
	}
	if _, ok := srv["url"]; ok {
		return "http"
	}
	return "stdio"
}

func findMCPItem(items []MCPServerItem, name string) *MCPServerItem {
	for i := range items {
		if items[i].Name == name {
			cp := items[i]
			return &cp
		}
	}
	return nil
}

func sortMCPItems(items []MCPServerItem) {
	rank := func(src string) int {
		switch src {
		case "user":
			return 0
		case "laptop", "forward", "project", "machine":
			return 1
		case "connector":
			return 2
		case "platform":
			return 3
		default:
			return 4
		}
	}
	sort.Slice(items, func(i, j int) bool {
		ri, rj := rank(items[i].Source), rank(items[j].Source)
		if ri != rj {
			return ri < rj
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].Checkout < items[j].Checkout
	})
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func parseWarningLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}
