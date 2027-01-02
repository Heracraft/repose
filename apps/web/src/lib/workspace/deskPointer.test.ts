import { describe, expect, it } from 'vitest';
import {
	applyDeskPointer,
	deskMentionPath,
	deskPageUrl,
	deskPointerFor,
	isWholeMention
} from './deskPointer';

const ROOT = '/home/dev/kestrel';
const file = { file: { path: `${ROOT}/docs/ARCHITECTURE.md`, worktree: ROOT } };
const page = { page: { port: 4311, path: '/api/summary' } };

describe('the phrase', () => {
	it.each([
		['Summarise this file.', 'Summarise this file'],
		['what does This  File do', 'what does This  File'],
		['Tighten this doc', 'Tighten this doc'],
		['Is this document current?', 'Is this document'],
		['explain this diff to me', 'explain this diff']
	])('%s points at the shown file', (draft, upTo) => {
		const p = deskPointerFor(draft, file, { root: ROOT });
		expect(p).toMatchObject({ kind: 'file', label: '@docs/ARCHITECTURE.md', mention: 'docs/ARCHITECTURE.md' });
		expect(draft.slice(0, p!.at)).toBe(upTo);
	});

	it.each(['Check this page', 'does this app load?', 'reload this preview'])(
		'%s points at the previewed address',
		(draft) => {
			expect(deskPointerFor(draft, page)).toMatchObject({
				kind: 'page',
				label: 'http://localhost:4311/api/summary'
			});
		}
	);

	it.each(['this filename is wrong', 'fix this', 'thisfile', 'this files', 'a file', 'this pager', 'this application'])(
		'%s is no pointer',
		(draft) => {
			expect(deskPointerFor(draft, { ...file, ...page }, { root: ROOT })).toBeNull();
		}
	);

	it('needs the thing it names beside the thread', () => {
		expect(deskPointerFor('Summarise this file', {})).toBeNull();
		expect(deskPointerFor('Summarise this file', page)).toBeNull();
		expect(deskPointerFor('Check this page', file, { root: ROOT })).toBeNull();
		expect(deskPointerFor('Check this page', { page: { port: 0 } })).toBeNull();
		// The folder list is no file.
		expect(deskPointerFor('this file', { file: { path: ROOT, worktree: ROOT } }, { root: ROOT })).toBeNull();
		expect(deskPointerFor('', file)).toBeNull();
	});

	it('says nothing once the mention is in the draft', () => {
		expect(
			deskPointerFor('Summarise this file @docs/ARCHITECTURE.md.', file, { root: ROOT })
		).toBeNull();
		expect(
			deskPointerFor('Check this page http://localhost:4311/api/summary', page)
		).toBeNull();
		// Another file's mention is not this one's.
		expect(deskPointerFor('this file, not @src/auth.mjs', file, { root: ROOT })).not.toBeNull();
	});
});

describe('the path a mention names', () => {
	it('is from the thread checkout when the file is in it', () => {
		expect(deskMentionPath(`${ROOT}/src/ledger.mjs`, ROOT, ROOT)).toBe('src/ledger.mjs');
		expect(deskMentionPath('src/ledger.mjs', ROOT, `${ROOT}/`)).toBe('src/ledger.mjs');
	});

	it('is whole for a file of another worktree', () => {
		expect(deskMentionPath('/home/dev/kestrel-fix/src/ledger.mjs', '/home/dev/kestrel-fix', ROOT)).toBe(
			'/home/dev/kestrel-fix/src/ledger.mjs'
		);
	});

	it('is from its own worktree when no checkout is known', () => {
		expect(deskMentionPath(`${ROOT}/src/ledger.mjs`, ROOT)).toBe('src/ledger.mjs');
		expect(deskMentionPath('/etc/hosts')).toBe('/etc/hosts');
	});

	it('gives an address a leading slash and drops a bare one', () => {
		expect(deskPageUrl(4311)).toBe('http://localhost:4311');
		expect(deskPageUrl(4311, '/')).toBe('http://localhost:4311');
		expect(deskPageUrl(4311, 'api/summary')).toBe('http://localhost:4311/api/summary');
	});
});

describe('accepting', () => {
	it('puts the mention right after the phrase and keeps the caret in the text that follows', () => {
		const draft = 'Summarise this file. Then list its risks';
		const p = deskPointerFor(draft, file, { root: ROOT })!;
		// The caret sits after "Then".
		const res = applyDeskPointer(draft, 25, p);
		expect(res.draft).toBe('Summarise this file @docs/ARCHITECTURE.md. Then list its risks');
		expect(res.draft.slice(0, res.caret)).toBe('Summarise this file @docs/ARCHITECTURE.md. Then');
	});

	it('leaves a caret before the phrase alone', () => {
		const draft = 'Summarise this file. Then list its risks';
		const p = deskPointerFor(draft, file, { root: ROOT })!;
		expect(applyDeskPointer(draft, 4, p).caret).toBe(4);
	});

	it('ends with one space when the phrase ends the draft, so typing goes on', () => {
		for (const draft of ['Summarise this file', 'Summarise this file  ']) {
			const p = deskPointerFor(draft, file, { root: ROOT })!;
			const res = applyDeskPointer(draft, draft.length, p);
			expect(res.draft).toBe('Summarise this file @docs/ARCHITECTURE.md ');
			expect(res.caret).toBe(res.draft.length);
		}
	});

	it('inserts an address the same way', () => {
		const draft = 'Does this page show three cards?';
		const p = deskPointerFor(draft, page)!;
		expect(applyDeskPointer(draft, draft.length, p).draft).toBe(
			'Does this page http://localhost:4311/api/summary show three cards?'
		);
	});

	it('offers nothing a second time', () => {
		const draft = 'Summarise this file';
		const p = deskPointerFor(draft, file, { root: ROOT })!;
		const next = applyDeskPointer(draft, draft.length, p).draft;
		expect(deskPointerFor(next, file, { root: ROOT })).toBeNull();
	});
});

describe('a mention that is already whole', () => {
	it('does not ask the file list again', () => {
		const mentioned = ['docs/ARCHITECTURE.md'];
		expect(isWholeMention('docs/ARCHITECTURE.md', mentioned)).toBe(true);
		expect(isWholeMention('docs/ARCHITECTURE.md.', mentioned)).toBe(true);
		expect(isWholeMention('docs/ARCHITECTURE.md?)', mentioned)).toBe(true);
		expect(isWholeMention('docs/ARCHITECTURE.mdx', mentioned)).toBe(false);
		expect(isWholeMention('docs/ARCH', mentioned)).toBe(false);
		expect(isWholeMention('docs/ARCHITECTURE.md', [])).toBe(false);
	});
});
