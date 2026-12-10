<script lang="ts">
	import {
		computeInlineEditDiff,
		renderDiffLineHtml,
		type ComputedDiff
	} from '$lib/workspace/diff';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ToolStep } from '$lib/workspace/types';
	import Icons, { type IconName } from '../shell/Icons.svelte';

	let {
		steps,
		streaming = false,
		paused = false,
		durationMs,
		editedFiles = []
	}: {
		steps?: ToolStep[] | null;
		streaming?: boolean;
		paused?: boolean;
		durationMs?: number;
		editedFiles?: string[] | null;
	} = $props();

	let safeSteps = $derived(Array.isArray(steps) ? steps : []);
	let safeEditedFiles = $derived(Array.isArray(editedFiles) ? editedFiles : []);

	let manualOpen = $state<boolean | null>(null);
	let openSteps = $state<Record<string, boolean>>({});

	let isExpanded = $derived(manualOpen !== null ? manualOpen : streaming || paused);

	function toggleFold(): void {
		manualOpen = !isExpanded;
	}

	function toggleStep(id: string): void {
		openSteps = { ...openSteps, [id]: !openSteps[id] };
	}

	function stepIcon(kind: ToolStep['kind']): IconName {
		switch (kind) {
			case 'read':
				return 'file';
			case 'edit':
				return 'edit';
			case 'write':
				return 'file';
			case 'bash':
				return 'terminal';
			case 'search':
				return 'search';
			case 'browser':
				return 'globe';
			case 'grant':
				return 'key';
			case 'think':
				return 'think';
			case 'subagent':
				return 'layers';
			default:
				return 'sliders';
		}
	}

	function formatDuration(ms?: number): string {
		if (!ms || ms <= 0) return '';
		if (ms < 1000) return `${ms}ms`;
		const secs = ms / 1000;
		if (secs < 60) return `${secs >= 10 ? Math.round(secs) : secs.toFixed(1)}s`;
		const m = Math.floor(secs / 60);
		const s = Math.round(secs % 60);
		return `${m}m ${s}s`;
	}

	function thinkBodyText(step: ToolStep): string {
		return (step.output || step.detail || '').trim();
	}

	function thinkPreviewLine(step: ToolStep): string {
		const raw = thinkBodyText(step);
		if (!raw) return '';
		const lines = raw.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
		if (lines.length === 0) return '';
		const pick = step.status === 'running' ? lines[lines.length - 1] : lines[0];
		return pick.length > 140 ? `${pick.slice(0, 140)}…` : pick;
	}

	function effectiveSubagentStatus(step: ToolStep): 'running' | 'ok' | 'error' {
		return step.subagent_status ?? step.status;
	}

	/**
	 * Flattens any nested grandchild subagent steps into level 2 with a muted role
	 * prefix so mobile 390px never collapses past 2 visual indent levels.
	 */
	function flattenSubsteps(substeps?: ToolStep[]): (ToolStep & { _rolePrefix?: string })[] {
		if (!Array.isArray(substeps) || substeps.length === 0) return [];
		const out: (ToolStep & { _rolePrefix?: string })[] = [];
		for (const child of substeps) {
			if (child.kind === 'subagent' && Array.isArray(child.substeps) && child.substeps.length > 0) {
				const prefix = child.subagent_role || child.label;
				for (const grand of child.substeps) {
					out.push({
						...grand,
						id: `${child.id}::${grand.id}`,
						_rolePrefix: prefix
					});
				}
			} else {
				out.push(child);
			}
		}
		return out;
	}

	function hasDetail(step: ToolStep): boolean {
		if (step.kind === 'subagent') {
			return Boolean(
				(step.substeps && step.substeps.length > 0) ||
					step.output ||
					step.detail ||
					effectiveSubagentStatus(step) === 'running'
			);
		}
		return Boolean(
			step.detail ||
				step.output ||
				step.old_string !== undefined ||
				step.new_string !== undefined
		);
	}

	function isDiffStep(step: ToolStep): boolean {
		return (
			(step.kind === 'edit' || step.kind === 'write') &&
			(Boolean(step.old_string) || Boolean(step.new_string))
		);
	}

	function getStepDiff(step: ToolStep): ComputedDiff {
		return computeInlineEditDiff(step.old_string ?? '', step.new_string ?? '', {
			context: 2,
			filePath: step.file_path
		});
	}

	function detectPorts(text?: string): number[] {
		if (!text) return [];
		const found: number[] = [];
		const re = /(?:localhost|127\.0\.0\.1|0\.0\.0\.0):(\d{4,5})\b/g;
		let match: RegExpExecArray | null = re.exec(text);
		while (match !== null) {
			const port = Number(match[1]);
			if (port >= 1024 && port <= 65535 && !found.includes(port)) {
				found.push(port);
			}
			match = re.exec(text);
		}
		return found.slice(0, 4);
	}

	const IMPERATIVE_STEP_RE =
		/^Run\s+((?:Check|Create|Verify|Inspect|List|Read|Search|Run|Build|Test|Fetch|Find|Get|Show|Update|Delete|Remove|Install|Start|Stop|Restart|Open|Close|Write|Edit|Compare|Count|Clone|Pull|Push|Commit|Merge|Rebase|Deploy|Lint|Format|Clean|Reset|Revert|Diff|Log|Status|Watch|Query|Curl|Print|Display|Summarize|Analyze|Trace|Debug|Profile|Monitor|Validate|Generate|Export|Import|Copy|Move|Rename|Sync|Upload|Download|Kill|Wait|Sleep)\b.*)$/;

	function formatStepLabel(label: string): string {
		const match = IMPERATIVE_STEP_RE.exec(label);
		return match ? match[1] : label;
	}

	function shortPath(path: string): string {
		const parts = path.split('/');
		if (parts.length <= 3) return path;
		return `…/${parts.slice(-2).join('/')}`;
	}

	let totalStepMs = $derived.by(() => {
		if (durationMs && durationMs > 0) return durationMs;
		return safeSteps.reduce((acc, s) => acc + (s.duration_ms ?? 0), 0);
	});

	let fileCount = $derived.by(() => {
		if (safeEditedFiles.length > 0) return safeEditedFiles.length;
		const seen: string[] = [];
		for (const s of safeSteps) {
			if ((s.kind === 'edit' || s.kind === 'write') && s.file_path && !seen.includes(s.file_path)) {
				seen.push(s.file_path);
			}
		}
		return seen.length;
	});

	let summaryText = $derived.by(() => {
		const parts: string[] = [];
		const allThink = safeSteps.length > 0 && safeSteps.every((s) => s.kind === 'think');
		if (paused) {
			parts.push(`${safeSteps.length} ${safeSteps.length === 1 ? 'step' : 'steps'}`);
		} else if (streaming) {
			const running = safeSteps.find((s) => s.status === 'running');
			if (running?.kind === 'think') {
				parts.push('Thinking');
			} else {
				parts.push(running ? formatStepLabel(running.label) : 'Working');
			}
			parts.push(`${safeSteps.length} ${safeSteps.length === 1 ? 'step' : 'steps'}`);
		} else if (allThink) {
			parts.push('Thought');
			const dur = formatDuration(totalStepMs);
			if (dur) parts.push(dur);
		} else {
			parts.push(`${safeSteps.length} ${safeSteps.length === 1 ? 'step' : 'steps'}`);
			const dur = formatDuration(totalStepMs);
			if (dur) parts.push(dur);
		}
		if (fileCount > 0) {
			parts.push(`${fileCount} ${fileCount === 1 ? 'file' : 'files'}`);
		}
		return parts.join(' · ');
	});
