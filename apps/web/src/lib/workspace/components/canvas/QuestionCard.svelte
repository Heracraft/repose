<script lang="ts" module>
	interface QuestionDraftState {
		activeIndex: number;
		selectedByQ: Record<string, string[]>;
		otherOpenByQ: Record<string, boolean>;
		otherTextByQ: Record<string, string>;
	}

	const MAX_CACHED_DRAFTS = 64;
	const draftCache: Record<string, QuestionDraftState> = Object.create(null);
	const draftOrder: string[] = [];

	function readDraft(id: string): QuestionDraftState {
		const existing = draftCache[id];
		if (existing) {
			return {
				activeIndex: existing.activeIndex,
				selectedByQ: { ...existing.selectedByQ },
				otherOpenByQ: { ...existing.otherOpenByQ },
				otherTextByQ: { ...existing.otherTextByQ }
			};
		}
		return {
			activeIndex: 0,
			selectedByQ: {},
			otherOpenByQ: {},
			otherTextByQ: {}
		};
	}

	function writeDraft(id: string, state: QuestionDraftState): void {
		if (!id) return;
		const existingIdx = draftOrder.indexOf(id);
		if (existingIdx >= 0) {
			draftOrder.splice(existingIdx, 1);
		} else if (draftOrder.length >= MAX_CACHED_DRAFTS) {
			const oldest = draftOrder.shift();
			if (oldest !== undefined) delete draftCache[oldest];
		}
		draftOrder.push(id);
		draftCache[id] = {
			activeIndex: state.activeIndex,
			selectedByQ: { ...state.selectedByQ },
			otherOpenByQ: { ...state.otherOpenByQ },
			otherTextByQ: { ...state.otherTextByQ }
		};
	}

	export function clearQuestionDraft(id: string): void {
		if (!id) return;
		delete draftCache[id];
		const idx = draftOrder.indexOf(id);
		if (idx >= 0) draftOrder.splice(idx, 1);
	}
</script>

