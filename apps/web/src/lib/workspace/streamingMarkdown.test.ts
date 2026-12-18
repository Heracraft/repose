import { describe, expect, it } from 'vitest';
import { renderMarkdown } from './markdown';
import { splitAssistantMarkdownBlocks, splitStableMarkdownBlocks } from './streamingMarkdown';
import { isThreadDetailEquivalent } from './threadCache';
import type { ThreadDetail } from './types';

describe('splitStableMarkdownBlocks', () => {
	it('splits top-level paragraphs while keeping fenced code blocks intact', () => {
		const md = [
			'Intro paragraph line 1.',
			'',
			'```go',
			'func hello() {',
			'',
			'    fmt.Println("hi")',
			'}',
			'```',
			'',
			'Closing paragraph still typing'
		].join('\n');

		const blocks = splitStableMarkdownBlocks(md);
		expect(blocks).toHaveLength(3);
		expect(blocks[0]).toBe('Intro paragraph line 1.');
		expect(blocks[1]).toContain('func hello()');
		expect(blocks[1]).toContain('fmt.Println("hi")');
		expect(blocks[2]).toBe('Closing paragraph still typing');
	});

	it('does not split an unclosed trailing code fence with blank lines', () => {
		const md = ['Lead paragraph.', '', '~~~ts', 'const a = 1;', '', 'const b = 2;'].join('\n');
		const blocks = splitStableMarkdownBlocks(md);
		expect(blocks).toHaveLength(2);
		expect(blocks[0]).toBe('Lead paragraph.');
		expect(blocks[1]).toContain('const b = 2;');
	});

	it('eliminates O(N^2) re-parsing across a 10 KB streamed reply with code blocks', () => {
		const sections: string[] = [];
		for (let s = 1; s <= 10; s += 1) {
			sections.push(`## Section ${s}\n\nParagraph ${s} explains the root cause and fix across all harnesses in detail.`);
			sections.push(
				'```go\n' + `func handler${s}(x int) int { return x * ${s} }\n`.repeat(12) + '```'
			);
		}
		const full = sections.join('\n\n');
		expect(full.length).toBeGreaterThan(6000);

		// Simulate 250 streaming chunks arriving incrementally.
		const cache = new Map<string, string>();
		let parseCalls = 0;
		let parsedChars = 0;
		const step = Math.max(1, Math.floor(full.length / 250));
		for (let len = step; len <= full.length; len += step) {
			const prefix = full.slice(0, len);
			const blocks = splitStableMarkdownBlocks(prefix);
			for (let i = 0; i < blocks.length; i += 1) {
				const b = blocks[i];
				const cacheable = i < blocks.length - 1;
				if (cacheable && cache.has(b)) continue;
				parseCalls += 1;
				parsedChars += b.length;
				const html = renderMarkdown(b);
				if (cacheable) cache.set(b, html);
			}
		}

		// Without block splitting, 250 streaming frames re-parse ~250 * (full.length / 2) chars (~900 KB+).
		// With block splitting, completed blocks parse once so total chars parsed drops >8x
		// AND the cache holds only completed blocks (never 250 ephemeral streaming prefixes).
		const naiveTotalChars = Math.floor((250 * full.length) / 2);
		expect(parsedChars).toBeLessThan(naiveTotalChars * 0.15);
		expect(cache.size).toBeLessThanOrEqual(35);
		expect(parseCalls).toBeGreaterThan(0);
	});
});

