import type {
	AgentOption,
	AsideEntry,
	AttachmentRef,
	Machine,
	PendingApproval,
	QueuedMessage,
	SlashCommandOption,
	ThreadDetail,
	ThreadSummary,
	Turn
} from '$lib/workspace/types';

export const SAMPLE_MACHINE_SLUG = 'kanali';

const NOW_ISO = new Date().toISOString();
const MIN_AGO = (n: number) => new Date(Date.now() - n * 60_000).toISOString();

// Crisp self-contained SVG preview attachment (zero network dependency, always loads cleanly).
const ELEVATION_SVG = `<svg xmlns="http://www.w3.org/2000/svg" width="960" height="440" viewBox="0 0 960 440">
  <rect width="960" height="440" fill="#0d0d11"/>
  <rect x="36" y="36" width="888" height="368" rx="14" fill="#131318" stroke="#2c2d37"/>
  <rect x="64" y="64" width="400" height="128" rx="10" fill="#131318" stroke="#2c2d37"/>
  <rect x="64" y="64" width="400" height="36" rx="10" fill="#08080b"/>
  <text x="80" y="87" fill="#a1a1aa" font-family="ui-sans-serif,system-ui" font-size="13">Before: header #08080b &lt; body #131318</text>
  <text x="80" y="130" fill="#f4f4f5" font-family="ui-sans-serif,system-ui" font-size="13">claude local-conductor (ws-ceb980)</text>
  <text x="80" y="160" fill="#a1a1aa" font-family="ui-sans-serif,system-ui" font-size="12">Header sank darker than its own card body</text>
  <rect x="496" y="64" width="400" height="128" rx="10" fill="#131318" stroke="#363846"/>
  <rect x="496" y="64" width="400" height="36" rx="10" fill="#1c1d26"/>
  <text x="512" y="87" fill="#f4f4f5" font-family="ui-sans-serif,system-ui" font-size="13" font-weight="600">After: header #1c1d26 &gt; body #131318</text>
  <text x="512" y="130" fill="#f4f4f5" font-family="ui-sans-serif,system-ui" font-size="13">claude local-conductor (ws-ceb980)</text>
  <text x="512" y="160" fill="#a1a1aa" font-family="ui-sans-serif,system-ui" font-size="12">Header steps up cleanly in dark mode</text>
  <rect x="64" y="224" width="832" height="148" rx="10" fill="#14151c" stroke="#2c2d37"/>
  <rect x="64" y="224" width="832" height="34" rx="10" fill="#1c1d26"/>
  <text x="80" y="246" fill="#e4e4e7" font-family="ui-monospace,monospace" font-size="12">workspace.css · Dark Elevation Ladder</text>
  <rect x="80" y="276" width="144" height="72" rx="8" fill="#08080b" stroke="#2c2d37"/>
  <text x="94" y="306" fill="#a1a1aa" font-family="ui-monospace,monospace" font-size="11">Rail / Chrome</text>
  <text x="94" y="328" fill="#e4e4e7" font-family="ui-monospace,monospace" font-size="12">#08080b</text>
  <rect x="242" y="276" width="144" height="72" rx="8" fill="#0d0d11" stroke="#2c2d37"/>
  <text x="256" y="306" fill="#a1a1aa" font-family="ui-monospace,monospace" font-size="11">Canvas</text>
  <text x="256" y="328" fill="#e4e4e7" font-family="ui-monospace,monospace" font-size="12">#0d0d11</text>
  <rect x="404" y="276" width="144" height="72" rx="8" fill="#131318" stroke="#363846"/>
  <text x="418" y="306" fill="#a1a1aa" font-family="ui-monospace,monospace" font-size="11">Card / Body</text>
  <text x="418" y="328" fill="#e4e4e7" font-family="ui-monospace,monospace" font-size="12">#131318</text>
  <rect x="566" y="276" width="144" height="72" rx="8" fill="#1c1d26" stroke="#3f4150"/>
  <text x="580" y="306" fill="#d4d4d8" font-family="ui-monospace,monospace" font-size="11">Card Header</text>
  <text x="580" y="328" fill="#f4f4f5" font-family="ui-monospace,monospace" font-size="12">#1c1d26</text>
  <rect x="728" y="276" width="152" height="72" rx="8" fill="#242632" stroke="#525567"/>
  <text x="742" y="306" fill="#e4e4e7" font-family="ui-monospace,monospace" font-size="11">Nested Control</text>
  <text x="742" y="328" fill="#ffffff" font-family="ui-monospace,monospace" font-size="12">#242632</text>
</svg>`;

