<!--
  A goal's steps, in the lead's order:
  - Every step state (working, doing, waiting, blocked, failed, todo, done)
    shares one calm, borderless single-line row anatomy with subtle hover
    elevation, quiet inline metadata, and an on-demand chevron to reveal the
    full note or verification detail.
  - Visual hierarchy comes from typographic weight and semantic marks rather
    than card boxes or left border stripes.
  - With `compact` (inside the standing right sidebar GoalBeside), the open
    worker step stands out on an elevated card while completed sibling steps
    recede cleanly with zero duplicate checkmarks.
-->
<script lang="ts">
	import { SvelteSet } from 'svelte/reactivity';
	import {
		foldSteps,
		isNewlyDone,
		proofOpensOutside,
		shortAge,
		type GoalStateKind,
		type Proof,
		type StepLook,
		type StepView
	} from '$lib/workspace/goals';
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { copyToClipboard, menuOrNull } from '$lib/workspace/contextMenuRows';
	import { formatThreadModelBadge } from '$lib/workspace/workerPool';
	import type { AgentOption } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import GoalText from './GoalText.svelte';
	import StepMark from './StepMark.svelte';

	let {
		views,
		agents = [],
		defaultModelBadge = '',
		goalKind,
		nowMs,
		seenAt,
		compact = false,
		activeThreadId,
		sideThreadId,
		openStepIds,
		onToggleStep,
		doneFoldOpen,
		onToggleDoneFold,
		onOpenThread,
		onOpenThreadSide,
		onOpenLeadLog,
		onOpenProof,
		onOutsideLink
	}: {
		views: StepView[];
		agents?: readonly AgentOption[];
		/** Lead/default model badge for the goal; step rows only show a model cue when a worker differs. */
		defaultModelBadge?: string;
		/** The goal's state, so an idle thread in a paused or held goal says that and not "Idle". */
		goalKind?: GoalStateKind;
		nowMs: number;
		/** When the person last looked at this goal; steps done after it are new. */
		seenAt?: string;
		/** A narrow list beside a thread: titles lead to threads, and no inline actions render. */
		compact?: boolean;
		/** The thread in the centre, beside these steps: its step is marked. */
		activeThreadId?: string;
		/** The thread currently open in the side split pane beside the goal. */
		sideThreadId?: string;
		/** Controlled set of expanded step IDs. */
		openStepIds?: readonly string[];
		onToggleStep?: (stepId: string) => void;
		/** Controlled open state of the leading done-steps fold. */
		doneFoldOpen?: boolean;
		onToggleDoneFold?: (open: boolean) => void;
		onOpenThread?: (threadId: string) => void;
		/** Opens a thread in the side split pane on single-click; double-click promotes via onOpenThread. */
		onOpenThreadSide?: (threadId: string) => void;
		/** Opens the lead's log view when clicking an active step run by the lead itself. */
		onOpenLeadLog?: () => void;
		/** A commit or a file: it opens in the app. */
		onOpenProof?: (proof: Proof, view: StepView) => void;
		/** A PR or a URL: returns true when the host took the link. */
		onOutsideLink?: (href: string, event: MouseEvent) => boolean;
	} = $props();

	let localFoldOpen = $state(false);
	let isFoldOpen = $derived(doneFoldOpen ?? localFoldOpen);
	let localOpenSteps = new SvelteSet<string>();

	function isStepNoteOpen(stepId: string): boolean {
		if (openStepIds !== undefined) {
			return openStepIds.includes(stepId);
		}
		return localOpenSteps.has(stepId);
	}

	function toggleStepNote(stepId: string): void {
		if (onToggleStep && openStepIds !== undefined) {
			onToggleStep(stepId);
			return;
		}
		if (localOpenSteps.has(stepId)) localOpenSteps.delete(stepId);
		else localOpenSteps.add(stepId);
		onToggleStep?.(stepId);
	}

	function hasActiveSelection(): boolean {
		if (typeof window === 'undefined') return false;
		const sel = window.getSelection();
		return Boolean(sel && !sel.isCollapsed && sel.toString().trim().length > 0);
	}

	function toggleFold(): void {
		const next = !isFoldOpen;
		if (onToggleDoneFold) {
			onToggleDoneFold(next);
			return;
		}
		localFoldOpen = next;
	}

	let rows = $derived(foldSteps(views, { seenAt }));
	let fold = $derived(rows[0]?.kind === 'fold' ? rows[0].views : []);
	let rest = $derived(rows.flatMap((r) => (r.kind === 'step' ? [r.view] : [])));

	const WORD: Record<StepLook, string> = {
		done: 'Done',
		todo: 'To do',
		doing: 'Doing',
		stalled: 'Stalled',
		blocked: 'Blocked',
		working: 'Working',
		waiting: 'Waiting on you',
		failed: 'Failed'
	};

	function isActiveLook(look: StepLook): boolean {
		return (
			look === 'doing' ||
			look === 'working' ||
			look === 'waiting' ||
			look === 'failed' ||
			look === 'stalled'
		);
	}

	function shouldOpenProofInApp(proof: Proof | undefined): boolean {
		if (!proof || !onOpenProof) return false;
		return proof.kind === 'commit' || proof.kind === 'file';
	}

	function hasActionableProof(proof: Proof | undefined): boolean {
		if (!proof || proof.kind === 'text' || proof.kind === 'verified') return false;
		if (proof.kind === 'pr' || proof.kind === 'url') return Boolean(proof.href);
		if (proof.kind === 'commit') return Boolean(onOpenProof || proof.href);
		if (proof.kind === 'file') return Boolean(onOpenProof);
		return false;
	}

	function primaryAction(v: StepView): 'thread' | 'lead-log' | 'proof' | null {
		if (v.thread && onOpenThread) return 'thread';
		if (isActiveLook(v.look) && onOpenLeadLog) return 'lead-log';
		if (hasActionableProof(v.proof)) return 'proof';
		return null;
	}

	function openProofDirect(v: StepView, event: MouseEvent): void {
		const proof = v.proof;
		if (!proof) return;
		if (shouldOpenProofInApp(proof)) {
			onOpenProof?.(proof, v);
			return;
		}
		if (proofOpensOutside(proof) && 'href' in proof && proof.href) {
			if (!onOutsideLink?.(proof.href, event) && typeof window !== 'undefined') {
				window.open(proof.href, '_blank', 'noopener,noreferrer');
			}
		}
	}

	/**
	 * A right-click on a step: its thread, its proof, its note. A step with fewer
	 * than two of these has no menu.
	 */
	function stepContextMenu(
		v: StepView,
		hasDetail: boolean,
		detailOpen: boolean
	): ContextMenuInput[] | null {
		const threadId = v.thread?.id;
		const proof = v.proof;
		const inApp = proof && shouldOpenProofInApp(proof) ? proof : undefined;
		const href = proof && 'href' in proof && proof.href ? proof.href : '';
		return menuOrNull([
			threadId !== undefined &&
				onOpenThreadSide && {
					type: 'item',
					id: 'open-split',
					label: 'Open in split',
					icon: 'thread-side',
					run: () => onOpenThreadSide(threadId)
				},
			threadId !== undefined &&
				onOpenThread && {
					type: 'item',
					id: 'open-centre',
					label: 'Open in the centre',
					icon: 'promote',
					run: () => onOpenThread(threadId)
				},
			inApp && {
				type: 'item',
				id: 'open-proof',
				label: inApp.kind === 'file' ? 'Open file' : 'View changes',
				icon: inApp.kind === 'file' ? 'file' : 'diff',
				run: () => onOpenProof?.(inApp, v)
			},
			href && {
				type: 'item',
				id: 'open-link',
				label: 'Open link',
				icon: 'external',
				run: () => {
					if (!onOutsideLink?.(href, new MouseEvent('click')) && typeof window !== 'undefined') {
						window.open(href, '_blank', 'noopener,noreferrer');
					}
				}
			},
			href && {
				type: 'item',
				id: 'copy-link',
				label: 'Copy link',
				icon: 'link',
				run: () => copyToClipboard(href, 'Link copied')
			},
			hasDetail && {
				type: 'item',
				id: 'toggle-note',
				label: detailOpen ? 'Hide note' : 'Show note',
				icon: detailOpen ? 'chevron-up' : 'chevron-down',
				run: () => toggleStepNote(v.step.id)
			}
		]);
	}

	/** Show a native title tooltip only when text actually clips, never covering adjacent rows. */
	function overflowTitle(el: HTMLElement, text: string) {
		let current = text;
		const sync = () => {
			const target = el.querySelector<HTMLElement>('.gs-row-title-text, .gs-beside-title') ?? el;
			el.title = target.scrollWidth > target.clientWidth + 1 ? current : '';
		};
		el.addEventListener('mouseenter', sync);
		return {
			update(next: string) {
				current = next;
				if (el.title) sync();
			},
			destroy() {
				el.removeEventListener('mouseenter', sync);
			}
		};
	}

	let lastSideOpenClick = { id: '', at: 0 };

	function openThreadDefault(threadId: string): void {
		const now = Date.now();
		if (
			onOpenThreadSide &&
			onOpenThread &&
			lastSideOpenClick.id === threadId &&
			now - lastSideOpenClick.at < 450
		) {
			lastSideOpenClick = { id: '', at: 0 };
			onOpenThread(threadId);
			return;
		}
		lastSideOpenClick = { id: threadId, at: now };
		if (onOpenThreadSide) onOpenThreadSide(threadId);
		else onOpenThread?.(threadId);
	}

	function runPrimary(v: StepView, event: MouseEvent): void {
		if (hasActiveSelection()) return;
		const action = primaryAction(v);
		if (action === 'thread' && v.thread) {
			openThreadDefault(v.thread.id);
		} else if (action === 'lead-log') {
			onOpenLeadLog?.();
		} else if (action === 'proof') {
			openProofDirect(v, event);
		}
	}

	function handleRowClick(v: StepView, event: MouseEvent): void {
		const target = event.target as HTMLElement | null;
		if (target?.closest('a, button')) return;
		runPrimary(v, event);
	}

	function handleRowDblClick(v: StepView, event: MouseEvent): void {
		if (!v.thread || !onOpenThread) return;
		const target = event.target as HTMLElement | null;
		if (target?.closest('a, [data-testid="goal-step-proof"], [data-testid="goal-step-note-toggle"]')) return;
		onOpenThread(v.thread.id);
	}

	/** Quiet inline status cue: omit generic "Working" (the mark already says it). */
	function inlineStatus(v: StepView): string {
		if (v.look === 'done') return '';
		if (v.look === 'working') {
			const line = v.fact?.line?.trim() ?? '';
			if (!line || /^working\.?$/i.test(line)) return '';
			return line;
		}
		if (v.look === 'waiting') return 'Waiting';
		if (v.look === 'failed') return 'Failed';
		if (v.reportWaits) return 'Report ready';
		switch (v.fact?.kind) {
			case 'paused':
				return 'Paused';
			case 'kept':
			case 'limit':
				return 'Held';
			case 'gone':
				return 'Deleted';
			case 'idle': {
				if (v.look !== 'stalled') return '';
				if (goalKind === 'draining') return 'Draining';
				if (goalKind === 'paused') return 'Paused';
				if (goalKind === 'held') return 'Held';
				const age = shortAge(v.fact.at, nowMs);
				return age && age !== 'now' ? `Idle ${age}` : 'Idle';
			}
			default:
				return v.look === 'blocked' ? 'Blocked' : '';
		}
	}

	function detailErrorLine(v: StepView): string {
		if (v.look === 'failed' && v.fact?.line && !/^failed\.?$/i.test(v.fact.line.trim())) {
			return v.fact.line.trim();
		}
		return '';
	}

	function stepModelCue(v: StepView): string {
		const badge = formatThreadModelBadge(v.thread, agents);
		if (!badge) return '';
		const base = badge.split(' · ')[0].trim();
		const defBase = defaultModelBadge.split(' · ')[0].trim();
		if (defBase && base.toLowerCase() === defBase.toLowerCase()) return '';
		return base || badge;
	}