</script>

{#snippet renderStepItem(step: ToolStep & { _rolePrefix?: string }, nested: boolean)}
	{@const expandable = hasDetail(step)}
	{@const diffStep = isDiffStep(step)}
	{@const stepDiff = diffStep ? getStepDiff(step) : null}
	{@const stepOpen = Boolean(openSteps[step.id])}
	{@const ports = step.kind === 'bash' ? detectPorts(step.output) : []}
	{@const isThink = step.kind === 'think'}
	{@const isSubagent = step.kind === 'subagent' && !nested}
	{@const subStatus = isSubagent ? effectiveSubagentStatus(step) : step.status}
	{@const flatSubs = isSubagent ? flattenSubsteps(step.substeps) : []}
	{@const latestSub = flatSubs.length > 0 ? flatSubs[flatSubs.length - 1] : undefined}
	{@const thinkPreview = isThink && !stepOpen ? thinkPreviewLine(step) : ''}

	<div class="step-item" class:is-error={subStatus === 'error'}>
		<div class="step-row" class:is-think={isThink} class:is-subagent={isSubagent}>
			<button
				type="button"
				class="step-trigger ws-interactive"
				disabled={!expandable}
				aria-expanded={expandable ? stepOpen : undefined}
				onclick={() => {
					if (expandable) toggleStep(step.id);
				}}
			>
				<span class="step-icon">
					{#if subStatus === 'running' && !paused}
						<span class="ws-dot-active"></span>
					{:else if subStatus === 'error'}
						<span class="step-err-icon"><Icons name="alert" size={13} /></span>
					{:else}
						<Icons name={stepIcon(step.kind)} size={13} />
					{/if}
				</span>

				{#if isThink}
					<span class="think-label">
						{step.status === 'running' ? 'Thinking' : 'Thought'}
					</span>
					{#if thinkPreview}
						<span class="think-preview">{thinkPreview}</span>
					{/if}
				{:else if isSubagent}
					<span class="step-label step-label--subagent">{formatStepLabel(step.label)}</span>
					{#if step.subagent_role}
						<span class="subagent-role">{step.subagent_role}</span>
					{/if}
					{#if flatSubs.length > 0}
						<span class="subagent-count ws-tabular">
							{flatSubs.length} {flatSubs.length === 1 ? 'step' : 'steps'}
						</span>
						{#if !stepOpen && subStatus === 'running' && latestSub?.label}
							<span class="subagent-live-hint">· {formatStepLabel(latestSub.label)}</span>
						{/if}
					{/if}
				{:else}
					{#if step._rolePrefix}
						<span class="subagent-prefix">{step._rolePrefix}</span>
					{/if}
					<span class="step-label">{formatStepLabel(step.label)}</span>
				{/if}

				{#if stepDiff && (stepDiff.additions > 0 || stepDiff.deletions > 0)}
					<span class="step-delta ws-mono">
						{#if stepDiff.additions > 0}
							<span class="delta-add">+{stepDiff.additions}</span>
						{/if}
						{#if stepDiff.deletions > 0}
							<span class="delta-del">-{stepDiff.deletions}</span>
						{/if}
					</span>
				{/if}

				{#if step.duration_ms && step.duration_ms > 0}
					<span class="step-dur ws-tabular">{formatDuration(step.duration_ms)}</span>
				{/if}
			</button>

			{#if step.file_path && (step.kind === 'edit' || step.kind === 'write')}
				<span class="file-chip ws-mono" title={step.file_path}>
					{shortPath(step.file_path)}
				</span>
			{/if}

			{#each ports as port (port)}
				<button
					type="button"
					class="chip-btn chip-btn--port ws-mono ws-interactive"
					title={`Preview port ${port}`}
					onclick={() => workspaceStore.openPortPreview(port)}
				>
					:{port}
				</button>
			{/each}

			{#if expandable}
				<button
					type="button"
					class="step-chev-btn ws-interactive"
					tabindex="-1"
					aria-hidden="true"
					onclick={() => toggleStep(step.id)}
				>
					<Icons name={stepOpen ? 'chevron-down' : 'chevron-right'} size={12} />
				</button>
			{/if}
		</div>

		{#if stepOpen && expandable}
			{#if isThink}
				<div class="think-detail ws-scroll">{thinkBodyText(step)}</div>
			{:else if isSubagent}
				<div class="subagent-nested">
					{#if flatSubs.length === 0 && subStatus === 'running'}
						<div class="subagent-starting">Starting subagent…</div>
					{:else}
						{#each flatSubs as sub (sub.id)}
							{@render renderStepItem(sub, true)}
						{/each}
					{/if}
					{#if step.output}
						<div class="subagent-output ws-scroll">{step.output}</div>
					{/if}
				</div>
			{:else}
				<div class="step-detail">
					{#if stepDiff && stepDiff.hunks.length > 0}
						<div class="inline-diff ws-diff-code">
							{#each stepDiff.hunks as hunk (hunk.header)}
								<div class="inline-hunk-head">{hunk.header}</div>
								{#each hunk.lines as line, idx (idx)}
									<div
										class="inline-diff-row"
										class:ws-diff-line-add={line.kind === 'add'}
										class:ws-diff-line-del={line.kind === 'del'}
									>
										<span class="inline-ln">{line.oldLine ?? ''}</span>
										<span class="inline-ln">{line.newLine ?? ''}</span>
										<span class="inline-sign">
											{line.kind === 'add' ? '+' : line.kind === 'del' ? '-' : ' '}
										</span>
										<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderDiffLineHtml escapes all text -->
										<span class="inline-text">{@html renderDiffLineHtml(line, step.file_path)}</span>
									</div>
								{/each}
							{/each}
						</div>
					{:else if step.kind === 'bash'}
						<div class="ws-code-block bash-block">
							{#if step.detail}
								<div class="bash-cmd ws-mono">$ {step.detail}</div>
							{/if}
							{#if step.output}
								<pre class="ws-code-scroll"><code>{step.output}</code></pre>
							{/if}
						</div>
					{:else}
						{#if step.detail}
							<div class="plain-detail ws-mono">{step.detail}</div>
						{/if}
						{#if step.output}
							<pre class="plain-output ws-scroll ws-mono">{step.output}</pre>
						{/if}
					{/if}
				</div>
			{/if}
		{/if}
	</div>
{/snippet}

<div class="worklog" class:is-open={isExpanded}>
	<button
		type="button"
		class="worklog-head ws-interactive"
		aria-expanded={isExpanded}
		onclick={toggleFold}
	>
		<span class="worklog-chev" aria-hidden="true">
			<Icons name={isExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
		</span>
		{#if streaming && !paused}
			<span class="ws-dot-active" aria-hidden="true"></span>
		{/if}
		<span class="worklog-summary ws-tabular">{summaryText}</span>
	</button>

	{#if isExpanded}
		<div class="worklog-list">
			{#each safeSteps as step (step.id)}
				{@render renderStepItem(step, false)}
			{/each}
		</div>
	{/if}
</div>

<style>
	/* Borderless inline disclosure — calm hierarchy, never looks like a user prompt box */
	.worklog {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: 4px;
		width: 100%;
	}

	.worklog-head {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 28px;
		max-width: 100%;
		padding: 0 8px 0 4px;
		margin-left: -4px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		text-align: left;
	}
	.worklog-head:hover {
		color: var(--ws-ink-2);
		background: var(--ws-hover-canvas);
	}

	.worklog-chev {
		display: inline-flex;
		color: var(--ws-ink-3);
		flex: none;
	}

	.worklog-summary {
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.worklog-list {
		display: flex;
		flex-direction: column;
		width: 100%;
		margin-left: 6px;
		padding-left: 10px;
		border-left: 1.5px solid var(--ws-border-soft);
		gap: 2px;
	}

	.step-item {
		width: 100%;
	}
	.step-item.is-error > .step-row .step-label {
		color: var(--hk-err);
	}

	.step-row {
		display: flex;
		align-items: center;
		gap: 6px;
		min-height: 30px;
		min-width: 0;
		width: 100%;
	}

	.step-trigger {
		display: flex;
		align-items: center;
		gap: 7px;
		flex: 1;
		min-width: 0;
		min-height: 30px;
		padding: 4px 8px 4px 4px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
		text-align: left;
	}
	.step-trigger:disabled {
		cursor: default;
	}
	.step-trigger:not(:disabled):hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.step-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		flex: none;
		color: var(--hk-text-3);
	}

	.step-err-icon {
		display: inline-flex;
		color: var(--hk-err);
	}

	.step-label {
		flex: 1 1 0%;
		min-width: 0;
		color: var(--hk-text-2);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.step-label--subagent {
		flex: 0 1 auto;
		min-width: 0;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	/* Thought row & calm italic expanded prose */
	.think-label {
		flex: none;
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.think-preview {
		flex: 1 1 auto;
		min-width: 0;
		font-size: var(--ws-text-sm);
		font-style: italic;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.think-detail {
		margin: 2px 0 6px 21px;
		padding: 6px 10px;
		border-left: 1px solid var(--ws-border-soft);
		max-height: 240px;
		overflow-y: auto;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		font-style: italic;
		color: var(--ws-ink-2);
		white-space: pre-wrap;
		word-break: break-word;
	}

	/* Subagent role badge, live count & nested 1px guide */
	.subagent-role {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		flex: 0 0 auto;
		flex-shrink: 0;
		white-space: nowrap;
	}

	.subagent-count {
		display: inline-flex;
		align-items: center;
		flex: 0 0 auto;
		flex-shrink: 0;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.subagent-live-hint {
		flex: 1 1 0%;
		min-width: 0;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.subagent-prefix {
		flex: none;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.subagent-nested {
		margin: 2px 0 6px 10px;
		padding-left: 12px;
		border-left: 1px solid var(--ws-border-soft);
		display: flex;
		flex-direction: column;
		gap: 2px;
	}

	.subagent-starting {
		padding: 4px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	.subagent-output {
		margin-top: 4px;
		padding-top: 6px;
		border-top: 1px solid var(--ws-border-soft);
		max-height: 180px;
		overflow-y: auto;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		white-space: pre-wrap;
		word-break: break-word;
	}

	.step-delta {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: 0 0 auto;
		flex-shrink: 0;
		white-space: nowrap;
		font-size: var(--ws-text-xs);
	}
	.delta-add {
		color: var(--ws-diff-add-ink);
	}
	.delta-del {
		color: var(--ws-diff-del-ink);
	}

	.step-dur {
		flex: 0 0 auto;
		flex-shrink: 0;
		white-space: nowrap;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}
	.step-row.is-subagent .step-dur {
		margin-left: auto;
	}

	.step-chev-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
		flex: 0 0 auto;
		flex-shrink: 0;
	}
	.step-chev-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.file-chip {
		display: inline-flex;
		align-items: center;
		height: 22px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		flex: none;
	}

	.chip-btn {
		display: inline-flex;
		align-items: center;
		height: 24px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		cursor: pointer;
		flex: none;
	}
	.chip-btn:hover {
		border-color: var(--ws-border-strong);
		color: var(--ws-ink);
	}
	.chip-btn--port {
		color: var(--ws-ink);
		border-color: var(--ws-border-soft);
	}

	.step-detail {
		padding: 6px 0 8px 20px;
	}

	.inline-diff {
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		overflow-x: auto;
	}

	.inline-hunk-head {
		padding: 4px 8px;
		background: var(--ws-rail-bg);
		color: var(--hk-text-3);
		font-size: var(--ws-text-xs);
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.inline-diff-row {
		display: grid;
		grid-template-columns: 34px 34px 16px minmax(0, 1fr);
		align-items: baseline;
		padding: 0 8px 0 4px;
		white-space: pre;
		line-height: 18px;
	}

	.inline-ln {
		padding-right: 6px;
		text-align: right;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
		user-select: none;
	}

	.inline-sign {
		text-align: center;
		color: var(--hk-text-3);
		user-select: none;
	}

	.inline-text {
		min-width: 0;
	}

	.bash-block .bash-cmd {
		padding: 7px 12px;
		border-bottom: 1px solid var(--hk-code-border);
		background: var(--hk-code-bar);
		color: var(--hk-code-key);
		font-size: var(--ws-text-sm);
		overflow-x: auto;
	}
	.bash-block pre {
		max-height: 240px;
		overflow-y: auto;
	}

	.plain-detail {
		font-size: var(--ws-text-sm);
		color: var(--hk-text-2);
		margin-bottom: 4px;
		word-break: break-word;
	}

	.plain-output {
		margin: 0;
		padding: 8px 10px;
		max-height: 220px;
		overflow: auto;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-rail-bg);
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--hk-text-2);
		white-space: pre-wrap;
		word-break: break-word;
	}

	@media (max-width: 767.98px) {
		.worklog-head {
			display: inline-flex;
			align-items: center;
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			padding: 0 10px 0 4px;
		}
		.step-trigger {
			min-height: 44px;
			padding: 8px 10px 8px 4px;
		}
		.chip-btn {
			min-height: 44px;
			min-width: 44px;
			padding: 0 12px;
		}
		.subagent-nested {
			margin-left: 6px;
			padding-left: 10px;
		}
		.subagent-live-hint {
			display: none;
		}
	}
</style>
