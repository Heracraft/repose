import { describe, expect, it } from 'vitest';
import {
	isDiagramFenceLanguage,
	isMermaidFileName,
	renderDiagramAsync,
	renderDiagramSync
} from './diagrams';
import { renderMarkdown } from './markdown';
import { splitStableMarkdownBlocks } from './streamingMarkdown';

const DIAGRAM_SAMPLES: Record<string, string> = {
	flowchart: 'flowchart LR\n  A[Client] --> B{Gateway}\n  B -->|OK| C[(Postgres)]\n  B -->|401| D[Auth]',
	sequence: 'sequenceDiagram\n  User->>Web: Prompt\n  Web->>Agent: Turn\n  Agent-->>Web: Stream SVG',
	state: 'stateDiagram-v2\n  [*] --> Running\n  Running --> Paused: idle\n  Paused --> Frozen: 30m\n  Frozen --> Running: wake',
	er: 'erDiagram\n  PROJECT ||--o{ MACHINE : owns\n  MACHINE ||--o{ THREAD : hosts',
	class: 'classDiagram\n  class WorkspaceStore {\n    +selectThread()\n    +openFile()\n  }',
	gantt: 'gantt\n  title Rollout\n  section Web\n  Tables :a1, 2026-12-01, 2d\n  Diagrams :after a1, 3d',
	pie: 'pie title Agents\n  "Claude" : 40\n  "Codex" : 30\n  "Antigravity" : 30',
	gitGraph: 'gitGraph\n  commit\n  branch feat\n  commit\n  checkout main\n  merge feat',
	mindmap: 'mindmap\n  root((Repose))\n    Workspace\n      Chat\n      Files',
	xychart: 'xychart-beta\n  title "Render time"\n  x-axis [p50, p95, p99]\n  bar [1, 3, 8]',
	timeline: 'timeline\n  title Launch\n  2026-10 : Alpha\n  2026-12 : Beta',
	journey: 'journey\n  title Deploy\n  section Setup\n    Install CLI: 5: User\n    Run agent: 5: User'
};