export const SAMPLE_IMAGE_DATA_URL = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(ELEVATION_SVG)}`;

// 240x135 real PNG (passes isSafeImageAttachment MIME check) depicting the dark elevation card.
export const SAMPLE_ATTACHMENT_PNG_URL =
	'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAPAAAACHCAIAAACnEEO8AAABm0lEQVR42u3aIQqEYBSFUTdgGCwGp4lZZDCa3KjVdQluwy5o843+HvhW8Djp8rI8/0jJlDmBgJaAloCWgBbQEtAS0BLQEtACWgJaAloCWgJaQJ/060cprAjQ1beRAgJaQAMtoCWgJaAFNNACGmgBLb0B9LKsOgpToIEGGmiggQYaaKCBBhpooGW2E9BAC2igBbQEtAS0gAZaQAMtoCWgpX+CbrtBCigIdFGUUkBAC2igBbQEtAS0gAZaQAMtoCWgJaAFNNACGmgBvW+aZqUX0AIaaAENtIAGWkADDbTZTgJaAlpAAy2g3VpAS0ALaKAFNNACWgJaAlpAe07ySAQ00EADDTTQQAtooAU00EADbbYT0BLQEtACGmgBDbSAloCWgBbQQAtooAW0lAzouulSCiyggRbQQAtooIEGGmiggRbQQAtooAU00EADDTTQQAtooAU00AIaaKCBBhpoCWgJaAENtIAGWkBLQEtAC2igBTTQAlp6MmgprMtBS3cOaAEtAS0BLQEtoCWgJaAloCWgBbQEtAS0BLQEtF7VBo/k002VlsdhAAAAAElFTkSuQmCC';

export const SAMPLE_ATTACHMENTS: AttachmentRef[] = [
	{
		id: 'att-img-1',
		name: 'accordion-elevation-report.png',
		kind: 'image',
		is_image: true,
		mime: 'image/png',
		width: 240,
		height: 135,
		size_bytes: 468,
		url: SAMPLE_ATTACHMENT_PNG_URL,
		preview_url: SAMPLE_ATTACHMENT_PNG_URL,
		data_url: SAMPLE_ATTACHMENT_PNG_URL
	},
	{
		id: 'att-file-1',
		name: 'workspace-elevation.diff',
		kind: 'file',
		is_image: false,
		mime: 'text/x-diff',
		size_bytes: 4_820,
		path: '/home/dev/kanali/workspace-elevation.diff'
	}
];

export const SAMPLE_DIAGRAM_SOURCE = `flowchart LR
  Rail["Rail / Chrome (#08080b)"] --> Canvas["Chat Canvas (#0d0d11)"]
  Canvas --> Card["Card / Accordion Body (#131318)"]
  Card --> Head["Card Header (--ws-card-head-bg)"]
  Head --> Ctrl["Nested Control (--ws-control-bg)"]`;

export const SAMPLE_AGENTS: AgentOption[] = [
	{
		kind: 'claude',
		label: 'Claude Code',
		installed: true,
		default_model: 'claude-opus-4-6',
		models: [
			{
				id: 'claude-opus-4-6',
				label: 'Opus 4.6',
				provider: 'anthropic',
				section: 'main',
				effort_levels: ['low', 'medium', 'high', 'max'],
				default_effort: 'high',
				supports_images: true
			},
			{
				id: 'claude-sonnet-4-6',
				label: 'Sonnet 4.6',
				provider: 'anthropic',
				section: 'main',
				effort_levels: ['low', 'medium', 'high'],
				default_effort: 'medium',
				supports_images: true
			}
		]
	},
	{
		kind: 'codex',
		label: 'Codex',
		installed: true,
		default_model: 'gpt-5.3-codex',
		models: [
			{
				id: 'gpt-5.3-codex',
				label: 'GPT-5.3 Codex',
				provider: 'openai',
				section: 'main',
				effort_levels: ['low', 'medium', 'high'],
				default_effort: 'high'
			},
			{
				id: 'gpt-5.3-codex-mini',
				label: 'GPT-5.3 Codex Mini',
				provider: 'openai',
				section: 'main'
			}
		]
	},
	{
		kind: 'agy',
		label: 'Antigravity',
		installed: true,
		default_model: 'gemini-4-neon-high',
		models: [
			{
				id: 'gemini-4-neon-high',
				label: 'Gemini 4 Neon (High)',
				provider: 'google',
				section: 'main',
				supports_images: true
			},
			{
				id: 'gemini-4-neon-low',
				label: 'Gemini 4 Neon (Low)',
				provider: 'google',
				section: 'main',
				supports_images: true
			},
			{
				id: 'orchestrator',
				label: 'Orchestrator',
				provider: 'google',
				section: 'main'
			},
			{
				id: 'claude-opus-4-6-thinking-high',
				label: 'Claude Opus 4.6 Thinking (High)',
				provider: 'anthropic',
				section: 'main',
				supports_images: true
			},
			{
				id: 'claude-opus-4-6-thinking-low',
				label: 'Claude Opus 4.6 Thinking (Low)',
				provider: 'anthropic',
				section: 'main',
				supports_images: true
			},
			{
				id: 'gpt-oss-120b',
				label: 'GPT-OSS 120B (Medium)',
				provider: 'openai',
				section: 'main'
			}
		]
	},
	{
		kind: 'opencode',
		label: 'opencode',
		installed: true,
		default_model: 'anthropic/claude-sonnet-4-6',
		models: [
			{
				id: 'anthropic/claude-sonnet-4-6',
				label: 'claude-sonnet-4-6',
				provider: 'anthropic',
				section: 'main'
			}
		]
	},
	{
		kind: 'pi',
		label: 'pi',
		installed: true,
		default_model: 'openai/gpt-5.3-codex',
		models: [
			{
				id: 'openai/gpt-5.3-codex',
				label: 'gpt-5.3-codex',
				provider: 'openai',
				section: 'main'
			}
		]
	}
];

export const SAMPLE_COMMANDS: SlashCommandOption[] = [
	{ name: 'compact', description: 'Compact thread context', source: 'builtin' },
	{ name: 'btw', description: 'Ask a quick side question', source: 'builtin' },
	{ name: 'clear', description: 'Start a fresh session', source: 'builtin' },
	{ name: 'review', description: 'Audit uncommitted changes', source: 'project' }
];

export function createSampleMachines(frozen = false): Machine[] {
	return [
		{
			slug: SAMPLE_MACHINE_SLUG,
			name: 'kanali',
			state: 'running',
			resting: frozen ? { since: MIN_AGO(42), tier: 'frozen' } : undefined,
			size: 'large',
			is_local: false,
			host_name: 'eu-west-2',
			memory_mb: 16384,
			memory_used_mb: 5840,
			disk_gb: 80,
			disk_used_gb: 24,
			keep_awake: false,
			default_repo: 'Heracraft/repose-internal',
			active_ports: 2,
			pending_approvals: 1,
			active_threads: 2
		},
		{
			slug: 'billing-worker',
			name: 'billing-worker',
			state: 'running',
			resting: { since: MIN_AGO(180), tier: 'paused' },
			size: 'small',
			is_local: false,
			memory_mb: 4096,
			memory_used_mb: 1120,
			disk_gb: 40,
			disk_used_gb: 11,
			keep_awake: false,
			default_repo: 'Heracraft/billing',
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0
		},
		{
			slug: 'release-box',
			name: 'release-box',
			state: 'stopped',
			size: 'tiny',
			is_local: false,
			memory_mb: 2048,
			memory_used_mb: 0,
			disk_gb: 20,
			disk_used_gb: 8,
			keep_awake: false,
			default_repo: 'Heracraft/release',
			active_ports: 0,
			pending_approvals: 0,
			active_threads: 0
		}
	];
}

export const SAMPLE_HELD_QUEUE: QueuedMessage[] = [
	{
		id: 'held-1',
		text: 'The owner approved it and I stopped the stray (kill -9 1364845, after verifying no child worker held the lockfile).',
		created_at: MIN_AGO(2),
		peer_origin: {
			from_id: 'ws-ceb980',
			from_name: 'claude local-conductor',
			from_label: 'claude local-conductor (ws-ceb980)',
			from_agent: 'claude',
			from_branch: 'main'
		}
	},
	{
		id: 'held-2',
		text: 'claude local-conductor (ws-ceb980) [reply_to d56ad630c] (msg bdbd02a33) says: Good to continue with the visual audit pass.',
		created_at: MIN_AGO(1),
		peer_origin: {
			from_id: 'relay',
			from_name: 'the agent relay',
			from_label: 'the agent relay'
		}
	}
];

export const SAMPLE_USER_QUEUE: QueuedMessage[] = [
	{
		id: 'uq-1',
		text: 'Run the desktop visual audit across light and dark at 1440px and 390px.',
		created_at: MIN_AGO(1)
	},
	{
		id: 'uq-2',
		text: 'Open a clean comparison link so I can inspect the accordion before and after.',
		created_at: NOW_ISO
	}
];

export const SAMPLE_TOOL_APPROVAL: PendingApproval = {
	id: 'apr-bash-1',
	machine: SAMPLE_MACHINE_SLUG,
	thread_id: 'thr-showcase',
	kind: 'tool_exec',
	tool_name: 'Bash',
	tool_pattern: 'pnpm exec playwright test',
	command: 'pnpm exec playwright test tests/workspace-elevation.spec.ts --project=chromium',
	reason: 'Run headless Chromium contrast and surface-elevation checks across all Workspace chat components.',
	status: 'pending',
	created_at: MIN_AGO(3)
};

export const SAMPLE_QUESTION_APPROVAL: PendingApproval = {
	id: 'apr-question-1',
	machine: SAMPLE_MACHINE_SLUG,
	thread_id: 'thr-showcase',
	kind: 'questionnaire',
	agent: 'claude',
	reason: 'Choose how to roll out the shared dark-mode elevation tokens.',
	status: 'pending',
	created_at: MIN_AGO(1),
	questions: [
		{
			id: 'q-surface',
			header: 'Headers',
			question: 'Which relative step-up contrast feels right for nested accordion and code headers in dark mode?',
			allow_other: true,
			options: [
				{
					value: 'balanced',
					label: 'Subtle tint step-up (+4% white overlay)',
					description: 'Matches --ws-card-head-bg so headers sit cleanly above card bodies without loud borders.',
					recommended: true
				},
				{
					value: 'crisp',
					label: 'Higher contrast header (+7% white overlay)',
					description: 'Stronger separation for dense multi-tool transcripts and data tables.'
				}
			]
		},
		{
			id: 'q-picker',
			header: 'Model picker',
			question: 'When browsing another agent tab, how should the effort selector behave?',
			allow_other: true,
			options: [
				{
					value: 'default',
					label: 'Lock to that agent’s default model',
					description: 'Zero vertical shift when hovering across mixed effort and non-effort models.',
					recommended: true
				},
				{
					value: 'active-only',
					label: 'Show only for the currently selected model',
					description: 'Hides the footer until you pick a model on that tab.'
				}
			]
		}
	]
};

export const SAMPLE_SETTLED_MIDTURN_QUESTION: PendingApproval = {
	id: 'apr-download-q',
	machine: SAMPLE_MACHINE_SLUG,
	thread_id: 'thr-showcase',
	kind: 'questionnaire',
	agent: 'agy',
	reason: 'Choose how /download should position Repose surfaces.',
	status: 'granted',
	created_at: MIN_AGO(3),
	questions: [
		{
			id: 'q-position',
			header: 'Layout',
			question: "How should /download position Repose's surfaces after the research?",
			allow_other: true,
			options: [
				{
					value: 'lean-hub',
					label: 'Lean surface hub (Desktop + CLI + Web/Own Hardware)',
					recommended: true
				},
				{
					value: 'card-hub',
					label: 'Three-surface card hub + macOS/Linux package table'
				}
			]
		},
		{
			id: 'q-hero',
			header: 'Hero',
			question: 'How should we treat the hero visual on the lean /download page?',
			allow_other: true,
			options: [
				{
					value: 'workspace-hero',
					label: 'Breathable unchromed Workspace hero',
					recommended: true
				},
				{
					value: 'no-hero',
					label: 'No full-width hero screenshot'
				}
			]
		}
	],
	answers: {
		'q-position': {
			other_text: 'Build both as separate preview URLs'
		},
		'q-hero': {
			selected: ['workspace-hero']
		}
	},
	answer: 'Layout: Build both as separate preview URLs · Hero: Breathable unchromed Workspace hero'
};

export const SAMPLE_ASIDE: AsideEntry = {
	id: 'aside-1',
	machine: SAMPLE_MACHINE_SLUG,
	question: 'Why did hovering Antigravity models jump up and down before clicking one?',
	answerMd:
		'`pickerEffortGroup` fell back to `filteredModels.visible[modelHighlightIdx]` whenever another agent was active. Antigravity mixes effort-variant models (`Gemini 4 Neon`) and single-variant models (`Orchestrator`), so moving the pointer mounted and unmounted `.mp-effort-footer` inside the bottom-anchored popover, shifting every row under the cursor.',
	status: 'ready',
	model: 'claude-opus-4-6',
	durationMs: 1420,
	createdAt: Date.now() - 120_000
};

const RICH_ASSISTANT_MD = `I audited all Workspace chat, inspector, modal, and markdown surfaces in dark mode and replaced every sunken \`--ws-rail-bg\` / \`--ws-canvas-bg\` fill inside cards with relative step-up tokens.

### Surface Elevation Map

| Surface | Before (Dark) | After (Dark) | Behaviour |
| --- | --- | --- | --- |
| Accordion & card header | \`#08080b\` (stepped down) | \`--ws-card-head-bg\` | Steps up over \`#131318\` body |
| Code block & output header | \`#0d0d11\` / \`#08080b\` | \`#1c1d26\` over \`#14151c\` | Header sits above code body |
| Inputs & copy buttons inside cards | \`#0d0d11\` | \`--ws-control-bg\` | Steps up at any nesting depth |
| Table \`<th>\` & \`<details>\` summary | \`#08080b\` | \`--ws-card-head-bg\` | Never darker than rows |

\`\`\`css
/* Relative step-up tokens keep nested headers and controls lighter at every depth */
:root[data-theme='dark'] .ws-root {
  --ws-card-head-bg: rgba(255, 255, 255, 0.045);
  --ws-card-head-hover-bg: rgba(255, 255, 255, 0.075);
  --ws-control-bg: rgba(255, 255, 255, 0.06);
  --ws-control-hover-bg: rgba(255, 255, 255, 0.105);
}
\`\`\`

\`\`\`mermaid
${SAMPLE_DIAGRAM_SOURCE}
\`\`\`

<details open>
<summary>Details accordion — header now steps up cleanly above the body</summary>

Every \`<details>\` block, held-agent queue card, subagent reply header, tool output card, and carousel header now renders lighter than its body in dark mode. Hovering the summary bar lifts it one step further instead of dipping dark.

</details>

> [!NOTE]
> Relative white-alpha tokens (\`--ws-card-head-bg\`, \`--ws-control-bg\`) guarantee upward elevation whether a card sits on canvas (\`#0d0d11\`), elevated surface (\`#131318\`), or a popover (\`#15151c\`).

> [!WARNING]
> Hovering an elevated \`#131318\` or \`#191920\` button with translucent \`--ws-hover-canvas\` (\`#111114\`) also caused a step-down on hover. Those controls now hover to \`--ws-control-hover-bg\`.

\`\`\`\`carousel
**Slide 1 — Held agent queue accordion**

Migrated both held agent messages and queued follow-ups in \`AgentCanvas.svelte\` onto the shared \`CollapsibleCard\` primitive.

<!-- slide -->
**Slide 2 — Antigravity model picker**

Removed hover-driven \`modelHighlightIdx\` from \`pickerEffortGroup\` so hovering mixed effort and non-effort models never shifts rows.
\`\`\`\`

- [x] Fix dark-mode step-downs across chat cards, markdown blocks, modals, and inspector controls
- [x] Eliminate Antigravity model picker hover oscillation
- [x] Consolidate duplicated Workspace UI into shared primitives
- [ ] Review live before/after comparison and ship`;

