// A grant's scope as the dashboard prints it. A connector's named scopes
// (viewer, editor, full) are the words the CLI takes, so they print as they
// are. A narrow scope is the api's own grammar, comma-separated
// product:access[:resource] with access read or edit
// (internal/connectors/narrow.go), which no page shows raw (council r3):
// "repo:edit:heracraft/skills" reads "Edit heracraft/skills".

export interface ScopeText {
	text: string;
	/** A named scope, an identifier: drawn in mono. A narrow one is a sentence. */
	named: boolean;
}

const VERB: Record<string, string> = { read: 'Read', edit: 'Edit' };

export function scopeText(scope: string): ScopeText {
	if (!scope.includes(':')) return { text: scope, named: true };
	const needs: string[] = [];
	for (const part of scope.split(',')) {
		const [product, access, ...rest] = part.trim().split(':');
		const verb = VERB[access?.toLowerCase() ?? ''];
		if (!product || !verb) return { text: scope, named: true };
		const resource = rest.join(':');
		// A repository names itself; any other product leads its resource.
		const what = product === 'repo' && resource ? resource : [product, resource].join(' ').trim();
		needs.push(`${needs.length === 0 ? verb : verb.toLowerCase()} ${what}`);
	}
	return { text: needs.join(', '), named: false };
}