describe('Pele diagram rendering across all permutations', () => {
	it('recognizes diagram fence aliases and standalone mermaid file extensions', () => {
		expect(isDiagramFenceLanguage('mermaid')).toBe(true);
		expect(isDiagramFenceLanguage('MERMAID')).toBe(true);
		expect(isDiagramFenceLanguage('mmd')).toBe(true);
		expect(isDiagramFenceLanguage('pele')).toBe(true);
		expect(isDiagramFenceLanguage('typescript')).toBe(false);
		expect(isDiagramFenceLanguage('')).toBe(false);

		expect(isMermaidFileName('arch.mmd')).toBe(true);
		expect(isMermaidFileName('docs/flow.MERMAID')).toBe(true);
		expect(isMermaidFileName('flow.mmd?raw=1')).toBe(true);
		expect(isMermaidFileName('README.md')).toBe(false);
		expect(isMermaidFileName('index.ts')).toBe(false);
	});

	it('renders every major Mermaid diagram type via pele/lazy and caches for instant sync renders', async () => {
		for (const [name, src] of Object.entries(DIAGRAM_SAMPLES)) {
			const asyncRes = await renderDiagramAsync(src);
			expect(asyncRes.status, `${name} should render via renderDiagramAsync`).toBe('svg');
			if (asyncRes.status === 'svg') {
				expect(asyncRes.svg).toContain('<svg');
				expect(asyncRes.svg).toContain('class="pele');
				expect(asyncRes.width).toBeGreaterThan(0);
				expect(asyncRes.height).toBeGreaterThan(0);
			}

			// After lazy load, renderDiagramSync returns synchronously with cached SVG.
			const syncRes = renderDiagramSync(src);
			expect(syncRes.status, `${name} should hit sync path after load`).toBe('svg');
		}
	});

	it('assigns distinct idPrefixes to different diagrams so SVG markers never collide', async () => {
		const a = await renderDiagramAsync('flowchart LR\n  A --> B');
		const b = await renderDiagramAsync('flowchart LR\n  X --> Y');
		expect(a.status).toBe('svg');
		expect(b.status).toBe('svg');
		if (a.status === 'svg' && b.status === 'svg') {
			expect(a.svg).not.toBe(b.svg);
		}
	});

	it('handles live token-by-token streaming without flashing red syntax errors', async () => {
		// Ensure flowchart module is loaded (as happens after first chunk).
		await renderDiagramAsync('flowchart LR\n  Seed --> Ready');

		const streamSteps = [
			'Here is the flow:\n\n```mermaid\n',
			'Here is the flow:\n\n```mermaid\nflowchart LR\n',
			'Here is the flow:\n\n```mermaid\nflowchart LR\n  A[Start] -->',
			'Here is the flow:\n\n```mermaid\nflowchart LR\n  A[Start] --> B[Finish]',
			'Here is the flow:\n\n```mermaid\nflowchart LR\n  A[Start] --> B[Finish]\n```\n\nDone.'
		];

		for (let i = 0; i < streamSteps.length - 1; i += 1) {
			const blocks = splitStableMarkdownBlocks(streamSteps[i]);
			const tail = blocks[blocks.length - 1];
			const html = renderMarkdown(tail, { streaming: true });
			// Partial diagrams never show an error banner during streaming.
			expect(html).not.toContain('ws-diagram-err');
			expect(html).not.toContain('data-ws-diagram-state="error"');
		}

		// Final settled reply renders both the SVG diagram and trailing prose cleanly.
		const finalHtml = renderMarkdown(streamSteps[streamSteps.length - 1]);
		expect(finalHtml).toContain('data-ws-diagram-state="ready"');
		expect(finalHtml).toContain('<svg');
		expect(finalHtml).toContain('<p>Done.</p>');
	});

	it('falls back cleanly to code view with an error caption on settled invalid Mermaid', async () => {
		await renderDiagramAsync('flowchart LR\n  Seed --> Ready');
		const bad = '```mermaid\nflowchart LR\n  A[Broken --> -->\n```';
		const html = renderMarkdown(bad, { streaming: false });
		expect(html).toContain('data-ws-diagram-state="error"');
		expect(html).toContain('data-ws-diagram-view="code"');
		expect(html).toContain('ws-diagram-err');
		expect(html).toContain('ws-diagram-code');
	});

	it('sanitizes XSS payloads and enforces size limits on untrusted diagram input', async () => {
		const xss = [
			'flowchart LR',
			'  A["<script>alert(1)</script>"] --> B["<img src=x onerror=alert(1)>"]',
			'  click B "javascript:alert(1)"'
		].join('\n');
		const res = await renderDiagramAsync(xss);
		expect(res.status).toBe('svg');
		if (res.status === 'svg') {
			expect(res.svg.toLowerCase()).not.toContain('<script');
			expect(res.svg.toLowerCase()).not.toContain('javascript:');
			expect(res.svg.toLowerCase()).not.toContain('onerror=');
		}

		const huge = 'flowchart LR\n' + '  A --> B\n'.repeat(10_000);
		const limitRes = await renderDiagramAsync(huge);
		expect(limitRes.status).toBe('error');
	});

	it('renders unified scrollable table shells identically for chat and markdown files', () => {
		const mdTable = [
			'| Column A | Column B | Column C | Column D | Column E | Column F |',
			'| :--- | :---: | ---: | :--- | :--- | :--- |',
			'| `api-gateway` | Healthy | 12ms | us-east-1 | Postgres 17 | Primary read/write node |'
		].join('\n');

		const chatHtml = renderMarkdown(mdTable);
		const fileHtml = renderMarkdown(mdTable, { basePath: '/home/dev/README.md', headingSlugs: true });

		for (const html of [chatHtml, fileHtml]) {
			expect(html).toContain('<div class="ws-md-table-shell"><div class="ws-md-table-wrap"><table>');
			expect(html).toContain('style="text-align:center"');
			expect(html).toContain('style="text-align:right"');
			expect(html).toContain('<code class="ws-inline-code">api-gateway</code>');
		}
	});
});