<script lang="ts">
	import { tick } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type {
		AgentKind,
		PendingApproval,
		QuestionAnswer,
		QuestionItem,
		QuestionOption
	} from '$lib/workspace/types';
	import { agentName } from '$lib/workspace/usageLimits';
	import Icons from '../shell/Icons.svelte';

	let {
		approval,
		showShortcuts = true,
		showMachine = false
	}: {
		approval: PendingApproval;
		showShortcuts?: boolean;
		showMachine?: boolean;
	} = $props();

	let activeIndex = $state<number>(0);
	let selectedByQ = $state<Record<string, string[]>>({});
	let otherOpenByQ = $state<Record<string, boolean>>({});
	let otherTextByQ = $state<Record<string, string>>({});
	let busy = $state<'submit' | 'cancel' | null>(null);
	let settledExpanded = $state<boolean>(false);
	let cardEl = $state<HTMLElement | undefined>(undefined);
	let otherInputEl = $state<HTMLInputElement | HTMLTextAreaElement | undefined>(undefined);

	let lastApprovalId = '';

	let questions = $derived<QuestionItem[]>(
		Array.isArray(approval.questions) ? approval.questions : []
	);
	let isMultiQuestion = $derived(questions.length > 1);
	let clampedIndex = $derived(
		questions.length === 0 ? 0 : Math.min(Math.max(activeIndex, 0), questions.length - 1)
	);
	let currentQuestion = $derived<QuestionItem | undefined>(questions[clampedIndex]);

	// Restore draft when approval.id changes; never wipe drafts on identical-ID SSE polls.
	$effect(() => {
		const nextId = approval.id;
		if (nextId !== lastApprovalId) {
			lastApprovalId = nextId;
			if (approval.status === 'pending') {
				const restored = readDraft(nextId);
				activeIndex = restored.activeIndex;
				selectedByQ = restored.selectedByQ;
				otherOpenByQ = restored.otherOpenByQ;
				otherTextByQ = restored.otherTextByQ;
			} else {
				clearQuestionDraft(nextId);
				activeIndex = 0;
				selectedByQ = {};
				otherOpenByQ = {};
				otherTextByQ = {};
			}
			settledExpanded = false;
			busy = null;
		} else if (approval.status !== 'pending') {
			clearQuestionDraft(nextId);
		}
	});

	function persistDraft(): void {
		if (approval.status !== 'pending') return;
		writeDraft(approval.id, {
			activeIndex,
			selectedByQ,
			otherOpenByQ,
			otherTextByQ
		});
	}

	function isQuestionAnswered(q: QuestionItem): boolean {
		const sel = selectedByQ[q.id] ?? [];
		const other = (otherTextByQ[q.id] ?? '').trim();
		const otherActive =
			(q.options?.length ?? 0) === 0 || Boolean(otherOpenByQ[q.id]);
		return sel.length > 0 || (otherActive && other.length > 0);
	}

	let answeredCount = $derived.by(() => {
		let count = 0;
		for (const q of questions) {
			if (isQuestionAnswered(q)) count++;
		}
		return count;
	});

	let missingRequiredIndex = $derived.by(() => {
		for (let i = 0; i < questions.length; i++) {
			const q = questions[i];
			if (q.required && !isQuestionAnswered(q)) return i;
		}
		return -1;
	});

	let canSubmit = $derived(
		approval.status === 'pending' &&
			questions.length > 0 &&
			answeredCount > 0 &&
			missingRequiredIndex === -1
	);

	let allAnswered = $derived(questions.length > 0 && answeredCount === questions.length);
	let currentAnswered = $derived(currentQuestion ? isQuestionAnswered(currentQuestion) : false);
	let hasNextQuestion = $derived(clampedIndex < questions.length - 1);

	type PrimaryAction =
		| {
				kind: 'next';
				targetIndex: number;
				label: string;
				arrow: 'right' | 'none';
				emphasized: boolean;
				disabled: boolean;
		  }
		| {
				kind: 'submit';
				label: string;
				emphasized: boolean;
				disabled: boolean;
		  };

	let primaryAction = $derived.by<PrimaryAction>(() => {
		if (!isMultiQuestion) {
			return {
				kind: 'submit',
				label: 'Submit answer',
				emphasized: true,
				disabled: !canSubmit
			};
		}
		if (allAnswered) {
			return {
				kind: 'submit',
				label: 'Submit answers',
				emphasized: true,
				disabled: !canSubmit
			};
		}
		if (hasNextQuestion) {
			return {
				kind: 'next',
				targetIndex: clampedIndex + 1,
				label: 'Next',
				arrow: 'right',
				emphasized: currentAnswered,
				disabled: false
			};
		}
		if (missingRequiredIndex !== -1 && missingRequiredIndex !== clampedIndex) {
			return {
				kind: 'next',
				targetIndex: missingRequiredIndex,
				label: `Answer Q${missingRequiredIndex + 1}`,
				arrow: 'none',
				emphasized: currentAnswered,
				disabled: false
			};
		}
		if (canSubmit) {
			return {
				kind: 'submit',
				label: currentAnswered
					? `Submit (${answeredCount} of ${questions.length})`
					: 'Skip & submit',
				emphasized: currentAnswered,
				disabled: false
			};
		}
		return {
			kind: 'submit',
			label: 'Submit answers',
			emphasized: true,
			disabled: true
		};
	});

	let title = $derived.by(() => {
		if (approval.agent) return `${agentName(approval.agent as AgentKind)} asks`;
		return questions.length > 1 ? 'Questions' : 'Question';
	});

	function optionSelected(q: QuestionItem, opt: QuestionOption): boolean {
		const sel = selectedByQ[q.id] ?? [];
		return sel.includes(opt.value);
	}

	function selectOption(q: QuestionItem, opt: QuestionOption): void {
		if (busy || approval.status !== 'pending') return;
		const prev = selectedByQ[q.id] ?? [];
		if (q.multi_select) {
			const exists = prev.includes(opt.value);
			const next = exists ? prev.filter((v) => v !== opt.value) : [...prev, opt.value];
			selectedByQ = { ...selectedByQ, [q.id]: next };
		} else {
			selectedByQ = { ...selectedByQ, [q.id]: [opt.value] };
			// Selecting a predefined option in single-select closes "Other".
			if (otherOpenByQ[q.id]) {
				otherOpenByQ = { ...otherOpenByQ, [q.id]: false };
			}
		}
		persistDraft();
	}

	async function toggleOther(q: QuestionItem): Promise<void> {
		if (busy || approval.status !== 'pending') return;
		const isOpen = Boolean(otherOpenByQ[q.id]);
		if (q.multi_select) {
			const nextOpen = !isOpen;
			otherOpenByQ = { ...otherOpenByQ, [q.id]: nextOpen };
			persistDraft();
			if (nextOpen) {
				await tick();
				otherInputEl?.focus();
			}
		} else {
			// Single-select: switching to Other clears predefined selection and focuses input.
			selectedByQ = { ...selectedByQ, [q.id]: [] };
			otherOpenByQ = { ...otherOpenByQ, [q.id]: true };
			persistDraft();
			await tick();
			otherInputEl?.focus();
		}
	}

	function updateOtherText(q: QuestionItem, value: string): void {
		otherTextByQ = { ...otherTextByQ, [q.id]: value };
		if (!q.multi_select && value.trim().length > 0 && (selectedByQ[q.id]?.length ?? 0) > 0) {
			selectedByQ = { ...selectedByQ, [q.id]: [] };
		}
		if ((q.options?.length ?? 0) > 0 && value.length > 0 && !otherOpenByQ[q.id]) {
			otherOpenByQ = { ...otherOpenByQ, [q.id]: true };
		}
		persistDraft();
	}

	function goToQuestion(idx: number): void {
		if (idx < 0 || idx >= questions.length) return;
		const wasInsideCard =
			typeof document !== 'undefined' &&
			document.activeElement instanceof Node &&
			cardEl !== undefined &&
			cardEl.contains(document.activeElement);
		activeIndex = idx;
		persistDraft();
		if (wasInsideCard) {
			const targetQ = questions[idx];
			void tick().then(() => {
				if ((targetQ?.options?.length ?? 0) === 0 && otherInputEl) {
					otherInputEl.focus();
					return;
				}
				if (
					typeof document !== 'undefined' &&
					cardEl &&
					!(document.activeElement instanceof Node && cardEl.contains(document.activeElement))
				) {
					cardEl.focus({ preventScroll: true });
				}
			});
		}
	}

	function buildAnswerPayload(): Record<string, QuestionAnswer> {
		const out: Record<string, QuestionAnswer> = {};
		for (const q of questions) {
			const sel = (selectedByQ[q.id] ?? []).filter((v) => v.trim().length > 0);
			const isFreeText = (q.options?.length ?? 0) === 0;
			const otherActive = isFreeText || Boolean(otherOpenByQ[q.id]);
			const other = otherActive ? (otherTextByQ[q.id] ?? '').trim() : '';
			if (sel.length === 0 && !other) continue;
			const entry: QuestionAnswer = {};
			if (sel.length > 0) entry.selected = sel;
			if (other) entry.other_text = other;
			out[q.id] = entry;
		}
		return out;
	}

	async function submit(): Promise<void> {
		if (busy || approval.status !== 'pending') return;
		if (missingRequiredIndex !== -1) {
			goToQuestion(missingRequiredIndex);
			toast.error('Answer all required questions before submitting.');
			return;
		}
		const payload = buildAnswerPayload();
		if (Object.keys(payload).length === 0) {
			toast.error('Select an answer before submitting.');
			return;
		}
		const machine = approval.machine;
		const id = approval.id;
		busy = 'submit';
		try {
			await workspaceStore.submitQuestionnaire(machine, id, payload);
			clearQuestionDraft(id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not submit answers');
		} finally {
			busy = null;
		}
	}

	async function cancel(): Promise<void> {
		if (busy || approval.status !== 'pending') return;
		const machine = approval.machine;
		const id = approval.id;
		busy = 'cancel';
		try {
			await workspaceStore.cancelQuestionnaire(machine, id);
			clearQuestionDraft(id);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : 'Could not dismiss question');
		} finally {
			busy = null;
		}
	}

	function runPrimaryAction(fromKeyboard = false): void {
		if (busy || approval.status !== 'pending') return;
		const action = primaryAction;
		if (action.disabled) return;
		if (action.kind === 'next') {
			if (fromKeyboard && !currentAnswered) return;
			goToQuestion(action.targetIndex);
			return;
		}
		if (fromKeyboard && isMultiQuestion && !allAnswered && !currentAnswered) return;
		void submit();
	}

	function isTextInputTarget(target: EventTarget | null): boolean {
		if (!(target instanceof HTMLElement)) return false;
		const tag = target.tagName;
		return (
			tag === 'INPUT' ||
			tag === 'TEXTAREA' ||
			tag === 'SELECT' ||
			target.isContentEditable
		);
	}

	function handleKeyboardEvent(e: KeyboardEvent, fromWindow: boolean): void {
		if (approval.status !== 'pending' || busy !== null) return;
		const q = currentQuestion;
		if (!q) return;

		const target = e.target;
		const insideCard =
			target instanceof Node && cardEl !== undefined && cardEl.contains(target);
		if (fromWindow) {
			// Global shortcut path: only act when showShortcuts is enabled,
			// the event was NOT already handled inside the card, and focus is
			// not inside any text input or terminal.
			if (!showShortcuts || insideCard) return;
			if (isTextInputTarget(target)) return;
			if (target instanceof HTMLElement && target.closest('.xterm, [data-terminal="true"]')) {
				return;
			}
		}

		// Ignore modifier combos except Cmd/Ctrl+Enter.
		if (e.altKey) return;
		const mod = e.metaKey || e.ctrlKey;
		if (mod) {
			if (e.key === 'Enter' && insideCard) {
				e.preventDefault();
				e.stopPropagation();
				runPrimaryAction(true);
			}
			return;
		}

		const inText = isTextInputTarget(target);

		if (e.key === 'Escape') {
			if (inText && target instanceof HTMLElement) {
				e.preventDefault();
				e.stopPropagation();
				target.blur();
				return;
			}
			if (insideCard) {
				e.preventDefault();
				e.stopPropagation();
				void cancel();
			}
			return;
		}

		if (inText) {
			// Single-line Other input: Enter advances or submits.
			if (e.key === 'Enter' && target instanceof HTMLInputElement) {
				e.preventDefault();
				e.stopPropagation();
				runPrimaryAction(true);
			}
			return;
		}

		if (e.key === 'ArrowLeft' && isMultiQuestion) {
			e.preventDefault();
			e.stopPropagation();
			goToQuestion(Math.max(0, clampedIndex - 1));
			return;
		}
		if (e.key === 'ArrowRight' && isMultiQuestion) {
			e.preventDefault();
			e.stopPropagation();
			goToQuestion(Math.min(questions.length - 1, clampedIndex + 1));
			return;
		}
		if (e.key === 'Enter' && insideCard) {
			// Enter on the option already chosen confirms it: the next question, or the
			// answer when the card is complete. On any other button Enter is that button's click.
			if (target instanceof HTMLButtonElement) {
				const chosen =
					target.classList.contains('q-opt') && target.getAttribute('aria-checked') === 'true';
				if (!chosen) return;
			}
			e.preventDefault();
			e.stopPropagation();
			runPrimaryAction(true);
			return;
		}

		if (/^[1-9]$/.test(e.key)) {
			const idx = Number(e.key) - 1;
			const opts = q.options ?? [];
			if (idx < opts.length) {
				e.preventDefault();
				e.stopPropagation();
				selectOption(q, opts[idx]);
				// Focus goes with the choice, so Enter confirms what the digit picked
				// and not the option focus happened to rest on.
				cardEl?.querySelectorAll<HTMLButtonElement>('.q-options .q-opt')[idx]?.focus();
				return;
			}
			if (idx === opts.length && q.allow_other && opts.length > 0) {
				e.preventDefault();
				e.stopPropagation();
				void toggleOther(q);
			}
		}
	}

	$effect(() => {
		if (!showShortcuts || approval.status !== 'pending' || typeof window === 'undefined') return;
		const onKeyDown = (e: KeyboardEvent) => handleKeyboardEvent(e, true);
		window.addEventListener('keydown', onKeyDown);
		return () => window.removeEventListener('keydown', onKeyDown);
	});

	function formatSettledAnswer(q: QuestionItem, ans?: QuestionAnswer): string {
		if (!ans) return '';
		const byVal: Record<string, string> = Object.create(null);
		for (const o of q.options ?? []) {
			byVal[o.value] = o.label || o.value;
		}
		const parts: string[] = [];
		for (const v of ans.selected ?? []) {
			const label = byVal[v] ?? v;
			if (label) parts.push(label);
		}
		if (ans.other_text && ans.other_text.trim()) {
			parts.push(ans.other_text.trim());
		}
		return parts.join(', ');
	}

	interface SettledQuestionRow {
		id: string;
		shortHeader: string;
		header: string;
		question: string;
		value: string;
	}

	interface SettledPreviewSegment {
		prefix: string;
		value: string;
		suffix?: string;
	}

	const SEP_DOT = ' · ';

	let settledBodyId = $derived(`q-settled-body-${approval.id}`);

	let settledRows = $derived.by<SettledQuestionRow[]>(() => {
		const answers = approval.answers ?? {};
		const rows: SettledQuestionRow[] = [];
		for (let i = 0; i < questions.length; i++) {
			const q = questions[i];
			const val = formatSettledAnswer(q, answers[q.id]);
			if (!val) continue;
			const header = (q.header ?? '').trim();
			const question = (q.question ?? '').trim();
			const shortHeader =
				header.length > 0 && header.length <= 28 && header !== question ? header : '';
			rows.push({
				id: q.id,
				shortHeader,
				header,
				question: question || header || `Question ${i + 1}`,
				value: val
			});
		}
		if (rows.length === 0 && approval.status === 'granted') {
			const fallbackVal = (approval.answer ?? '').trim();
			if (fallbackVal) {
				if (questions.length === 1) {
					const q = questions[0];
					const header = (q.header ?? '').trim();
					const question = (q.question ?? '').trim();
					const shortHeader =
						header.length > 0 && header.length <= 28 && header !== question ? header : '';
					rows.push({
						id: q.id || 'q-0',
						shortHeader,
						header,
						question: question || header,
						value: fallbackVal
					});
				} else {
					const promptText = (approval.reason ?? '').trim();
					if (promptText && promptText !== fallbackVal) {
						rows.push({
							id: approval.id || 'q-0',
							shortHeader: '',
							header: '',
							question: promptText,
							value: fallbackVal
						});
					}
				}
			}
		}
		return rows;
	});

	let canExpandSettled = $derived(
		approval.status === 'granted' &&
			settledRows.length > 0 &&
			settledRows.some((r) => r.question.length > 0 && r.question !== r.value)
	);

	let settledPreviewSegments = $derived.by<SettledPreviewSegment[]>(() => {
		if (settledRows.length === 1) {
			const only = settledRows[0];
			return [
				{
					prefix: isMultiQuestion && only.shortHeader ? only.shortHeader : '',
					value: only.value
				}
			];
		}
		if (settledRows.length > 1) {
			const hasAnyShortHeader = settledRows.some((r) => r.shortHeader.length > 0);
			if (hasAnyShortHeader) {
				return settledRows.map((r) => ({
					prefix: r.shortHeader,
					value: r.value
				}));
			}
			const uniqueValues = Array.from(new Set(settledRows.map((r) => r.value)));
			if (uniqueValues.length === 1) {
				return [
					{
						prefix: '',
						value: uniqueValues[0],
						suffix: `${settledRows.length} questions`
					}
				];
			}
			return settledRows.map((r) => ({ prefix: '', value: r.value }));
		}
		const raw = (approval.answer ?? '').trim();
		return raw ? [{ prefix: '', value: raw }] : [];
	});
