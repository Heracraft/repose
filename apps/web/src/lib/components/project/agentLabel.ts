// An agent as a person reads its name in a conversation (council r1):
// "Claude", "Codex", "Gemini", where the CLI and the machine say
// "claude", "codex", "gemini". opencode and pi write their own names in
// lower case, so they stay as they are; an agent this list does not know
// keeps the name the machine reports.
const NAMES: Record<string, string> = {
	claude: 'Claude',
	codex: 'Codex',
	gemini: 'Gemini',
	agy: 'Antigravity',
	shell: 'Terminal'
};

export function agentLabel(agent: string): string {
	return NAMES[agent] ?? agent;
}

/**
 * A name the dashboard built from an agent's ("claude (started 10:40)",
 * "claude · no terminal"), with the agent's own word swapped for its label.
 */
export function relabel(name: string, agent: string): string {
	return name === agent || name.startsWith(`${agent} `)
		? agentLabel(agent) + name.slice(agent.length)
		: name;
}
