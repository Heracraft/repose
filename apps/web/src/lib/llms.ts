// The docs as plain markdown for agents (DECISIONS I-412): /llms.txt lists
// every page and every command, /docs/<slug>.md is one page's source with its links made
// absolute. The machine guide points an agent on a guest here, so a command
// it suggests matches the docs instead of its memory.
import { DOCS, docsBySection, type Doc } from './docs';
import { ORIGIN } from './links';

export { ORIGIN };

/** A docs link, /docs/sync#where, as the .md page an agent can fetch. */
export function absoluteLinks(body: string): string {
	return body.replace(
		/\]\(\/docs(?:\/([a-z0-9-]+))?(#[^)\s]*)?\)/g,
		(_, slug: string | undefined, anchor = '') => `](${ORIGIN}/docs/${slug ?? 'index'}.md${anchor})`
	);
}

export function docMarkdown(doc: Doc): string {
	const status = doc.experimental
		? '\n\nExperimental: this setup is new and can change or stop working.'
		: '';
	return `# ${doc.title}\n\n> ${doc.description}${status}\n\n${absoluteLinks(doc.body.trim())}\n`;
}

/** A markdown line as plain text: links keep their words, table escapes go. */
function plain(text: string): string {
	return text
		.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
		.replace(/\\\|/g, '|')
		.trim();
}

/** The text up to the first full stop that ends a sentence. */
function firstSentence(text: string): string {
	return /^.*?[.!?](?=\s|$)/.exec(text)?.[0] ?? text.replace(/:$/, '.');
}

/**
 * One line per command in the CLI reference, `usage`: what it does. A reader
 * that fetches only llms.txt can then name the command for a task, instead
 * of answering that it could not find one (I-2780). Read from the reference's
 * own headings and tables, so there is no second list to keep.
 */
export function commandLines(body: string): string[] {
	const found = new Map<string, string>();
	const add = (usage: string, what: string) => {
		const key = plain(usage);
		if (what && !found.has(key)) found.set(key, firstSentence(plain(what)));
	};
	const lines = body.split('\n');
	lines.forEach((line, i) => {
		const row = /^\| `(repose [^`]+)`\s*\| (.+?)\s*\|$/.exec(line);
		if (row) return add(row[1], row[2]);
		const heading = /^### `(repose [^`]+)`$/.exec(line);
		if (!heading) return;
		const next = lines.slice(i + 1).find((l) => l.trim() !== '') ?? '';
		// A table or an example under the heading is not a description.
		if (/^[A-Z`]/.test(next) && !next.startsWith('```')) add(heading[1], next);
	});
	return [...found].map(([usage, what]) => `- \`${usage}\`: ${what}`);
}

export function llmsTxt(): string {
	const lines = [
		'# repose',
		'',
		"> Isolated Ubuntu Linux microVMs per project for coding agents (Claude Code, Codex, Gemini CLI, OpenCode, Antigravity CLI, and Pi) with zero-trust cloud grants, snapshots, schedules, and webhooks, on repose cloud or your own Linux server or Mac mini (Apache 2.0). These pages describe the latest release of the `repose` CLI; `repose --version` prints the one installed, and on a repose machine `~/.repose/cli-version` holds the version on the user's laptop.",
		''
	];
	for (const { section, docs } of docsBySection()) {
		lines.push(`## ${section}`, '');
		for (const d of docs)
			lines.push(`- [${d.title}](${ORIGIN}/docs/${d.slug}.md): ${d.description}`);
		lines.push('');
	}
	const cli = DOCS.find((d) => d.slug === 'cli');
	if (cli) {
		lines.push('## Commands', '', `Flags are in the [CLI reference](${ORIGIN}/docs/cli.md).`, '');
		lines.push(...commandLines(cli.body), '');
	}
	return lines.join('\n');
}

export const SLUGS = DOCS.map((d) => d.slug);
