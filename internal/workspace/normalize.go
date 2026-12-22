package workspace

import "strings"

// JSON-safe slice normalizers ensuring every array field in every REST and SSE
// payload serializes as [] (or is omitted when omitempty) rather than JSON null.

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func cloneSlice[T any](s []T) []T {
	out := make([]T, len(s))
	copy(out, s)
	return out
}

func normalizeAttachmentRef(a AttachmentRef) AttachmentRef {
	if a.Size == 0 && a.SizeBytes > 0 {
		a.Size = a.SizeBytes
	} else if a.SizeBytes == 0 && a.Size > 0 {
		a.SizeBytes = a.Size
	}
	if a.PreviewURL == "" && a.URL != "" {
		a.PreviewURL = a.URL
	} else if a.URL == "" && a.PreviewURL != "" {
		a.URL = a.PreviewURL
	}
	if !a.IsImage && (strings.EqualFold(a.Kind, "image") || isSafeRasterImageMIME(strings.ToLower(strings.TrimSpace(a.MIME)))) {
		a.IsImage = true
	}
	if a.Kind == "" {
		if a.IsImage {
			a.Kind = "image"
		} else {
			a.Kind = "file"
		}
	}
	return a
}

func normalizeAttachmentRefs(in []AttachmentRef) []AttachmentRef {
	if len(in) == 0 {
		return nil
	}
	out := make([]AttachmentRef, len(in))
	for i, a := range in {
		out[i] = normalizeAttachmentRef(a)
	}
	return out
}

func normalizeToolStep(s ToolStep) ToolStep {
	if len(s.Substeps) == 0 {
		s.Substeps = nil
		return s
	}
	subs := make([]ToolStep, len(s.Substeps))
	for i, sub := range s.Substeps {
		subs[i] = normalizeToolStep(sub)
	}
	s.Substeps = subs
	return s
}

func cloneToolStep(s ToolStep) ToolStep {
	if s.ExitCode != nil {
		v := *s.ExitCode
		s.ExitCode = &v
	}
	if s.Compaction != nil {
		c := *s.Compaction
		s.Compaction = &c
	}
	if len(s.Substeps) > 0 {
		subs := make([]ToolStep, len(s.Substeps))
		for i, sub := range s.Substeps {
			subs[i] = cloneToolStep(sub)
		}
		s.Substeps = subs
	} else {
		s.Substeps = nil
	}
	return s
}

func cloneToolSteps(in []ToolStep) []ToolStep {
	out := make([]ToolStep, len(in))
	for i, st := range in {
		out[i] = cloneToolStep(st)
	}
	return out
}

func normalizeTurn(t Turn) Turn {
	if t.Steps == nil {
		t.Steps = []ToolStep{}
	} else {
		steps := make([]ToolStep, len(t.Steps))
		for i, st := range t.Steps {
			steps[i] = normalizeToolStep(st)
		}
		t.Steps = steps
	}
	if len(t.Blocks) > 0 {
		t.Blocks = cloneSlice(t.Blocks)
	} else {
		t.Blocks = nil
	}
	t.EditedFiles = nonNilSlice(t.EditedFiles)
	t.Attachments = normalizeAttachmentRefs(t.Attachments)
	return t
}

func normalizeQueuedMessage(q QueuedMessage) QueuedMessage {
	q.Attachments = normalizeAttachmentRefs(q.Attachments)
	return q
}

func normalizeThreadDetail(td ThreadDetail) ThreadDetail {
	if td.Turns == nil {
		td.Turns = []Turn{}
	} else {
		turns := make([]Turn, len(td.Turns))
		for i, t := range td.Turns {
			turns[i] = normalizeTurn(t)
		}
		td.Turns = turns
	}
	if td.Queue == nil {
		td.Queue = []QueuedMessage{}
	} else {
		q := make([]QueuedMessage, len(td.Queue))
		for i, item := range td.Queue {
			q[i] = normalizeQueuedMessage(item)
		}
		td.Queue = q
	}
	td.PendingApprovals = nonNilSlice(td.PendingApprovals)
	if td.CreatedAt == "" {
		// Threads saved before created_at existed take their first prompt's time.
		if len(td.Turns) > 0 && td.Turns[0].CreatedAt != "" {
			td.CreatedAt = td.Turns[0].CreatedAt
		} else {
			td.CreatedAt = td.UpdatedAt
		}
	}
	return td
}

func normalizeThreadSummaries(list []ThreadSummary) []ThreadSummary {
	return nonNilSlice(list)
}

func normalizeConnectorGrant(g ConnectorGrant) ConnectorGrant {
	g.AvailableScopes = nonNilSlice(g.AvailableScopes)
	return g
}

func normalizeMCPServerStatus(m MCPServerStatus) MCPServerStatus {
	m.Agents = nonNilSlice(m.Agents)
	return m
}

