// A grant's scope as the dashboard prints it. A connector's named scopes
// (viewer, editor, full) are the words the CLI takes, so they print as they
// are. A narrow scope is the api's own grammar, comma-separated
// product:access[:resource] with access read or edit
// (internal/connectors/narrow.go), which no page shows raw (council r3):
// "repo:edit:heracraft/skills" reads "Edit heracraft/skills".
//
// Multi-part grants group products that share (access, resource) so a 9-part
// grant in one resource group reads "Edit acr, containerapps, ... in rag-prod;
// read logs, monitor in rag-prod" instead of repeating the verb and resource.

export interface ScopeText {
	text: string;
	/** A named scope, an identifier: drawn in mono. A narrow one is a sentence. */
	named: boolean;
}

export interface ScopeGroup {
	access: 'read' | 'edit';
	verb: 'Read' | 'Edit';
	/** Product names, or repository owner/name when product === 'repo' with a resource. */
	items: string[];
	/** Shared resource qualifier (e.g. Azure RG, S3 bucket, DNS zone), or empty. */
	resource: string;
	/** Capitalised readable phrase for this group. */
	text: string;
}

export interface ScopeSummary {
	/** Compact grouped text with at most maxItems products/repos shown. */
	summary: string;
	/** Number of omitted items (0 when every item is shown in summary). */
	overflowCount: number;
	/** Full grouped text with all items. */
	full: string;
	/** Named preset or unparseable identifier. */
	named: boolean;
}

const VERB: Record<'read' | 'edit', 'Read' | 'Edit'> = { read: 'Read', edit: 'Edit' };

function formatGroup(verb: string, items: string[], resource: string): string {
	const list = items.join(', ');
	return resource ? `${verb} ${list} in ${resource}` : `${verb} ${list}`;
}

function joinGroups(groups: { verb: 'Read' | 'Edit'; items: string[]; resource: string }[]): string {
	const useSemi = groups.length > 1 && groups.some((g) => g.items.length > 1);
	const sep = useSemi ? '; ' : ', ';
	return groups
		.map((g, idx) => formatGroup(idx === 0 ? g.verb : g.verb.toLowerCase(), g.items, g.resource))
		.join(sep);
}

/**
 * Parses a narrow scope string into groups keyed by (access, resource) in
 * first-seen order. Returns null for named presets (viewer, editor, full) or
 * unparseable strings.
 */
export function scopeGroups(scope: string): ScopeGroup[] | null {
	if (!scope.includes(':')) return null;
	const parts = scope.split(',');
	const order: string[] = [];
	const byKey = new Map<
		string,
		{ access: 'read' | 'edit'; verb: 'Read' | 'Edit'; items: string[]; resource: string }
	>();
	for (const raw of parts) {
		const [product, accessRaw, ...rest] = raw.trim().split(':');
		const access = accessRaw?.toLowerCase();
		if (!product || (access !== 'read' && access !== 'edit')) return null;
		const rawResource = rest.join(':');
		// A repository names itself; any other product groups under its shared resource.
		const isRepo = product === 'repo' && rawResource !== '';
		const item = isRepo ? rawResource : product;
		const resource = isRepo ? '' : rawResource;
		const key = `${access}\0${resource}`;
		let g = byKey.get(key);
		if (!g) {
			g = { access, verb: VERB[access], items: [], resource };
			byKey.set(key, g);
			order.push(key);
		}
		if (!g.items.includes(item)) g.items.push(item);
	}
	if (order.length === 0) return null;
	return order.map((k) => {
		const g = byKey.get(k)!;
		return {
			...g,
			text: formatGroup(g.verb, g.items, g.resource)
		};
	});
}

export function scopeText(scope: string): ScopeText {
	const groups = scopeGroups(scope);
	if (!groups) return { text: scope, named: true };
	return { text: joinGroups(groups), named: false };
}

/**
 * Returns both a compact summary (capped at maxItems products/repos) and the
 * full grouped text for interactive "+N more" expansion in dense rows.
 */
export function scopeSummary(scope: string, maxItems = 3): ScopeSummary {
	const groups = scopeGroups(scope);
	if (!groups) {
		return { summary: scope, overflowCount: 0, full: scope, named: true };
	}
	const full = joinGroups(groups);
	const total = groups.reduce((acc, g) => acc + g.items.length, 0);
	if (maxItems <= 0 || total <= maxItems) {
		return { summary: full, overflowCount: 0, full, named: false };
	}
	let remaining = maxItems;
	const sliced: { verb: 'Read' | 'Edit'; items: string[]; resource: string }[] = [];
	for (const g of groups) {
		if (remaining <= 0) break;
		const take = g.items.slice(0, remaining);
		sliced.push({ verb: g.verb, items: take, resource: g.resource });
		remaining -= take.length;
	}
	return {
		summary: joinGroups(sliced),
		overflowCount: total - maxItems,
		full,
		named: false
	};
}
