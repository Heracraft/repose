<script lang="ts" module>
	// Bounded in-memory draft cache for non-secret free-text questions so toggling
	// Goal Log <-> Overview or visiting a worker thread never wipes half-typed text.
	// Secret drafts are NEVER stored here and always cleared on unmount.
	const MAX_ANSWER_DRAFTS = 64;
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- plain module memo cache, never rendered directly
	const answerDraftCache = new Map<string, string>();

	function readAnswerDraft(id: string): string {
		return id ? (answerDraftCache.get(id) ?? '') : '';
	}

	function writeAnswerDraft(id: string, value: string): void {
		if (!id) return;
		if (!value) {
			answerDraftCache.delete(id);
			return;
		}
		if (answerDraftCache.has(id)) answerDraftCache.delete(id);
		answerDraftCache.set(id, value);
		while (answerDraftCache.size > MAX_ANSWER_DRAFTS) {
			const oldest = answerDraftCache.keys().next().value;
			if (oldest === undefined) break;
			answerDraftCache.delete(oldest);
		}
	}

	export function clearApprovalAnswerDraft(id: string): void {
		if (id) answerDraftCache.delete(id);
	}
</script>

<script lang="ts">
	import { tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { agentLink } from '$lib/agent-link';
	import { isWorkspaceFeatureEnabled } from '$lib/workspace/featureFlags';
	import {
		allowChoice,
		grantDuration,
		setGrantDuration,
		setToolAllowScope,
		toolAllowScope,
		type ToolAllowScope
	} from '$lib/workspace/approvalChoice.svelte';
	import {
		buildGrantDurationOptions,
		formatApprovalDuration,
		formatApprovalScopeInline,
		parseApprovalScopes
	} from '$lib/workspace/approvalFormat';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { PendingApproval } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import QuestionCard from './QuestionCard.svelte';

	let {
		approval,
		showShortcuts = true,
		showMachine = false,
		source
	}: {
		approval: PendingApproval;
		showShortcuts?: boolean;
		showMachine?: boolean;
		/** The thread that raised the approval, where the card sits outside that thread. */
		source?: { title: string; onopen?: () => void };
	} = $props();

	const canMaskArea =
		typeof CSS !== 'undefined' &&
		typeof CSS.supports === 'function' &&
		CSS.supports('-webkit-text-security', 'disc');

	let busy = $state<string | null>(null);
	let answerDraft = $state<string>('');
	let secretDraft = $state<string>('');
	let secretMultiline = $state<boolean>(false);
	let showSecret = $state<boolean>(false);
	let fieldFocused = $state<boolean>(false);
	let answerFieldEl = $state<HTMLTextAreaElement | undefined>(undefined);
	let secretFieldEl = $state<HTMLInputElement | undefined>(undefined);
	let secretAreaEl = $state<HTMLTextAreaElement | undefined>(undefined);

	let lastApprovalId = '';

	$effect(() => {
		const nextId = approval.id;
		if (nextId !== lastApprovalId) {
			const hadPrev = lastApprovalId !== '';
			lastApprovalId = nextId;
			if (hadPrev) {
				answerFieldEl?.blur();
				secretFieldEl?.blur();
				secretAreaEl?.blur();
			}
			if (approval.status === 'pending' && approval.kind === 'question') {
				answerDraft = readAnswerDraft(nextId);
			} else {
				clearApprovalAnswerDraft(nextId);
				answerDraft = '';
			}
			secretDraft = '';
			secretMultiline = false;
			showSecret = false;
			fieldFocused = false;
			if (answerFieldEl) {
				answerFieldEl.style.height = '';
				if (answerDraft) {
					void tick().then(() => growAnswerField());
				}
			}
		} else if (approval.status !== 'pending') {
			clearApprovalAnswerDraft(nextId);
		}
	});

	$effect(() => () => {
		secretDraft = '';
		secretMultiline = false;
		showSecret = false;
	});

	let isQuestion = $derived(approval.kind === 'question');
	let isSecret = $derived(approval.kind === 'secret');
	let canToggleSecret = $derived(!secretMultiline || canMaskArea);
	let questionOptions = $derived.by(() => {
		if (!isQuestion || !Array.isArray(approval.options)) return [];
		const seen: Record<string, boolean> = Object.create(null);
		const out: string[] = [];
		for (const raw of approval.options) {
			if (typeof raw !== 'string') continue;
			if (raw.trim().length === 0 || seen[raw]) continue;
			seen[raw] = true;
			out.push(raw);
		}
		return out;
	});
	let isChoiceQuestion = $derived(isQuestion && questionOptions.length > 0);
	let isFreeTextQuestion = $derived(isQuestion && questionOptions.length === 0);
	let safeLink = $derived(agentLink(approval.link));
	let windowName = $derived(
		approval.window && approval.window !== approval.agent ? approval.window : ''
	);

	// Hold control-plane questions open while the user focuses or types a draft.
	// Extract primitive machine/id outside the effect so fleet/governance polls
	// creating new PendingApproval objects with identical machine+id never re-fire /hold.
	let holdMachine = $derived(approval.machine);
	let holdId = $derived(approval.id);
	let shouldHold = $derived(
		approval.status === 'pending' &&
			(isFreeTextQuestion || isSecret) &&
			(fieldFocused || answerDraft.trim() !== '' || secretDraft !== '')
	);

	$effect(() => {
		if (!shouldHold) return;
		const machine = holdMachine;
		const id = holdId;
		workspaceStore.holdApprovalQuestion(machine, id);
		const timer = setInterval(() => {
			workspaceStore.holdApprovalQuestion(machine, id);
		}, 60_000);
		return () => {
			clearInterval(timer);
		};
	});

	let selectedDuration = $derived(grantDuration(approval));
	let durationOptions = $derived<SegmentedOption[]>(
		approval.kind === 'connector_grant'
			? buildGrantDurationOptions(approval.duration_s).map((d) => ({
					value: String(d.seconds),
					label: d.label,
					disabled: busy !== null
				}))
			: []
	);

	async function decide(action: 'deny' | 'allow'): Promise<void> {
		if (busy || approval.status !== 'pending') return;
		const machine = approval.machine;
		const id = approval.id;
		const scope = approval.scope;
		const choice = action === 'deny' ? { decision: 'deny' as const } : allowChoice(approval);
		busy = action;
		try {
			await workspaceStore.decideApproval(
				machine,
				id,
				choice.decision,
				'durationS' in choice ? choice.durationS : undefined,
				scope
			);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Approval request failed');
		} finally {
			busy = null;
		}
	}

	async function submitFreeTextAnswer(): Promise<void> {
		const trimmed = answerDraft.trim();
		if (!trimmed || busy || approval.status !== 'pending') return;
		const machine = approval.machine;
		const id = approval.id;
		busy = 'send';
		try {
			await workspaceStore.answerQuestion(machine, id, trimmed);
			clearApprovalAnswerDraft(id);
			if (approval?.id === id) {
				answerDraft = '';
				if (answerFieldEl) answerFieldEl.style.height = '';
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not send answer');
		} finally {
			busy = null;
		}
	}

	async function submitOptionAnswer(option: string): Promise<void> {
		if (!option || busy || approval.status !== 'pending') return;
		const machine = approval.machine;
		const id = approval.id;
		busy = `opt:${option}`;
		try {
			await workspaceStore.answerQuestion(machine, id, option);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not send answer');
		} finally {
			busy = null;
		}
	}

	async function submitSecret(): Promise<void> {
		const normalized = secretDraft.replace(/\r?\n$/, '');
		if (!normalized || busy || approval.status !== 'pending') return;
		const machine = approval.machine;
		const id = approval.id;
		const secretName = approval.connector;
		busy = 'save';
		try {
			await workspaceStore.submitSecretPrompt(machine, id, normalized);
			secretDraft = '';
			secretMultiline = false;
			showSecret = false;
			toast.success(secretName ? `Saved ${secretName}` : 'Secret saved');
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not save secret');
		} finally {
			busy = null;
		}
	}

	async function dismissCurrent(kind: 'question' | 'secret'): Promise<void> {
		if (busy || approval.status !== 'pending') return;
		const machine = approval.machine;
		const id = approval.id;
		if (kind === 'secret') {
			secretDraft = '';
			secretMultiline = false;
			showSecret = false;
		}
		busy = 'dismiss';
		try {
			await workspaceStore.dismissQuestion(machine, id, kind);
			if (kind === 'question') {
				clearApprovalAnswerDraft(id);
				if (approval?.id === id) {
					answerDraft = '';
				}
			}
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not dismiss');
		} finally {
			if (kind === 'secret') {
				secretDraft = '';
				secretMultiline = false;
				showSecret = false;
			}
			busy = null;
		}
	}

	function growAnswerField(): void {
		if (!answerFieldEl) return;
		answerFieldEl.style.height = 'auto';
		const style = getComputedStyle(answerFieldEl);
		const line = parseFloat(style.lineHeight) || 20;
		const pad = (parseFloat(style.paddingTop) || 0) + (parseFloat(style.paddingBottom) || 0);
		const edge = answerFieldEl.offsetHeight - answerFieldEl.clientHeight;
		const max = line * 4 + pad + edge;
		const next = Math.min(answerFieldEl.scrollHeight + edge, max);
		answerFieldEl.style.height = `${next}px`;
		answerFieldEl.style.overflowY = answerFieldEl.scrollHeight + edge > max ? 'auto' : 'hidden';
	}

	function onAnswerKeydown(e: KeyboardEvent): void {
		if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
			e.preventDefault();
			void submitFreeTextAnswer();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			answerFieldEl?.blur();
		}
	}

	async function onSecretPaste(e: ClipboardEvent): Promise<void> {
		if (secretMultiline) return;
		const text = e.clipboardData?.getData('text/plain') ?? '';
		if (!/\r|\n/.test(text.replace(/\r?\n$/, ''))) return;
		e.preventDefault();
		secretDraft = text;
		secretMultiline = true;
		await tick();
		secretAreaEl?.focus();
		if (secretAreaEl) {
			secretAreaEl.selectionStart = secretAreaEl.selectionEnd = secretDraft.length;
		}
	}

	function onSecretKeydown(e: KeyboardEvent): void {
		if (e.key === 'Enter' && !e.isComposing) {
			e.preventDefault();
			void submitSecret();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			secretFieldEl?.blur();
		}
	}

	function onSecretAreaKeydown(e: KeyboardEvent): void {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && !e.isComposing) {
			e.preventDefault();
			void submitSecret();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			secretAreaEl?.blur();
		}
	}

	let title = $derived.by(() => {
		if (approval.kind === 'connector_grant') {
			return approval.connector || 'Access requested';
		}
		if (approval.kind === 'secret') {
			return approval.connector ? `Secret ${approval.connector}` : 'Secret requested';
		}
		if (approval.kind === 'question') {
			return approval.agent ? `${approval.agent} asks` : 'Question';
		}
		const tn = (approval.tool_name ?? '').toLowerCase();
		if (tn === 'edit' || tn === 'write' || tn === 'multiedit' || tn === 'notebookedit') {
			return 'Edit file';
		}
		if (!tn || tn === 'bash' || tn === 'exec' || tn === 'shell' || tn === 'command') {
			return 'Run command';
		}
		return 'Use tool';
	});

	let badgeIcon = $derived<'terminal' | 'key' | 'message' | 'lock'>(
		approval.kind === 'question'
			? 'message'
			: approval.kind === 'secret'
				? 'lock'
				: approval.kind === 'tool_exec'
					? 'terminal'
					: 'key'
	);

	let scopeChip = $derived(
		approval.scope ||
			(approval.kind === 'tool_exec' ? approval.tool_pattern || approval.tool_name : '')
	);
	let scopes = $derived(parseApprovalScopes(scopeChip, approval.kind));
	let inlineSingleScope = $derived(scopes.length === 1 && scopes[0].length <= 24);

	let sessionRuleTitle = $derived(
		approval.tool_pattern
			? `${approval.tool_pattern} in this thread`
			: approval.tool_name
				? `${approval.tool_name} in this thread`
				: 'Matching commands in this thread'
	);
	let toolScopeOptions = $derived<SegmentedOption<ToolAllowScope>[]>([
		{ value: 'once', label: 'Once', disabled: busy !== null },
		{ value: 'session', label: 'Session', title: sessionRuleTitle, disabled: busy !== null }
	]);

	function normalizeCompareText(s?: string): string {
		return (s ?? '')
			.trim()
			.replace(/^(?:run|execute|allow|command)\s+/i, '')
			.replace(/^`+|`+$/g, '')
			.trim()
			.toLowerCase();
	}

	let showScopeDescription = $derived.by(() => {
		const desc = (approval.scope_description ?? '').trim();
		if (!desc) return false;
		if (approval.kind === 'tool_exec' && approval.command) {
			if (normalizeCompareText(desc) === normalizeCompareText(approval.command)) {
				return false;
			}
		}
		return true;
	});

	let showReason = $derived.by(() => {
		const r = (approval.reason ?? '').trim();
		if (!r) return false;
		if (approval.kind === 'tool_exec' && approval.command) {
			const nr = normalizeCompareText(r);
			const nc = normalizeCompareText(approval.command);
			if (nr === nc || nr === `run ${nc}` || nr === `allow ${nc}`) {
				return false;
			}
		}
		if (
			showScopeDescription &&
			normalizeCompareText(r) === normalizeCompareText(approval.scope_description)
		) {
			return false;
		}
		return true;
	});
