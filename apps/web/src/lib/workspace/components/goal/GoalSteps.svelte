<!--
  A goal's steps, in the lead's order, with ruthless visual prioritization:
  - Active, waiting, blocked, stalled, or failed steps render as prominent
    elevated focus cards with a semantic left bar and full notes visible.
  - Completed steps recede into airy single-line summary rows: title on the
    left, subtle inline commit SHA + Thread link + note disclosure chevron on
    the right. Clicking the row opens its worker thread directly; clicking the
    chevron reveals the full step note on demand.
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
	import { formatThreadModelBadge } from '$lib/workspace/workerPool';
	import type { AgentOption } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import GoalText from './GoalText.svelte';
	import StepMark from './StepMark.svelte';

	let {
		views,
		agents = [],
		goalKind,
		nowMs,
		seenAt,
		compact = false,
		lead = 'the agent',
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
		/** The goal's state, so an idle thread in a paused or held goal says that and not "Idle". */
		goalKind?: GoalStateKind;
		nowMs: number;
		/** When the person last looked at this goal; steps done after it are new. */
		seenAt?: string;
		/** A narrow list beside a thread: titles lead to threads, and no inline actions render. */
		compact?: boolean;
		/** What the person calls the agent that leads. */
		lead?: string;
		/** The thread in the centre, beside these steps: its step is marked. */
		activeThreadId?: string;
		/** The thread currently open in the side split pane beside the goal. */
		sideThreadId?: string;
		/** Controlled set of expanded completed step IDs. */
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

	function isFeaturedLook(look: StepLook): boolean {
		return isActiveLook(look) || look === 'blocked';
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
		if (proofOpensOutside(proof) && 'href' in proof && proof.href) {
			if (!onOutsideLink?.(proof.href, event) && typeof window !== 'undefined') {
				window.open(proof.href, '_blank', 'noopener,noreferrer');
			}
			return;
		}
		if (proof.kind === 'commit' || proof.kind === 'file') {
			onOpenProof?.(proof, v);
		}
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

	/** The line under a title: the thread's own state, said once. */
	function factLine(v: StepView): string {
		if (v.look === 'done') return '';
		if (v.look === 'working') return v.fact?.line ?? 'Working';
		if (v.look === 'waiting') return 'Waiting on you';
		if (v.look === 'failed') return v.fact?.line || 'Failed';
		if (v.reportWaits) return `Its report waits for ${lead}`;
		switch (v.fact?.kind) {
			case 'paused':
				return 'Paused';
			case 'kept':
			case 'limit':
				return 'Held';
			case 'settled':
				return 'Thread done';
			case 'gone':
				return 'Thread deleted';
			case 'idle': {
				if (v.look !== 'stalled') return '';
				if (goalKind === 'paused') return 'Paused';
				if (goalKind === 'held') return 'Held';
				const age = shortAge(v.fact.at, nowMs);
				return age && age !== 'now' ? `Idle for ${age}` : 'Idle';
			}
			default:
				return v.look === 'blocked' ? 'Blocked' : '';
		}
	}
</script>

{#snippet proofAction(v: StepView, inlineQuiet: boolean)}
	{@const proof = v.proof}
	{#if proof && proof.kind !== 'text' && proof.kind !== 'verified'}
		{#if proofOpensOutside(proof) && 'href' in proof && proof.href}
			<!-- eslint-disable svelte/no-navigation-without-resolve -- a proof outside this app -->
			<a
				class="gs-action ws-interactive"
				class:is-quiet={inlineQuiet}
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
				{:else if proof.kind === 'commit' && !inlineQuiet}
					<Icons name="diff" size={11} />
				{/if}
				<span class="gs-action-text">
					{#if proof.kind === 'pr'}PR {proof.label}{:else if proof.kind === 'commit'}{#if inlineQuiet}<span class="gs-sha">{proof.label}</span>{:else}Commit <span class="gs-sha">{proof.label}</span>{/if}{:else}{proof.label}{/if}
				</span>
				<Icons name="external" size={10} />
			</a>
			<!-- eslint-enable svelte/no-navigation-without-resolve -->
		{:else if proof.kind === 'pr'}
			<span class="gs-proof-static" class:is-quiet={inlineQuiet} data-testid="goal-step-proof">
				<Icons name="git-pr" size={11} />
				<span>PR {proof.label}</span>
			</span>
		{:else if onOpenProof}
			<button
				type="button"
				class="gs-action ws-interactive"
				class:is-quiet={inlineQuiet}
				title={proof.kind === 'file'
					? `Open ${proof.path}`
					: proof.kind === 'commit'
						? `View changes in ${proof.label}`
						: undefined}
				data-testid="goal-step-proof"
				onclick={(e) => {
					e.stopPropagation();
					onOpenProof?.(proof, v);
				}}
			>
				{#if proof.kind === 'commit' && !inlineQuiet}
					<Icons name="diff" size={11} />
				{:else if proof.kind === 'file'}
					<Icons name="file-text" size={11} />
				{/if}
				<span class="gs-action-text">
					{#if proof.kind === 'commit'}{#if inlineQuiet}<span class="gs-sha">{proof.label}</span>{:else}Changes <span class="gs-sha">{proof.label}</span>{/if}{:else if inlineQuiet}{proof.label}{:else}Open {proof.label}{/if}
				</span>
			</button>
		{/if}
	{/if}
{/snippet}

{#snippet stepRow(v: StepView)}
	{@const fact = factLine(v)}
	{@const action = compact ? null : primaryAction(v)}
	{@const canNavigate = !compact && action !== null}
	{@const hasThread = Boolean(v.thread && onOpenThread)}
	{@const isLeadActive = !v.thread && isActiveLook(v.look) && Boolean(onOpenLeadLog)}
	{@const proofActionable = hasActionableProof(v.proof)}
	{@const hasStaticPr = v.proof?.kind === 'pr' && !v.proof.href}
	{@const isDone = v.look === 'done'}
	{@const featured = !compact && isFeaturedLook(v.look)}
	{@const isCurrentBeside = Boolean(compact && activeThreadId && v.thread?.id === activeThreadId)}
	{@const isSideOpen = Boolean(!compact && sideThreadId && v.thread?.id === sideThreadId)}
	{@const fresh = isNewlyDone(v.step, seenAt)}
	{@const hasDetail = Boolean(
		!compact &&
			isDone &&
			(v.step.note?.trim() || v.proof?.kind === 'verified' || v.proof?.kind === 'text')
	)}
	{@const detailOpen = hasDetail && isStepNoteOpen(v.step.id)}
	{@const modelBadge = formatThreadModelBadge(v.thread, agents)}
	{@const showFeaturedActions = !compact && !isDone && (proofActionable || hasStaticPr)}
	{@const showDoneTrailing =
		!compact &&
		isDone &&
		(Boolean(modelBadge) ||
			proofActionable ||
			hasStaticPr ||
			hasThread ||
			v.proof?.kind === 'verified' ||
			hasDetail)}
	{@const affordance =
		!compact && !isDone && !showFeaturedActions
			? action === 'thread'
				? 'Open thread'
				: action === 'lead-log'
					? 'View log'
					: ''
			: ''}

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
					title={isDone ? v.step.title : `Open ${v.thread.title}`}
					onclick={() => v.thread && onOpenThread?.(v.thread.id)}
				>
					<span class="gs-beside-mark">
						{#if isDone}
							<span class="gs-dot" class:is-current={isCurrentBeside} aria-hidden="true"></span>
							<span class="hk-sr">{WORD[v.look]}</span>
						{:else}
							<StepMark look={v.look} label={WORD[v.look]} />
						{/if}
					</span>
					<span class="gs-beside-title">{v.step.title}</span>
				</button>
			{:else}
				<div class="gs-beside-static">
					<span class="gs-beside-mark">
						{#if isDone}
							<span class="gs-dot" aria-hidden="true"></span>
							<span class="hk-sr">{WORD[v.look]}</span>
						{:else}
							<StepMark look={v.look} label={WORD[v.look]} />
						{/if}
					</span>
					<span class="gs-beside-title">{v.step.title}</span>
				</div>
			{/if}
		</li>
	{:else if isDone}
		<!-- Deprioritized completed step: sleek compact single-line summary row with on-demand note reveal -->
		<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
		<li
			class="gs-row gs-row--done"
			class:can-open={canNavigate}
			class:is-fresh={fresh}
			class:is-expanded={detailOpen}
			class:is-side-open={isSideOpen}
			data-look={v.look}
			data-testid="goal-step"
			onclick={canNavigate ? (e) => handleRowClick(v, e) : undefined}
			ondblclick={hasThread ? (e) => handleRowDblClick(v, e) : undefined}
		>
			<div class="gs-done-bar">
				<span class="gs-mark">
					{#if goalKind === 'finished'}
						<span class="gs-dot" aria-hidden="true"></span>
						<span class="hk-sr">Done</span>
					{:else}
						<StepMark look="done" label="Done" />
					{/if}
				</span>

				<div class="gs-done-title-wrap">
					{#if canNavigate}
						<button
							type="button"
							class="gs-title gs-done-title ws-interactive"
							data-testid="goal-step-primary"
							title={action === 'thread' && v.thread ? `Open ${v.thread.title}` : v.step.title}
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
							<span class="gs-done-title-text">
								{v.step.title}{#if fresh}<span class="hk-sr">, new since you looked</span>{/if}
							</span>
						</button>
					{:else}
						<span class="gs-title gs-done-title" title={v.step.title}>
							<span class="gs-done-title-text">{v.step.title}</span>
						</span>
					{/if}
				</div>

				{#if showDoneTrailing}
					<div class="gs-done-trail" data-testid="goal-step-actions">
						{#if modelBadge}
							<span class="gs-model-tag is-quiet" data-testid="goal-step-model" title={v.thread?.model || modelBadge}>
								{modelBadge}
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
						{@render proofAction(v, true)}
						{#if hasThread && v.thread}
							<button
								type="button"
								class="gs-action is-quiet ws-interactive"
								data-testid="goal-step-thread"
								title={`Open ${v.thread.title} in side pane (double-click for full view)`}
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
								title={detailOpen ? 'Hide note' : 'Show note'}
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
				<div class="gs-done-detail" data-testid="goal-step-detail">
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
	{:else}
		<!-- Active/waiting/blocked featured card or quiet upcoming todo row -->
		<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
		<li
			class="gs-row"
			class:gs-row--featured={featured}
			class:gs-row--todo={v.look === 'todo'}
			class:can-open={canNavigate}
			class:is-side-open={isSideOpen}
			data-look={v.look}
			data-testid="goal-step"
			onclick={canNavigate ? (e) => handleRowClick(v, e) : undefined}
			ondblclick={hasThread ? (e) => handleRowDblClick(v, e) : undefined}
		>
			<span class="gs-mark"><StepMark look={v.look} label={WORD[v.look]} /></span>
			<div class="gs-main">
				{#if canNavigate}
					<button
						type="button"
						class="gs-title is-press ws-interactive"
						data-testid="goal-step-primary"
						title={action === 'thread' && v.thread
							? `Open ${v.thread.title}`
							: action === 'lead-log'
								? `View ${lead} log`
								: v.step.title}
						onclick={(e) => {
							e.stopPropagation();
							runPrimary(v, e);
						}}
					>
						<span class="gs-title-text">{v.step.title}</span>
						{#if affordance}
							<span class="gs-affordance" class:is-active={isActiveLook(v.look)} aria-hidden="true">
								<span>{affordance}</span>
								<Icons name="arrow-right" size={11} />
							</span>
						{/if}
					</button>
				{:else}
					<span class="gs-title">
						<span class="gs-title-text">{v.step.title}</span>
					</span>
				{/if}

				{#if fact || modelBadge}
					<div class="gs-meta-row">
						{#if modelBadge}
							<span class="gs-model-tag" data-testid="goal-step-model" title={v.thread?.model || modelBadge}>
								{modelBadge}
							</span>
						{/if}
						{#if fact}
							<p
								class="gs-fact"
								data-tone={v.look === 'waiting' || v.look === 'stalled' || v.look === 'blocked'
									? 'wait'
									: v.look === 'failed'
										? 'fail'
										: undefined}
							>
								{fact}
							</p>
						{/if}
					</div>
				{/if}

				{#if v.step.note}
					<p class="gs-note"><GoalText text={v.step.note} {onOutsideLink} /></p>
				{/if}

				{#if v.proof?.kind === 'verified'}
					<p class="gs-verified" data-testid="goal-step-verified">
						<span class="gs-verified-tag">{v.proof.label}</span>
						<span class="gs-verified-detail"><GoalText text={v.proof.detail} {onOutsideLink} /></span>
					</p>
				{:else if v.proof?.kind === 'text'}
					<p class="gs-note"><GoalText text={v.proof.label} {onOutsideLink} /></p>
				{/if}

				{#if showFeaturedActions}
					<div class="gs-actions" data-testid="goal-step-actions">
						{@render proofAction(v, false)}
						{#if hasThread && v.thread}
							<button
								type="button"
								class="gs-action gs-action-muted ws-interactive"
								data-testid="goal-step-thread"
								title={`Open ${v.thread.title} in side pane (double-click for full view)`}
								onclick={(e) => {
									e.stopPropagation();
									if (v.thread) openThreadDefault(v.thread.id);
								}}
								ondblclick={(e) => {
									e.stopPropagation();
									if (v.thread) onOpenThread?.(v.thread.id);
								}}
							>
								<Icons name="message" size={11} />
								<span>Thread</span>
							</button>
						{:else if isLeadActive}
							<button
								type="button"
								class="gs-action gs-action-muted ws-interactive"
								data-testid="goal-step-log"
								title={`View ${lead} log`}
								onclick={(e) => {
									e.stopPropagation();
									onOpenLeadLog?.();
								}}
							>
								<Icons name="align-left" size={11} />
								<span>View log</span>
							</button>
						{/if}
					</div>
				{/if}
			</div>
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

	/* ---- Base Overview step row */
	.gs-row {
		position: relative;
		display: grid;
		grid-template-columns: 14px minmax(0, 1fr);
		column-gap: 10px;
		align-items: start;
		padding: 6px 0;
		font-size: var(--ws-text-md);
		line-height: 20px;
	}

	/* ---- Featured Elevated Card (Active / Waiting / Blocked / Stalled / Failed) */
	.gs-row--featured {
		margin: 5px 0;
		padding: 13px 16px 13px 15px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md, 10px);
		background: var(--ws-panel-card-bg);
		box-shadow: var(--ws-elevated-shadow);
		overflow: hidden;
	}
	.gs-row--featured::before {
		content: '';
		position: absolute;
		left: 0;
		top: 0;
		bottom: 0;
		width: 2px;
		background: var(--ws-status-working);
	}
	.gs-row--featured[data-look='waiting']::before,
	.gs-row--featured[data-look='blocked']::before,
	.gs-row--featured[data-look='stalled']::before {
		background: var(--ws-status-approval);
	}
	.gs-row--featured[data-look='failed']::before {
		background: var(--ws-status-failed);
	}
	.gs-row--featured.can-open {
		cursor: pointer;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-row--featured .gs-title {
		font-size: var(--ws-text-base);
		font-weight: 600;
		line-height: 21px;
		letter-spacing: -0.01em;
		color: var(--ws-ink);
	}
	.gs-row--featured .gs-note {
		margin-top: 4px;
		color: var(--ws-ink-2);
		line-height: 19px;
	}

	/* ---- Deprioritized Single-Line Completed Row */
	.gs-row--done {
		display: flex;
		flex-direction: column;
		gap: 0;
		margin: 0 -10px;
		padding: 5px 10px;
		border-radius: var(--ws-radius-sm, 6px);
		transition: background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-row--done.can-open {
		cursor: pointer;
	}
	.gs-done-bar {
		display: flex;
		align-items: center;
		gap: 10px;
		min-height: 26px;
		min-width: 0;
	}
	.gs-done-title-wrap {
		flex: 1 1 0;
		min-width: 0;
		display: flex;
		align-items: center;
	}
	.gs-done-title {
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
	.gs-row--done.is-fresh .gs-done-title {
		color: var(--ws-ink);
		font-weight: 500;
	}
	.gs-done-title-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gs-done-trail {
		display: inline-flex;
		align-items: center;
		gap: 3px;
		flex: none;
		margin-left: auto;
	}
	.gs-done-detail {
		padding: 4px 8px 6px 24px;
		display: flex;
		flex-direction: column;
		gap: 4px;
	}

	/* ---- Upcoming Todo Row */
	.gs-row--todo {
		margin: 0 -10px;
		padding: 5px 10px;
		border-radius: var(--ws-radius-sm, 6px);
	}
	.gs-row--todo.can-open {
		cursor: pointer;
	}
	.gs-row--todo .gs-title {
		color: var(--ws-ink-3);
		font-weight: 400;
	}

	.gs-mark {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 14px;
		height: 20px;
		flex: none;
	}
	.gs-main {
		display: flex;
		flex-direction: column;
		align-items: stretch;
		min-width: 0;
	}
	.gs-title-text {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		overflow: hidden;
		min-width: 0;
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
	.gs-title.is-press {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 10px;
		width: 100%;
		margin: 0;
		padding: 0;
		border-radius: 3px;
		cursor: pointer;
	}
	.gs-affordance {
		display: inline-flex;
		align-items: center;
		gap: 3px;
		flex: none;
		height: 20px;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
		opacity: 0;
		transition:
			opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease-out);
	}
	.gs-affordance.is-active {
		opacity: 0.85;
	}
	.gs-row.can-open:focus-within .gs-affordance {
		opacity: 1;
		color: var(--ws-ink-2);
	}
	.gs-title:focus-visible,
	.gs-beside-btn:focus-visible,
	.gs-action:focus-visible,
	.gs-note-toggle:focus-visible,
	.gs-fold:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	.gs-fact,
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
	.gs-note:not(.is-got) {
		color: var(--ws-ink-3);
	}
	.gs-fact {
		font-weight: 500;
	}
	.gs-meta-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		margin-top: 3px;
	}
	.gs-meta-row .gs-fact {
		margin-top: 0;
	}
	.gs-model-tag {
		display: inline-flex;
		align-items: center;
		height: 19px;
		padding: 0 6px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-pill, 999px);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
		flex: none;
	}
	.gs-model-tag.is-quiet {
		height: 18px;
		border-color: transparent;
		color: var(--ws-ink-3);
		font-weight: 450;
	}
	.gs-fact[data-tone='wait'] {
		color: var(--ws-status-approval);
	}
	.gs-fact[data-tone='fail'] {
		color: var(--ws-status-failed);
	}
	.gs-verified {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 6px;
		margin: 4px 0 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		user-select: text;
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
	.gs-verified-detail {
		min-width: 0;
		overflow-wrap: anywhere;
		color: var(--ws-ink-2);
	}

	/* ---- Actions: subtle ghost tokens on done rows, clean soft pills on featured cards */
	.gs-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		margin-top: 8px;
	}
	.gs-action {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 24px;
		padding: 0 8px;
		min-width: 0;
		max-width: 100%;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1;
		text-decoration: none;
		cursor: pointer;
		box-sizing: border-box;
	}
	.gs-action-muted {
		background: transparent;
		color: var(--ws-ink-3);
	}
	.gs-action.is-quiet {
		height: 22px;
		padding: 0 6px;
		border-color: transparent;
		background: transparent;
		color: var(--ws-ink-3);
		font-weight: 450;
	}
	.gs-proof-static {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 6px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		box-sizing: border-box;
	}
	.gs-proof-static.is-quiet {
		background: transparent;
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
		padding: 2px 0;
	}
	.gs-fold {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		height: 28px;
		margin: 0 0 0 -8px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: none;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.gs-fold-chev {
		display: inline-flex;
		margin-left: -2px;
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
		.gs-row--featured.can-open:hover {
			border-color: var(--ws-border-strong);
		}
		.gs-row--done.can-open:hover,
		.gs-row--todo.can-open:hover {
			background: var(--ws-hover-canvas);
		}
		.gs-row--done.can-open:hover .gs-done-title {
			color: var(--ws-ink);
		}
		.gs-row.can-open:hover .gs-affordance {
			opacity: 1;
			color: var(--ws-ink-2);
		}
		.gs-action:hover {
			border-color: var(--ws-border-strong);
			background: var(--ws-surface-subtle);
			color: var(--ws-ink);
		}
		.gs-action.is-quiet:hover,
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
		.gs-affordance,
		.gs-note-chev,
		.gs-fold-chev {
			transition: none;
		}
	}

	@container goal (max-width: 620px) {
		.gs-done-bar {
			flex-wrap: wrap;
			row-gap: 3px;
		}
		.gs-done-title-wrap {
			flex: 1 1 calc(100% - 28px);
		}
		.gs-done-title-text {
			white-space: normal;
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
		}
		.gs-done-trail {
			width: 100%;
			padding-left: 24px;
			margin-left: 0;
		}
	}

	@media (max-width: 767.98px) {
		.gs-done-bar {
			flex-wrap: wrap;
			row-gap: 4px;
		}
		.gs-done-title-wrap {
			flex: 1 1 calc(100% - 28px);
		}
		.gs-done-title-text {
			white-space: normal;
			display: -webkit-box;
			-webkit-box-orient: vertical;
			-webkit-line-clamp: 2;
			line-clamp: 2;
		}
		.gs-done-trail {
			width: 100%;
			padding-left: 24px;
			margin-left: 0;
		}
		.gs-affordance {
			opacity: 0.75;
		}
		.gs-fold {
			height: 34px;
		}
	}
</style>
