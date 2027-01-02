<!--
  Unified, clutter-free Goal composer with progressive Repose-native Context
  (DECISIONS I-2742):
  - Paste screenshots (Cmd/Ctrl+V) or drag-and-drop images/files directly onto
    the composer box.
  - One quiet "+ Context" menu reveals machine skills, repo files, prior
    Workspace threads, standing instructions (shared with all workers), and an
    optional Goal name — keeping quick starts one-click fast.
-->
<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import type {
		AttachmentRef,
		GoalContext,
		SkillOption,
		ThreadSummary
	} from '$lib/workspace/types';
	import Icons from './Icons.svelte';

	const MAX_GOAL_CHARS = 4000;
	const COUNTER_THRESHOLD = 3400;
	const MAX_INSTRUCTIONS_CHARS = 4000;
	const MAX_NAME_CHARS = 80;

	type SubPicker = 'menu' | 'skills' | 'files' | 'threads' | null;

	let {
		id = 'goal',
		machine,
		threads = [],
		allowName = false,
		autofocus = true,
		error = '',
		text = $bindable(''),
		name = $bindable(''),
		context = $bindable<GoalContext>({}),
		onInputText
	}: {
		id?: string;
		machine?: string;
		threads?: readonly ThreadSummary[];
		allowName?: boolean;
		autofocus?: boolean;
		error?: string;
		text: string;
		name?: string;
		context: GoalContext;
		onInputText?: (val: string) => void;
	} = $props();

	let subPicker = $state<SubPicker>(null);
	let pickerQuery = $state('');
	let showNameRow = $state(false);
	let showInstructionsRow = $state(false);
	let dragOver = $state(false);
	let uploadingCount = $state(0);

	let skills = $state<SkillOption[]>([]);
	let skillsLoading = $state(false);
	let skillsLoadedFor = '';

	let repoFiles = $state<string[]>([]);
	let filesLoading = $state(false);
	let fileSearchTimer: ReturnType<typeof setTimeout> | null = null;

	let menuWrapEl = $state<HTMLElement | undefined>(undefined);
	let fileInputEl = $state<HTMLInputElement | undefined>(undefined);
	let pickerInputEl = $state<HTMLInputElement | undefined>(undefined);
	let hydratedPreviews = $state<Record<string, string>>({});

	const showCounter = $derived(text.length >= COUNTER_THRESHOLD);
	const attachments = $derived(context.attachments ?? []);
	const selectedSkills = $derived(context.skills ?? []);
	const selectedFiles = $derived(context.files ?? []);
	const selectedThreads = $derived(context.thread_ids ?? []);
	const hasAnyChip = $derived(
		attachments.length > 0 ||
			selectedSkills.length > 0 ||
			selectedFiles.length > 0 ||
			selectedThreads.length > 0
	);

	function composerAttachmentKey(att: AttachmentRef): string {
		return att.id || att.url || att.path || att.name;
	}

	function resolveComposerThumbSrc(att: AttachmentRef): string {
		const cached = hydratedPreviews[composerAttachmentKey(att)];
		if (cached) return cached;
		const raw = att.preview_url || att.url || att.data_url || '';
		if (!raw) return '';
		if (api.needsAttachmentHydration?.()) {
			const lower = raw.trim().toLowerCase();
			return lower.startsWith('blob:') || lower.startsWith('data:') || lower.startsWith('https:')
				? raw
				: '';
		}
		return raw;
	}

	$effect(() => {
		if (!machine || !api.needsAttachmentHydration?.()) return;
		const list = attachments;
		if (list.length === 0) return;
		let cancelled = false;
		for (const att of list) {
			if (!att.is_image) continue;
			const key = composerAttachmentKey(att);
			if (resolveComposerThumbSrc(att)) continue;
			void api
				.hydrateHostedAttachment(machine, att)
				.then((hydrated) => {
					if (cancelled) return;
					if (hydrated.preview_url && hydrated.preview_url !== att.preview_url) {
						hydratedPreviews = { ...hydratedPreviews, [key]: hydrated.preview_url };
					}
				})
				.catch(() => {});
		}
		return () => {
			cancelled = true;
		};
	});

	// Auto-expand optional rows when pre-populated (e.g. Edit goal).
	$effect(() => {
		if (allowName && name.trim()) showNameRow = true;
		if (context.instructions?.trim()) showInstructionsRow = true;
	});

	// Close menu on outside click.
	$effect(() => {
		if (!subPicker || typeof window === 'undefined') return;
		const onDown = (e: PointerEvent) => {
			if (menuWrapEl && !menuWrapEl.contains(e.target as Node)) {
				subPicker = null;
				pickerQuery = '';
			}
		};
		window.addEventListener('pointerdown', onDown, true);
		return () => window.removeEventListener('pointerdown', onDown, true);
	});

	// Reset machine-bound pickers and caches when the target machine changes.
	let lastMachine: string | undefined = undefined;
	$effect(() => {
		const cur = machine;
		if (lastMachine !== undefined && lastMachine !== cur) {
			skills = [];
			skillsLoadedFor = '';
			repoFiles = [];
			hydratedPreviews = {};
			if (fileSearchTimer) {
				clearTimeout(fileSearchTimer);
				fileSearchTimer = null;
			}
			if (subPicker === 'skills' || subPicker === 'files' || subPicker === 'threads') {
				subPicker = null;
				pickerQuery = '';
			}
		}
		lastMachine = cur;
	});

	async function ensureSkillsLoaded(): Promise<void> {
		const target = machine;
		if (!target || skillsLoadedFor === target) return;
		skillsLoading = true;
		try {
			const loaded = await api.listSkills(target);
			if (machine !== target) return;
			skills = loaded;
			skillsLoadedFor = target;
		} catch {
			if (machine !== target) return;
			skills = [];
		} finally {
			if (machine === target) skillsLoading = false;
		}
	}

	async function queryRepoFiles(q: string): Promise<void> {
		const target = machine;
		if (!target) return;
		filesLoading = true;
		try {
			const res = await api.searchFiles(target, { q: q.trim() });
			if (machine !== target) return;
			repoFiles = (res.files ?? []).slice(0, 25);
		} catch {
			if (machine !== target) return;
			repoFiles = [];
		} finally {
			if (machine === target) filesLoading = false;
		}
	}

	function openSub(kind: SubPicker): void {
		subPicker = kind;
		pickerQuery = '';
		if (kind === 'skills') {
			void ensureSkillsLoaded();
		} else if (kind === 'files') {
			void queryRepoFiles('');
		}
		if (kind && kind !== 'menu') {
			setTimeout(() => pickerInputEl?.focus(), 20);
		}
	}

	function handlePickerQueryChange(val: string): void {
		pickerQuery = val;
		if (subPicker === 'files') {
			if (fileSearchTimer) clearTimeout(fileSearchTimer);
			fileSearchTimer = setTimeout(() => {
				void queryRepoFiles(val);
			}, 140);
		}
	}

	const filteredSkills = $derived.by(() => {
		const q = pickerQuery.trim().toLowerCase();
		if (!q) return skills;
		return skills
			.filter(
				(s) =>
					s.name.toLowerCase().includes(q) ||
					(s.description ?? '').toLowerCase().includes(q)
			)
			.sort((a, b) => {
				const aName = a.name.toLowerCase();
				const bName = b.name.toLowerCase();
				const aHit = aName.includes(q) ? (aName.startsWith(q) ? 0 : 1) : 2;
				const bHit = bName.includes(q) ? (bName.startsWith(q) ? 0 : 1) : 2;
				return aHit - bHit || aName.localeCompare(bName);
			});
	});

	const filteredThreads = $derived.by(() => {
		const q = pickerQuery.trim().toLowerCase();
		const list = threads
			.filter((t) => (!machine || t.machine === machine) && !t.is_subagent)
			.slice(0, 40);
		if (!q) return list.slice(0, 15);
		return list
			.filter(
				(t) =>
					(t.title || '').toLowerCase().includes(q) ||
					t.id.toLowerCase().includes(q)
			)
			.slice(0, 15);
	});

	function updateContext(patch: Partial<GoalContext>): void {
		context = { ...context, ...patch };
	}

	function toggleSkill(skillName: string): void {
		const cur = context.skills ?? [];
		if (cur.includes(skillName)) {
			updateContext({ skills: cur.filter((s) => s !== skillName) });
		} else if (cur.length < 15) {
			updateContext({ skills: [...cur, skillName] });
		}
	}

	function toggleFile(path: string): void {
		const cur = context.files ?? [];
		if (cur.includes(path)) {
			updateContext({ files: cur.filter((f) => f !== path) });
		} else if (cur.length < 30) {
			updateContext({ files: [...cur, path] });
		}
	}

	function toggleThread(tid: string): void {
		const cur = context.thread_ids ?? [];
		if (cur.includes(tid)) {
			updateContext({ thread_ids: cur.filter((x) => x !== tid) });
		} else if (cur.length < 10) {
			updateContext({ thread_ids: [...cur, tid] });
		}
	}

	function removeAttachment(attId: string): void {
		updateContext({
			attachments: (context.attachments ?? []).filter((a) => (a.id || a.name) !== attId)
		});
	}

	async function uploadFiles(fileList: FileList | File[]): Promise<void> {
		if (!machine) {
			toast.error('No machine selected for upload.');
			return;
		}
		const files = Array.from(fileList);
		if (files.length === 0) return;
		const existing = context.attachments ?? [];
		const room = Math.max(0, 20 - existing.length);
		if (room === 0) {
			toast.error('A goal holds at most 20 uploaded files.');
			return;
		}
		const batch = files.slice(0, room);
		uploadingCount += batch.length;
		const added: AttachmentRef[] = [];
		for (const file of batch) {
			try {
				const res = await api.uploadAttachment(machine, file);
				if (res.attachment) added.push(res.attachment);
			} catch (err) {
				toast.error(formatWorkspaceError(err, `Could not upload ${file.name}.`));
			} finally {
				uploadingCount = Math.max(0, uploadingCount - 1);
			}
		}
		if (added.length > 0) {
			updateContext({ attachments: [...(context.attachments ?? []), ...added] });
		}
	}

	function handlePaste(e: ClipboardEvent): void {
		const items = e.clipboardData?.items;
		if (!items) return;
		const files: File[] = [];
		for (const item of Array.from(items)) {
			if (item.kind === 'file') {
				const f = item.getAsFile();
				if (f) files.push(f);
			}
		}
		if (files.length > 0) {
			e.preventDefault();
			void uploadFiles(files);
		}
	}

	function handleDrop(e: DragEvent): void {
		e.preventDefault();
		dragOver = false;
		const files = e.dataTransfer?.files;
		if (files && files.length > 0) {
			void uploadFiles(files);
		}
	}

	function threadLabel(tid: string): string {
		const t = threads.find((x) => x.id === tid);
		return t?.title?.trim() || tid;
	}
