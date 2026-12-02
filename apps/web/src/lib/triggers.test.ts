import { describe, expect, it } from 'vitest';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import {
	TRIGGER_REASONS,
	dedupeWords,
	eventFiles,
	eventNote,
	maskedURL,
	reasonSentence
} from './triggers';

// vitest runs with apps/web as the root, and the Go sources are four
// directories up: a repo-relative path, not an import URL, because this
// file is served to the browser bundle too.
const goSource = (path: string) => readFileSync(resolve('../../', path), 'utf8');

/**
 * A Go string expression of literals and names joined by `+`, built as
 * Go builds it: `"https://" + host + "/" + token` with the names given.
 * Anything else in the expression throws, so a changed Go function fails
 * here instead of being read wrong.
 */
function goString(expr: string, names: Record<string, string>): string {
	let out = '';
	let operand = true;
	for (const m of expr.matchAll(/"((?:[^"\\]|\\.)*)"|([A-Za-z_][\w.]*)|(\+)|(\S)/g)) {
		if (m[4] !== undefined) throw new Error(`not a string expression: ${expr}`);
		if (m[3] !== undefined) {
			if (operand) throw new Error(`a + with no operand: ${expr}`);
			operand = true;
			continue;
		}
		if (!operand) throw new Error(`two operands with no +: ${expr}`);
		if (m[1] !== undefined) out += JSON.parse(`"${m[1]}"`) as string;
		else if (m[2] in names) out += names[m[2]];
		else throw new Error(`no value for ${m[2]} in ${expr}`);
		operand = false;
	}
	if (operand) throw new Error(`not a whole expression: ${expr}`);
	return out;
}

// The reasons are one table (I-1256). The Go copy in
// internal/triggerrun is what the api writes, hostd bounds and the CLI
// prints; this holds the browser's copy to it, reason for reason. The
// first draft had four copies and two of them were already missing
// `clock_late`, so the most common skip on a machine that was off
// printed a raw token on two surfaces. The words are each surface's
// own to change; a reason one surface does not know is the defect.
describe('the trigger reasons', () => {
	const go = goSource('internal/triggerrun/triggerrun.go');
	const block = go.match(/var Sentences = map\[string\]string\{([\s\S]*?)\n\}/);
	const consts = Object.fromEntries(
		[...go.matchAll(/(Reason\w+)\s+= "([^"]+)"/g)].map((m) => [m[1], m[2]])
	);
	const fromGo = [...(block?.[1] ?? '').matchAll(/(Reason\w+):\s+"[^"]+",/g)].map(
		(m) => consts[m[1]]
	);

	it('reads the Go table', () => {
		expect(fromGo.length).toBeGreaterThan(20);
		expect(fromGo).not.toContain(undefined);
	});

	it('knows every reason the Go table knows, and no other', () => {
		expect(Object.keys(TRIGGER_REASONS).sort()).toEqual([...fromGo].sort());
	});

	it('has words for every reason', () => {
		for (const [reason, words] of Object.entries(TRIGGER_REASONS)) {
			expect(words.trim(), reason).not.toBe('');
			expect(reasonSentence(reason), reason).toBe(words);
		}
	});

	it('keeps a gate’s own line after the colon', () => {
		const said = reasonSentence('gated: no signature header');
		expect(said).toContain('no signature header');
		expect(said.startsWith(TRIGGER_REASONS.gated)).toBe(true);
	});

	it('prints a reason a newer api knows and this build does not', () => {
		expect(reasonSentence('something_new')).toBe('something_new');
		expect(reasonSentence(undefined)).toBe('');
	});
});