</script>

{#if approval.status !== 'pending'}
	<div
		class="q-settled-wrap"
		class:is-granted={approval.status === 'granted'}
		class:is-denied={approval.status === 'denied'}
		class:is-open={settledExpanded && canExpandSettled}
		data-approval-kind={approval.kind}
	>
		{#if approval.status === 'denied'}
			<div class="q-settled-dismissed">
				<span class="q-settled-dismissed-icon" aria-hidden="true">
					<Icons name="x" size={12} />
				</span>
				<span>Dismissed</span>
			</div>
		{:else if canExpandSettled}
			<button
				type="button"
				class="q-settled-toggle ws-interactive"
				aria-expanded={settledExpanded}
				aria-controls={settledExpanded ? settledBodyId : undefined}
				onclick={() => (settledExpanded = !settledExpanded)}
			>
				<span class="q-settled-icon" aria-hidden="true">
					<Icons name="check" size={13} strokeWidth={1.75} />
				</span>
				<span class="q-settled-title">Answered</span>
				{#if settledExpanded}
					{#if settledRows.length > 1}
						<span class="q-settled-sep" aria-hidden="true">·</span>
						<span class="q-settled-count ws-tabular">{settledRows.length} questions</span>
					{/if}
				{:else if settledPreviewSegments.length > 0}
					<span class="q-settled-sep" aria-hidden="true">·</span>
					<span class="q-settled-preview">
						{#each settledPreviewSegments as seg, idx (idx)}{#if idx > 0}<span class="q-settled-dot">{SEP_DOT}</span>{/if}{#if seg.prefix}<span class="q-settled-k">{`${seg.prefix}: `}</span>{/if}<span class="q-settled-v">{seg.value}</span>{#if seg.suffix}<span class="q-settled-dot">{SEP_DOT}</span><span class="q-settled-k">{seg.suffix}</span>{/if}{/each}
					</span>
				{/if}
				<span class="q-settled-chev" aria-hidden="true">
					<Icons name={settledExpanded ? 'chevron-down' : 'chevron-right'} size={12} />
				</span>
			</button>
			{#if settledExpanded}
				<dl class="q-settled-list" id={settledBodyId}>
					{#each settledRows as row (row.id)}
						<div class="q-settled-row">
							<dt class="q-settled-dt">
								{#if row.shortHeader}
									<span class="q-settled-topic">{row.shortHeader}</span><span
										class="q-settled-topic-sep"
										aria-hidden="true">·</span
									>
								{/if}
								<span>{row.question}</span>
							</dt>
							<dd class="q-settled-dd">{row.value}</dd>
						</div>
					{/each}
				</dl>
			{/if}
		{:else}
			<div class="q-settled-inline">
				<span class="q-settled-icon" aria-hidden="true">
					<Icons name="check" size={13} strokeWidth={1.75} />
				</span>
				<span class="q-settled-title">Answered</span>
				{#if settledPreviewSegments.length > 0}
					<span class="q-settled-sep" aria-hidden="true">·</span>
					<span class="q-settled-value">{settledPreviewSegments[0].value}</span>
				{/if}
			</div>
		{/if}
	</div>
{:else if currentQuestion}
	{@const q = currentQuestion}
	{@const opts = q.options ?? []}
	{@const isFreeTextOnly = opts.length === 0}
	{@const otherOpen = Boolean(otherOpenByQ[q.id])}
	{@const otherText = otherTextByQ[q.id] ?? ''}
	<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
	<section
		bind:this={cardEl}
		class="q-card"
		tabindex="-1"
		data-approval-kind="questionnaire"
		aria-label={title}
		onkeydown={(e) => handleKeyboardEvent(e, false)}
	>
		<div class="q-head">
			<span class="q-badge">
				<Icons name="message" size={14} />
				<span>{title}</span>
			</span>
			<div class="q-head-meta">
				{#if isMultiQuestion}
					<span class="q-counter ws-tabular">
						Question {clampedIndex + 1} of {questions.length}
					</span>
				{/if}
				{#if showMachine && approval.machine}
					<span class="q-machine ws-mono">{approval.machine}</span>
				{/if}
			</div>
		</div>

		{#if isMultiQuestion}
			<div class="q-tabs" role="tablist" aria-label="Questions">
				{#each questions as item, idx (item.id)}
					{@const answered = isQuestionAnswered(item)}
					{@const active = idx === clampedIndex}
					<button
						type="button"
						role="tab"
						class="q-tab ws-interactive"
						class:is-active={active}
						class:is-answered={answered}
						aria-selected={active}
						onclick={() => goToQuestion(idx)}
					>
						{#if answered}
							<span class="q-tab-badge is-answered" class:is-active={active} aria-hidden="true">
								<Icons name="check" size={10} strokeWidth={2.2} />
							</span>
						{:else if item.header}
							<span
								class="q-tab-badge ws-tabular"
								class:is-active={active}
								aria-hidden="true"
							>
								{idx + 1}
							</span>
						{:else}
							<span class="q-tab-pip" class:is-active={active} aria-hidden="true"></span>
						{/if}
						<span class="q-tab-label">{item.header || `Question ${idx + 1}`}</span>
						{#if answered}
							<span class="q-sr-only"> (answered)</span>
						{/if}
					</button>
				{/each}
			</div>
		{/if}

		<div class="q-body">
			<div class="q-prompt-row">
				<p class="q-prompt">{q.question}</p>
				{#if q.multi_select}
					<span class="q-mode-hint">Select one or more</span>
				{/if}
			</div>

			{#if isFreeTextOnly}
				<textarea
					bind:this={otherInputEl}
					class="q-textarea"
					rows={2}
					placeholder="Write an answer…"
					aria-label={q.question}
					value={otherText}
					disabled={busy !== null}
					oninput={(e) => updateOtherText(q, e.currentTarget.value)}
				></textarea>
			{:else}
				<div
					class="q-options"
					role={q.multi_select ? 'group' : 'radiogroup'}
					aria-label={q.question}
				>
					{#each opts as opt, optIdx (opt.value)}
						{@const picked = optionSelected(q, opt)}
						<button
							type="button"
							role={q.multi_select ? 'checkbox' : 'radio'}
							aria-checked={picked}
							class="q-opt ws-interactive"
							class:is-selected={picked}
							disabled={busy !== null}
							onclick={() => selectOption(q, opt)}
						>
							<span
								class="q-indicator"
								class:is-checkbox={Boolean(q.multi_select)}
								class:is-checked={picked}
								aria-hidden="true"
							>
								{#if picked}
									{#if q.multi_select}
										<Icons name="check" size={11} />
									{:else}
										<span class="q-radio-dot"></span>
									{/if}
								{/if}
							</span>
							<span class="q-opt-copy">
								<span class="q-opt-top">
									<span class="q-opt-label">{opt.label}</span>
									{#if opt.recommended}
										<span class="q-rec-badge">Recommended</span>
									{/if}
								</span>
								{#if opt.description}
									<span class="q-opt-desc">{opt.description}</span>
								{/if}
							</span>
							{#if optIdx < 9}
								<kbd class="ws-kbd q-opt-kbd">{optIdx + 1}</kbd>
							{/if}
						</button>
					{/each}

					{#if q.allow_other}
						<div class="q-other-wrap" class:is-selected={otherOpen}>
							<button
								type="button"
								role={q.multi_select ? 'checkbox' : 'radio'}
								aria-checked={otherOpen}
								class="q-opt q-opt--other ws-interactive"
								class:is-selected={otherOpen}
								disabled={busy !== null}
								onclick={() => void toggleOther(q)}
							>
								<span
									class="q-indicator"
									class:is-checkbox={Boolean(q.multi_select)}
									class:is-checked={otherOpen}
									aria-hidden="true"
								>
									{#if otherOpen}
										{#if q.multi_select}
											<Icons name="check" size={11} />
										{:else}
											<span class="q-radio-dot"></span>
										{/if}
									{/if}
								</span>
								<span class="q-opt-copy">
									<span class="q-opt-top">
										<span class="q-opt-label">Other…</span>
									</span>
								</span>
								{#if opts.length < 9}
									<kbd class="ws-kbd q-opt-kbd">{opts.length + 1}</kbd>
								{/if}
							</button>
							{#if otherOpen}
								<div class="q-other-input-row">
									<input
										bind:this={otherInputEl}
										type="text"
										class="q-other-input"
										placeholder="Type your answer…"
										aria-label="Other answer"
										value={otherText}
										disabled={busy !== null}
										oninput={(e) => updateOtherText(q, e.currentTarget.value)}
									/>
								</div>
							{/if}
						</div>
					{/if}
				</div>
			{/if}
		</div>

		<div class="q-footer">
			<button
				type="button"
				class="q-btn q-btn--secondary ws-interactive"
				disabled={busy !== null}
				aria-busy={busy === 'cancel'}
				onclick={() => void cancel()}
			>
				{busy === 'cancel' ? 'Dismissing…' : 'Dismiss'}
			</button>

			<div class="q-footer-right">
				{#if isMultiQuestion && clampedIndex > 0}
					<button
						type="button"
						class="q-btn q-btn--secondary ws-interactive"
						disabled={busy !== null}
						onclick={() => goToQuestion(clampedIndex - 1)}
					>
						<Icons name="arrow-left" size={13} />
						<span>Back</span>
					</button>
				{/if}

				<button
					type="button"
					class="q-btn ws-interactive"
					class:q-btn--primary={primaryAction.emphasized}
					class:q-btn--secondary={!primaryAction.emphasized}
					disabled={busy !== null || primaryAction.disabled}
					aria-busy={busy === 'submit'}
					onclick={() => runPrimaryAction(false)}
				>
					{#if busy === 'submit'}
						<span>Submitting…</span>
					{:else}
						<span>{primaryAction.label}</span>
						{#if primaryAction.kind === 'next' && primaryAction.arrow === 'right'}
							<Icons name="arrow-right" size={13} />
						{/if}
					{/if}
				</button>
			</div>
		</div>
	</section>
{/if}

<style>
	.q-card {
		display: flex;
		flex-direction: column;
		gap: 12px;
		padding: 14px 16px;
		border: 1px solid var(--ws-approval-border);
		border-radius: var(--ws-radius-md);
		background: var(--ws-approval-bg);
		box-shadow: var(--ws-elevated-shadow);
		width: 100%;
		min-width: 0;
		max-width: 100%;
		box-sizing: border-box;
		container-type: inline-size;
		container-name: qcard;
	}

	.q-card:focus:not(:focus-visible) {
		outline: none;
	}

	.q-head {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-width: 0;
	}

	.q-badge {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
	}
	.q-badge :global(svg) {
		color: var(--ws-ink-2);
		flex: none;
	}

	.q-head-meta {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		margin-left: auto;
	}

	.q-counter {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.q-machine {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.q-tabs {
		display: inline-flex;
		align-items: center;
		align-self: flex-start;
		gap: 2px;
		padding: 3px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-seg-track-bg);
		box-shadow: inset 0 0 0 1px var(--ws-approval-seg-border);
		overflow-x: auto;
		scrollbar-width: none;
		min-width: 0;
		max-width: 100%;
		box-sizing: border-box;
	}
	.q-tabs::-webkit-scrollbar {
		display: none;
	}

	.q-tab {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 28px;
		padding: 0 10px 0 8px;
		border: 0;
		border-radius: calc(var(--ws-radius-sm) - 2px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			box-shadow var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, ease);
	}
	.q-tab:active:not(:disabled) {
		transform: scale(0.98);
	}
	.q-tab.is-active {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		font-weight: 600;
		box-shadow: var(--ws-seg-shadow);
	}
	.q-tab.is-answered:not(.is-active) {
		color: var(--ws-ink);
	}

	.q-tab-badge {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		border-radius: 999px;
		border: 1px solid var(--ws-border-strong);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: 10px;
		font-weight: 600;
		line-height: 1;
		flex: none;
		box-sizing: border-box;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease);
	}
	.q-tab-badge.is-active {
		border-color: var(--ws-invert-bg);
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.q-tab-badge.is-answered:not(.is-active) {
		border-color: var(--ws-border-hover);
		background: var(--ws-approval-chip-bg);
		color: var(--ws-ink);
	}

	.q-tab-pip {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--ws-ink-3);
		flex: none;
		transition: background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease);
	}
	.q-tab-pip.is-active {
		background: var(--ws-ink);
	}

	.q-tab-label {
		max-width: 140px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.q-sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		padding: 0;
		margin: -1px;
		overflow: hidden;
		clip: rect(0, 0, 0, 0);
		white-space: nowrap;
		border: 0;
	}

	.q-body {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.q-prompt-row {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		justify-content: space-between;
		gap: 4px 10px;
		min-width: 0;
	}

	.q-prompt {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		line-height: 1.45;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
		white-space: pre-wrap;
	}

	.q-mode-hint {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.q-options {
		display: flex;
		flex-direction: column;
		gap: 5px;
		min-width: 0;
	}

	/* A wide card (a goal's page) uses at most 2 generous columns so multi-word options stay legible. */
	@container qcard (min-width: 760px) {
		.q-options {
			display: grid;
			grid-template-columns: repeat(2, minmax(0, 1fr));
			gap: 8px;
		}
	}

	.q-opt {
		display: flex;
		align-items: flex-start;
		gap: 10px;
		width: 100%;
		min-width: 0;
		padding: 10px 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-field);
		color: var(--ws-ink);
		font: inherit;
		text-align: left;
		cursor: pointer;
		box-sizing: border-box;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, ease);
	}
	.q-opt:active:not(:disabled) {
		transform: scale(0.994);
	}
	.q-opt:disabled {
		opacity: 0.55;
		cursor: not-allowed;
	}
	.q-opt.is-selected {
		border-color: var(--ws-border-hover);
		background: var(--hk-field-on);
	}

	.q-indicator {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 15px;
		height: 15px;
		margin-top: 2px;
		border-radius: 999px;
		border: 1.5px solid var(--ws-ink-3);
		background: transparent;
		color: var(--ws-invert-ink);
		flex: none;
		box-sizing: border-box;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease);
	}
	.q-indicator.is-checkbox {
		border-radius: 4px;
	}
	.q-indicator.is-checked {
		border-color: var(--ws-invert-bg);
		background: var(--ws-invert-bg);
	}
	.q-radio-dot {
		width: 5px;
		height: 5px;
		border-radius: 999px;
		background: var(--ws-invert-ink);
	}

	.q-opt-copy {
		display: flex;
		flex-direction: column;
		gap: 2px;
		flex: 1 1 auto;
		min-width: 0;
	}

	.q-opt-top {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.q-opt-label {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		line-height: 1.4;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
	}

	.q-rec-badge {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border: 1px solid var(--ws-approval-chip-border);
		border-radius: 999px;
		background: var(--ws-approval-chip-bg);
		color: var(--ws-ink-2);
		font-size: 11px;
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
	}
	.q-opt.is-selected .q-rec-badge {
		border-color: var(--ws-border-strong);
		background: var(--ws-control-bg);
	}

	.q-opt-desc {
		font-size: var(--ws-text-xs);
		line-height: 1.4;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}

	.q-opt-kbd {
		flex: none;
		margin-top: 1px;
		margin-left: auto;
	}

	.q-other-wrap {
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-field);
		overflow: hidden;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease);
	}
	.q-other-wrap.is-selected {
		border-color: var(--ws-border-hover);
		background: var(--hk-field-on);
	}
	.q-opt--other {
		border: 0;
		border-radius: 0;
		background: transparent;
	}
	.q-opt--other:active:not(:disabled) {
		transform: none;
	}
	.q-opt--other.is-selected {
		border: 0;
		background: transparent;
	}

	.q-other-input-row {
		padding: 0 11px 10px 36px;
		box-sizing: border-box;
	}

	.q-other-input,
	.q-textarea {
		width: 100%;
		min-width: 0;
		padding: 7px 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 1.4;
		box-sizing: border-box;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			box-shadow var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease);
	}
	.q-textarea {
		min-height: 68px;
		resize: vertical;
	}
	.q-other-input::placeholder,
	.q-textarea::placeholder {
		color: var(--ws-ink-3);
	}
	.q-other-input:focus,
	.q-textarea:focus {
		outline: none;
		border-color: var(--ws-border-hover);
		box-shadow: 0 0 0 1px var(--ws-border-strong);
	}

	.q-footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding-top: 2px;
	}

	.q-footer-right {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		margin-left: auto;
	}

	.q-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 6px;
		height: var(--ws-btn-sm-h, 28px);
		padding: 0 12px;
		border-radius: var(--ws-radius-btn-sm, 6px);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		transition:
			border-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, ease),
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, ease);
	}
	.q-btn:active:not(:disabled) {
		transform: scale(0.97);
	}
	.q-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}
	.q-btn--secondary {
		border: 1px solid var(--ws-approval-secondary-border);
		background: var(--ws-control-bg);
		color: var(--ws-approval-secondary-ink);
	}
	.q-btn--primary {
		border: 1px solid var(--ws-approval-primary-border);
		background: var(--ws-approval-primary-bg);
		color: var(--ws-approval-primary-ink);
		box-shadow: var(--ws-approval-primary-shadow);
	}
	.q-btn--primary:disabled {
		opacity: 1;
		border-color: var(--ws-border-soft);
		background: var(--hk-field);
		color: var(--ws-ink-3);
		box-shadow: none;
	}

	@media (hover: hover) and (pointer: fine) {
		.q-tab:hover:not(.is-active) {
			color: var(--ws-ink);
		}
		.q-opt:hover:not(:disabled):not(.is-selected) {
			border-color: var(--ws-border-strong);
			background: var(--hk-field-on);
		}
		.q-other-wrap:hover:not(.is-selected) {
			border-color: var(--ws-border-strong);
			background: var(--hk-field-on);
		}
		.q-btn--secondary:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
			background: var(--ws-control-hover-bg);
			color: var(--ws-ink);
		}
		.q-btn--primary:hover:not(:disabled) {
			background: var(--ws-approval-primary-bg-hover);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.q-tab,
		.q-tab-badge,
		.q-tab-pip,
		.q-opt,
		.q-indicator,
		.q-other-wrap,
		.q-other-input,
		.q-textarea,
		.q-btn {
			transition: none;
		}
		.q-tab:active,
		.q-opt:active,
		.q-btn:active {
			transform: none;
		}
	}

	/* Settled collapsed summary & expandable Q&A card */
	.q-settled-wrap {
		display: flex;
		flex-direction: column;
		align-self: flex-start;
		width: fit-content;
		max-width: 100%;
		min-width: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
		box-sizing: border-box;
	}
	.q-settled-wrap.is-open {
		width: 100%;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		overflow: hidden;
	}

	.q-settled-dismissed {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 26px;
		color: var(--ws-ink-3);
	}
	.q-settled-dismissed-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-muted);
		flex: none;
	}

	.q-settled-inline,
	.q-settled-toggle {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-height: 30px;
		min-width: 0;
		max-width: 100%;
		padding: 5px 10px 5px 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-step-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		text-align: left;
		cursor: default;
		box-sizing: border-box;
	}
	.q-settled-toggle {
		cursor: pointer;
	}
	.q-settled-toggle:active {
		transform: scale(0.992);
	}
	.q-settled-toggle:focus-visible {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}
	.q-settled-wrap.is-open > .q-settled-toggle {
		display: flex;
		width: 100%;
		padding: 6px 12px 6px 11px;
		border: 0;
		border-bottom: 1px solid var(--ws-border-soft);
		border-radius: 0;
		background: var(--ws-card-head-bg);
	}
	.q-settled-wrap.is-open > .q-settled-toggle:active {
		transform: none;
	}
	.q-settled-wrap.is-open > .q-settled-toggle:focus-visible {
		box-shadow: inset 0 0 0 2px var(--ws-accent);
	}

	.q-settled-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-2);
		flex: none;
	}
	.q-settled-title {
		font-weight: 500;
		color: var(--ws-ink-2);
		white-space: nowrap;
		flex: none;
	}
	.q-settled-sep {
		color: var(--ws-ink-3);
		flex: none;
	}
	.q-settled-count {
		color: var(--ws-ink-3);
		white-space: nowrap;
		flex: none;
	}
	.q-settled-value,
	.q-settled-preview {
		display: block;
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
	}
	.q-settled-value {
		font-weight: 500;
	}
	.q-settled-k {
		font-weight: 400;
		color: var(--ws-ink-2);
	}
	.q-settled-v {
		font-weight: 500;
		color: var(--ws-ink);
	}
	.q-settled-dot {
		color: var(--ws-ink-3);
	}
	.q-settled-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		flex: none;
		margin-left: 2px;
	}
	.q-settled-wrap.is-open > .q-settled-toggle .q-settled-chev {
		margin-left: auto;
	}

	.q-settled-list {
		margin: 0;
		padding: 0;
		display: flex;
		flex-direction: column;
		min-width: 0;
	}
	.q-settled-row {
		display: flex;
		flex-direction: column;
		gap: 3px;
		padding: 10px 12px;
		min-width: 0;
	}
	.q-settled-row + .q-settled-row {
		border-top: 1px solid var(--ws-border-soft);
	}
	.q-settled-dt {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 400;
		line-height: 1.45;
		color: var(--ws-ink-2);
		overflow-wrap: anywhere;
	}
	.q-settled-topic {
		font-weight: 500;
		color: var(--ws-ink-2);
	}
	.q-settled-topic-sep {
		margin: 0 5px;
		color: var(--ws-ink-3);
	}
	.q-settled-dd {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		line-height: 1.45;
		color: var(--ws-ink);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	@media (hover: hover) and (pointer: fine) {
		.q-settled-wrap:not(.is-open) > .q-settled-toggle:hover {
			background: var(--ws-step-bg-strong);
			border-color: var(--ws-border-strong);
		}
		.q-settled-wrap.is-open > .q-settled-toggle:hover {
			background: var(--ws-card-head-hover-bg);
		}
		.q-settled-toggle:hover .q-settled-chev,
		.q-settled-toggle:hover .q-settled-title,
		.q-settled-toggle:hover .q-settled-icon {
			color: var(--ws-ink);
		}
	}

	@media (pointer: coarse) {
		.q-other-input,
		.q-textarea {
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.q-card {
			padding: 12px;
			gap: 10px;
		}
		.q-tabs {
			width: 100%;
		}
		.q-tab {
			flex: 1 1 0;
			justify-content: center;
			min-height: 44px;
			padding: 0 10px;
			font-size: var(--ws-text-sm);
		}
		.q-opt {
			min-height: 44px;
			padding: 10px 12px;
		}
		.q-opt-kbd {
			display: none;
		}
		.q-other-input-row {
			padding: 0 12px 12px 12px;
		}
		.q-other-input,
		.q-textarea {
			min-height: 44px;
			padding: 10px 12px;
			font-size: 16px;
		}
		.q-footer {
			flex-wrap: wrap;
			gap: 6px;
		}
		.q-footer-right {
			gap: 6px;
		}
		.q-btn {
			min-height: 44px;
			height: 44px;
			padding: 0 12px;
			font-size: var(--ws-text-sm);
		}
		.q-settled-toggle,
		.q-settled-wrap.is-open > .q-settled-toggle {
			min-height: 44px;
			padding: 8px 12px 8px 11px;
		}
	}
</style>
