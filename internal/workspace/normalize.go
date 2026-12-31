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
	s.Label = RedactSecrets(s.Label)
	s.Summary = RedactSecrets(s.Summary)
	s.Command = RedactSecrets(s.Command)
	s.Detail = RedactSecrets(s.Detail)
	s.OldString = RedactSecrets(s.OldString)
	s.NewString = RedactSecrets(s.NewString)
	s.Output = RedactSecrets(s.Output)
	s.ErrorMsg = RedactSecrets(s.ErrorMsg)
	if s.Compaction != nil {
		cp := *s.Compaction
		cp.Summary = RedactSecrets(cp.Summary)
		cp.Error = RedactSecrets(cp.Error)
		s.Compaction = &cp
	}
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
		blks := cloneSlice(t.Blocks)
		if !t.Streaming {
			for i := range blks {
				if blks[i].Kind == "text" && blks[i].Text != "" {
					blks[i].Text = RedactSecrets(blks[i].Text)
				}
			}
		}
		t.Blocks = blks
	} else {
		t.Blocks = nil
	}
	if !t.Streaming && t.AssistantMD != "" {
		t.AssistantMD = RedactSecrets(t.AssistantMD)
	}
	if len(t.Approvals) > 0 {
		aps := make([]PendingApproval, len(t.Approvals))
		for i, ap := range t.Approvals {
			aps[i] = clonePendingApproval(ap)
		}
		t.Approvals = aps
	} else {
		t.Approvals = nil
	}
	t.EditedFiles = nonNilSlice(t.EditedFiles)
	t.Attachments = normalizeAttachmentRefs(t.Attachments)
	return t
}

const maxTurnApprovals = 32

// upsertTurnApproval records or updates an approval/questionnaire on a turn and,
// when appendBlock is true, appends a chronological TurnBlock{Kind:"approval"}
// at the current end of Turn.Blocks so later steps and prose render after it.
// Turn.Approval stays mirrored to the latest approval for one-release backwards
// compatibility with older clients.
func upsertTurnApproval(t *Turn, ap PendingApproval, appendBlock bool) {
	if t == nil || ap.ID == "" {
		return
	}
	cp := clonePendingApproval(ap)
	if appendBlock && len(t.Blocks) == 0 && (len(t.Steps) > 0 || t.AssistantMD != "") {
		seeded := make([]TurnBlock, 0, len(t.Steps)+2)
		for _, st := range t.Steps {
			seeded = append(seeded, TurnBlock{Kind: "step", StepID: st.ID})
		}
		if t.AssistantMD != "" {
			seeded = append(seeded, TurnBlock{Kind: "text", Text: t.AssistantMD})
		}
		t.Blocks = seeded
	}
	found := false
	for i := range t.Approvals {
		if t.Approvals[i].ID == cp.ID {
			t.Approvals[i] = clonePendingApproval(cp)
			found = true
			break
		}
	}
	if !found {
		t.Approvals = append(t.Approvals, clonePendingApproval(cp))
	}
	if appendBlock || t.Approval == nil || t.Approval.ID == cp.ID {
		latest := clonePendingApproval(cp)
		t.Approval = &latest
	}
	if appendBlock {
		hasBlock := false
		for _, blk := range t.Blocks {
			if blk.Kind == "approval" && blk.ApprovalID == cp.ID {
				hasBlock = true
				break
			}
		}
		if !hasBlock {
			t.Blocks = append(t.Blocks, TurnBlock{
				Kind:       "approval",
				ApprovalID: cp.ID,
			})
		}
	}
	// Cap per-turn approval history so long supervised turns stay bounded on disk and SSE.
	for len(t.Approvals) > maxTurnApprovals {
		dropIdx := -1
		for i, item := range t.Approvals {
			if item.Status != "pending" {
				dropIdx = i
				break
			}
		}
		if dropIdx < 0 {
			dropIdx = 0
		}
		droppedID := t.Approvals[dropIdx].ID
		t.Approvals = append(t.Approvals[:dropIdx], t.Approvals[dropIdx+1:]...)
		if len(t.Blocks) > 0 {
			kept := t.Blocks[:0]
			for _, blk := range t.Blocks {
				if blk.Kind == "approval" && blk.ApprovalID == droppedID {
					continue
				}
				kept = append(kept, blk)
			}
			t.Blocks = kept
		}
		if t.Approval != nil && t.Approval.ID == droppedID {
			if len(t.Approvals) > 0 {
				latest := clonePendingApproval(t.Approvals[len(t.Approvals)-1])
				t.Approval = &latest
			} else {
				t.Approval = nil
			}
		}
	}
}

// updateTurnApproval updates an approval already recorded on t (in either
// Turn.Approvals or legacy Turn.Approval) without changing its block position.
func updateTurnApproval(t *Turn, ap PendingApproval) bool {
	if t == nil || ap.ID == "" {
		return false
	}
	matched := false
	for i := range t.Approvals {
		if t.Approvals[i].ID == ap.ID {
			t.Approvals[i] = clonePendingApproval(ap)
			matched = true
		}
	}
	if t.Approval != nil && t.Approval.ID == ap.ID {
		cp := clonePendingApproval(ap)
		t.Approval = &cp
		matched = true
	}
	return matched
}

// turnApprovalList returns all unique approvals recorded on t (Approvals plus
// legacy Approval if not already present).
func turnApprovalList(t Turn) []PendingApproval {
	if len(t.Approvals) == 0 {
		if t.Approval == nil {
			return nil
		}
		return []PendingApproval{*t.Approval}
	}
	out := make([]PendingApproval, 0, len(t.Approvals)+1)
	seen := make(map[string]bool, len(t.Approvals)+1)
	for _, ap := range t.Approvals {
		if ap.ID != "" && !seen[ap.ID] {
			seen[ap.ID] = true
			out = append(out, ap)
		}
	}
	if t.Approval != nil && t.Approval.ID != "" && !seen[t.Approval.ID] {
		out = append(out, *t.Approval)
	}
	return out
}

// reconcilePendingTurnApprovals drops pending approvals (and their matching
// approval blocks) after a workspace daemon restart while retaining settled
// answers and decisions in their chronological blocks.
func reconcilePendingTurnApprovals(t *Turn) {
	if t == nil {
		return
	}
	var dropped map[string]bool
	if len(t.Approvals) > 0 {
		kept := make([]PendingApproval, 0, len(t.Approvals))
		for _, ap := range t.Approvals {
			if ap.Status == "pending" {
				if dropped == nil {
					dropped = make(map[string]bool)
				}
				dropped[ap.ID] = true
				continue
			}
			kept = append(kept, ap)
		}
		if len(kept) == 0 {
			t.Approvals = nil
		} else {
			t.Approvals = kept
		}
	}
	if t.Approval != nil && t.Approval.Status == "pending" {
		if dropped == nil {
			dropped = make(map[string]bool)
		}
		dropped[t.Approval.ID] = true
		if len(t.Approvals) > 0 {
			latest := clonePendingApproval(t.Approvals[len(t.Approvals)-1])
			t.Approval = &latest
		} else {
			t.Approval = nil
		}
	}
	if len(dropped) > 0 && len(t.Blocks) > 0 {
		kept := make([]TurnBlock, 0, len(t.Blocks))
		for _, blk := range t.Blocks {
			if blk.Kind == "approval" && dropped[blk.ApprovalID] {
				continue
			}
			kept = append(kept, blk)
		}
		t.Blocks = kept
	}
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
		inParallel(len(turns), func(i int) { turns[i] = normalizeTurn(td.Turns[i]) })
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
