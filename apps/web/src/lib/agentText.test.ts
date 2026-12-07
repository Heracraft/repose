import { describe, expect, it } from 'vitest';
import { blocks, inline, plain, preview } from './agentText';

const FOLDED =
	'Both are done. - **main:** `/home/dev/kanali` was 4 commits behind `origin/main`. - **worktree:** clean';

describe('agentText', () => {
	it('reads bold and inline code, never the markers', () => {
		expect(inline('a **b** `c` d')).toEqual([
			{ kind: 'text', text: 'a ' },
			{ kind: 'strong', text: 'b' },
			{ kind: 'text', text: ' ' },
			{ kind: 'code', text: 'c' },
			{ kind: 'text', text: ' d' }
		]);
	});

	it('drops a marker a cut left without its partner', () => {
		expect(plain('see **`first-responder/SKILL.md`:** the repo and `cut')).toBe(
			'see first-responder/SKILL.md: the repo and cut'
		);
	});

	it('puts a folded list back into items', () => {
		const b = blocks(FOLDED);
		expect(b[0]).toEqual({ kind: 'p', parts: [{ kind: 'text', text: 'Both are done.' }] });
		expect(b[1].kind).toBe('ul');
		if (b[1].kind !== 'ul') return;
		expect(b[1].items).toHaveLength(2);
		expect(b[1].items[0][0]).toEqual({ kind: 'strong', text: 'main:' });
	});

	it('leaves a dash inside a sentence alone', () => {
		expect(blocks('pick a - or b')).toEqual([
			{ kind: 'p', parts: [{ kind: 'text', text: 'pick a - or b' }] }
		]);
	});

	it('reads numbered items and headings on their own lines', () => {
		const b = blocks('## Plan\n1. **EAS (cloud):** build\n2. local');
		expect(b[0]).toEqual({ kind: 'p', parts: [{ kind: 'strong', text: 'Plan' }] });
		expect(b[1].kind).toBe('ol');
	});

	it('joins a preview on one line with middots, code kept', () => {
		const p = preview(FOLDED);
		expect(p.map((x) => x.text).join('')).toBe(
			'Both are done. · main: /home/dev/kanali was 4 commits behind origin/main. · worktree: clean'
		);
		expect(p.some((x) => x.kind === 'strong')).toBe(false);
		expect(p.filter((x) => x.kind === 'code').map((x) => x.text)).toEqual([
			'/home/dev/kanali',
			'origin/main'
		]);
	});

	it('keeps a link’s words', () => {
		expect(plain('see [the docs](https://repose.run/docs)')).toBe('see the docs');
	});

	it('strips API-truncated markdown link syntax', () => {
		expect(plain('version 1.0.0 ([APK](htt…')).toBe('version 1.0.0 (APK…');
		expect(plain('policy in [apps/login/svelte.config.js](../shule…')).toBe(
			'policy in apps/login/svelte.config.js…'
		);
		expect(plain('check [infra/coolify/deploy.mts:…')).toBe('check infra/coolify/deploy.mts:…');
	});
});
