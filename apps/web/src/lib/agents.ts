// The six agents every machine ships (docs/features/agents.md), as the
// dashboard names them: the id is the binary, the CLI's `--agent` and the
// api's `agent_default`; the name is the product's own (I-1702).
export const AGENTS: { id: string; name: string }[] = [
	{ id: 'claude', name: 'Claude Code' },
	{ id: 'codex', name: 'Codex' },
	{ id: 'opencode', name: 'opencode' },
	{ id: 'gemini', name: 'Gemini CLI' },
	{ id: 'agy', name: 'Antigravity CLI' },
	{ id: 'pi', name: 'pi' }
];

/**
 * The agents a machine on this runtime has: Antigravity CLI is on the
 * Ubuntu base (erofs) only, so a NixOS machine is not offered it (I-1762).
 */
export const agentsFor = (runtime: string | undefined) =>
	runtime === 'erofs' ? AGENTS : AGENTS.filter((a) => a.id !== 'agy');

/** "Claude Code" for claude; an id that is not one of the six is itself. */
export const agentName = (id: string) => AGENTS.find((a) => a.id === id)?.name ?? id;