// The line repose adds after a webhook run's prompt names the event's
// files (DECISIONS I-1896), and a trigger's page prints the page's own
// copy of it under "The agent gets". What is held here is what the line
// carries, not its words.
describe('the line the agent gets about its event', () => {
	const run = eventFiles('triage', '01900000-0000-7000-8000-000000000001');

	it('names the event’s file and its headers’ file', () => {
		const note = eventNote(run.payload, run.headers);
		expect(note).toContain(run.payload);
		expect(note).toContain(run.headers);
	});

	// guestd names the payload alone for a fire with a payload and no
	// delivery (`--payload`, `--run`, Run again; I-1896). The page's
	// helper has no such form yet: it takes the headers' file as
	// required and prints the word `undefined` in its place (reported
	// with apps/web/src/lib/triggers.ts eventNote). Drop `.fails` when it
	// has the form.
	it.fails('names the event’s file alone, and no headers file, when there is none', () => {
		const note = eventNote as (payload: string, headers?: string) => string;
		const both = note(run.payload, run.headers);
		// What the two-file line says between the two paths introduces the
		// headers' file; a one-file line has nothing to introduce.
		const between = both.slice(
			both.indexOf(run.payload) + run.payload.length,
			both.indexOf(run.headers)
		);
		const one = note(run.payload, undefined);
		expect(one).toContain(run.payload);
		expect(one).not.toContain(between);
		expect(one).not.toContain(String(undefined));
	});

	// guestd's runDir: <home>/.repose/triggers/<name>/runs/<run>, with the
	// body in one file and the headers in another. The page names the two
	// files a run's Details list, and they have to be where guestd puts
	// them.
	it('names the files guestd writes, under the run’s own directory', () => {
		const go = goSource('internal/guestd/trigger/trigger.go');
		const body = (fn: string) =>
			go.match(
				new RegExp(`\\nfunc \\(r \\*Runner\\) ${fn}\\([^)]*\\) string \\{\\n([\\s\\S]*?)\\n\\}`)
			)?.[1] ?? '';
		const names = (fn: string) => [...body(fn).matchAll(/"([^"\\]*)"/g)].map((m) => m[1]);
		for (const fn of ['triggerDir', 'runDir', 'payloadPath', 'headersPath']) {
			expect(names(fn), fn).not.toEqual([]);
		}
		// `~` is the home guestd joins first, the dev user's.
		expect(body('triggerDir')).toContain('r.paths.Home()');
		const dir = ['~', ...names('triggerDir'), 'triage', ...names('runDir'), 'R1'].join('/');
		expect(eventFiles('triage', 'R1')).toEqual({
			payload: [dir, ...names('payloadPath')].join('/'),
			headers: [dir, ...names('headersPath')].join('/')
		});
	});
});

// The page draws a webhook URL with its token hidden (I-1906): the token
// is the URL's only secret, and a shared screen is a screen. The URLs
// are the ones the api and the fake build, read from their Go source, so
// a token moved to another place in the URL fails here first.
describe('a webhook URL as the page draws it', () => {
	const builders = {
		api: goSource('internal/api/webhooks/webhooks.go').match(
			/\nfunc \(s \*Store\) URL\(projectID, name, token string\) string \{\n\s*return ([^\n]+)\n\}/
		)?.[1],
		fake: goSource('internal/fakes/api/webhooks.go').match(
			/\nfunc webhookURL\(projectID, name, token string\) string \{\n\s*return ([^\n]+)\n\}/
		)?.[1]
	};
	// Tokens of the real length and alphabet (16 bytes, base64url).
	const tokens = ['q0Zf3x_9-Kp2LmN8vB4wTg', 'AAAAAAAAAAAAAAAAAAAAAA', '_-_-_-_-_-_-_-_-_-_-_-'];

	for (const [who, expr] of Object.entries(builders)) {
		it(`never holds the token of a URL the ${who} builds`, () => {
			expect(expr, `${who}: the Go function`).toBeTruthy();
			for (const token of tokens) {
				const url = goString(expr!, {
					's.hostname': 'hooks.repose.run',
					FakeWebhookHost: 'hooks.repose.test',
					projectID: '01900000-0000-7000-8000-000000000002',
					name: 'triage',
					token
				});
				expect(url, who).toContain(token);
				const drawn = maskedURL(url);
				expect(drawn, who).not.toContain(token);
				// The rest still says which URL it is.
				expect(drawn.startsWith(url.slice(0, url.length - token.length)), who).toBe(true);
			}
		});
	}
});

// A dedupe key is `header:NAME` or `json:FIELD` (internal/api/triggers
// ValidDedupe); the page prints it in words. What is held here is that
// the words name the field and never print the key's own syntax.
describe('a dedupe key in words', () => {
	it('names the header or the body field, without the key’s syntax', () => {
		for (const [kind, field] of [
			['header', 'X-GitHub-Delivery'],
			['json', 'data.id']
		]) {
			const words = dedupeWords(`${kind}:${field}`);
			expect(words).toContain(field);
			expect(words).not.toContain(`${kind}:`);
		}
	});

	it('tells a header from a body field of the same name', () => {
		expect(dedupeWords('header:id')).not.toBe(dedupeWords('json:id'));
	});

	it('prints a key it does not know as it came, and nothing for none', () => {
		expect(dedupeWords('query:id')).toBe('query:id');
		expect(dedupeWords(undefined)).toBe('');
		expect(dedupeWords('')).toBe('');
	});
});