describe('splitAssistantMarkdownBlocks', () => {
	it('keeps loose ordered lists in one block so numbering does not reset', () => {
		const md = ['Intro.', '', '1. First', '', '1. Second', '', '1. Third', '', 'Outro.'].join('\n');
		const blocks = splitAssistantMarkdownBlocks(md);
		expect(blocks).toEqual(['Intro.', '1. First\n\n1. Second\n\n1. Third', 'Outro.']);

		const html = blocks.map((b) => renderMarkdown(b)).join('');
		expect(html.match(/<ol>/g)).toHaveLength(1);
		expect(html.match(/<li>/g)).toHaveLength(3);
	});

	it('keeps 4-space indented list continuations inside the same list block', () => {
		const md = [
			'- First item',
			'',
			'    Continuation paragraph inside item 1.',
			'',
			'- Second item',
			'',
			'Closing paragraph.'
		].join('\n');
		const blocks = splitAssistantMarkdownBlocks(md);
		expect(blocks).toEqual([
			'- First item\n\n    Continuation paragraph inside item 1.\n\n- Second item',
			'Closing paragraph.'
		]);

		const html = renderMarkdown(blocks[0]);
		expect(html.match(/<ul>/g)).toHaveLength(1);
		expect(html).toContain('Continuation paragraph inside item 1.');
	});

	it('returns source unsplit when link-reference definitions are present', () => {
		const md = ['Read [Repose docs][r] first.', '', 'Second paragraph.', '', '[r]: https://repose.run'].join(
			'\n'
		);
		const blocks = splitAssistantMarkdownBlocks(md);
		expect(blocks).toEqual([md]);
		expect(renderMarkdown(blocks[0])).toContain('href="https://repose.run"');
	});

	it('ignores inline code `<details>` and fenced code <details> so prose still splits cleanly', () => {
		const md = [
			'Use `<details>` to collapse long logs.',
			'',
			'```html',
			'<details><summary>Code sample</summary>',
			'```',
			'',
			'Second paragraph.',
			'',
			'Third paragraph.'
		].join('\n');
		const blocks = splitAssistantMarkdownBlocks(md);
		expect(blocks).toEqual([
			'Use `<details>` to collapse long logs.',
			'```html\n<details><summary>Code sample</summary>\n```',
			'Second paragraph.',
			'Third paragraph.'
		]);
	});

	it('merges multi-paragraph uppercase <DETAILS> disclosures case-insensitively', () => {
		const md = [
			'<DETAILS><SUMMARY>More</SUMMARY>',
			'',
			'Hidden paragraph 1.',
			'',
			'Hidden paragraph 2.',
			'',
			'</DETAILS>',
			'',
			'After disclosure.'
		].join('\n');
		const blocks = splitAssistantMarkdownBlocks(md);
		expect(blocks).toHaveLength(2);
		expect(blocks[0]).toContain('Hidden paragraph 1.');
		expect(blocks[0]).toContain('Hidden paragraph 2.');
		expect(blocks[0]).toContain('</DETAILS>');
		expect(blocks[1]).toBe('After disclosure.');
	});
});

describe('isThreadDetailEquivalent', () => {
	function makeThread(): ThreadDetail {
		return {
			id: 'thr-1',
			machine: 'kanali',
			title: 'Test',
			agent: 'agy',
			model: 'gemini-4-neon-high',
			worktree: '/home/dev/kanali',
			branch: 'main',
			access_mode: 'full',
			bucket: 'ready',
			status: 'idle',
			pinned: false,
			settled: false,
			diff_additions: 0,
			diff_deletions: 0,
			turn_count: 1,
			context_tokens: 0,
			output_tokens: 0,
			updated_at: '2026-12-14T06:00:00Z',
			queue: [],
			pending_approvals: [],
			turns: [
				{
					id: 'turn-1',
					index: 0,
					prompt: 'hi',
					created_at: '2026-12-14T06:00:00Z',
					steps: [{ id: 'st-1', kind: 'bash', label: 'Run', status: 'running', output: '' }],
					assistant_md: 'ok',
					streaming: false,
					edited_files: [],
					context_tokens: 0,
					output_tokens: 0
				}
			]
		};
	}

	it('detects step status, plan_ready, and approval status changes within the same second', () => {
		const a = makeThread();
		const b = makeThread();
		expect(isThreadDetailEquivalent(a, b)).toBe(true);

		b.turns[0].steps[0].status = 'ok';
		expect(isThreadDetailEquivalent(a, b)).toBe(false);

		const c = makeThread();
		c.turns[0].plan_ready = true;
		expect(isThreadDetailEquivalent(a, c)).toBe(false);

		const d = makeThread();
		const e = makeThread();
		d.pending_approvals = [
			{
				id: 'apr-1',
				machine: 'kanali',
				thread_id: 'thr-1',
				kind: 'tool_exec',
				reason: 'bash',
				status: 'pending',
				created_at: '2026-12-14T06:00:00Z'
			}
		];
		e.pending_approvals = [{ ...d.pending_approvals[0], status: 'granted' }];
		expect(isThreadDetailEquivalent(d, e)).toBe(false);
	});
});
