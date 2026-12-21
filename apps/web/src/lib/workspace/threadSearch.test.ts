import { describe, expect, it } from 'vitest';
import { collectDomSearchRanges } from './domHighlight';
import {
	buildSnippet,
	compileSearchPattern,
	findRegexSpans,
	searchTurns,
	splitHighlightSegments,
	splitSnippetBySpan
} from './threadSearch';
import type { Turn } from './types';

function makeTurn(overrides: Partial<Turn> = {}): Turn {
	return {
		id: 'turn-1',
		index: 0,
		prompt: '',
		created_at: '2026-12-20T14:00:00Z',
		steps: [],
		assistant_md: '',
		streaming: false,
		edited_files: [],
		context_tokens: 0,
		output_tokens: 0,
		...overrides
	};
}

describe('threadSearch', () => {
	it('compiles literal, case-sensitive, whole-word, and regex queries safely', () => {
		const lit = compileSearchPattern('foo.bar');
		expect(lit.error).toBeNull();
		expect(findRegexSpans('fooXbar foo.bar', lit.regex!)).toEqual([[8, 15]]);

		const ci = compileSearchPattern('Token', { caseSensitive: false });
		expect(findRegexSpans('token TOKEN', ci.regex!)).toEqual([
			[0, 5],
			[6, 11]
		]);

		const cs = compileSearchPattern('Token', { caseSensitive: true });
		expect(findRegexSpans('token Token TOKEN', cs.regex!)).toEqual([[6, 11]]);

		const ww = compileSearchPattern('id', { wholeWord: true });
		expect(findRegexSpans('valid id_1 id = 42', ww.regex!)).toEqual([[11, 13]]);

		const bad = compileSearchPattern('[unclosed', { regex: true });
		expect(bad.regex).toBeNull();
		expect(bad.error).toBeTruthy();

		// Zero-width regex matches never loop infinitely.
		const zero = compileSearchPattern('^|foo', { regex: true });
		expect(zero.error).toBeNull();
		expect(findRegexSpans('abc foo def', zero.regex!)).toEqual([[4, 7]]);
	});

	it('counts individual occurrences across prompts, replies, tool steps, and nested substeps', () => {
		const turns: Turn[] = [
			makeTurn({
				id: 't1',
				index: 0,
				prompt: 'Fix gateway timeout and check gateway logs',
				steps: [
					{
						id: 's1',
						kind: 'bash',
						label: 'Run gateway check',
						command: 'curl http://gateway/health',
						output: 'gateway: ok',
						status: 'ok',
						substeps: [
							{
								id: 'sub1',
								kind: 'read',
								label: 'Read gateway.go',
								output: 'const gatewayAddr = "127.0.0.1"',
								status: 'ok'
							}
						]
					}
				],
				assistant_md: 'Updated gateway retry backoff so gateway recovers fast.'
			})
		];

		const all = searchTurns(turns, 'gateway');
		expect(all.error).toBeNull();
		expect(all.matchedTurnIds.has('t1')).toBe(true);
		// 2 in prompt + 2 in reply + 5 in step/substep fields = 9 occurrences
		expect(all.matches.length).toBeGreaterThanOrEqual(8);
		expect(all.toolMatchCount).toBeGreaterThanOrEqual(4);

		const promptsOnly = searchTurns(turns, 'gateway', { scope: 'prompts' });
		expect(promptsOnly.matches).toHaveLength(2);
		expect(promptsOnly.matches.every((m) => m.source === 'prompt')).toBe(true);

		const repliesOnly = searchTurns(turns, 'gateway', { scope: 'replies' });
		expect(repliesOnly.matches).toHaveLength(2);
		expect(repliesOnly.matches.every((m) => m.source === 'reply')).toBe(true);

		const toolsOnly = searchTurns(turns, 'gateway', { scope: 'tools' });
		expect(toolsOnly.matches.every((m) => m.source === 'tool')).toBe(true);
		expect(toolsOnly.matches.some((m) => m.stepId === 'sub1' && m.parentStepId === 's1')).toBe(true);
	});

	it('respects interleaved blocks without double-counting assistant_md', () => {
		const turns: Turn[] = [
			makeTurn({
				id: 't-blocks',
				assistant_md: 'alpha beta',
				blocks: [
					{ kind: 'text', text: 'alpha' },
					{ kind: 'step', step_id: 's1' },
					{ kind: 'text', text: 'beta alpha' }
				]
			})
		];
		const res = searchTurns(turns, 'alpha', { scope: 'replies' });
		expect(res.matches).toHaveLength(2);
	});

	it('caps huge result sets cleanly without throwing', () => {
		const turns: Turn[] = [
			makeTurn({
				id: 't-big',
				assistant_md: 'needle '.repeat(600)
			})
		];
		const res = searchTurns(turns, 'needle', {}, 50);
		expect(res.matches).toHaveLength(50);
		expect(res.capped).toBe(true);
	});

	it('extracts clean snippets and highlight segments with exact offsets', () => {
		const longText =
			'First sentence with lots of introductory context before the important TokenRefresh mutex fix happens right here in the middle of a long paragraph.';
		const idx = longText.indexOf('TokenRefresh');
		const { snippet, matchStart, matchEnd } = buildSnippet(
			longText,
			idx,
			idx + 'TokenRefresh'.length
		);
		expect(snippet.slice(matchStart, matchEnd)).toBe('TokenRefresh');
		expect(snippet.startsWith('…')).toBe(true);

		const spanSegs = splitSnippetBySpan(snippet, matchStart, matchEnd);
		expect(spanSegs.filter((s) => s.match).map((s) => s.text)).toEqual(['TokenRefresh']);

		const segs = splitHighlightSegments('Fix TokenRefresh in tokenrefresh.go', 'tokenrefresh');
		expect(segs.filter((s) => s.match).map((s) => s.text)).toEqual([
			'TokenRefresh',
			'tokenrefresh'
		]);
	});

	it('builds DOM Ranges spanning syntax-highlighted spans while skipping UI chrome', () => {
		const root = document.createElement('div');
		root.innerHTML = `
			<article data-turn-id="turn-1">
				<div class="user-turn">
					<p class="user-text">Fix handleSearch(ctx) bug</p>
					<div class="user-turn-actions"><button>handleSearch</button></div>
				</div>
				<div class="ws-md">
					<div class="ws-md-block">
						<pre><div class="code-head"><span>go</span><button class="code-copy">handleSearch</button></div><code><span class="tok-fn">handleSearch</span><span class="tok-punc">(</span><span class="tok-arg">ctx</span><span class="tok-punc">)</span></code></pre>
					</div>
				</div>
				<div class="step-item" data-step-id="step-42">
					<div class="step-body">Matched handleSearch(ctx) in search.go</div>
				</div>
			</article>
		`;
		document.body.appendChild(root);
		try {
			const res = collectDomSearchRanges(root, 'handleSearch(ctx)');
			// Document order: prompt first, then code block reply, then step-item tool.
			expect(res.ranges).toHaveLength(3);
			expect(res.ranges.map((r) => r.source)).toEqual(['prompt', 'reply', 'tool']);
			expect(res.ranges[0].range.toString()).toBe('handleSearch(ctx)');
			expect(res.ranges[1].range.toString()).toBe('handleSearch(ctx)');
			expect(res.ranges[2].stepId).toBe('step-42');
			expect(res.ranges[2].range.toString()).toBe('handleSearch(ctx)');

			const repliesOnly = collectDomSearchRanges(root, 'handleSearch(ctx)', { scope: 'replies' });
			expect(repliesOnly.ranges).toHaveLength(1);
			expect(repliesOnly.ranges[0].source).toBe('reply');
		} finally {
			root.remove();
		}
	});
});