</script>

{#if approval.kind === 'questionnaire' || (approval.kind === 'question' && approval.status !== 'pending')}
	<QuestionCard {approval} {showShortcuts} {showMachine} />
{:else if approval.status !== 'pending'}
	<div
		class="approval-settled"
		class:is-granted={approval.status === 'granted'}
		class:is-denied={approval.status === 'denied'}
	>
		<Icons name={approval.status === 'granted' ? 'check' : 'x'} size={13} />
		<span class="settled-label">
			{#if approval.status === 'granted'}
				{#if approval.kind === 'question'}
					Answered
				{:else if approval.kind === 'secret'}
					Saved
				{:else if approval.kind === 'tool_exec'}
					{approval.decision_scope === 'session' ? 'Allowed for session' : 'Allowed once'}
				{:else}
					Allowed
				{/if}
			{:else if approval.kind === 'question' || approval.kind === 'secret'}
				Dismissed
			{:else}
				Denied
			{/if}
			{#if approval.kind === 'question' && approval.status === 'granted' && approval.answer}
				<span aria-hidden="true">·</span>
				<span class="settled-name">{approval.answer}</span>
			{:else if approval.connector}
				<span class="ws-mono settled-name">{approval.connector}</span>
			{:else if approval.command}
				<span aria-hidden="true">·</span>
				<code class="ws-mono settled-cmd">{approval.command}</code>
			{:else if approval.tool_name}
				<span aria-hidden="true">·</span>
				<span class="ws-mono settled-name">{approval.tool_name}</span>
			{/if}
			{#if approval.scope && approval.kind !== 'tool_exec' && approval.kind !== 'question'}
				<span>({formatApprovalScopeInline(approval.scope, approval.kind)}{approval.status === 'granted' && approval.kind === 'connector_grant' ? ` · ${formatApprovalDuration(selectedDuration)}` : ''})</span>
			{:else if approval.status === 'granted' && approval.kind === 'connector_grant'}
				<span>({formatApprovalDuration(selectedDuration)})</span>
			{/if}
		</span>
	</div>
{:else}
	<section
		class="approval-card"
		data-approval-kind={approval.kind}
		aria-label={approval.kind === 'connector_grant' && approval.connector
			? `Access request for ${approval.connector}`
			: title}
	>
		<div class="approval-body">
			<div class="approval-head">
				<span class="approval-badge">
					<Icons name={badgeIcon} size={14} />
					<span>{title}</span>
				</span>
				{#if windowName && (isQuestion || isSecret)}
					<span class="approval-scope ws-mono">{windowName}</span>
				{/if}
				{#if inlineSingleScope}
					<span class="approval-scope ws-mono">{scopes[0]}</span>
				{/if}
				{#if showMachine && approval.machine}
					<span class="approval-machine ws-mono">{approval.machine}</span>
				{:else if approval.confirm_web_only}
					<span class="approval-note">Web confirmation required</span>
				{/if}
			</div>

			{#if approval.subagent_thread_id && approval.subagent_thread_id !== approval.thread_id}
				<button
					type="button"
					class="approval-source ws-interactive"
					onclick={() => {
						if (
							isWorkspaceFeatureEnabled('nestedThreadSplit') &&
							typeof workspaceStore.openSideThread === 'function'
						) {
							workspaceStore.openSideThread(approval.machine, approval.subagent_thread_id!);
						} else {
							void workspaceStore.selectThread(approval.machine, approval.subagent_thread_id!);
						}
					}}
					ondblclick={() =>
						void workspaceStore.selectThread(approval.machine, approval.subagent_thread_id!)}
				>
					From: {approval.subagent_title || approval.subagent_role || 'subagent'}
				</button>
			{:else if source}
				{#if source.onopen}
					<button type="button" class="approval-source ws-interactive" onclick={source.onopen}>
						From: {source.title}
					</button>
				{:else}
					<p class="approval-source">From: {source.title}</p>
				{/if}
			{/if}

			{#if scopes.length > 0 && !inlineSingleScope}
				<div class="approval-scope-list">
					{#each scopes as scopeItem (scopeItem)}
						<span class="approval-scope ws-mono">{scopeItem}</span>
					{/each}
				</div>
			{/if}

			{#if showScopeDescription && approval.scope_description}
				<p class="approval-desc">{approval.scope_description}</p>
			{/if}

			{#if approval.command}
				<pre class="approval-cmd ws-mono ws-scroll">{approval.command}</pre>
			{/if}

			{#if showReason && approval.reason}
				<p class="approval-reason" class:is-question={isQuestion || isSecret}>{approval.reason}</p>
			{/if}

			{#if safeLink}
				<!-- eslint-disable svelte/no-navigation-without-resolve -- external agent link validated by agentLink() -->
				<a
					class="approval-link"
					href={safeLink.href}
					target="_blank"
					rel="noopener noreferrer"
				>
					<span>{safeLink.text}</span>
					<Icons name="external" size={12} />
				</a>
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			{/if}
		</div>

		{#if isFreeTextQuestion}
			<div class="question-compose">
				<textarea
					class="question-input"
					rows="1"
					aria-label="Your answer"
					placeholder="Your answer"
					bind:this={answerFieldEl}
					bind:value={answerDraft}
					disabled={busy !== null}
					oninput={() => {
						writeAnswerDraft(approval.id, answerDraft);
						growAnswerField();
					}}
					onfocus={() => {
						fieldFocused = true;
					}}
					onblur={() => {
						fieldFocused = false;
					}}
					onkeydown={onAnswerKeydown}
				></textarea>
				<div class="question-compose-btns">
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						disabled={busy !== null}
						aria-busy={busy === 'dismiss'}
						onclick={() => void dismissCurrent('question')}
					>
						<span>{busy === 'dismiss' ? 'Dismissing…' : 'Dismiss'}</span>
					</button>
					<button
						type="button"
						class="hk-btn hk-btn-sm"
						disabled={busy !== null || !answerDraft.trim()}
						aria-busy={busy === 'send'}
						onclick={() => void submitFreeTextAnswer()}
					>
						<span>{busy === 'send' ? 'Sending…' : 'Send'}</span>
					</button>
				</div>
			</div>
		{:else if isChoiceQuestion}
			<div class="approval-actions approval-actions--question">
				<div class="question-options" role="group" aria-label="Answer options">
					{#each questionOptions as option, idx (`${idx}:${option}`)}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							disabled={busy !== null}
							aria-busy={busy === `opt:${option}`}
							onclick={() => void submitOptionAnswer(option)}
						>
							<span>{busy === `opt:${option}` ? 'Sending…' : option}</span>
						</button>
					{/each}
				</div>
				<div class="action-btns">
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						disabled={busy !== null}
						aria-busy={busy === 'dismiss'}
						onclick={() => void dismissCurrent('question')}
					>
						<span>{busy === 'dismiss' ? 'Dismissing…' : 'Dismiss'}</span>
					</button>
				</div>
			</div>
		{:else if isSecret}
			<div class="question-compose">
				<div class="secret-input-wrap" class:is-multiline={secretMultiline}>
					{#if secretMultiline}
						<textarea
							class="question-input secret-area ws-mono"
							class:is-masked={canMaskArea && !showSecret}
							rows="4"
							autocomplete="off"
							autocapitalize="off"
							spellcheck="false"
							data-bwignore
							data-1p-ignore
							data-lpignore="true"
							data-form-type="other"
							aria-label={approval.connector
								? `Secret value for ${approval.connector}`
								: 'Secret value'}
							aria-keyshortcuts="Control+Enter Meta+Enter"
							placeholder="Paste secret value"
							bind:this={secretAreaEl}
							bind:value={secretDraft}
							disabled={busy !== null}
							onfocus={() => {
								fieldFocused = true;
							}}
							onblur={() => {
								fieldFocused = false;
							}}
							onkeydown={onSecretAreaKeydown}
						></textarea>
					{:else}
						<input
							class="question-input secret-input ws-mono"
							type={showSecret ? 'text' : 'password'}
							autocomplete="off"
							autocapitalize="off"
							spellcheck="false"
							data-bwignore
							data-1p-ignore
							data-lpignore="true"
							data-form-type="other"
							aria-label={approval.connector
								? `Secret value for ${approval.connector}`
								: 'Secret value'}
							placeholder="Paste secret value"
							bind:this={secretFieldEl}
							bind:value={secretDraft}
							disabled={busy !== null}
							onpaste={onSecretPaste}
							onfocus={() => {
								fieldFocused = true;
							}}
							onblur={() => {
								fieldFocused = false;
							}}
							onkeydown={onSecretKeydown}
						/>
					{/if}
					{#if canToggleSecret}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm secret-toggle-btn"
							aria-pressed={showSecret}
							aria-label={showSecret ? 'Hide secret value' : 'Show secret value'}
							disabled={busy !== null}
							onclick={() => {
								showSecret = !showSecret;
							}}
						>
							{showSecret ? 'Hide' : 'Show'}
						</button>
					{/if}
				</div>
				<div class="question-compose-btns">
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						disabled={busy !== null}
						aria-busy={busy === 'dismiss'}
						onclick={() => void dismissCurrent('secret')}
					>
						<span>{busy === 'dismiss' ? 'Dismissing…' : 'Dismiss'}</span>
					</button>
					<button
						type="button"
						class="hk-btn hk-btn-sm"
						disabled={busy !== null || !secretDraft.replace(/\r?\n$/, '')}
						aria-busy={busy === 'save'}
						onclick={() => void submitSecret()}
					>
						<span>{busy === 'save' ? 'Saving…' : 'Save'}</span>
					</button>
				</div>
			</div>
		{:else}
			<div class="approval-actions">
				{#if approval.kind === 'connector_grant' && !approval.fixed_duration}
					<SegmentedControl
						class="approval-choice"
						role="radiogroup"
						size="md"
						equalWidth
						ariaLabel="Access duration"
						options={durationOptions}
						value={String(selectedDuration)}
						onchange={(v) => setGrantDuration(approval, Number(v))}
					/>
				{:else if approval.kind === 'connector_grant'}
					<span class="approval-fixed">For {formatApprovalDuration(selectedDuration)}</span>
				{:else}
					<SegmentedControl
						class="approval-choice"
						role="radiogroup"
						size="md"
						equalWidth
						ariaLabel="How long the approval lasts"
						options={toolScopeOptions}
						value={toolAllowScope(approval)}
						onchange={(v) => setToolAllowScope(approval, v)}
					/>
				{/if}

				<div class="approval-pair">
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						disabled={busy !== null}
						aria-busy={busy === 'deny'}
						onclick={() => void decide('deny')}
					>
						<span>Deny</span>
						{#if showShortcuts && shortcutPrefs.formatPrimary('deny')}
							<kbd class="ws-kbd">{shortcutPrefs.formatPrimary('deny')}</kbd>
						{/if}
					</button>
					<button
						type="button"
						class="hk-btn hk-btn-sm"
						disabled={busy !== null}
						aria-busy={busy === 'allow'}
						onclick={() => void decide('allow')}
					>
						<span>Allow</span>
						{#if showShortcuts && shortcutPrefs.formatPrimary('allow')}
							<kbd class="ws-kbd kbd-invert">{shortcutPrefs.formatPrimary('allow')}</kbd>
						{/if}
					</button>
				</div>
			</div>
		{/if}
	</section>
{/if}

<style>
	.approval-card {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding: 14px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
		min-width: 0;
	}
	.approval-body {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.approval-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px 8px;
		min-width: 0;
	}

	.approval-badge {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}
	.approval-badge :global(svg) {
		color: var(--ws-ink-2);
		flex: none;
	}

	.approval-scope-list {
		display: flex;
		flex-wrap: wrap;
		gap: 5px;
		min-width: 0;
		max-width: 100%;
	}

	.approval-scope {
		display: inline-flex;
		align-items: center;
		min-height: 22px;
		max-width: 100%;
		padding: 3px 7px;
		border: 1px solid var(--ws-approval-chip-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-chip-bg);
		color: var(--ws-approval-chip-ink);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 1.35;
		overflow-wrap: anywhere;
		word-break: break-word;
		box-sizing: border-box;
	}

	.approval-machine,
	.approval-note {
		margin-left: auto;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.approval-desc {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}

	.approval-cmd {
		margin: 0;
		padding: 10px 12px;
		max-height: 160px;
		border: 1px solid var(--ws-approval-seg-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-approval-seg-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		line-height: 18px;
		overflow: auto;
		white-space: pre-wrap;
		word-break: break-word;
	}

	.approval-reason {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		line-height: 19px;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
	}

	.approval-reason.is-question {
		font-weight: 400;
		line-height: 1.45;
		white-space: pre-wrap;
	}

	.approval-link {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		align-self: flex-start;
		color: var(--ws-accent);
		font-size: var(--ws-text-sm);
		text-decoration: none;
		overflow-wrap: anywhere;
	}

	.question-compose {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: 8px;
		padding-top: 2px;
		min-width: 0;
	}

	.question-input {
		flex: 1 1 200px;
		min-width: 0;
		min-height: 32px;
		padding: 6px 10px;
		border: 1px solid var(--ws-approval-secondary-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		line-height: 1.4;
		resize: none;
		box-sizing: border-box;
	}
	.question-input::placeholder {
		color: var(--ws-ink-muted);
	}
	.question-input:focus {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}
	.question-input:disabled {
		opacity: 0.65;
	}

	.secret-input-wrap {
		display: flex;
		flex: 1 1 200px;
		align-items: stretch;
		min-width: 0;
		gap: 8px;
	}
	.secret-input-wrap.is-multiline {
		flex-basis: 100%;
		align-items: flex-start;
	}
	.secret-input {
		flex: 1 1 0;
		height: 32px;
		padding: 0 10px;
	}
	.secret-area {
		flex: 1 1 0;
		min-width: 0;
		min-height: 84px;
		max-height: 180px;
		padding: 8px 10px;
		resize: vertical;
		overflow: auto;
	}
	.secret-area.is-masked {
		-webkit-text-security: disc;
	}
	.secret-toggle-btn {
		flex: none;
	}
	/* Beside the one-line field, Show takes the field's height. */
	.approval-card .secret-input-wrap:not(.is-multiline) .secret-toggle-btn {
		height: auto;
	}

	.question-compose-btns {
		display: inline-flex;
		align-items: center;
		justify-content: flex-end;
		gap: 8px;
		margin-left: auto;
		flex: none;
	}
	/* The one-line field's 32px height, so the row lines up. */
	.approval-card .question-compose-btns button {
		height: 32px;
		min-height: 32px;
	}

	.question-options {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		min-width: 0;
		max-width: 100%;
	}

	.approval-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding-top: 4px;
	}

	.approval-fixed {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
	}

	/* Deny and Allow share one width and the segmented control's 32px height. */
	.approval-pair {
		display: grid;
		grid-auto-flow: column;
		grid-auto-columns: minmax(72px, 1fr);
		gap: 8px;
		margin-left: auto;
	}
	.approval-card .approval-pair button {
		height: 32px;
		min-height: 32px;
	}
	.approval-card button[aria-busy='true'] {
		cursor: progress;
	}

	.approval-source {
		margin: 0;
		padding: 0;
		border: 0;
		background: none;
		align-self: flex-start;
		max-width: 100%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--hk-text-3);
		text-align: left;
	}
	button.approval-source {
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		button.approval-source:hover {
			color: var(--ws-ink);
			text-decoration: underline;
		}
		.approval-link:hover {
			text-decoration: underline;
		}
	}

	@media (pointer: coarse) {
		.question-input {
			font-size: 16px;
		}
	}

	.settled-cmd {
		max-width: 320px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
	}

	.kbd-invert {
		border: 0;
		border-radius: 4px;
		padding: 0 5px;
		background: var(--ws-approval-kbd-bg);
		color: var(--ws-approval-kbd-ink);
	}

	/* Compact inline status chip for resolved approvals */
	.approval-settled {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--hk-text-3);
		align-self: flex-start;
	}
	.approval-settled.is-granted {
		color: var(--ws-ink);
	}
	.approval-settled.is-denied {
		color: var(--hk-text-3);
	}

	.settled-label {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 4px;
		color: var(--hk-text-2);
	}
	.settled-name {
		font-weight: 500;
		color: var(--hk-text);
	}

	@media (max-width: 767.98px) {
		.approval-link {
			min-height: 44px;
			padding: 6px 0;
		}
		.question-compose {
			flex-direction: column;
			align-items: stretch;
			gap: 10px;
		}
		.question-input {
			flex: none;
			width: 100%;
			min-height: 44px;
			padding: 10px 12px;
			font-size: var(--ws-text-lg);
		}
		.secret-input-wrap {
			flex: none;
			width: 100%;
		}
		.secret-input {
			flex: 1 1 0;
			width: auto;
			min-width: 0;
			height: 44px;
			padding: 0 12px;
		}
		.secret-area {
			flex: 1 1 0;
			width: auto;
			min-width: 0;
			max-width: 100%;
			min-height: 88px;
			padding: 10px 12px;
		}
		.question-compose-btns {
			width: 100%;
			justify-content: flex-end;
			margin-left: 0;
		}
		.question-options {
			width: 100%;
			gap: 8px;
		}
		.approval-card .question-options button {
			max-width: 100%;
			white-space: normal;
			overflow-wrap: anywhere;
			height: auto;
			padding-block: 8px;
			line-height: 1.3;
			text-align: left;
		}
	}
</style>