</script>

{#snippet proofAction(v: StepView)}
	{@const proof = v.proof}
	{#if proof && proof.kind !== 'text' && proof.kind !== 'verified'}
		{#if shouldOpenProofInApp(proof)}
			<button
				type="button"
				class="gs-action is-quiet ws-interactive"
				title={proof.kind === 'file' ? `Open ${proof.path}` : `View changes in ${proof.label}`}
				data-testid="goal-step-proof"
				onclick={(e) => {
					e.stopPropagation();
					onOpenProof?.(proof, v);
				}}
			>
				{#if proof.kind === 'file'}
					<Icons name="file-text" size={11} />
				{/if}
				<span class="gs-action-text">
					{#if proof.kind === 'commit'}<span class="gs-sha">{proof.label}</span>{:else}{proof.label}{/if}
				</span>
			</button>
		{:else if proofOpensOutside(proof) && 'href' in proof && proof.href}
			<!-- eslint-disable svelte/no-navigation-without-resolve -- a proof outside this app -->
			<a
				class="gs-action is-quiet ws-interactive"
				href={proof.href}
				target="_blank"
				rel="noopener noreferrer"
				title={proof.href}
				data-testid="goal-step-proof"
				onclick={(e) => {
					e.stopPropagation();
					if (onOutsideLink?.(proof.href ?? '', e)) e.preventDefault();
				}}
			>
				{#if proof.kind === 'pr'}
					<Icons name="git-pr" size={11} />
				{/if}
				<span class="gs-action-text">
					{#if proof.kind === 'pr'}PR {proof.label}{:else if proof.kind === 'commit'}<span class="gs-sha">{proof.label}</span>{:else}{proof.label}{/if}
				</span>
				<Icons name="external" size={10} />
			</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		{:else if proof.kind === 'pr'}
			<span class="gs-proof-static is-quiet" data-testid="goal-step-proof">
				<Icons name="git-pr" size={11} />
				<span>PR {proof.label}</span>
			</span>
		{/if}
	{/if}
{/snippet}

{#snippet stepRow(v: StepView)}
	{@const statusCue = inlineStatus(v)}
	{@const errDetail = detailErrorLine(v)}
	{@const action = compact ? null : primaryAction(v)}
	{@const canNavigate = !compact && action !== null}
	{@const hasThread = Boolean(v.thread && onOpenThread)}
	{@const proofActionable = hasActionableProof(v.proof)}
	{@const hasStaticPr = v.proof?.kind === 'pr' && !v.proof.href}
	{@const isDone = v.look === 'done'}
	{@const isTodo = v.look === 'todo'}
	{@const isCurrentBeside = Boolean(compact && activeThreadId && v.thread?.id === activeThreadId)}
	{@const isSideOpen = Boolean(!compact && sideThreadId && v.thread?.id === sideThreadId)}
	{@const fresh = isNewlyDone(v.step, seenAt)}
	{@const hasDetail = Boolean(
		!compact &&
			(v.step.note?.trim() ||
				errDetail ||
				v.proof?.kind === 'verified' ||
				v.proof?.kind === 'text')
	)}
	{@const detailOpen = hasDetail && isStepNoteOpen(v.step.id)}
	{@const modelCue = stepModelCue(v)}
	{@const statusTone =
		v.look === 'waiting' || v.look === 'stalled' || v.look === 'blocked'
			? 'wait'
			: v.look === 'failed'
				? 'fail'
				: undefined}
	{@const showTrailing =
		!compact &&
		(Boolean(statusCue) ||
			Boolean(modelCue) ||
			proofActionable ||
			hasStaticPr ||
			hasThread ||
			v.proof?.kind === 'verified' ||
			hasDetail)}

	{#if compact}
		<li
			class="gs-beside-item"
			class:is-current={isCurrentBeside}
			data-look={v.look}
			data-testid="goal-step"
		>
			{#if v.thread && onOpenThread}
				<button
					type="button"
					class="gs-beside-btn ws-interactive"
					aria-current={isCurrentBeside ? 'true' : undefined}
					use:overflowTitle={v.step.title}
					onclick={() => v.thread && onOpenThread?.(v.thread.id)}
				>
					<span class="gs-beside-mark">
						<span class="gs-dot" class:is-current={isCurrentBeside} aria-hidden="true"></span>
						<span class="hk-sr">{WORD[v.look]}</span>
					</span>
					<span class="gs-beside-title">{v.step.title}</span>
				</button>
			{:else}
				<div class="gs-beside-static">
					<span class="gs-beside-mark">
						<span class="gs-dot" aria-hidden="true"></span>
						<span class="hk-sr">{WORD[v.look]}</span>
					</span>
					<span class="gs-beside-title">{v.step.title}</span>
				</div>
			{/if}
		</li>
	{:else}
		<!-- Unified sleek single-line row across ALL step states (done, working, waiting, blocked, failed, todo) -->
		<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
		<li
			class="gs-row"
			class:gs-row--done={isDone}
			class:gs-row--todo={isTodo}
			class:gs-row--active={!isDone && !isTodo}
			class:can-open={canNavigate}
			class:is-fresh={fresh}
			class:is-expanded={detailOpen}
			class:is-side-open={isSideOpen}
			data-look={v.look}
			data-testid="goal-step"
			use:contextMenuTarget={{
				label: 'Step actions',
				build: () => stepContextMenu(v, hasDetail, detailOpen)
			}}
			onclick={canNavigate ? (e) => handleRowClick(v, e) : undefined}
			ondblclick={hasThread ? (e) => handleRowDblClick(v, e) : undefined}
		>
			<div class="gs-row-bar">
				<span class="gs-mark">
					{#if isDone}
						<span class="gs-dot" aria-hidden="true"></span>
						<span class="hk-sr">Done</span>
					{:else}
						<StepMark look={v.look} label={WORD[v.look]} />
					{/if}
				</span>

				<div class="gs-row-title-wrap">
					{#if canNavigate}
						<button
							type="button"
							class="gs-title gs-row-title ws-interactive"
							data-testid="goal-step-primary"
							use:overflowTitle={v.step.title}
							onclick={(e) => {
								e.stopPropagation();
								runPrimary(v, e);
							}}
							ondblclick={(e) => {
								if (v.thread && onOpenThread) {
									e.stopPropagation();
									onOpenThread(v.thread.id);
								}
							}}
						>
							<span class="gs-row-title-text">
								{v.step.title}{#if fresh}<span class="hk-sr">, new since you looked</span>{/if}
							</span>
						</button>
					{:else}
						<span class="gs-title gs-row-title" use:overflowTitle={v.step.title}>
							<span class="gs-row-title-text">{v.step.title}</span>
						</span>
					{/if}
				</div>

				{#if showTrailing}
					<div class="gs-row-trail" data-testid="goal-step-actions">
						{#if statusCue}
							<span class="gs-status-cue" data-tone={statusTone}>{statusCue}</span>
						{/if}
						{#if modelCue}
							<span class="gs-model-tag is-quiet" data-testid="goal-step-model">
								{modelCue}
							</span>
						{/if}
						{#if v.proof?.kind === 'verified'}
							<span class="gs-verified-tag" data-testid="goal-step-verified">
								{v.proof.label}
								{#if !detailOpen}
									<span class="hk-sr">: {v.proof.detail}</span>
								{/if}
							</span>
						{/if}
						{@render proofAction(v)}
						{#if hasThread && v.thread}
							<button
								type="button"
								class="gs-action is-quiet ws-interactive"
								data-testid="goal-step-thread"
								onclick={(e) => {
									e.stopPropagation();
									if (v.thread) openThreadDefault(v.thread.id);
								}}
								ondblclick={(e) => {
									e.stopPropagation();
									if (v.thread) onOpenThread?.(v.thread.id);
								}}
							>
								<span>Thread</span>
							</button>
						{/if}
						{#if hasDetail}
							<button
								type="button"
								class="gs-note-toggle ws-interactive"
								aria-expanded={detailOpen}
								aria-label={detailOpen ? 'Hide step note' : 'Show step note'}
								data-testid="goal-step-note-toggle"
								onclick={(e) => {
									e.stopPropagation();
									toggleStepNote(v.step.id);
								}}
							>
								<span class="gs-note-chev" class:is-open={detailOpen} aria-hidden="true">
									<Icons name="chevron-right" size={11} />
								</span>
							</button>
						{/if}
					</div>
				{/if}
			</div>

			{#if detailOpen}
				<div class="gs-row-detail" data-testid="goal-step-detail">
					{#if errDetail}
						<p class="gs-note" data-tone="fail">{errDetail}</p>
					{/if}
					{#if v.step.note}
						<p class="gs-note is-got"><GoalText text={v.step.note} {onOutsideLink} /></p>
					{/if}
					{#if v.proof?.kind === 'verified'}
						<p class="gs-verified-line">
							<GoalText text={v.proof.detail} {onOutsideLink} />
						</p>
					{:else if v.proof?.kind === 'text'}
						<p class="gs-note"><GoalText text={v.proof.label} {onOutsideLink} /></p>
					{/if}
				</div>
			{/if}
		</li>
	{/if}
{/snippet}

<ol class="gs" class:is-compact={compact} data-testid="goal-steps">
	{#if fold.length > 0}
		<li class="gs-fold-row">
			<button type="button" class="gs-fold ws-interactive" aria-expanded={isFoldOpen} onclick={toggleFold}>
				<span class="gs-mark">
					<span class="gs-dot" aria-hidden="true"></span>
				</span>
				<span>{fold.length} completed steps</span>
				<span class="gs-fold-chev" class:is-open={isFoldOpen}><Icons name="chevron-right" size={12} /></span>
			</button>
		</li>
		{#if isFoldOpen}
			{#each fold as v (v.step.id)}
				{@render stepRow(v)}
			{/each}
		{/if}
	{/if}
	{#each rest as v (v.step.id)}
		{@render stepRow(v)}
	{/each}
</ol>

<style>
	.gs {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.gs-row.is-side-open {
		background: var(--ws-selected-row-bg);
	}
	.gs.is-compact {
		gap: 3px;
	}

	/* ---- Standing Right Sidebar (compact) items */
	.gs-beside-item {
		margin: 0;
		padding: 0;
	}
	.gs-beside-btn,
	.gs-beside-static {
		display: grid;
		grid-template-columns: 14px minmax(0, 1fr);
		column-gap: 8px;
		align-items: start;
		width: 100%;
		padding: 7px 10px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-md);
		line-height: 19px;
		text-align: left;
		box-sizing: border-box;
	}
	.gs-beside-btn {
		cursor: pointer;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-beside-item[data-look='done']:not(.is-current) .gs-beside-btn,
	.gs-beside-item[data-look='done']:not(.is-current) .gs-beside-static,
	.gs-beside-item[data-look='todo']:not(.is-current) .gs-beside-btn,
	.gs-beside-item[data-look='todo']:not(.is-current) .gs-beside-static {
		color: var(--ws-ink-3);
	}
	.gs-beside-item.is-current .gs-beside-btn {
		background: var(--ws-panel-card-bg);
		border-color: var(--ws-border-soft);
		box-shadow: var(--ws-selected-rail-shadow);
		color: var(--ws-ink);
		font-weight: 600;
	}
	.gs-beside-mark {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 19px;
	}
	.gs-beside-title {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	/* ---- Quiet monochrome dot for receded completed steps */
	.gs-dot {
		display: inline-block;
		width: 4px;
		height: 4px;
		border-radius: var(--ws-radius-pill, 999px);
		background: var(--ws-border-hover);
		flex: none;
	}
	.gs-dot.is-current {
		width: 5px;
		height: 5px;
		background: var(--ws-ink);
	}

	.gs-mark {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 20px;
		flex: none;
	}
	.gs-title {
		display: block;
		max-width: 100%;
		margin: 0;
		padding: 0;
		border: 0;
		background: none;
		color: var(--ws-ink);
		font: inherit;
		font-weight: 500;
		text-align: left;
		overflow-wrap: anywhere;
		user-select: text;
	}

	/* ---- Unified sleek single-line Overview step row (all states) */
	.gs-row {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 0;
		margin: 0 -10px;
		padding: 5px 10px;
		border-radius: var(--ws-radius-sm, 6px);
		font-size: var(--ws-text-md);
		line-height: 20px;
		transition: background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-row.can-open {
		cursor: pointer;
	}
	.gs-row-bar {
		display: flex;
		align-items: center;
		gap: 10px;
		min-height: 26px;
		min-width: 0;
	}
	.gs-row-title-wrap {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		display: flex;
		align-items: center;
	}
	.gs-row-title {
		display: inline-flex;
		align-items: center;
		max-width: 100%;
		min-width: 0;
		font-size: var(--ws-text-md);
		font-weight: 400;
		line-height: 20px;
		color: var(--ws-ink-2);
		cursor: inherit;
		border-radius: 3px;
	}
	.gs-row--active .gs-row-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.gs-row--done.is-fresh .gs-row-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.gs-row--todo .gs-row-title {
		color: var(--ws-ink-3);
		font-weight: 400;
	}
	.gs-row-title-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gs-row-trail {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: 0 1 auto;
		min-width: 0;
		max-width: 55%;
		overflow: hidden;
	}
	.gs-row-detail {
		padding: 4px 8px 6px 24px;
		display: flex;
		flex-direction: column;
		gap: 4px;
	}
	.gs-status-cue {
		flex: 0 1 auto;
		min-width: 0;
		font-size: var(--ws-text-xs);
		font-weight: 450;
		line-height: 16px;
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		max-width: 180px;
	}
	.gs-status-cue[data-tone='wait'] {
		color: var(--ws-status-approval);
		font-weight: 500;
	}
	.gs-status-cue[data-tone='fail'] {
		color: var(--ws-status-failed);
		font-weight: 500;
	}
	.gs-title:focus-visible,
	.gs-beside-btn:focus-visible,
	.gs-action:focus-visible,
	.gs-note-toggle:focus-visible,
	.gs-fold:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gs-note,
	.gs-verified-line {
		margin: 2px 0 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
		text-wrap: pretty;
		user-select: text;
	}
	.gs-note[data-tone='fail'] {
		color: var(--ws-status-failed);
	}
	.gs-note:not(.is-got) {
		color: var(--ws-ink-3);
	}
	.gs-model-tag {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 5px;
		border: 0;
		border-radius: var(--ws-radius-pill, 999px);
		background: transparent;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 450;
		line-height: 1;
		white-space: nowrap;
		flex: none;
	}
	.gs-verified-tag {
		display: inline-flex;
		align-items: center;
		padding: 0 6px;
		height: 20px;
		border-radius: var(--ws-radius-sm, 6px);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		flex: none;
	}

	/* ---- Quiet borderless inline step actions */
	.gs-action {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
		height: 22px;
		padding: 0 6px;
		min-width: 0;
		max-width: 100%;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 450;
		line-height: 1;
		text-decoration: none;
		cursor: pointer;
		box-sizing: border-box;
	}
	.gs-proof-static {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 6px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		box-sizing: border-box;
	}
	.gs-action-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gs-sha {
		font-family: var(--hk-font-mono);
		font-variant-ligatures: no-contextual;
		color: inherit;
	}
	.gs-note-toggle {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	.gs-note-chev {
		display: inline-flex;
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-note-chev.is-open {
		transform: rotate(90deg);
	}

	.gs-fold-row {
		padding: 0;
	}
	.gs-fold {
		display: inline-flex;
		align-items: center;
		gap: 10px;
		min-height: 26px;
		margin: 0 -10px;
		padding: 5px 10px;
		border: 0;
		border-radius: var(--ws-radius-sm, 6px);
		background: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 450;
		cursor: pointer;
	}
	.gs-fold-chev {
		display: inline-flex;
		margin-left: -4px;
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-fold-chev.is-open {
		transform: rotate(90deg);
	}

	@media (hover: hover) and (pointer: fine) {
		.gs-beside-item:not(.is-current) .gs-beside-btn:hover {
			background: var(--ws-hover-rail);
			color: var(--ws-ink);
		}
		.gs-row.can-open:hover {
			background: var(--ws-hover-canvas);
		}
		.gs-row.can-open:hover .gs-row-title {
			color: var(--ws-ink);
		}
		.gs-action:hover,
		.gs-note-toggle:hover {
			border-color: transparent;
			background: var(--ws-surface-subtle);
			color: var(--ws-ink);
		}
		.gs-fold:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink-2);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.gs-note-chev,
		.gs-fold-chev {
			transition: none;
		}
	}

	@container goal (max-width: 620px) {
		.gs-row-bar {
			flex-wrap: wrap;
			row-gap: 3px;
		}
		.gs-row-title-wrap {
			flex: 1 1 calc(100% - 28px);
		}
		.gs-row-title-text {
			white-space: normal;
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
		}
		.gs-row-trail {
			width: 100%;
			max-width: 100%;
			padding-left: 24px;
		}
	}

	@media (max-width: 767.98px) {
		.gs-row-bar {
			flex-wrap: wrap;
			row-gap: 4px;
		}
		.gs-row-title-wrap {
			flex: 1 1 calc(100% - 28px);
		}
		.gs-row-title-text {
			white-space: normal;
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
		}
		.gs-row-trail {
			width: 100%;
			max-width: 100%;
			padding-left: 24px;
		}
		.gs-fold {
			min-height: 34px;
		}
	}
</style>
