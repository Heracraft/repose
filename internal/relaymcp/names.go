package relaymcp

// The names of the relay's tools. What a prompt tells an agent to call comes
// from here too, so the two cannot part (DECISIONS I-2704).
const (
	ToolList           = "agents_list"
	ToolSend           = "agent_send"
	ToolWait           = "agent_wait"
	ToolDelegate       = "delegate_task"
	ToolManageSubagent = "manage_subagent"
	// ToolSpawn is what machines on a base from before I-2645 have in the place
	// of ToolDelegate. It starts threads for the sidebar, and no subagents.
	ToolSpawn = "agent_spawn"
)