func normalizeGovernance(g MachineGovernance) MachineGovernance {
	if g.Connectors == nil {
		g.Connectors = []ConnectorGrant{}
	} else {
		conns := make([]ConnectorGrant, len(g.Connectors))
		for i, c := range g.Connectors {
			conns[i] = normalizeConnectorGrant(c)
		}
		g.Connectors = conns
	}
	g.PendingApprovals = nonNilSlice(g.PendingApprovals)
	if g.MCPServers == nil {
		g.MCPServers = []MCPServerStatus{}
	} else {
		mcps := make([]MCPServerStatus, len(g.MCPServers))
		for i, m := range g.MCPServers {
			mcps[i] = normalizeMCPServerStatus(m)
		}
		g.MCPServers = mcps
	}
	g.Webhooks = nonNilSlice(g.Webhooks)
	g.Triggers = nonNilSlice(g.Triggers)
	g.TriggerRuns = nonNilSlice(g.TriggerRuns)
	g.Snapshots = nonNilSlice(g.Snapshots)
	return g
}

func normalizeApprovalDecision(r ApprovalDecisionResponse) ApprovalDecisionResponse {
	if r.Grant != nil {
		cp := normalizeConnectorGrant(*r.Grant)
		r.Grant = &cp
	}
	return r
}

func normalizeFleet(f FleetResponse) FleetResponse {
	f.Machines = nonNilSlice(f.Machines)
	return f
}

func normalizeGit(g GitState) GitState {
	g.Worktrees = nonNilSlice(g.Worktrees)
	g.Files = nonNilSlice(g.Files)
	return g
}

func normalizePorts(p []ListeningPort) []ListeningPort {
	return nonNilSlice(p)
}

func normalizeBrowserTabs(r BrowserTabsResponse) BrowserTabsResponse {
	r.Tabs = nonNilSlice(r.Tabs)
	return r
}

func normalizeBrowserTabSlice(tabs []BrowserTab) []BrowserTab {
	return nonNilSlice(tabs)
}

func normalizeTerminals(w []TerminalWindow) []TerminalWindow {
	return nonNilSlice(w)
}

func normalizeAgentModelOption(m AgentModelOption) AgentModelOption {
	if len(m.EffortLevels) == 0 {
		m.EffortLevels = nil
	} else {
		m.EffortLevels = cloneSlice(m.EffortLevels)
	}
	return m
}

func normalizeAgents(a []AgentOption) []AgentOption {
	if a == nil {
		return []AgentOption{}
	}
	out := make([]AgentOption, len(a))
	for i, opt := range a {
		if opt.Models == nil {
			opt.Models = []AgentModelOption{}
		} else {
			mods := make([]AgentModelOption, len(opt.Models))
			for j, m := range opt.Models {
				mods[j] = normalizeAgentModelOption(m)
			}
			opt.Models = mods
		}
		out[i] = opt
	}
	return out
}

func normalizeWorkspaceEvent(ev WorkspaceEvent) WorkspaceEvent {
	if ev.Step != nil {
		st := normalizeToolStep(*ev.Step)
		ev.Step = &st
	}
	switch p := ev.Payload.(type) {
	case ThreadDetail:
		ev.Payload = normalizeThreadDetail(p)
	case *ThreadDetail:
		if p != nil {
			ev.Payload = normalizeThreadDetail(*p)
		}
	case MachineGovernance:
		ev.Payload = normalizeGovernance(p)
	case *MachineGovernance:
		if p != nil {
			ev.Payload = normalizeGovernance(*p)
		}
	case FleetResponse:
		ev.Payload = normalizeFleet(p)
	case *FleetResponse:
		if p != nil {
			ev.Payload = normalizeFleet(*p)
		}
	case GitState:
		ev.Payload = normalizeGit(p)
	case *GitState:
		if p != nil {
			ev.Payload = normalizeGit(*p)
		}
	case ConnectorGrant:
		ev.Payload = normalizeConnectorGrant(p)
	case *ConnectorGrant:
		if p != nil {
			ev.Payload = normalizeConnectorGrant(*p)
		}
	case ApprovalDecisionResponse:
		ev.Payload = normalizeApprovalDecision(p)
	case BrowserTabsResponse:
		ev.Payload = normalizeBrowserTabs(p)
	case []ListeningPort:
		ev.Payload = normalizePorts(p)
	case []ThreadSummary:
		ev.Payload = normalizeThreadSummaries(p)
	case []TerminalWindow:
		ev.Payload = normalizeTerminals(p)
	case []AgentOption:
		ev.Payload = normalizeAgents(p)
	case map[string]any:
		cp := make(map[string]any, len(p))
		for k, v := range p {
			switch val := v.(type) {
			case []ListeningPort:
				cp[k] = normalizePorts(val)
			case []ThreadSummary:
				cp[k] = normalizeThreadSummaries(val)
			case []TerminalWindow:
				cp[k] = normalizeTerminals(val)
			case []BrowserTab:
				cp[k] = normalizeBrowserTabSlice(val)
			case []AgentOption:
				cp[k] = normalizeAgents(val)
			case []string:
				cp[k] = nonNilSlice(val)
			case ThreadDetail:
				cp[k] = normalizeThreadDetail(val)
			case MachineGovernance:
				cp[k] = normalizeGovernance(val)
			case FleetResponse:
				cp[k] = normalizeFleet(val)
			case GitState:
				cp[k] = normalizeGit(val)
			default:
				cp[k] = v
			}
		}
		ev.Payload = cp
	}
	return ev
}