export function createSampleThread(opts: {
	includeHeld?: boolean;
	includeUserQueue?: boolean;
	includeToolApproval?: boolean;
	includeQuestionCard?: boolean;
	showUsageLimit?: boolean;
	showLoginCard?: boolean;
}): ThreadDetail {
	const turns: Turn[] = [
		{
			id: 'turn-1',
			index: 0,
			prompt:
				'Find every dark-mode elevation step-down across the chat window, accordions, code blocks, and modals, and fix the Antigravity model picker hover glitch.',
			attachments: SAMPLE_ATTACHMENTS,
			access_mode: 'full',
			created_at: MIN_AGO(14),
			duration_ms: 8420,
			executed_model: 'claude-opus-4-6',
			agent: 'claude',
			streaming: false,
			edited_files: [
				'apps/web/src/lib/workspace/workspace.css',
				'apps/web/src/lib/workspace/components/canvas/AgentCanvas.svelte',
				'apps/web/src/lib/workspace/components/canvas/ComposerBar.svelte'
			],
			context_tokens: 48200,
			output_tokens: 2140,
			steps: [
				{
					id: 'step-read-1',
					kind: 'read',
					label: 'Read workspace.css',
					file_path: 'apps/web/src/lib/workspace/workspace.css',
					start_line: 140,
					end_line: 260,
					status: 'ok',
					duration_ms: 110
				},
				{
					id: 'step-edit-1',
					kind: 'edit',
					label: 'Edit AgentCanvas.svelte',
					file_path: 'apps/web/src/lib/workspace/components/canvas/AgentCanvas.svelte',
					old_string: `.queue-head {\n  background: var(--ws-rail-bg);\n}`,
					new_string: `/* Migrated to shared CollapsibleCard */\n.ws-cc-head {\n  background: var(--ws-card-head-bg);\n}`,
					status: 'ok',
					duration_ms: 240
				},
				{
					id: 'step-bash-1',
					kind: 'bash',
					label: 'Run Workspace UI guardrails',
					command: 'pnpm --filter web test:unit ui-guardrails.test.ts ComposerBar.picker.svelte.test.ts',
					output:
						' ✓ src/lib/workspace/ui-guardrails.test.ts (9 tests) 42ms\n ✓ src/lib/workspace/components/canvas/ComposerBar.picker.svelte.test.ts (5 tests) 186ms\n\n Test Files  2 passed (2)\n      Tests  14 passed (14)',
					exit_code: 0,
					status: 'ok',
					duration_ms: 1840
				},
				{
					id: 'step-subagent-1',
					kind: 'subagent',
					label: 'Dark Mode Surface Auditor',
					subagent_id: 'sub-dark-audit',
					subagent_role: 'research',
					subagent_status: 'ok',
					status: 'ok',
					duration_ms: 3920,
					detail:
						'Audit every Workspace Svelte component and workspace.css rule for dark-mode elevation step-downs where a nested header, input, or button paints darker than its container or body.',
					substeps: [
						{
							id: 'sub-s1',
							kind: 'search',
							label: 'Search --ws-rail-bg & --ws-canvas-bg in components/',
							summary: '24 matches across 16 files',
							status: 'ok',
							duration_ms: 190
						},
						{
							id: 'sub-s2',
							kind: 'read',
							label: 'Read WorkLogFold.svelte',
							file_path: 'apps/web/src/lib/workspace/components/canvas/WorkLogFold.svelte',
							status: 'ok',
							duration_ms: 140
						}
					],
					output:
						'Confirmed 18 step-down headers and controls across AgentCanvas, WorkLogFold, ApprovalCard, QuestionCard, ComposerBar, DiagramLightbox, and markdown primitives. Zero remaining nested uses of --ws-rail-bg.'
				}
			],
			assistant_md: RICH_ASSISTANT_MD,
			approval: opts.includeToolApproval ? SAMPLE_TOOL_APPROVAL : undefined
		},
		{
			id: 'turn-2',
			index: 1,
			prompt:
				'Verified the held-message accordion and WorkLog output cards in Chromium dark mode. Zero surface-fill-step-down findings across 1440px and 390px.',
			peer_origin: {
				from_id: 'ws-ceb980',
				from_name: 'claude local-conductor',
				from_label: 'claude local-conductor (ws-ceb980)',
				from_agent: 'claude',
				from_branch: 'chat-elevation',
				received_at: MIN_AGO(5)
			},
			created_at: MIN_AGO(5),
			duration_ms: 2150,
			executed_model: 'claude-opus-4-6',
			agent: 'claude',
			streaming: false,
			edited_files: [],
			context_tokens: 52100,
			output_tokens: 410,
			steps: [
				{
					id: 'step-compact-1',
					kind: 'compaction',
					label: 'Compact context',
					status: 'ok',
					duration_ms: 3400,
					compaction: {
						state: 'done',
						trigger: 'auto',
						started_at: MIN_AGO(6),
						duration_ms: 3400,
						before_tokens: 158400,
						after_tokens: 31200,
						summary:
							'Preserved all dark-mode elevation token mappings, Antigravity picker root cause, and shared primitive contracts.'
					}
				},
				{
					id: 'step-peer-send-1',
					kind: 'other',
					label: 'agent_send',
					status: 'ok',
					duration_ms: 95,
					detail: JSON.stringify({
						to: 'claude local-conductor (ws-ceb980)',
						text: 'Shared CollapsibleCard, ToggleSwitch, BottomSheet, LightboxShell, and MachineStatusGlyph are wired across Workspace. Ready for visual audit.'
					}),
					output: JSON.stringify({
						status: 'delivered',
						msg_id: 'msg-941a',
						target: 'claude local-conductor',
						target_agent: 'claude',
						target_branch: 'chat-elevation'
					})
				},
				{
					id: 'step-peer-wait-1',
					kind: 'other',
					label: 'agent_wait',
					status: 'ok',
					duration_ms: 680,
					output: JSON.stringify({
						kind: 'message',
						from: 'ws-ceb980',
						from_name: 'claude local-conductor',
						from_agent: 'claude',
						from_branch: 'chat-elevation',
						msg_id: 'msg-942b',
						reply_to: 'msg-941a',
						text: 'Audit passed cleanly in both dark and light themes.'
					})
				}
			],
			assistant_md:
				'All peer relay handoffs, compaction strips, and subagent reply cards share the same upward dark-mode elevation ladder.',
			approval: opts.includeQuestionCard ? SAMPLE_QUESTION_APPROVAL : undefined,
			approvals: opts.includeQuestionCard ? [SAMPLE_QUESTION_APPROVAL] : undefined
		},
		{
			id: 'turn-midturn-answer',
			index: 2,
			prompt:
				'Promote the desktop app on /download. Research how Linear, OrbStack, Zed, Tailscale, and Cursor structure their download pages, ask me before committing to a layout, then build the chosen variants.',
			access_mode: 'full',
			created_at: MIN_AGO(4),
			duration_ms: 19400,
			executed_model: 'gemini-4-neon-high',
			agent: 'agy',
			streaming: false,
			edited_files: [
				'apps/web/src/routes/design/download-v1/+page.server.ts',
				'apps/web/src/routes/design/download-v2/+page.server.ts'
			],
			context_tokens: 58900,
			output_tokens: 1320,
			steps: [
				{
					id: 'step-dl-1',
					kind: 'think',
					label: 'Thought',
					detail:
						'Comparing Linear (119 words), OrbStack (80 words), Zed (166 words), Tailscale (319 words), and Cursor /download pages before archiving the previous showcase.',
					status: 'ok',
					duration_ms: 1200
				},
				{
					id: 'step-dl-2',
					kind: 'bash',
					label: 'Archive full showcase UI for future reuse',
					command: 'cp apps/web/src/routes/download/+page.svelte apps/web/src/routes/design/download-showcase-archive.svelte',
					status: 'ok',
					duration_ms: 180
				},
				{
					id: 'step-dl-3',
					kind: 'other',
					label: 'Ask question',
					summary: "How should /download position Repose's surfaces after the research?",
					status: 'ok',
					duration_ms: 420
				},
				{
					id: 'step-dl-4',
					kind: 'think',
					label: 'Thought',
					detail:
						'User asked to build both alternative journeys in parallel as two separate preview URLs.',
					status: 'ok',
					duration_ms: 850
				},
				{
					id: 'step-dl-5',
					kind: 'write',
					label: 'Created +page.server.ts',
					file_path: 'apps/web/src/routes/design/download-v1/+page.server.ts',
					new_string: 'export const prerender = false;\nexport function load() {\n  return { variant: "v1" };\n}\n',
					status: 'ok',
					duration_ms: 140
				},
				{
					id: 'step-dl-6',
					kind: 'write',
					label: 'Created +page.server.ts',
					file_path: 'apps/web/src/routes/design/download-v2/+page.server.ts',
					new_string: 'export const prerender = false;\nexport function load() {\n  return { variant: "v2" };\n}\n',
					status: 'ok',
					duration_ms: 155
				}
			],
			blocks: [
				{ kind: 'step', step_id: 'step-dl-1' },
				{ kind: 'step', step_id: 'step-dl-2' },
				{ kind: 'step', step_id: 'step-dl-3' },
				{ kind: 'approval', approval_id: SAMPLE_SETTLED_MIDTURN_QUESTION.id },
				{ kind: 'step', step_id: 'step-dl-4' },
				{ kind: 'step', step_id: 'step-dl-5' },
				{ kind: 'step', step_id: 'step-dl-6' },
				{
					kind: 'text',
					text: 'Done with the live research (Linear `119 words`, OrbStack `80 words`, Zed `166 words`, Tailscale `319 words`, Cursor `Desktop | Terminal | Web` + package table — none of them pitch the platform on `/download`). I also archived the previous showcase UI for future reuse.\n\nThree parallel builds are now ready:\n\n1. **Preview upgrade** — crisp live web page inside the Workspace hero.\n2. **Journey 1 (`/design/download-v1`)** — lean surface hub with unchromed Workspace hero.\n3. **Journey 2 (`/design/download-v2`)** — three-surface card hub with macOS/Linux package table.\n\nYour answered card now stays right where the question happened, with the follow-up edits and this reply flowing underneath it.'
				}
			],
			assistant_md:
				'Done with the live research (Linear `119 words`, OrbStack `80 words`, Zed `166 words`, Tailscale `319 words`, Cursor `Desktop | Terminal | Web` + package table — none of them pitch the platform on `/download`). I also archived the previous showcase UI for future reuse.\n\nThree parallel builds are now ready:\n\n1. **Preview upgrade** — crisp live web page inside the Workspace hero.\n2. **Journey 1 (`/design/download-v1`)** — lean surface hub with unchromed Workspace hero.\n3. **Journey 2 (`/design/download-v2`)** — three-surface card hub with macOS/Linux package table.\n\nYour answered card now stays right where the question happened, with the follow-up edits and this reply flowing underneath it.',
			approval: SAMPLE_SETTLED_MIDTURN_QUESTION,
			approvals: [SAMPLE_SETTLED_MIDTURN_QUESTION]
		}
	];

	if (opts.showUsageLimit) {
		turns.push({
			id: 'turn-limit',
			index: turns.length,
			prompt: 'Run the full Playwright screenshot capture for the mobile sheet.',
			created_at: MIN_AGO(2),
			steps: [],
			assistant_md: '',
			streaming: false,
			edited_files: [],
			agent: 'claude',
			error_code: 'usage_limit',
			limit: {
				agent: 'claude',
				window: 'five_hour',
				resets_at: new Date(Date.now() + 95 * 60_000).toISOString()
			},
			context_tokens: 52100,
			output_tokens: 0
		});
	}

	if (opts.showLoginCard) {
		turns.push({
			id: 'turn-login',
			index: turns.length,
			prompt: 'Verify the Codex model catalog against this machine.',
			created_at: MIN_AGO(1),
			steps: [],
			assistant_md: '',
			streaming: false,
			edited_files: [],
			agent: 'codex',
			error_code: 'not_logged_in',
			context_tokens: 52100,
			output_tokens: 0
		});
	}

	const queue: QueuedMessage[] = [
		...(opts.includeHeld ? SAMPLE_HELD_QUEUE : []),
		...(opts.includeUserQueue ? SAMPLE_USER_QUEUE : [])
	];

	const pending_approvals: PendingApproval[] = [];

	return {
		id: 'thr-showcase',
		machine: SAMPLE_MACHINE_SLUG,
		title: 'Fix dark-mode elevation step-downs & Antigravity picker',
		agent: 'claude',
		model: 'claude-opus-4-6',
		effort: 'high',
		worktree: '/home/dev/kanali-chat-elevation',
		branch: 'chat-elevation',
		access_mode: 'full',
		bucket: pending_approvals.length > 0 ? 'needs_you' : 'active',
		status: pending_approvals.length > 0 ? 'needs_you' : 'idle',
		pinned: false,
		settled: false,
		diff_additions: 618,
		diff_deletions: 382,
		turn_count: turns.length,
		context_tokens: 52100,
		context_window: 200000,
		can_compact: true,
		output_tokens: 2550,
		updated_at: NOW_ISO,
		created_at: MIN_AGO(18),
		hold: opts.showUsageLimit
			? {
					agent: 'claude',
					window: 'five_hour',
					resets_at: new Date(Date.now() + 95 * 60_000).toISOString()
				}
			: undefined,
		trigger_origin: {
			kind: 'webhook',
			route: '/hooks/design-audit',
			trigger_name: 'design-audit',
			received_at: MIN_AGO(15),
			wake_ms: 420,
			status_code: 200,
			payload_preview: JSON.stringify({
				event: 'visual_audit.requested',
				branch: 'chat-elevation',
				viewports: ['1440x900', '390x844'],
				themes: ['dark', 'light']
			})
		},
		turns,
		queue,
		pending_approvals
	};
}

export function createSampleThreadSummaries(detail: ThreadDetail): ThreadSummary[] {
	return [
		{
			id: detail.id,
			machine: detail.machine,
			title: detail.title,
			agent: detail.agent,
			model: detail.model,
			effort: detail.effort,
			worktree: detail.worktree,
			branch: detail.branch,
			access_mode: detail.access_mode,
			bucket: detail.bucket,
			status: detail.status,
			pinned: detail.pinned,
			settled: detail.settled,
			diff_additions: detail.diff_additions,
			diff_deletions: detail.diff_deletions,
			turn_count: detail.turn_count,
			context_tokens: detail.context_tokens,
			context_window: detail.context_window,
			can_compact: detail.can_compact,
			output_tokens: detail.output_tokens,
			updated_at: detail.updated_at,
			created_at: detail.created_at
		}
	];
}