</script>

<div class="gc">
	{#if allowName && showNameRow}
		<div class="gc-opt-row">
			<div class="gc-opt-head">
				<label for={`${id}-name`} class="hk-field-label">Goal name <span class="gc-opt-tag">optional</span></label>
				<button
					type="button"
					class="gc-opt-hide"
					aria-label="Hide goal name"
					onclick={() => {
						name = '';
						showNameRow = false;
					}}
				>
					<Icons name="x" size={11} />
				</button>
			</div>
			<input
				id={`${id}-name`}
				type="text"
				class="hk-input"
				maxlength={MAX_NAME_CHARS}
				placeholder="Short title (leave blank to auto-name)"
				bind:value={name}
				data-testid={`${id}-name-input`}
			/>
		</div>
	{/if}

	<div class="gc-label-row">
		<label for={`${id}-text`} class="hk-field-label">What should get done?</label>
		{#if showCounter}
			<span
				class="gc-count ws-tabular"
				class:is-warn={text.length >= 3850 && text.length < MAX_GOAL_CHARS}
				class:is-max={text.length >= MAX_GOAL_CHARS}
				data-testid={`${id}-char-count`}
			>
				{text.length.toLocaleString('en-US')} / {MAX_GOAL_CHARS.toLocaleString('en-US')}
			</span>
		{/if}
	</div>

	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div
		class="gc-box"
		class:is-drag={dragOver}
		bind:this={menuWrapEl}
		ondragover={(e) => {
			e.preventDefault();
			dragOver = true;
		}}
		ondragleave={(e) => {
			if (!e.currentTarget.contains(e.relatedTarget as Node | null)) dragOver = false;
		}}
		ondrop={handleDrop}
		data-testid={`${id}-composer-box`}
	>
		<textarea
			id={`${id}-text`}
			class="gc-textarea"
			rows="4"
			maxlength={MAX_GOAL_CHARS}
			placeholder="Describe the outcome, constraints, or what you want to see at the end…"
			data-autofocus={autofocus ? '' : undefined}
			aria-invalid={error ? 'true' : undefined}
			aria-describedby={error ? `${id}-error` : undefined}
			bind:value={text}
			oninput={() => onInputText?.(text)}
			onpaste={handlePaste}
			onkeydown={(e) => {
				if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
					e.preventDefault();
					e.currentTarget.form?.requestSubmit();
				}
			}}
		></textarea>

		{#if hasAnyChip || uploadingCount > 0}
			<div class="gc-chips" data-testid={`${id}-context-chips`}>
				{#each attachments as att (att.id || att.name)}
					{@const thumbSrc = att.is_image ? resolveComposerThumbSrc(att) : ''}
					<span
						class="gc-chip"
						class:is-media={Boolean(thumbSrc)}
						title={att.path || att.name}
						data-testid={`${id}-chip-attachment`}
					>
						{#if thumbSrc}
							<img
								class="gc-thumb"
								src={thumbSrc}
								alt={att.name}
							/>
						{:else}
							<Icons name={att.is_image ? 'image' : 'paperclip'} size={11} />
						{/if}
						<span class="gc-chip-text">{att.name}</span>
						<button
							type="button"
							class="gc-chip-rm"
							aria-label={`Remove ${att.name}`}
							onclick={() => removeAttachment(att.id || att.name)}
						>
							<Icons name="x" size={10} />
						</button>
					</span>
				{/each}

				{#each selectedSkills as sk (sk)}
					<span class="gc-chip" title={`Skill: ${sk}`} data-testid={`${id}-chip-skill`}>
						<Icons name="dollar-skill" size={11} />
						<span class="gc-chip-text">{sk}</span>
						<button
							type="button"
							class="gc-chip-rm"
							aria-label={`Remove skill ${sk}`}
							onclick={() => toggleSkill(sk)}
						>
							<Icons name="x" size={10} />
						</button>
					</span>
				{/each}

				{#each selectedFiles as f (f)}
					<span class="gc-chip" title={f} data-testid={`${id}-chip-file`}>
						<Icons name="file-text" size={11} />
						<span class="gc-chip-text">{f}</span>
						<button
							type="button"
							class="gc-chip-rm"
							aria-label={`Remove file ${f}`}
							onclick={() => toggleFile(f)}
						>
							<Icons name="x" size={10} />
						</button>
					</span>
				{/each}

				{#each selectedThreads as tid (tid)}
					<span class="gc-chip" title={threadLabel(tid)} data-testid={`${id}-chip-thread`}>
						<Icons name="message" size={11} />
						<span class="gc-chip-text">{threadLabel(tid)}</span>
						<button
							type="button"
							class="gc-chip-rm"
							aria-label={`Remove thread ${threadLabel(tid)}`}
							onclick={() => toggleThread(tid)}
						>
							<Icons name="x" size={10} />
						</button>
					</span>
				{/each}

				{#if uploadingCount > 0}
					<span class="gc-chip is-uploading">Uploading {uploadingCount}…</span>
				{/if}
			</div>
		{/if}

		<div class="gc-bar">
			<div class="gc-bar-left">
				<input
					type="file"
					multiple
					class="gc-file-hidden"
					bind:this={fileInputEl}
					onchange={(e) => {
						const files = e.currentTarget.files;
						if (files && files.length > 0) void uploadFiles(files);
						e.currentTarget.value = '';
					}}
				/>
				<button
					type="button"
					class="gc-add-btn"
					aria-haspopup="menu"
					aria-expanded={subPicker !== null}
					data-testid={`${id}-add-context`}
					onclick={() => (subPicker = subPicker ? null : 'menu')}
				>
					<Icons name="plus" size={12} />
					<span>Add context</span>
				</button>
			</div>

			{#if !hasAnyChip}
				<span class="gc-drop-hint">Paste images or drop files</span>
			{/if}
		</div>

		{#if subPicker === 'menu'}
			<div class="gc-tray" role="menu" data-testid={`${id}-context-menu`}>
				<button
					type="button"
					class="gc-menu-item"
					role="menuitem"
					data-testid={`${id}-ctx-upload`}
					onclick={() => {
						subPicker = null;
						fileInputEl?.click();
					}}
				>
					<Icons name="image" size={13} />
					<span>Upload images or files</span>
				</button>
				<button
					type="button"
					class="gc-menu-item"
					role="menuitem"
					data-testid={`${id}-ctx-skills`}
					onclick={() => openSub('skills')}
				>
					<Icons name="dollar-skill" size={13} />
					<span>Attach skills</span>
					{#if selectedSkills.length > 0}
						<span class="gc-menu-count ws-tabular">{selectedSkills.length}</span>
					{/if}
				</button>
				<button
					type="button"
					class="gc-menu-item"
					role="menuitem"
					data-testid={`${id}-ctx-files`}
					onclick={() => openSub('files')}
				>
					<Icons name="file-text" size={13} />
					<span>Attach repo files</span>
					{#if selectedFiles.length > 0}
						<span class="gc-menu-count ws-tabular">{selectedFiles.length}</span>
					{/if}
				</button>
				<button
					type="button"
					class="gc-menu-item"
					role="menuitem"
					data-testid={`${id}-ctx-threads`}
					onclick={() => openSub('threads')}
				>
					<Icons name="message" size={13} />
					<span>Reference threads</span>
					{#if selectedThreads.length > 0}
						<span class="gc-menu-count ws-tabular">{selectedThreads.length}</span>
					{/if}
				</button>
				<div class="gc-menu-sep"></div>
				<button
					type="button"
					class="gc-menu-item"
					role="menuitem"
					data-testid={`${id}-ctx-instructions`}
					onclick={() => {
						showInstructionsRow = true;
						subPicker = null;
					}}
				>
					<Icons name="align-left" size={13} />
					<span>Standing instructions</span>
				</button>
				{#if allowName && !showNameRow}
					<button
						type="button"
						class="gc-menu-item"
						role="menuitem"
						data-testid={`${id}-ctx-name`}
						onclick={() => {
							showNameRow = true;
							subPicker = null;
						}}
					>
						<Icons name="edit" size={13} />
						<span>Goal name</span>
					</button>
				{/if}
			</div>
		{:else if subPicker === 'skills' || subPicker === 'files' || subPicker === 'threads'}
			<div class="gc-tray" data-testid={`${id}-context-subpicker`}>
				<div class="gc-picker-head">
					<button
						type="button"
						class="gc-back-btn"
						aria-label="Back to context menu"
						onclick={() => (subPicker = 'menu')}
					>
						<Icons name="chevron-left" size={12} />
					</button>
					<input
						type="text"
						class="gc-picker-search"
						placeholder={subPicker === 'skills'
							? 'Filter skills…'
							: subPicker === 'files'
								? 'Search repo files…'
								: 'Filter threads…'}
						value={pickerQuery}
						bind:this={pickerInputEl}
						oninput={(e) => handlePickerQueryChange(e.currentTarget.value)}
						onkeydown={(e) => {
							if (e.key === 'Escape') {
								e.preventDefault();
								e.stopPropagation();
								subPicker = null;
							}
						}}
					/>
					<button
						type="button"
						class="gc-back-btn"
						aria-label="Close picker"
						onclick={() => (subPicker = null)}
					>
						<Icons name="x" size={12} />
					</button>
				</div>
				<div class="gc-picker-list ws-scroll">
					{#if subPicker === 'skills'}
						{#if skillsLoading}
							<div class="gc-picker-empty">Loading skills…</div>
						{:else if filteredSkills.length === 0}
							<div class="gc-picker-empty">No skills found on this machine.</div>
						{:else}
							{#each filteredSkills as sk (sk.name)}
								{@const picked = selectedSkills.includes(sk.name)}
								<button
									type="button"
									class="gc-pick-row"
									class:is-selected={picked}
									onclick={() => toggleSkill(sk.name)}
								>
									<span class="gc-pick-check">{#if picked}<Icons name="check" size={11} />{/if}</span>
									<span class="gc-pick-body">
										<span class="gc-pick-title">{sk.name}</span>
										{#if sk.description}
											<span class="gc-pick-sub">{sk.description}</span>
										{/if}
									</span>
									{#if sk.source}
										<span class="gc-pick-tag">{sk.source}</span>
									{/if}
								</button>
							{/each}
						{/if}
					{:else if subPicker === 'files'}
						{#if filesLoading}
							<div class="gc-picker-empty">Searching files…</div>
						{:else if repoFiles.length === 0}
							<div class="gc-picker-empty">No matching files.</div>
						{:else}
							{#each repoFiles as f (f)}
								{@const picked = selectedFiles.includes(f)}
								<button
									type="button"
									class="gc-pick-row"
									class:is-selected={picked}
									onclick={() => toggleFile(f)}
								>
									<span class="gc-pick-check">{#if picked}<Icons name="check" size={11} />{/if}</span>
									<span class="gc-pick-title gc-mono">{f}</span>
								</button>
							{/each}
						{/if}
					{:else if subPicker === 'threads'}
						{#if filteredThreads.length === 0}
							<div class="gc-picker-empty">No threads on this machine.</div>
						{:else}
							{#each filteredThreads as t (t.id)}
								{@const picked = selectedThreads.includes(t.id)}
								<button
									type="button"
									class="gc-pick-row"
									class:is-selected={picked}
									onclick={() => toggleThread(t.id)}
								>
									<span class="gc-pick-check">{#if picked}<Icons name="check" size={11} />{/if}</span>
									<span class="gc-pick-body">
										<span class="gc-pick-title">{t.title || t.id}</span>
										<span class="gc-pick-sub">{t.branch || t.agent}</span>
									</span>
								</button>
							{/each}
						{/if}
					{/if}
				</div>
			</div>
		{/if}
	</div>

	{#if showInstructionsRow}
		<div class="gc-opt-row">
			<div class="gc-opt-head">
				<label for={`${id}-instructions`} class="hk-field-label">
					Standing instructions <span class="gc-opt-tag">shared with every worker</span>
				</label>
				<button
					type="button"
					class="gc-opt-hide"
					aria-label="Hide standing instructions"
					onclick={() => {
						updateContext({ instructions: '' });
						showInstructionsRow = false;
					}}
				>
					<Icons name="x" size={11} />
				</button>
			</div>
			<textarea
				id={`${id}-instructions`}
				class="hk-textarea gc-inst"
				rows="2"
				maxlength={MAX_INSTRUCTIONS_CHARS}
				placeholder="Rules every worker inherits (tests to run, style constraints, guardrails)…"
				value={context.instructions ?? ''}
				oninput={(e) => updateContext({ instructions: e.currentTarget.value })}
				data-testid={`${id}-instructions-input`}
			></textarea>
		</div>
	{/if}
</div>

<style>
	.gc {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
		min-width: 0;
		max-width: 100%;
	}
	.gc-label-row,
	.gc-opt-head {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.5rem;
	}
	.gc-opt-row {
		display: flex;
		flex-direction: column;
		gap: 0.25rem;
	}
	.gc-opt-tag {
		font-weight: 400;
		color: var(--hk-text-3);
		font-size: 0.72rem;
		margin-left: 0.25rem;
	}
	.gc-opt-hide {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0.15rem;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.gc-opt-hide:hover {
		color: var(--hk-text);
	}
	.gc-count {
		font-size: 0.72rem;
		color: var(--hk-text-3);
	}
	.gc-count.is-warn {
		color: var(--ws-status-approval);
	}
	.gc-count.is-max {
		color: var(--hk-err);
	}
	.gc-box {
		display: flex;
		flex-direction: column;
		min-width: 0;
		max-width: 100%;
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		transition:
			border-color 120ms ease,
			box-shadow 120ms ease,
			background 120ms ease;
	}
	.gc-box:focus-within {
		border-color: var(--hk-accent);
		box-shadow:
			0 0 0 1px var(--hk-accent),
			0 0 0 4px var(--hk-ring);
	}
	.gc-box.is-drag {
		border-color: var(--hk-accent);
		border-style: dashed;
		background: var(--hk-field-on);
	}
	.gc-textarea {
		width: 100%;
		box-sizing: border-box;
		field-sizing: content;
		min-height: 5.5rem;
		max-height: 15rem;
		padding: 0.65rem 0.75rem 0.45rem;
		border: 0;
		outline: 0;
		resize: none;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.875rem;
		line-height: 1.5;
	}
	.gc-textarea::placeholder {
		color: var(--hk-text-3);
	}
	.gc-chips {
		display: flex;
		flex-wrap: wrap;
		gap: 0.3125rem;
		padding: 0.25rem 0.75rem 0.35rem;
	}
	.gc-chip {
		display: inline-flex;
		align-items: center;
		gap: 0.35rem;
		max-width: 16rem;
		padding: 0.2rem 0.45rem;
		border-radius: var(--hk-radius-6);
		border: 1px solid var(--hk-border);
		background: var(--hk-field-on);
		color: var(--hk-text);
		font-size: 0.73rem;
		line-height: 1.25;
	}
	.gc-chip.is-media {
		padding: 0.15rem 0.45rem 0.15rem 0.2rem;
	}
	.gc-chip.is-uploading {
		color: var(--hk-text-3);
	}
	.gc-thumb {
		width: 28px;
		height: 18px;
		padding: 1px;
		box-sizing: border-box;
		border: 1px solid var(--hk-border);
		border-radius: 3px;
		background: var(--hk-field-on);
		object-fit: contain;
		flex: 0 0 auto;
	}
	.gc-chip-text {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gc-chip-rm {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0.08rem;
		border: 0;
		border-radius: 50%;
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.gc-chip-rm:hover {
		color: var(--hk-text);
	}
	.gc-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.5rem;
		padding: 0.35rem 0.5rem 0.4rem;
		border-top: 1px solid var(--hk-hairline);
	}
	.gc-bar-left {
		position: relative;
		display: flex;
		align-items: center;
	}
	.gc-file-hidden {
		display: none;
	}
	.gc-add-btn {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		padding: 0.25rem 0.5rem;
		border: 0;
		border-radius: calc(var(--hk-radius-6) - 2px);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: 0.78rem;
		font-weight: 500;
		cursor: pointer;
	}
	.gc-add-btn:hover {
		background: var(--hk-field-on);
		color: var(--hk-text);
	}
	.gc-drop-hint {
		font-size: 0.72rem;
		color: var(--hk-text-3);
		padding-right: 0.25rem;
	}
	.gc-tray {
		padding: 0.3rem;
		border-top: 1px solid var(--hk-hairline);
		border-radius: 0 0 calc(var(--hk-radius) - 1px) calc(var(--hk-radius) - 1px);
		background: transparent;
	}
	.gc-menu-item {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		width: 100%;
		padding: 0.4rem 0.5rem;
		border: 0;
		border-radius: calc(var(--hk-radius-6) - 2px);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.8rem;
		text-align: left;
		cursor: pointer;
	}
	.gc-menu-item:hover {
		background: var(--hk-field-on);
	}
	.gc-menu-count {
		margin-left: auto;
		font-size: 0.72rem;
		color: var(--hk-text-3);
	}
	.gc-menu-sep {
		height: 1px;
		background: var(--hk-hairline);
		margin: 0.25rem 0.2rem;
	}
	.gc-picker-head {
		display: flex;
		align-items: center;
		gap: 0.35rem;
		padding: 0.2rem 0.25rem 0.35rem;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.gc-back-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 1.5rem;
		height: 1.5rem;
		border: 0;
		border-radius: calc(var(--hk-radius-6) - 2px);
		background: transparent;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.gc-back-btn:hover {
		background: var(--hk-field-on);
		color: var(--hk-text);
	}
	.gc-picker-search {
		flex: 1 1 auto;
		min-width: 0;
		border: 0;
		outline: 0;
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: 0.8rem;
	}
	.gc-picker-list {
		max-height: 13rem;
		overflow-y: auto;
		padding-top: 0.25rem;
	}
	.gc-picker-empty {
		padding: 0.75rem 0.5rem;
		font-size: 0.78rem;
		color: var(--hk-text-3);
		text-align: center;
	}
	.gc-pick-row {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		width: 100%;
		padding: 0.375rem 0.45rem;
		border: 0;
		border-radius: calc(var(--hk-radius-6) - 2px);
		background: transparent;
		color: var(--hk-text);
		text-align: left;
		cursor: pointer;
	}
	.gc-pick-row:hover {
		background: var(--hk-field-on);
	}
	.gc-pick-row.is-selected {
		background: var(--hk-field-on);
	}
	.gc-pick-check {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 0.9rem;
		height: 0.9rem;
		flex: 0 0 auto;
	}
	.gc-pick-body {
		display: flex;
		flex-direction: column;
		min-width: 0;
		flex: 1 1 auto;
	}
	.gc-pick-title {
		font-size: 0.8rem;
		font-weight: 500;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gc-pick-sub {
		font-size: 0.71rem;
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.gc-pick-tag {
		flex: 0 0 auto;
		font-size: 0.68rem;
		color: var(--hk-text-3);
	}
	.gc-mono {
		font-family: var(--hk-font-mono);
		font-size: 0.76rem;
		font-weight: 400;
	}
	.gc-inst {
		field-sizing: content;
		min-height: 3.25rem;
		max-height: 9rem;
		resize: none;
		font-size: 0.82rem;
	}
</style>
