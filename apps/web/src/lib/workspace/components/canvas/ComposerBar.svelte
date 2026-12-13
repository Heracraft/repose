<script lang="ts">
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		findModelVariantGroup,
		groupModelVariants,
		resolveVariantForEffort,
		type ModelVariantGroup
	} from '$lib/workspace/modelVariants';
	import {
		extractActiveDollarSkills,
		findExactSlashCommand,
		formatSlashSourceLabel,
		getArmedAsideDraft,
		insertDollarSkillToken,
		isAsideCommandToken,
		matchDollarSkills,
		matchSlashCommands,
		parseDollarSkillTrigger,
		parseSlashInput,
		removeDollarSkillToken,
		SLASH_CATEGORY_LABELS,
		type SlashCommandMeta
	} from '$lib/workspace/slash';
	import {
		formatEffortLabel,
		formatModelName,
		workspaceStore
	} from '$lib/workspace/store.svelte';
	import type {
		AccessMode,
		AgentKind,
		AgentModelOption,
		AgentOption,
		AttachmentRef,
		ComposerAttachment,
		EffortLevel,
		SlashCommandOption
	} from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		hero = false,
		onPreviewImage
	}: {
		hero?: boolean;
		onPreviewImage?: (
			images: AttachmentRef[],
			clicked: AttachmentRef,
			triggerEl: HTMLElement
		) => void;
	} = $props();

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	let isMobile = $derived(mobileQuery.current);

	const MAX_VISIBLE_MODELS = 40;
	const MODEL_SEARCH_THRESHOLD = 8;

	const ACCESS_MODES: readonly { id: AccessMode; label: string; desc: string }[] = [
		{
			id: 'full',
			label: 'YOLO',
			desc: 'Skip tool and command approvals; connector grants still ask'
		},
		{
			id: 'supervised',
			label: 'Ask first',
			desc: 'Prompt before edits and shell commands'
		},
		{
			id: 'plan',
			label: 'Plan only',
			desc: 'Read and propose edits without modifying files'
		}
	];

	interface SlashCommand extends SlashCommandMeta {
		run: (arg: string) => void | Promise<void>;
	}

	let textareaEl = $state<HTMLTextAreaElement | null>(null);
	let rootEl = $state<HTMLDivElement | null>(null);
	let fileInputEl = $state<HTMLInputElement | null>(null);

	const MAX_ATTACHMENTS = 8;
	const MAX_FILE_BYTES = 50 * 1024 * 1024;
	const MAX_OPTIMISTIC_PREVIEW_BYTES = 5 * 1024 * 1024;
	const RASTER_IMAGE_MIMES = new Set(['image/png', 'image/jpeg', 'image/webp', 'image/gif']);
	const RASTER_IMAGE_EXT_RE = /\.(png|jpe?g|webp|gif)$/i;
	const BLOCKED_KEY_RE =
		/(?:\.(?:pem|key|p12|pfx|jks|kdbx|env)$|^(?:id_rsa|id_ed25519|id_ecdsa|id_dsa)(?:\.|$)|^\.env(?:\.|$)|^credentials\.json$|^service-account.*\.json$|secret.*key)/i;

	let dragDepth = $state(0);
	let isDropActive = $derived(dragDepth > 0);
	const retryFilesById: Record<string, File> = {};
	let failedThumbIds = $state<Record<string, boolean>>({});
	let composerAlert = $state<string | null>(null);
	let composerAlertTimer: ReturnType<typeof setTimeout> | null = null;

	function showComposerAlert(msg: string): void {
		composerAlert = msg;
		if (composerAlertTimer) clearTimeout(composerAlertTimer);
		composerAlertTimer = setTimeout(() => {
			composerAlert = null;
			composerAlertTimer = null;
		}, 6000);
	}

	function dismissComposerAlert(): void {
		composerAlert = null;
		if (composerAlertTimer) {
			clearTimeout(composerAlertTimer);
			composerAlertTimer = null;
		}
	}

	function isSafeRasterImageFile(file: File): boolean {
		const mime = file.type.toLowerCase();
		if (mime === 'image/svg+xml' || /\.svgz?$/i.test(file.name)) return false;
		if (mime) return RASTER_IMAGE_MIMES.has(mime);
		return RASTER_IMAGE_EXT_RE.test(file.name);
	}

	function isSafeImageAttachment(att: AttachmentRef): boolean {
		if (att.mime?.toLowerCase() === 'image/svg+xml' || /\.svgz?$/i.test(att.name ?? '')) {
			return false;
		}
		return Boolean(att.is_image || att.kind === 'image');
	}

	let attachments = $derived(workspaceStore.composerAttachments);
	let readyAttachments = $derived(attachments.filter((a) => a.upload_state === 'ready'));
	let hasUploadingAttachment = $derived(attachments.some((a) => a.upload_state === 'uploading'));
	let hasErrorAttachment = $derived(attachments.some((a) => a.upload_state === 'error'));

	let openMenu = $state<'actions' | 'agent' | 'worktree' | 'access' | 'mobile_settings' | null>(
		null
	);
	let submitStrategy = $state<'queue' | 'steer'>('queue');
	let mentionedFiles = $state<string[]>([]);

	// @file autocomplete state
	let mentionActive = $state(false);
	let mentionStart = $state(-1);
	let mentionQuery = $state('');
	let mentionResults = $state<string[]>([]);
	let mentionIndex = $state(0);
	let mentionTimer: ReturnType<typeof setTimeout> | null = null;
	let mentionAbort: AbortController | null = null;

	// Slash command autocomplete state
	let slashIndex = $state(0);
	let slashListEl = $state<HTMLDivElement | null>(null);
	let slashFadeBottom = $state(false);
	let slashDismissedDraft = $state<string | null>(null);

	// $skill composable autocomplete state
	let caretPos = $state(0);
	let skillIndex = $state(0);
	let skillListEl = $state<HTMLDivElement | null>(null);
	let skillFadeBottom = $state(false);
	let skillDismissedDraft = $state<string | null>(null);

	// 2-zone Agent & Model picker state
	let pickerAgentKind = $state<AgentKind>('claude');
	let modelQuery = $state('');
	let modelHighlightIdx = $state(0);
	let modelListNavActive = $state(false);
	let modelSearchEl = $state<HTMLInputElement | null>(null);
	let modelListEl = $state<HTMLDivElement | null>(null);
	let desktopModelFadeBottom = $state(false);
	let desktopAgentsEl = $state<HTMLDivElement | null>(null);
	let desktopAgentsFadeLeft = $state(false);
	let desktopAgentsFadeRight = $state(false);
	let mobAgentsEl = $state<HTMLDivElement | null>(null);
	let mobAgentsFadeLeft = $state(false);
	let mobAgentsFadeRight = $state(false);
	let mobModelListEl = $state<HTMLDivElement | null>(null);
	let mobModelFadeBottom = $state(false);
	let mobSheetBodyEl = $state<HTMLDivElement | null>(null);
	let mobSheetFadeBottom = $state(false);
	let agentPickerBtnEl = $state<HTMLButtonElement | null>(null);

	// Local override for permissions when composing before a thread exists
	let draftAccess = $state<AccessMode>('full');

	let availableAgents = $derived(workspaceStore.agents);

	let activeThread = $derived(
		workspaceStore.draftNewThread ? undefined : workspaceStore.activeThread
	);
	let isStreaming = $derived(activeThread?.status === 'working');
	let currentAgent = $derived<AgentKind>(activeThread?.agent ?? workspaceStore.draftAgent);
	let currentModel = $derived<string>(activeThread?.model ?? workspaceStore.draftModel);
	let currentAccess = $derived<AccessMode>(activeThread?.access_mode ?? draftAccess);
	let currentEffort = $derived<EffortLevel | undefined>(workspaceStore.activeEffort);
	let currentModelOption = $derived<AgentModelOption | undefined>(
		workspaceStore.currentModelOption
	);
	let machineSlug = $derived(workspaceStore.activeMachineSlug);

	let pickerEffortGroup = $derived.by<ModelVariantGroup | undefined>(() => {
		const ag = pickerAgent;
		if (!ag) return undefined;
		if (ag.kind === currentAgent) {
			const match = groupedPickerModels.find((g) => g.members.some((m) => m.id === currentModel));
			if (match) return match;
		}
		return (
			filteredModels.visible[modelHighlightIdx] ??
			groupedPickerModels.find((g) => g.isDefault) ??
			groupedPickerModels[0]
		);
	});
	let pickerEffortLevels = $derived<EffortLevel[]>(pickerEffortGroup?.effortLevels ?? []);

	function formatPickerEffortLabel(level: EffortLevel, group?: ModelVariantGroup): string {
		return group?.effortLabels[level] ?? formatEffortLabel(level);
	}

	function formatBytes(bytes?: number): string {
		if (!bytes || bytes <= 0) return '';
		if (bytes < 1024) return `${bytes} B`;
		if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
		return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
	}

	function buildClipboardImageName(mime: string): string {
		const ext = mime.includes('jpeg')
			? 'jpg'
			: mime.includes('webp')
				? 'webp'
				: mime.includes('gif')
					? 'gif'
					: 'png';
		const d = new Date();
		const pad = (n: number) => String(n).padStart(2, '0');
		const stamp = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`;
		return `screenshot-${stamp}.${ext}`;
	}

	function validateAttachmentFile(file: File): string | null {
		const base = file.name.split(/[\\/]/).pop() ?? file.name;
		if (base.startsWith('.')) {
			return 'Hidden files cannot be attached.';
		}
		if (BLOCKED_KEY_RE.test(base)) {
			return 'Private keys and secret files cannot be attached.';
		}
		if (file.size > MAX_FILE_BYTES) {
			return 'File exceeds 50 MB limit. Use repose cp for larger files.';
		}
		return null;
	}

	async function uploadSingleFile(file: File, existingLocalId?: string): Promise<void> {
		const slug = machineSlug;
		if (!slug) {
			showComposerAlert('Select a machine before attaching files.');
			return;
		}
		const isImage = isSafeRasterImageFile(file);
		const localId =
			existingLocalId ?? `up-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
		retryFilesById[localId] = file;
		if (failedThumbIds[localId]) {
			const next = { ...failedThumbIds };
			delete next[localId];
			failedThumbIds = next;
		}

		if (existingLocalId) {
			workspaceStore.updateComposerAttachment(localId, {
				upload_state: 'uploading',
				error_message: undefined
			});
		} else {
			const optimistic: ComposerAttachment = {
				local_id: localId,
				name: file.name,
				kind: isImage ? 'image' : 'file',
				is_image: isImage,
				mime: file.type || (isImage ? 'image/png' : 'application/octet-stream'),
				size: file.size,
				size_bytes: file.size,
				upload_state: 'uploading'
			};
			workspaceStore.addComposerAttachment(optimistic);

			if (isImage && file.size <= MAX_OPTIMISTIC_PREVIEW_BYTES && typeof FileReader !== 'undefined') {
				const reader = new FileReader();
				reader.onload = () => {
					if (typeof reader.result !== 'string') return;
					const current = workspaceStore.composerAttachments.find(
						(a) => a.local_id === localId
					);
					if (current && current.upload_state === 'uploading') {
						workspaceStore.updateComposerAttachment(localId, {
							data_url: reader.result
						});
					}
				};
				reader.readAsDataURL(file);
			}
		}

		try {
			const { attachment } = await api.uploadAttachment(slug, file);
			delete retryFilesById[localId];
			workspaceStore.updateComposerAttachment(localId, {
				...attachment,
				data_url: undefined,
				object_url: undefined,
				upload_state: 'ready',
				error_message: undefined
			});
		} catch (err) {
			const msg = err instanceof Error ? err.message : 'Upload failed';
			workspaceStore.updateComposerAttachment(localId, {
				upload_state: 'error',
				error_message: msg
			});
			showComposerAlert(msg);
		}
	}

	function enqueueFiles(files: File[]): void {
		if (files.length === 0) return;
		let remainingSlots = MAX_ATTACHMENTS - workspaceStore.composerAttachments.length;
		if (remainingSlots <= 0) {
			showComposerAlert('Attach up to 8 files per message.');
			return;
		}
		let firstErr: string | null = null;
		let accepted = 0;
		for (const file of files) {
			if (remainingSlots <= 0) {
				firstErr = firstErr ?? 'Attach up to 8 files per message.';
				break;
			}
			const err = validateAttachmentFile(file);
			if (err) {
				firstErr = firstErr ?? err;
				continue;
			}
			remainingSlots -= 1;
			accepted += 1;
			void uploadSingleFile(file);
		}
		if (firstErr) {
			showComposerAlert(firstErr);
		} else if (accepted > 0) {
			dismissComposerAlert();
		}
	}

	function openFilePicker(): void {
		openMenu = null;
		fileInputEl?.click();
	}

	function handleFileInputChange(e: Event): void {
		const input = e.currentTarget as HTMLInputElement;
		const list = input.files ? Array.from(input.files) : [];
		input.value = '';
		enqueueFiles(list);
	}

	function handlePaste(e: ClipboardEvent): void {
		const dt = e.clipboardData;
		if (!dt) return;
		const files: File[] = [];
		if (dt.items && dt.items.length > 0) {
			for (const item of Array.from(dt.items)) {
				if (item.kind === 'file') {
					const blob = item.getAsFile();
					if (!blob) continue;
					const needsName =
						!blob.name || blob.name === 'image.png' || blob.name === 'blob';
					const named =
						needsName && blob.type.startsWith('image/')
							? new File([blob], buildClipboardImageName(blob.type), {
									type: blob.type || 'image/png'
								})
							: blob;
					files.push(named);
				}
			}
		} else if (dt.files && dt.files.length > 0) {
			for (const f of Array.from(dt.files)) {
				files.push(f);
			}
		}
		if (files.length === 0) return;
		e.preventDefault();
		enqueueFiles(files);
	}

	function hasDraggedFiles(e: DragEvent): boolean {
		const types = e.dataTransfer?.types;
		if (!types) return false;
		return Array.from(types).includes('Files');
	}

	function handleDragEnter(e: DragEvent): void {
		if (!hasDraggedFiles(e)) return;
		e.preventDefault();
		dragDepth += 1;
	}

	function handleDragOver(e: DragEvent): void {
		if (!hasDraggedFiles(e)) return;
		e.preventDefault();
		if (e.dataTransfer) {
			e.dataTransfer.dropEffect = 'copy';
		}
	}

	function handleDragLeave(e: DragEvent): void {
		if (!hasDraggedFiles(e)) return;
		dragDepth = Math.max(0, dragDepth - 1);
	}

	function handleDrop(e: DragEvent): void {
		dragDepth = 0;
		if (!hasDraggedFiles(e)) return;
		e.preventDefault();
		const files = e.dataTransfer?.files ? Array.from(e.dataTransfer.files) : [];
		enqueueFiles(files);
	}

	function retryAttachment(att: ComposerAttachment): void {
		const file = retryFilesById[att.local_id];
		if (!file) {
			workspaceStore.removeComposerAttachment(att.local_id);
			return;
		}
		void uploadSingleFile(file, att.local_id);
	}

	function removeAttachment(att: ComposerAttachment): void {
		delete retryFilesById[att.local_id];
		if (failedThumbIds[att.local_id]) {
			const next = { ...failedThumbIds };
			delete next[att.local_id];
			failedThumbIds = next;
		}
		workspaceStore.removeComposerAttachment(att.local_id);
	}

	function handleThumbError(att: ComposerAttachment): void {
		failedThumbIds = { ...failedThumbIds, [att.local_id]: true };
	}

	function openComposerLightbox(att: ComposerAttachment, triggerEl: HTMLElement): void {
		if (!onPreviewImage || att.upload_state !== 'ready') return;
		const readyImages = attachments.filter(
			(a) => a.upload_state === 'ready' && isSafeImageAttachment(a) && Boolean(a.preview_url || a.url)
		);
		if (readyImages.length === 0) return;
		onPreviewImage(readyImages, att, triggerEl);
	}

	async function pickEffort(level: EffortLevel): Promise<void> {
		const targetAg = pickerAgent;
		const targetGroup = pickerEffortGroup;
		const resolved = targetGroup ? resolveVariantForEffort(targetGroup, level) : null;
		const targetModel = resolved?.model;
		if (targetAg && targetModel && (targetAg.kind !== currentAgent || targetModel.id !== currentModel)) {
			workspaceStore.setDraftAgentModel(targetAg.kind, targetModel.id);
			if (activeThread) {
				try {
					await workspaceStore.updateThreadSettings({
						agent: targetAg.kind,
						model: targetModel.id,
						effort: level
					});
					return;
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Failed to update effort');
					return;
				}
			}
		}
		await workspaceStore.setEffort(level);
	}

	let pickerAgent = $derived.by<AgentOption | undefined>(() => {
		const exact = availableAgents.find((a) => a.kind === pickerAgentKind && a.installed);
		if (exact) return exact;
		const current = availableAgents.find((a) => a.kind === currentAgent && a.installed);
		if (current) return current;
		return availableAgents.find((a) => a.installed) ?? availableAgents[0];
	});

	let rawPickerModels = $derived<AgentModelOption[]>(pickerAgent?.models ?? []);
	let groupedPickerModels = $derived<ModelVariantGroup[]>(
		groupModelVariants(rawPickerModels, pickerAgent?.default_model)
	);
	let showModelSearch = $derived(groupedPickerModels.length > MODEL_SEARCH_THRESHOLD);
	let trimmedModelQuery = $derived(modelQuery.trim().toLowerCase());
	let pickerHasMainSection = $derived(groupedPickerModels.some((g) => g.section === 'main'));

	function isGroupSelected(g: ModelVariantGroup, agent: AgentOption | undefined): boolean {
		return Boolean(agent && agent.kind === currentAgent && g.members.some((m) => m.id === currentModel));
	}

	function isMainTierGroup(g: ModelVariantGroup, agent: AgentOption | undefined): boolean {
		if (!agent) return false;
		return isGroupSelected(g, agent) || g.isDefault || g.section === 'main';
	}

	function groupPriorityRank(g: ModelVariantGroup, agent: AgentOption): number {
		if (isGroupSelected(g, agent)) return 0;
		if (g.isDefault) return 1;
		if (g.section === 'main') return 2;
		return 3;
	}

	function groupRowLabel(g: ModelVariantGroup): string {
		const raw = g.label.trim();
		return raw || formatModelName(g.defaultModel.id);
	}

	function groupRowMeta(g: ModelVariantGroup): string {
		const prov = g.provider?.trim() ?? '';
		if (prov && g.isDefault) return `${prov} · default`;
		if (prov) return prov;
		if (g.isDefault) return 'default';
		return '';
	}

	let filteredModels = $derived.by(() => {
		const agent = pickerAgent;
		if (!agent || groupedPickerModels.length === 0) {
			return { visible: [] as ModelVariantGroup[], total: 0, hasMore: false };
		}

		const query = trimmedModelQuery;
		const tokens = query ? query.split(/\s+/).filter(Boolean) : [];
		const ranked: {
			group: ModelVariantGroup;
			index: number;
			priority: number;
			matchScore: number;
		}[] = [];

		for (let i = 0; i < groupedPickerModels.length; i += 1) {
			const g = groupedPickerModels[i];
			const labelLower = g.label.toLowerCase();
			const idLower = g.key.toLowerCase();
			const memberIds = g.members.map((m) => m.id.toLowerCase()).join(' ');
			const memberLabels = g.members.map((m) => (m.label || '').toLowerCase()).join(' ');
			let matchScore = 0;

			if (tokens.length > 0) {
				const haystack = `${labelLower} ${idLower} ${memberLabels} ${memberIds} ${(g.provider ?? '').toLowerCase()} ${(g.section ?? '').toLowerCase()}`;
				let matched = true;
				for (const tok of tokens) {
					if (!haystack.includes(tok)) {
						matched = false;
						break;
					}
				}
				if (!matched) continue;

				if (labelLower === query || idLower === query) {
					matchScore = 0;
				} else if (labelLower.startsWith(query) || idLower.startsWith(query)) {
					matchScore = 1;
				} else if (labelLower.includes(query)) {
					matchScore = 2;
				} else {
					matchScore = 3;
				}
			}

			ranked.push({
				group: g,
				index: i,
				priority: groupPriorityRank(g, agent),
				matchScore
			});
		}

		ranked.sort((a, b) => {
			if (a.matchScore !== b.matchScore) return a.matchScore - b.matchScore;
			if (a.priority !== b.priority) return a.priority - b.priority;
			return a.index - b.index;
		});

		const total = ranked.length;
		const visible = ranked.slice(0, MAX_VISIBLE_MODELS).map((r) => r.group);
		return { visible, total, hasMore: total > MAX_VISIBLE_MODELS };
	});

	let currentWorktree = $derived.by(() => {
		const wtPath = activeThread?.worktree ?? workspaceStore.gitState?.active_worktree;
		const list = workspaceStore.gitState?.worktrees ?? [];
		const match = list.find((w) => w.path === wtPath);
		if (match) return match;
		if (activeThread?.branch) {
			const byBranch = list.find((w) => w.branch === activeThread.branch);
			if (byBranch) return byBranch;
			return {
				path: wtPath ?? '',
				name: activeThread.branch,
				branch: activeThread.branch,
				is_primary: true,
				dirty_count: 0
			};
		}
		return list[0];
	});

	let sortedWorktrees = $derived.by(() => {
		const list = workspaceStore.gitState?.worktrees ?? [];
		if (list.length <= 1 || !currentWorktree) return list;
		const activeIdx = list.findIndex(
			(w) =>
				w.path === currentWorktree.path ||
				(Boolean(currentWorktree.branch) && w.branch === currentWorktree.branch)
		);
		if (activeIdx <= 0) return list;
		return [list[activeIdx], ...list.slice(0, activeIdx), ...list.slice(activeIdx + 1)];
	});

	async function switchModeAndMaybeSend(mode: AccessMode, arg: string): Promise<void> {
		const trimmed = arg.trim();
		const label = ACCESS_MODES.find((m) => m.id === mode)?.label ?? mode;
		await pickAccess(mode);
		if (trimmed) {
			if (!activeThread) {
				await workspaceStore.createThread({
					agent: currentAgent,
					model: currentModel || undefined,
					effort: currentEffort,
					worktree: currentWorktree?.path || undefined,
					access_mode: mode,
					prompt: trimmed
				});
			} else {
				await workspaceStore.sendMessage(trimmed, {
					mode: isStreaming ? submitStrategy : 'send',
					effort: currentEffort
				});
			}
			return;
		}
		toast(`Mode: ${label}`);
	}

	async function handleEffortSlash(arg: string): Promise<void> {
		const levels = currentModelOption?.effort_levels ?? [];
		if (levels.length === 0) {
			toast('Active model manages effort automatically');
			return;
		}
		const norm = arg.trim().toLowerCase();
		const mapped: EffortLevel | undefined =
			norm === 'low'
				? 'low'
				: norm === 'med' || norm === 'medium'
					? 'medium'
					: norm === 'high'
						? 'high'
						: norm === 'max' || norm === 'xhigh'
							? 'max'
							: undefined;
		if (!mapped) {
			toggleAgentPicker();
			return;
		}
		if (!levels.includes(mapped)) {
			toast.error(`Supported effort for this model: ${levels.join(', ')}`);
			return;
		}
		await workspaceStore.setEffort(mapped);
		toast(`Effort: ${formatEffortLabel(mapped)}`);
	}

	const builtinSlashCommands: SlashCommand[] = [
		{
			name: '/btw',
			aliases: ['/aside', '/side'],
			description: 'Ask a read-only side question without changing thread history',
			category: 'thread',
			argHint: '<question>',
			insertOnPick: true,
			run: async (arg) => {
				const q = arg.trim();
				if (!q) {
					if (workspaceStore.reopenLastAside()) {
						return;
					}
					workspaceStore.composerDraft = '/btw ';
					requestAnimationFrame(() => {
						if (!textareaEl) return;
						const len = workspaceStore.composerDraft.length;
						textareaEl.focus();
						textareaEl.setSelectionRange(len, len);
					});
					return;
				}
				await workspaceStore.askAside(q);
			}
		},
		{
			name: '/model',
			description: 'Switch agent, model, or effort',
			category: 'thread',
			argHint: '[filter]',
			run: (arg) => {
				pickerAgentKind = initialPickerAgent();
				modelQuery = arg.trim();
				modelHighlightIdx = 0;
				modelListNavActive = false;
				if (isMobile) {
					openMenu = 'mobile_settings';
				} else {
					openMenu = 'agent';
					focusDesktopPicker();
				}
			}
		},
		{
			name: '/clear',
			description: 'Start a fresh session on next message',
			category: 'thread',
			run: () => {
				if (!activeThread) {
					toast('Start a thread before using /clear');
					return;
				}
				workspaceStore.armFreshSession();
				textareaEl?.focus();
			}
		},
		{
			name: '/compact',
			description: 'Compact conversation context',
			category: 'thread',
			argHint: '[focus]',
			run: async (arg) => {
				await workspaceStore.compactThread(arg);
			}
		},
		{
			name: '/yolo',
			aliases: ['/full', '/auto'],
			description: 'Switch to YOLO (skip tool approvals)',
			category: 'mode',
			argHint: '[prompt]',
			run: (arg) => switchModeAndMaybeSend('full', arg)
		},
		{
			name: '/ask',
			aliases: ['/supervised', '/default'],
			description: 'Switch to Ask first',
			category: 'mode',
			argHint: '[prompt]',
			run: (arg) => switchModeAndMaybeSend('supervised', arg)
		},
		{
			name: '/plan',
			description: 'Switch to Plan only (optionally with a prompt)',
			category: 'mode',
			argHint: '[prompt]',
			run: (arg) => switchModeAndMaybeSend('plan', arg)
		},
		{
			name: '/effort',
			description: 'Set reasoning effort (low, medium, high, max)',
			category: 'mode',
			argHint: '<level>',
			insertOnPick: true,
			run: (arg) => handleEffortSlash(arg)
		},
		{
			name: '/thinking',
			description: 'Toggle always expanding thinking steps',
			category: 'thread',
			run: () => {
				const on = workspaceStore.toggleAlwaysExpandThinking();
				toast(on ? 'Thinking steps always expanded' : 'Thinking steps collapsed by default');
			}
		},
		{
			name: '/zoom',
			description: 'Resize conversation text (in, out, reset)',
			category: 'workspace',
			argHint: '[in|out|reset]',
			run: (arg) => {
				const v = arg.trim().toLowerCase();
				let px: number;
				if (v === 'out' || v === '-') px = workspaceStore.adjustChatFontSize(-1);
				else if (v === 'reset' || v === '0') px = workspaceStore.resetChatFontSize();
				else px = workspaceStore.adjustChatFontSize(1);
				toast(`Chat text size: ${px}px`);
			}
		},
		{
			name: '/new',
			description: 'Start a new thread',
			category: 'workspace',
			run: () => workspaceStore.startDraftThread()
		},
		{
			name: '/done',
			aliases: ['/settle'],
			description: 'Mark current thread done',
			category: 'workspace',
			run: async () => {
				if (!activeThread) {
					toast('No active thread');
					return;
				}
				await workspaceStore.settleThread(activeThread.machine, activeThread.id, true);
			}
		},
		{
			name: '/preview',
			description: 'Open app preview',
			category: 'workspace',
			run: () => {
				workspaceStore.openInspector('preview');
				if (isMobile) workspaceStore.mobileTab = 'preview';
			}
		},
		{
			name: '/browser',
			description: 'Open machine browser',
			category: 'workspace',
			run: () => {
				workspaceStore.openBrowser();
				if (isMobile) workspaceStore.mobileTab = 'preview';
			}
		},
		{
			name: '/refresh',
			description: 'Refresh machines and threads',
			category: 'workspace',
			run: () => workspaceStore.refreshAll(true)
		},
		{
			name: '/snapshot',
			description: 'Save a snapshot',
			category: 'workspace',
			run: async () => {
				const slug = workspaceStore.activeMachineSlug;
				if (!slug) return;
				await workspaceStore.createSnapshot(slug);
			}
		},
		{
			name: '/wake',
			description: 'Wake active machine',
			category: 'workspace',
			run: async () => {
				const slug = workspaceStore.activeMachineSlug;
				if (slug) await workspaceStore.runLifecycle(slug, 'wake');
			}
		},
		{
			name: '/freeze',
			description: 'Put active machine to sleep',
			category: 'workspace',
			run: async () => {
				const slug = workspaceStore.activeMachineSlug;
				if (slug) await workspaceStore.runLifecycle(slug, 'freeze');
			}
		}
	];

	let availableSkills = $derived<SlashCommandOption[]>(
		workspaceStore.slashCommands.filter((item) => item.category === 'skill')
	);

	let allSlashCommands = $derived.by<SlashCommand[]>(() => {
		const builtins: SlashCommand[] = [...builtinSlashCommands];
		if (availableSkills.length > 0) {
			const compactIdx = builtins.findIndex((c) => c.name === '/compact');
			const skillsCmd: SlashCommand = {
				name: '/skills',
				description: 'Insert a skill ($)',
				category: 'thread',
				run: (arg) => {
					switchSlashToSkills(arg);
				}
			};
			if (compactIdx >= 0) {
				builtins.splice(compactIdx + 1, 0, skillsCmd);
			} else {
				builtins.unshift(skillsCmd);
			}
		}

		// eslint-disable-next-line svelte/prefer-svelte-reactivity -- local accumulator inside derived
		const builtinNames = new Set<string>();
		for (const c of builtins) {
			builtinNames.add(c.name.toLowerCase());
			for (const a of c.aliases ?? []) builtinNames.add(a.toLowerCase());
		}

		const dynamic: SlashCommand[] = [];
		for (const item of workspaceStore.slashCommands) {
			// Keep ambient skills in the `$` skill picker; only custom commands,
			// live ACP commands, and explicit manual-only skills appear under `/`.
			if (item.category === 'skill' && !item.manual_only) continue;
			const slashName = item.name.startsWith('/') ? item.name : `/${item.name}`;
			if (builtinNames.has(slashName.toLowerCase())) continue;
			const category =
				item.category === 'command'
					? 'command'
					: item.category === 'agent'
						? 'agent'
						: 'skill';
			dynamic.push({
				name: slashName,
				description:
					item.description ||
					(category === 'command'
						? 'Run custom command'
						: category === 'agent'
							? 'Run agent command'
							: 'Run skill'),
				category,
				source: item.source,
				argHint: item.arg_hint,
				manualOnly: item.manual_only,
				insertOnPick: true,
				run: async (arg) => {
					const prompt = arg.trim() ? `${slashName} ${arg.trim()}` : slashName;
					if (!activeThread) {
						await workspaceStore.createThread({
							agent: currentAgent,
							model: currentModel || undefined,
							effort: currentEffort,
							worktree: currentWorktree?.path || undefined,
							access_mode: draftAccess,
							prompt
						});
					} else {
						await workspaceStore.sendMessage(prompt, {
							mode: isStreaming ? submitStrategy : 'send',
							effort: currentEffort
						});
					}
				}
			});
		}
		return [...builtins, ...dynamic];
	});

	$effect(() => {
		const machine = workspaceStore.activeMachineSlug;
		const agent = currentAgent;
		const worktree = currentWorktree?.path;
		if (!machine || !agent) return;
		void workspaceStore.refreshCommandsForAgent(agent, worktree);
	});

	let slashMatches = $derived(matchSlashCommands(allSlashCommands, workspaceStore.composerDraft));

	let slashOpen = $derived(
		slashMatches.length > 0 &&
			!mentionActive &&
			slashDismissedDraft !== workspaceStore.composerDraft
	);

	let showSlashCategories = $derived.by(() => {
		const parsed = parseSlashInput(workspaceStore.composerDraft);
		return Boolean(parsed && !parsed.hasSpace && parsed.bare === '');
	});

	let skillTrigger = $derived(parseDollarSkillTrigger(workspaceStore.composerDraft, caretPos));

	let skillMatches = $derived(
		skillTrigger ? matchDollarSkills(availableSkills, skillTrigger.query) : []
	);

	let skillOpen = $derived(
		Boolean(skillTrigger) &&
			skillMatches.length > 0 &&
			!mentionActive &&
			!slashOpen &&
			skillDismissedDraft !== workspaceStore.composerDraft
	);

	let referencedSkills = $derived(
		extractActiveDollarSkills(workspaceStore.composerDraft, availableSkills)
	);

	let armedAside = $derived(getArmedAsideDraft(workspaceStore.composerDraft));

	function syncCaret(): void {
		if (!textareaEl) {
			caretPos = workspaceStore.composerDraft.length;
			return;
		}
		caretPos = textareaEl.selectionStart ?? workspaceStore.composerDraft.length;
	}

	function scrollActiveSlashIntoView(): void {
		requestAnimationFrame(() => {
			const row = slashListEl?.querySelector<HTMLElement>('[data-slash-active="true"]');
			row?.scrollIntoView({ block: 'nearest' });
		});
	}

	function scrollActiveSkillIntoView(): void {
		requestAnimationFrame(() => {
			const row = skillListEl?.querySelector<HTMLElement>('[data-skill-active="true"]');
			row?.scrollIntoView({ block: 'nearest' });
		});
	}

	function triggerSlashFromButton(): void {
		openMenu = null;
		mentionActive = false;
		slashDismissedDraft = null;
		skillDismissedDraft = null;
		if (workspaceStore.composerDraft.trim() === '/') {
			workspaceStore.composerDraft = '';
			caretPos = 0;
			return;
		}
		workspaceStore.composerDraft = '/';
		caretPos = 1;
		slashIndex = 0;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			textareaEl.focus();
			textareaEl.setSelectionRange(1, 1);
		});
	}

	function switchSlashToSkills(initialQuery = ''): void {
		openMenu = null;
		mentionActive = false;
		slashDismissedDraft = null;
		skillDismissedDraft = null;
		const q = initialQuery.trim().replace(/^\$/, '');
		const next = q ? `$${q}` : '$';
		workspaceStore.composerDraft = next;
		caretPos = next.length;
		skillIndex = 0;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			textareaEl.focus();
			textareaEl.setSelectionRange(next.length, next.length);
		});
	}

	function triggerSkillFromButton(): void {
		openMenu = null;
		mentionActive = false;
		slashDismissedDraft = null;
		skillDismissedDraft = null;
		const draft = workspaceStore.composerDraft;
		const active = parseDollarSkillTrigger(draft, caretPos);
		if (active && active.query === '') {
			const next = draft.slice(0, active.start) + draft.slice(active.end);
			workspaceStore.composerDraft = next;
			caretPos = active.start;
			requestAnimationFrame(() => {
				if (!textareaEl) return;
				textareaEl.focus();
				textareaEl.setSelectionRange(active.start, active.start);
			});
			return;
		}
		const pos =
			textareaEl && typeof document !== 'undefined' && document.activeElement === textareaEl
				? (textareaEl.selectionStart ?? draft.length)
				: draft.length;
		const before = draft.slice(0, pos);
		const after = draft.slice(pos);
		const needsSpace = before.length > 0 && !/[\s([{,:;]$/.test(before);
		const insert = needsSpace ? ' $' : '$';
		const next = `${before}${insert}${after}`;
		const nextPos = before.length + insert.length;
		workspaceStore.composerDraft = next;
		caretPos = nextPos;
		skillIndex = 0;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			textareaEl.focus();
			textareaEl.setSelectionRange(nextPos, nextPos);
		});
	}

	function insertDollarSkill(skill: SlashCommandOption): void {
		const trigger = skillTrigger;
		if (!trigger) return;
		const { nextDraft, nextCaret } = insertDollarSkillToken(
			workspaceStore.composerDraft,
			trigger,
			skill.name
		);
		workspaceStore.composerDraft = nextDraft;
		caretPos = nextCaret;
		skillDismissedDraft = null;
		skillIndex = 0;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			textareaEl.focus();
			textareaEl.setSelectionRange(nextCaret, nextCaret);
		});
	}

	function removeReferencedSkill(skillName: string): void {
		const next = removeDollarSkillToken(workspaceStore.composerDraft, skillName);
		workspaceStore.composerDraft = next;
		caretPos = next.length;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			textareaEl.focus();
			textareaEl.setSelectionRange(next.length, next.length);
		});
	}

	function clearArmedAside(): void {
		const armed = armedAside;
		if (!armed) return;
		workspaceStore.composerDraft = armed.question;
		caretPos = armed.question.length;
		requestAnimationFrame(() => textareaEl?.focus());
	}

	function rankFiles(files: string[]): string[] {
		const isHidden = (p: string) => p.startsWith('.') || p.includes('/.');
		const isBinary = (p: string) =>
			/\.(webp|png|jpe?g|gif|ico|woff2?|ttf|pdf|mp4|webm|zip)$/i.test(p);
		const priorityDir = (p: string) =>
			/^(apps|internal|cmd|src|packages|docs)\//i.test(p) ? 0 : 1;

		return [...files].sort((a, b) => {
			const scoreA = (isHidden(a) ? 4 : 0) + (isBinary(a) ? 2 : 0) + priorityDir(a);
			const scoreB = (isHidden(b) ? 4 : 0) + (isBinary(b) ? 2 : 0) + priorityDir(b);
			if (scoreA !== scoreB) return scoreA - scoreB;
			return a.localeCompare(b);
		});
	}

	function syncHeight(): void {
		if (!textareaEl) return;
		textareaEl.style.height = 'auto';
		const minH = hero ? 56 : 44;
		const next = Math.min(200, Math.max(minH, textareaEl.scrollHeight));
		textareaEl.style.height = `${next}px`;
	}

	$effect(() => {
		void workspaceStore.composerDraft;
		void hero;
		syncHeight();
	});

	let activeDecisionKey = $derived.by(() => {
		if (!activeThread || workspaceStore.draftNewThread) return '';
		const pending = workspaceStore.activePendingApprovals[0];
		if (pending) return `${activeThread.id}:apr:${pending.id}`;
		const turns = activeThread.turns ?? [];
		const last = turns.length > 0 ? turns[turns.length - 1] : undefined;
		if (
			activeThread.access_mode === 'plan' &&
			activeThread.status !== 'working' &&
			activeThread.status !== 'error' &&
			last &&
			!last.streaming &&
			!last.plan_approved &&
			Boolean(last.plan_ready)
		) {
			return `${activeThread.id}:plan:${last.id}`;
		}
		return '';
	});

	let lastBlurredDecisionKey = '';

	$effect(() => {
		const key = activeDecisionKey;
		if (!key) {
			lastBlurredDecisionKey = '';
			return;
		}
		if (key !== lastBlurredDecisionKey) {
			lastBlurredDecisionKey = key;
			if (
				textareaEl &&
				typeof document !== 'undefined' &&
				document.activeElement === textareaEl &&
				workspaceStore.composerDraft.trim() === '' &&
				attachments.length === 0
			) {
				textareaEl.blur();
			}
		}
	});

	$effect(() => {
		void workspaceStore.activeThreadId;
		void workspaceStore.draftNewThread;
		dismissComposerAlert();
	});

	$effect(() => {
		if (workspaceStore.composerFocusNonce > 0 && textareaEl) {
			textareaEl.focus();
			const len = textareaEl.value.length;
			textareaEl.setSelectionRange(len, len);
		}
	});

	$effect(() => {
		if (slashIndex >= slashMatches.length) {
			slashIndex = 0;
		}
	});

	$effect(() => {
		if (skillIndex >= skillMatches.length) {
			skillIndex = 0;
		}
	});

	$effect(() => {
		const len = filteredModels.visible.length;
		if (len === 0 || modelHighlightIdx >= len) {
			modelHighlightIdx = 0;
		}
	});

	function updateDesktopAgentsFade(): void {
		const el = desktopAgentsEl;
		if (!el) {
			desktopAgentsFadeLeft = false;
			desktopAgentsFadeRight = false;
			return;
		}
		const maxScroll = el.scrollWidth - el.clientWidth;
		desktopAgentsFadeLeft = maxScroll > 1 && el.scrollLeft > 1;
		desktopAgentsFadeRight = maxScroll > 1 && el.scrollLeft < maxScroll - 1;
	}

	function updateMobAgentsFade(): void {
		const el = mobAgentsEl;
		if (!el) {
			mobAgentsFadeLeft = false;
			mobAgentsFadeRight = false;
			return;
		}
		const maxScroll = el.scrollWidth - el.clientWidth;
		mobAgentsFadeLeft = maxScroll > 1 && el.scrollLeft > 1;
		mobAgentsFadeRight = maxScroll > 1 && el.scrollLeft < maxScroll - 1;
	}

	function updateSlashFade(): void {
		const el = slashListEl;
		if (!el) {
			slashFadeBottom = false;
			return;
		}
		const maxScroll = el.scrollHeight - el.clientHeight;
		slashFadeBottom = maxScroll > 2 && el.scrollTop < maxScroll - 2;
	}

	function updateSkillFade(): void {
		const el = skillListEl;
		if (!el) {
			skillFadeBottom = false;
			return;
		}
		const maxScroll = el.scrollHeight - el.clientHeight;
		skillFadeBottom = maxScroll > 2 && el.scrollTop < maxScroll - 2;
	}

	function updateDesktopModelFade(): void {
		const el = modelListEl;
		if (!el) {
			desktopModelFadeBottom = false;
			return;
		}
		const maxScroll = el.scrollHeight - el.clientHeight;
		desktopModelFadeBottom = maxScroll > 2 && el.scrollTop < maxScroll - 2;
	}

	function updateMobModelFade(): void {
		const el = mobModelListEl;
		if (!el) {
			mobModelFadeBottom = false;
			return;
		}
		const maxScroll = el.scrollHeight - el.clientHeight;
		mobModelFadeBottom = maxScroll > 2 && el.scrollTop < maxScroll - 2;
	}

	function updateMobSheetFade(): void {
		const el = mobSheetBodyEl;
		if (!el) {
			mobSheetFadeBottom = false;
			return;
		}
		const maxScroll = el.scrollHeight - el.clientHeight;
		mobSheetFadeBottom = maxScroll > 2 && el.scrollTop < maxScroll - 2;
	}

	$effect(() => {
		if (!slashOpen || !slashListEl) {
			slashFadeBottom = false;
			return;
		}
		void slashMatches.length;
		const el = slashListEl;
		const raf = requestAnimationFrame(updateSlashFade);
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(updateSlashFade);
		ro.observe(el);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	$effect(() => {
		if (!skillOpen || !skillListEl) {
			skillFadeBottom = false;
			return;
		}
		void skillMatches.length;
		const el = skillListEl;
		const raf = requestAnimationFrame(updateSkillFade);
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(updateSkillFade);
		ro.observe(el);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	$effect(() => {
		if (openMenu !== 'agent' || !modelListEl) {
			desktopModelFadeBottom = false;
			return;
		}
		void filteredModels.visible.length;
		const el = modelListEl;
		const raf = requestAnimationFrame(updateDesktopModelFade);
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(updateDesktopModelFade);
		ro.observe(el);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	$effect(() => {
		if (openMenu !== 'mobile_settings') {
			mobAgentsFadeLeft = false;
			mobAgentsFadeRight = false;
			mobModelFadeBottom = false;
			mobSheetFadeBottom = false;
			return;
		}
		void availableAgents.length;
		void filteredModels.visible.length;
		const raf = requestAnimationFrame(() => {
			updateMobAgentsFade();
			updateMobModelFade();
			updateMobSheetFade();
		});
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(() => {
			updateMobAgentsFade();
			updateMobModelFade();
			updateMobSheetFade();
		});
		if (mobAgentsEl) ro.observe(mobAgentsEl);
		if (mobModelListEl) ro.observe(mobModelListEl);
		if (mobSheetBodyEl) ro.observe(mobSheetBodyEl);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	$effect(() => {
		if (openMenu !== 'agent' || !desktopAgentsEl) {
			desktopAgentsFadeLeft = false;
			desktopAgentsFadeRight = false;
			return;
		}
		void availableAgents.length;
		const el = desktopAgentsEl;
		const raf = requestAnimationFrame(updateDesktopAgentsFade);
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(updateDesktopAgentsFade);
		ro.observe(el);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	function closeAllPopovers(): void {
		openMenu = null;
		mentionActive = false;
		modelQuery = '';
		modelListNavActive = false;
	}

	function focusDesktopPicker(): void {
		if (isMobile) return;
		requestAnimationFrame(() => {
			if (openMenu !== 'agent') return;
			if (modelSearchEl) {
				modelSearchEl.focus();
			} else if (modelListEl) {
				modelListEl.focus({ preventScroll: true });
			}
		});
	}

	function scrollHighlightedModelIntoView(): void {
		requestAnimationFrame(() => {
			const row = modelListEl?.querySelector<HTMLElement>('[data-model-highlighted="true"]');
			row?.scrollIntoView({ block: 'nearest' });
		});
	}

	function initialPickerAgent(): AgentKind {
		return (
			availableAgents.find((a) => a.kind === currentAgent && a.installed)?.kind ??
			availableAgents.find((a) => a.installed)?.kind ??
			currentAgent
		);
	}

	function toggleAgentPicker(): void {
		mentionActive = false;
		if (openMenu === 'agent') {
			openMenu = null;
			modelQuery = '';
			modelListNavActive = false;
			return;
		}
		pickerAgentKind = initialPickerAgent();
		modelQuery = '';
		modelHighlightIdx = 0;
		modelListNavActive = false;
		openMenu = 'agent';
		focusDesktopPicker();
	}

	function toggleMobileSettings(): void {
		mentionActive = false;
		if (openMenu === 'mobile_settings') {
			openMenu = null;
			modelQuery = '';
			modelListNavActive = false;
			return;
		}
		pickerAgentKind = initialPickerAgent();
		modelQuery = '';
		modelHighlightIdx = 0;
		modelListNavActive = false;
		openMenu = 'mobile_settings';
	}

	function selectPickerAgent(ag: AgentOption): void {
		if (!ag.installed) return;
		pickerAgentKind = ag.kind;
		modelQuery = '';
		modelHighlightIdx = 0;
		modelListNavActive = false;
		if (modelListEl) {
			modelListEl.scrollTop = 0;
		}
		if (!isMobile && openMenu === 'agent') {
			focusDesktopPicker();
		}
	}

	function handleWindowClick(e: MouseEvent): void {
		if (!openMenu && !mentionActive && !slashOpen && !skillOpen) return;
		if (openMenu === 'mobile_settings') return; // Handled by sheet scrim
		if (rootEl && e.target instanceof Node && !rootEl.contains(e.target)) {
			closeAllPopovers();
			if (slashOpen) slashDismissedDraft = workspaceStore.composerDraft;
			if (skillOpen) skillDismissedDraft = workspaceStore.composerDraft;
		}
	}

	function handleWindowKeyDown(e: KeyboardEvent): void {
		if (openMenu === 'agent') {
			const items = filteredModels.visible;
			if (e.key === 'ArrowDown') {
				e.preventDefault();
				if (items.length > 0) {
					modelListNavActive = true;
					modelHighlightIdx = (modelHighlightIdx + 1) % items.length;
					if (document.activeElement instanceof HTMLElement && document.activeElement.closest('.mp-agents')) {
						(modelSearchEl ?? modelListEl)?.focus({ preventScroll: true });
					}
					scrollHighlightedModelIntoView();
				}
				return;
			}
			if (e.key === 'ArrowUp') {
				e.preventDefault();
				if (items.length > 0) {
					modelListNavActive = true;
					modelHighlightIdx = (modelHighlightIdx - 1 + items.length) % items.length;
					if (document.activeElement instanceof HTMLElement && document.activeElement.closest('.mp-agents')) {
						(modelSearchEl ?? modelListEl)?.focus({ preventScroll: true });
					}
					scrollHighlightedModelIntoView();
				}
				return;
			}
			if (e.key === 'Enter') {
				const targetEl = e.target instanceof HTMLElement ? e.target : null;
				if (targetEl?.closest('.mp-search-clear')) {
					return;
				}
				const agentTab = targetEl?.closest<HTMLButtonElement>('.mp-agent-tab');
				if (agentTab && !modelListNavActive && !agentTab.classList.contains('is-active')) {
					return;
				}
				e.preventDefault();
				const chosen = items[modelHighlightIdx];
				if (chosen && pickerAgent) {
					void pickModelGroup(pickerAgent.kind, chosen);
				}
				return;
			}
			if (e.key === 'Escape') {
				e.preventDefault();
				if (modelQuery.length > 0) {
					modelQuery = '';
					modelHighlightIdx = 0;
					modelSearchEl?.focus();
				} else {
					openMenu = null;
					agentPickerBtnEl?.focus();
				}
				return;
			}
		}

		if (e.key !== 'Escape') return;
		if (openMenu === 'mobile_settings' && modelQuery.length > 0) {
			e.preventDefault();
			modelQuery = '';
			modelHighlightIdx = 0;
			return;
		}
		if (openMenu || mentionActive) {
			e.preventDefault();
			closeAllPopovers();
		}
	}

	function checkMentionTrigger(): void {
		if (!textareaEl) return;
		const pos = textareaEl.selectionStart ?? 0;
		const before = workspaceStore.composerDraft.slice(0, pos);
		const match = /(^|\s)@([^\s@]*)$/.exec(before);
		if (!match) {
			mentionActive = false;
			mentionStart = -1;
			return;
		}
		openMenu = null;
		const query = match[2] ?? '';
		mentionStart = pos - query.length - 1;
		mentionQuery = query;
		mentionActive = true;
		mentionIndex = 0;

		if (mentionTimer) clearTimeout(mentionTimer);
		mentionTimer = setTimeout(() => {
			void fetchFiles(query);
		}, 120);
	}

	async function fetchFiles(q: string): Promise<void> {
		const slug = workspaceStore.activeMachineSlug;
		if (!slug) return;
		mentionAbort?.abort();
		mentionAbort = new AbortController();
		try {
			const res = await api.searchFiles(
				slug,
				{
					worktree: currentWorktree?.path || undefined,
					q: q || undefined
				},
				mentionAbort.signal
			);
			mentionResults = rankFiles(res.files).slice(0, 12);
			mentionIndex = 0;
		} catch {
			// Ignore aborted or failed lookup
		}
	}

	function triggerMentionFromButton(): void {
		openMenu = null;
		const current = workspaceStore.composerDraft;
		const needsSpace = current.length > 0 && !/\s$/.test(current);
		workspaceStore.composerDraft = `${current}${needsSpace ? ' ' : ''}@`;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			const len = workspaceStore.composerDraft.length;
			textareaEl.focus();
			textareaEl.setSelectionRange(len, len);
			checkMentionTrigger();
		});
	}

	function insertMention(filePath: string): void {
		if (!textareaEl || mentionStart < 0) return;
		const pos = textareaEl.selectionStart ?? workspaceStore.composerDraft.length;
		const before = workspaceStore.composerDraft.slice(0, mentionStart);
		const after = workspaceStore.composerDraft.slice(pos);
		const insertion = `@${filePath} `;
		workspaceStore.composerDraft = `${before}${insertion}${after}`;
		if (!mentionedFiles.includes(filePath)) {
			mentionedFiles = [...mentionedFiles, filePath];
		}
		mentionActive = false;
		mentionStart = -1;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			const cursor = before.length + insertion.length;
			textareaEl.focus();
			textareaEl.setSelectionRange(cursor, cursor);
		});
	}

	async function executeSlash(cmd: SlashCommand, arg = '', fromMenu = false): Promise<void> {
		slashDismissedDraft = null;
		if (fromMenu && cmd.insertOnPick && !arg.trim()) {
			workspaceStore.composerDraft = `${cmd.name} `;
			requestAnimationFrame(() => {
				if (!textareaEl) return;
				const len = workspaceStore.composerDraft.length;
				textareaEl.focus();
				textareaEl.setSelectionRange(len, len);
			});
			return;
		}
		openMenu = null;
		workspaceStore.composerDraft = '';
		try {
			await cmd.run(arg);
		} catch (err) {
			toast.error(err instanceof Error ? err.message : `Command ${cmd.name} failed`);
		}
	}

	async function submit(forcedMode?: 'send' | 'steer' | 'queue'): Promise<void> {
		const raw = workspaceStore.composerDraft.trim();
		const outgoingAtts: AttachmentRef[] = readyAttachments.map((a) => ({
			id: a.id,
			name: a.name,
			kind: a.kind,
			path: a.path,
			mime: a.mime,
			size: a.size ?? a.size_bytes,
			size_bytes: a.size_bytes ?? a.size,
			is_image: a.is_image,
			preview_url: a.preview_url || a.url,
			url: a.url || a.preview_url,
			width: a.width,
			height: a.height
		}));
		if (!raw && outgoingAtts.length === 0) return;

		// Handle ephemeral side questions (/btw, /aside, /side) BEFORE sendingMessage
		// guards so they work even while the main thread is busy or streaming.
		if (raw && outgoingAtts.length === 0) {
			const parsed = parseSlashInput(raw);
			if (parsed) {
				if (parsed.cmdToken === '/') {
					slashDismissedDraft = null;
					textareaEl?.focus();
					return;
				}
				const exactSlash = findExactSlashCommand(allSlashCommands, parsed.cmdToken);
				if (exactSlash && isAsideCommandToken(parsed.cmdToken)) {
					if (workspaceStore.wakingState || workspaceStore.wakeError) return;
					closeAllPopovers();
					await executeSlash(exactSlash, parsed.arg, false);
					return;
				}
			}
		}

		if (
			workspaceStore.sendingMessage ||
			workspaceStore.wakingState ||
			workspaceStore.wakeError ||
			hasUploadingAttachment ||
			hasErrorAttachment
		)
			return;

		closeAllPopovers();

		if (raw && outgoingAtts.length === 0) {
			if (raw.startsWith('!') && raw.length > 1) {
				const shellCmd = raw.slice(1).trim();
				if (shellCmd) {
					workspaceStore.composerDraft = '';
					try {
						await workspaceStore.runShellCommand(shellCmd);
					} catch (err) {
						toast.error(err instanceof Error ? err.message : 'Shell command failed');
					}
					return;
				}
			}
			const parsed = parseSlashInput(raw);
			if (parsed) {
				const exactSlash = findExactSlashCommand(allSlashCommands, parsed.cmdToken);
				if (exactSlash) {
					await executeSlash(exactSlash, parsed.arg, false);
					return;
				}
			}
		}

		const mode = forcedMode ?? (isStreaming ? submitStrategy : 'send');
		const mentions = mentionedFiles.filter((f) => raw.includes(`@${f}`));
		try {
			if (!activeThread) {
				await workspaceStore.createThread({
					agent: currentAgent,
					model: currentModel || undefined,
					effort: currentEffort,
					worktree: currentWorktree?.path || undefined,
					access_mode: draftAccess,
					prompt: raw,
					mentions: mentions.length > 0 ? mentions : undefined,
					attachments: outgoingAtts.length > 0 ? outgoingAtts : undefined
				});
			} else {
				await workspaceStore.sendMessage(raw, {
					mode,
					effort: currentEffort,
					mentions: mentions.length > 0 ? mentions : undefined,
					attachments: outgoingAtts.length > 0 ? outgoingAtts : undefined
				});
			}
			mentionedFiles = [];
			mentionActive = false;
			dismissComposerAlert();
		} catch (err) {
			const msg = err instanceof Error ? err.message : 'Failed to send message';
			if (/attachment.*(?:not found|expired)/i.test(msg)) {
				for (const att of readyAttachments) {
					workspaceStore.removeComposerAttachment(att.local_id);
				}
				showComposerAlert('Attachments expired after 24 hours and were removed. Re-attach to send.');
			} else {
				showComposerAlert(msg);
			}
		}
	}

	function handleKeyDown(e: KeyboardEvent): void {
		if (
			e.altKey &&
			!e.metaKey &&
			!e.ctrlKey &&
			!e.shiftKey &&
			e.key === 'ArrowUp' &&
			workspaceStore.composerDraft.trim() === '' &&
			attachments.length === 0 &&
			(activeThread?.queue.length ?? 0) > 0
		) {
			e.preventDefault();
			e.stopPropagation();
			void workspaceStore.recallLatestQueued();
			return;
		}
		if (mentionActive && mentionResults.length > 0) {
			if (e.key === 'ArrowDown') {
				e.preventDefault();
				mentionIndex = (mentionIndex + 1) % mentionResults.length;
				return;
			}
			if (e.key === 'ArrowUp') {
				e.preventDefault();
				mentionIndex = (mentionIndex - 1 + mentionResults.length) % mentionResults.length;
				return;
			}
			if (e.key === 'Enter' || e.key === 'Tab') {
				e.preventDefault();
				const file = mentionResults[mentionIndex];
				if (file) insertMention(file);
				return;
			}
			if (e.key === 'Escape') {
				e.preventDefault();
				mentionActive = false;
				return;
			}
		}

		if (slashOpen && slashMatches.length > 0) {
			if (e.key === 'ArrowDown') {
				e.preventDefault();
				slashIndex = (slashIndex + 1) % slashMatches.length;
				scrollActiveSlashIntoView();
				return;
			}
			if (e.key === 'ArrowUp') {
				e.preventDefault();
				slashIndex = (slashIndex - 1 + slashMatches.length) % slashMatches.length;
				scrollActiveSlashIntoView();
				return;
			}
			if (e.key === 'Escape') {
				e.preventDefault();
				if (workspaceStore.composerDraft.trim() === '/') {
					workspaceStore.composerDraft = '';
					caretPos = 0;
				} else {
					slashDismissedDraft = workspaceStore.composerDraft;
				}
				return;
			}
			if (e.key === 'Tab') {
				e.preventDefault();
				const cmd = slashMatches[slashIndex];
				if (cmd) {
					slashDismissedDraft = null;
					const next = cmd.insertOnPick || cmd.argHint ? `${cmd.name} ` : cmd.name;
					workspaceStore.composerDraft = next;
					caretPos = next.length;
				}
				return;
			}
			if (e.key === 'Enter' && !e.shiftKey) {
				e.preventDefault();
				const cmd = slashMatches[slashIndex];
				if (cmd) void executeSlash(cmd, '', true);
				return;
			}
		}

		if (skillOpen && skillMatches.length > 0) {
			if (e.key === 'ArrowDown') {
				e.preventDefault();
				skillIndex = (skillIndex + 1) % skillMatches.length;
				scrollActiveSkillIntoView();
				return;
			}
			if (e.key === 'ArrowUp') {
				e.preventDefault();
				skillIndex = (skillIndex - 1 + skillMatches.length) % skillMatches.length;
				scrollActiveSkillIntoView();
				return;
			}
			if (e.key === 'Escape') {
				e.preventDefault();
				skillDismissedDraft = workspaceStore.composerDraft;
				return;
			}
			if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
				e.preventDefault();
				const sk = skillMatches[skillIndex];
				if (sk) insertDollarSkill(sk);
				return;
			}
		}

		if (e.key === 'Escape' && (openMenu || mentionActive)) {
			e.preventDefault();
			closeAllPopovers();
			return;
		}

		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			void submit(isStreaming ? 'steer' : 'send');
			return;
		}

		if (e.key === 'Enter' && !e.shiftKey && !isMobile) {
			e.preventDefault();
			void submit();
		}
	}

	async function pickModelGroup(agent: AgentKind, group: ModelVariantGroup): Promise<void> {
		const preferred = agent === currentAgent ? currentEffort : undefined;
		const resolved = resolveVariantForEffort(group, preferred);
		if (openMenu !== 'mobile_settings') {
			openMenu = null;
			modelQuery = '';
			modelListNavActive = false;
		}
		workspaceStore.setDraftAgentModel(agent, resolved.model.id);
		if (activeThread) {
			try {
				await workspaceStore.updateThreadSettings({
					agent,
					model: resolved.model.id,
					...(resolved.effort ? { effort: resolved.effort } : {})
				});
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'Failed to switch model');
			}
		} else if (resolved.effort) {
			await workspaceStore.setEffort(resolved.effort);
		}
	}

	async function pickWorktree(path: string): Promise<void> {
		if (openMenu !== 'mobile_settings') openMenu = null;
		if (activeThread) {
			try {
				await workspaceStore.updateThreadSettings({ worktree: path });
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'Failed to switch branch');
			}
		} else {
			await workspaceStore.refreshGit(path);
		}
	}

	async function pickAccess(mode: AccessMode): Promise<void> {
		if (openMenu !== 'mobile_settings') openMenu = null;
		draftAccess = mode;
		if (activeThread) {
			try {
				await workspaceStore.updateThreadSettings({ access_mode: mode });
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'Failed to update mode');
			}
		}
	}

	let currentVariantHit = $derived.by(() => {
		const opt = availableAgents.find((a) => a.kind === currentAgent);
		return findModelVariantGroup(opt, currentModel);
	});

	let nonDefaultEffortLabel = $derived.by(() => {
		const hit = currentVariantHit;
		if (hit?.group.variants && hit.effort) {
			const def = hit.group.defaultEffort ?? hit.group.effortLevels[0];
			return hit.effort !== def ? formatPickerEffortLabel(hit.effort, hit.group) : '';
		}
		const eff = currentEffort;
		const opt = currentModelOption;
		if (!eff || !opt?.effort_levels?.length) return '';
		const def = opt.default_effort ?? opt.effort_levels[0];
		return eff !== def ? formatEffortLabel(eff) : '';
	});

	let agentDisplay = $derived.by(() => {
		const opt = availableAgents.find((a) => a.kind === currentAgent);
		const agentLabel = opt?.label ?? currentAgent;
		const modelLabel = currentVariantHit?.group.variants
			? currentVariantHit.group.label
			: formatModelName(currentModel, opt ? [opt] : undefined);
		const base = modelLabel ? `${agentLabel} · ${modelLabel}` : agentLabel;
		return nonDefaultEffortLabel ? `${base} · ${nonDefaultEffortLabel}` : base;
	});

	let modelShortDisplay = $derived.by(() => {
		const opt = availableAgents.find((a) => a.kind === currentAgent);
		const base =
			(currentVariantHit?.group.variants
				? currentVariantHit.group.label
				: formatModelName(currentModel, opt ? [opt] : undefined)) ||
			opt?.label ||
			currentAgent;
		return nonDefaultEffortLabel ? `${base} (${nonDefaultEffortLabel})` : base;
	});

	let accessLabel = $derived(
		ACCESS_MODES.find((m) => m.id === currentAccess)?.label ?? 'YOLO'
	);

	let activeMachine = $derived(workspaceStore.activeMachine);
	let isRestingMachine = $derived(
		Boolean(activeMachine && activeMachine.state === 'running' && activeMachine.resting)
	);
	let isStoppedMachine = $derived(
		Boolean(
			activeMachine && (activeMachine.state === 'stopped' || activeMachine.state === 'destroyed')
		)
	);

	let placeholderText = $derived.by(() => {
		if (armedAside) return 'Ask a read-only side question…';
		if (isStreaming) return 'Send next or interrupt…';
		if (isRestingMachine && machineSlug) return `Send to wake ${machineSlug}…`;
		if (isStoppedMachine && machineSlug) return `Start ${machineSlug} to send a message…`;
		if (machineSlug) return `Ask ${machineSlug} anything…`;
		return 'Ask anything…';
	});

	let isShellDraft = $derived(workspaceStore.composerDraft.trimStart().startsWith('!'));

	let contextWindowLimit = $derived.by(() => {
		const m = (currentModel || '').toLowerCase();
		if (m.includes('gemini') || m.includes('orchestrator') || m.includes('claude-opus-5') || m.includes('claude-sonnet-5')) {
			return 1_000_000;
		}
		return 200_000;
	});

	let activeContextTokens = $derived(activeThread?.context_tokens ?? 0);
	let contextPct = $derived(
		activeContextTokens > 0 ? Math.min(100, Math.round((activeContextTokens / contextWindowLimit) * 100)) : 0
	);
	let contextTone = $derived<'normal' | 'warn' | 'crit'>(
		contextPct >= 85 ? 'crit' : contextPct >= 70 ? 'warn' : 'normal'
	);

	function formatCompactTokens(n: number): string {
		if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
		if (n >= 1_000) return `${Math.round(n / 1_000)}k`;
		return String(n);
	}

	let hasDraft = $derived(
		workspaceStore.composerDraft.trim().length > 0 || attachments.length > 0
	);

	let activeAccessMode = $derived(
		ACCESS_MODES.find((m) => m.id === currentAccess) ?? ACCESS_MODES[0]
	);

	let canSubmit = $derived.by(() => {
		if (workspaceStore.wakingState || workspaceStore.wakeError) return false;
		if (armedAside) {
			return armedAside.question.length > 0;
		}
		return (
			(workspaceStore.composerDraft.trim().length > 0 || readyAttachments.length > 0) &&
			!hasUploadingAttachment &&
			!hasErrorAttachment &&
			!workspaceStore.sendingMessage
		);
	});
</script>

<svelte:window onclick={handleWindowClick} onkeydown={handleWindowKeyDown} />

<div
	class="composer-wrap"
	class:is-hero={hero}
	bind:this={rootEl}
	role="presentation"
	ondragenter={handleDragEnter}
	ondragover={handleDragOver}
	ondragleave={handleDragLeave}
	ondrop={handleDrop}
>
	<input
		bind:this={fileInputEl}
		type="file"
		multiple
		class="sr-file-input"
		aria-hidden="true"
		tabindex="-1"
		onchange={handleFileInputChange}
	/>
	{#if mentionActive}
		<div class="composer-pop ws-scroll" role="listbox" aria-label="Mention file">
			<div class="pop-head">
				<span>Files</span>
				{#if mentionQuery}
					<span class="ws-mono">@{mentionQuery}</span>
				{/if}
			</div>
			{#if mentionResults.length === 0}
				<div class="pop-empty">No matching files</div>
			{:else}
				{#each mentionResults as file, i (file)}
					<button
						type="button"
						role="option"
						aria-selected={i === mentionIndex}
						class="pop-row ws-mono ws-interactive"
						class:is-active={i === mentionIndex}
						onpointerdown={(e) => e.preventDefault()}
						onclick={() => insertMention(file)}
					>
						<Icons name="file" size={12} />
						<span class="pop-path">{file}</span>
					</button>
				{/each}
			{/if}
		</div>
	{:else if slashOpen}
		<div
			class="composer-pop composer-pop--slash"
			role="listbox"
			aria-label="Quick commands"
		>
			<div class="pop-head">
				<span>Commands</span>
				<span class="pop-head-right">
					<span class="pop-head-hint">{isMobile ? 'Tap to pick' : 'Tab to complete · Enter to run'}</span>
					{#if availableSkills.length > 0}
						<button
							type="button"
							class="pop-head-switch ws-mono ws-interactive"
							onpointerdown={(e) => e.preventDefault()}
							onclick={() => switchSlashToSkills()}
						>
							{isMobile ? '$' : '$ for skills'}
						</button>
					{/if}
				</span>
			</div>
			<div
				bind:this={slashListEl}
				class="pop-list ws-scroll"
				class:ws-scroll-fade-b={slashFadeBottom}
				onscroll={updateSlashFade}
			>
				{#each slashMatches as cmd, i (cmd.name)}
					{#if showSlashCategories && (i === 0 || slashMatches[i - 1]?.category !== cmd.category)}
						<div class="pop-group-label" role="presentation">{SLASH_CATEGORY_LABELS[cmd.category]}</div>
					{/if}
					<button
						type="button"
						role="option"
						aria-selected={i === slashIndex}
						data-slash-active={i === slashIndex ? 'true' : undefined}
						class="pop-row pop-row--slash ws-interactive"
						class:is-active={i === slashIndex}
						onpointerdown={(e) => e.preventDefault()}
						onmouseenter={() => {
							slashIndex = i;
						}}
						onclick={() => void executeSlash(cmd, '', true)}
					>
						<span class="pop-cmd-wrap">
							<span class="ws-mono pop-cmd">
								{cmd.name}{#if cmd.argHint}<span class="pop-arg"> {cmd.argHint}</span>{/if}
							</span>
							{#if cmd.aliases && cmd.aliases.length > 0}
								<span class="ws-mono pop-aliases">{cmd.aliases.join(' · ')}</span>
							{/if}
						</span>
						<span class="pop-desc">{cmd.description}</span>
						{#if cmd.source}
							<span class="pop-tag">{formatSlashSourceLabel(cmd.source)}</span>
						{/if}
					</button>
				{/each}
			</div>
		</div>
	{:else if skillOpen}
		<div
			class="composer-pop composer-pop--slash composer-pop--skill"
			role="listbox"
			aria-label="Skills"
		>
			<div class="pop-head">
				<span>Skills</span>
				<span class="pop-head-hint">{isMobile ? 'Tap to insert' : 'Tab or Enter to insert'}</span>
			</div>
			<div
				bind:this={skillListEl}
				class="pop-list ws-scroll"
				class:ws-scroll-fade-b={skillFadeBottom}
				onscroll={updateSkillFade}
			>
				{#each skillMatches as skill, i (skill.name)}
					<button
						type="button"
						role="option"
						aria-selected={i === skillIndex}
						data-skill-active={i === skillIndex ? 'true' : undefined}
						class="pop-row pop-row--slash pop-row--skill ws-interactive"
						class:is-active={i === skillIndex}
						onpointerdown={(e) => e.preventDefault()}
						onmouseenter={() => {
							skillIndex = i;
						}}
						onclick={() => insertDollarSkill(skill)}
					>
						<span class="pop-cmd-wrap">
							<span class="ws-mono pop-cmd">
								${skill.name}{#if skill.arg_hint}<span class="pop-arg"> {skill.arg_hint}</span>{/if}
							</span>
						</span>
						<span class="pop-desc">{skill.description || 'Use skill'}</span>
						{#if skill.source}
							<span class="pop-tag">{formatSlashSourceLabel(skill.source)}</span>
						{/if}
					</button>
				{/each}
			</div>
		</div>
	{/if}

	{#if referencedSkills.length > 0}
		<div class="composer-skills-strip" role="region" aria-label="Active skills">
			{#each referencedSkills as sk (sk.name)}
				<span class="composer-skill-chip" title={sk.description || sk.name}>
					<span class="composer-skill-name ws-mono">${sk.name}</span>
					<button
						type="button"
						class="composer-skill-remove ws-interactive"
						aria-label={`Remove $${sk.name}`}
						onclick={() => removeReferencedSkill(sk.name)}
					>
						<Icons name="x" size={11} />
					</button>
				</span>
			{/each}
		</div>
	{/if}

	{#if armedAside}
		<div class="composer-aside-armed" role="status" aria-live="polite">
			<span class="composer-aside-lead">
				<span class="composer-aside-pill ws-mono">{armedAside.token}</span>
				<span class="composer-aside-text">
					{isStreaming
						? 'Read-only · runs alongside turn'
						: 'Read-only · not saved to thread'}
				</span>
			</span>
			<button
				type="button"
				class="composer-aside-cancel ws-interactive"
				aria-label="Cancel side question mode"
				onclick={clearArmedAside}
			>
				Cancel
			</button>
		</div>
	{/if}

	{#if workspaceStore.freshSessionArmed}
		<div class="composer-fresh" role="status">
			<span class="composer-fresh-lead">
				<Icons name="refresh" size={12} />
				<span>Next message starts a fresh session. Earlier messages stay visible.</span>
			</span>
			<button
				type="button"
				class="composer-fresh-undo ws-interactive"
				onclick={() => workspaceStore.clearFreshSession()}
			>
				Keep session
			</button>
		</div>
	{/if}

	{#if composerAlert}
		<div class="composer-alert" role="alert">
			<span class="composer-alert-lead">
				<Icons name="alert" size={13} />
				<span>{composerAlert}</span>
			</span>
			<button
				type="button"
				class="composer-alert-dismiss ws-interactive"
				aria-label="Dismiss alert"
				onclick={dismissComposerAlert}
			>
				<Icons name="x" size={12} />
			</button>
		</div>
	{/if}

	<div class="composer-box composer-frame" class:is-drop-active={isDropActive}>
		{#if !isMobile && openMenu === 'agent'}
			<div class="mp-popover" role="dialog" aria-label="Choose agent and model">
				{#if availableAgents.length === 0}
					<div class="mp-empty">
						{workspaceStore.initialized ? 'No agents available' : 'Loading models…'}
					</div>
				{:else}
					<!-- Zone 1: Horizontal agent switcher strip -->
					<div
						bind:this={desktopAgentsEl}
						class="mp-agents"
						class:has-fade-left={desktopAgentsFadeLeft}
						class:has-fade-right={desktopAgentsFadeRight}
						role="tablist"
						aria-label="Agents"
						onscroll={updateDesktopAgentsFade}
					>
						{#each availableAgents as ag (ag.kind)}
							{@const isTabActive = pickerAgent?.kind === ag.kind}
							<button
								type="button"
								role="tab"
								aria-selected={isTabActive}
								aria-disabled={!ag.installed}
								disabled={!ag.installed}
								class="mp-agent-tab ws-interactive"
								class:is-active={isTabActive}
								title={ag.installed ? ag.label : `${ag.label} is not installed`}
								onfocus={() => {
									modelListNavActive = false;
								}}
								onclick={() => selectPickerAgent(ag)}
							>
								<span>{ag.label}</span>
							</button>
						{/each}
					</div>

					<!-- Zone 2a: Conditional search input (> 8 models) -->
					{#if showModelSearch}
						<div class="mp-search-wrap">
							<span class="mp-search-ico" aria-hidden="true">
								<Icons name="search" size={13} />
							</span>
							<input
								bind:this={modelSearchEl}
								type="search"
								class="mp-search-input"
								placeholder={`Filter ${groupedPickerModels.length} models…`}
								aria-label={`Filter ${pickerAgent?.label ?? 'agent'} models`}
								autocomplete="off"
								spellcheck="false"
								bind:value={modelQuery}
								oninput={() => {
									modelHighlightIdx = 0;
									if (modelListEl) modelListEl.scrollTop = 0;
								}}
							/>
							{#if modelQuery.length > 0}
								<button
									type="button"
									class="mp-search-clear ws-interactive"
									aria-label="Clear filter"
									onclick={() => {
										modelQuery = '';
										modelHighlightIdx = 0;
										modelSearchEl?.focus();
									}}
								>
									<Icons name="x" size={12} />
								</button>
							{/if}
						</div>
					{/if}

					<!-- Zone 2b: Fast capped model list -->
					<div
						bind:this={modelListEl}
						tabindex="-1"
						class="mp-list ws-scroll"
						class:ws-scroll-fade-b={desktopModelFadeBottom}
						role="listbox"
						aria-label={`${pickerAgent?.label ?? 'Agent'} models`}
						onscroll={updateDesktopModelFade}
					>
						{#if filteredModels.visible.length === 0}
							<div class="mp-empty">
								{trimmedModelQuery ? 'No matching models' : 'No models available'}
							</div>
						{:else}
							{#each filteredModels.visible as g, idx (g.key)}
								{@const isSelected = isGroupSelected(g, pickerAgent)}
								{@const isHighlighted = idx === modelHighlightIdx}
								{@const meta = groupRowMeta(g)}
								{#if !trimmedModelQuery && pickerHasMainSection && idx > 0 && isMainTierGroup(filteredModels.visible[idx - 1], pickerAgent) && !isMainTierGroup(g, pickerAgent)}
									<div class="mp-section-div" role="separator"></div>
								{/if}
								<button
									type="button"
									role="option"
									aria-selected={isSelected}
									data-model-highlighted={isHighlighted ? 'true' : undefined}
									class="mp-row ws-interactive"
									class:is-selected={isSelected}
									class:is-highlighted={isHighlighted}
									onfocus={() => {
										modelHighlightIdx = idx;
										modelListNavActive = true;
									}}
									onmouseenter={() => {
										modelHighlightIdx = idx;
									}}
									onclick={() => {
										if (pickerAgent) {
											void pickModelGroup(pickerAgent.kind, g);
										}
									}}
								>
									<span class="mp-label" title={g.defaultModel.id}>{groupRowLabel(g)}</span>
									<span class="mp-trail">
										{#if meta}
											<span class="mp-meta">{meta}</span>
										{/if}
										{#if isSelected}
											<span class="mp-check" aria-hidden="true">
												<Icons name="check" size={12} />
											</span>
										{/if}
									</span>
								</button>
							{/each}
						{/if}
					</div>

					{#if filteredModels.hasMore}
						<div class="mp-footer ws-tabular">
							Showing {filteredModels.visible.length} of {filteredModels.total}. Type to filter.
						</div>
					{/if}

					{#if pickerEffortLevels.length > 0}
						{@const activeEff =
							pickerAgent?.kind === currentAgent &&
							pickerEffortGroup &&
							isGroupSelected(pickerEffortGroup, pickerAgent)
								? (currentEffort ?? pickerEffortGroup.defaultEffort ?? pickerEffortLevels[0])
								: (pickerEffortGroup?.defaultEffort ?? pickerEffortLevels[0])}
						<div class="mp-effort-footer">
							<span class="mp-effort-label">Effort</span>
							<div class="mp-effort-seg" role="group" aria-label="Reasoning effort">
								{#each pickerEffortLevels as lvl (lvl)}
									<button
										type="button"
										class="mp-effort-btn ws-interactive"
										class:is-selected={activeEff === lvl}
										aria-pressed={activeEff === lvl}
										onclick={() => void pickEffort(lvl)}
									>
										{formatPickerEffortLabel(lvl, pickerEffortGroup)}
									</button>
								{/each}
							</div>
						</div>
					{/if}
				{/if}
			</div>
		{/if}
		{#if isDropActive}
			<div class="drop-bar" role="status" aria-live="polite">
				<Icons name="paperclip" size={13} />
				<span>Drop files to attach</span>
			</div>
		{/if}

		{#if attachments.length > 0}
			<div class="att-strip" aria-label="Attached files">
				{#each attachments as att (att.local_id)}
					{@const isImg = isSafeImageAttachment(att)}
					{@const thumbSrc =
						att.upload_state === 'ready'
							? att.preview_url || att.url || ''
							: att.data_url || att.preview_url || att.url || ''}
					{@const showThumb = isImg && Boolean(thumbSrc) && !failedThumbIds[att.local_id]}
					{@const sizeLabel = formatBytes(att.size_bytes ?? att.size)}
					<div
						class="att-chip"
						class:att-chip--image={isImg}
						class:att-chip--file={!isImg}
						class:is-uploading={att.upload_state === 'uploading'}
						class:is-error={att.upload_state === 'error'}
					>
						{#if showThumb && att.upload_state === 'ready' && onPreviewImage}
							<button
								type="button"
								class="att-thumb-btn ws-interactive"
								aria-label={`View ${att.name}`}
								onclick={(e) => openComposerLightbox(att, e.currentTarget)}
							>
								<img
									class="att-thumb"
									src={thumbSrc}
									alt={att.name}
									onerror={() => handleThumbError(att)}
								/>
							</button>
						{:else if showThumb}
							<img
								class="att-thumb"
								src={thumbSrc}
								alt={att.name}
								onerror={() => handleThumbError(att)}
							/>
						{:else}
							<span class="att-file-tile" aria-hidden="true">
								<Icons name={isImg ? 'camera' : 'file'} size={16} />
							</span>
						{/if}
						<div class="att-meta">
							<span class="att-name" title={att.name}>{att.name}</span>
							{#if att.upload_state === 'error'}
								<span class="att-err-row">
									<span class="att-err-text">Upload failed</span>
									<button
										type="button"
										class="att-retry ws-interactive"
										onclick={() => retryAttachment(att)}
									>
										Retry
									</button>
								</span>
							{:else if sizeLabel}
								<span class="att-size ws-tabular">{sizeLabel}</span>
							{/if}
						</div>
						<button
							type="button"
							class="att-remove ws-interactive"
							aria-label={`Remove ${att.name}`}
							onclick={() => removeAttachment(att)}
						>
							<Icons name="x" size={12} />
						</button>
						{#if att.upload_state === 'uploading'}
							<span class="att-progress" aria-hidden="true"></span>
						{/if}
					</div>
				{/each}
			</div>
		{/if}

		<textarea
			bind:this={textareaEl}
			class="composer-input ws-scroll"
			rows="1"
			spellcheck="true"
			placeholder={placeholderText}
			value={workspaceStore.composerDraft}
			onfocus={() => {
				openMenu = null;
				syncCaret();
			}}
			oninput={(e) => {
				workspaceStore.composerDraft = e.currentTarget.value;
				caretPos = e.currentTarget.selectionStart ?? e.currentTarget.value.length;
				slashDismissedDraft = null;
				skillDismissedDraft = null;
				if (workspaceStore.composerDraft.trimStart().startsWith('/')) {
					openMenu = null;
				}
				checkMentionTrigger();
			}}
			onpaste={handlePaste}
			onclick={() => {
				syncCaret();
				checkMentionTrigger();
			}}
			onkeyup={syncCaret}
			onselect={syncCaret}
			onkeydown={handleKeyDown}
		></textarea>

		<div
			class="composer-bar"
			class:is-streaming={isStreaming}
			class:is-streaming-draft={isStreaming && hasDraft}
		>
			<div class="bar-left">
				<!-- + Quick Actions button (Desktop 30x30 / Mobile 44x44) -->
				<div class="ctrl-anchor ctrl-anchor--fixed">
					<button
						type="button"
						class="plus-btn ws-interactive"
						aria-label="Add file or quick action"
						aria-haspopup="menu"
						aria-expanded={openMenu === 'actions'}
						title="Add file or quick action"
						onclick={() => {
							mentionActive = false;
							openMenu = openMenu === 'actions' ? null : 'actions';
						}}
					>
						<Icons name="plus" size={isMobile ? 17 : 15} />
					</button>

					{#if openMenu === 'actions'}
						<div class="picker-menu picker-menu--actions" role="menu">
							<button
								type="button"
								role="menuitem"
								class="picker-item ws-interactive"
								onclick={openFilePicker}
							>
								<span class="picker-item-lead">
									<Icons name="paperclip" size={13} />
									<span>Attach file or image</span>
								</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="picker-item ws-interactive"
								onclick={triggerMentionFromButton}
							>
								<span class="picker-item-lead">
									<Icons name="file" size={13} />
									<span>Mention a file</span>
								</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="picker-item ws-interactive"
								onclick={triggerSlashFromButton}
							>
								<span class="picker-item-lead">
									<span class="slash-menu-glyph ws-mono" aria-hidden="true">/</span>
									<span>Slash commands</span>
								</span>
							</button>
							{#if availableSkills.length > 0}
								<button
									type="button"
									role="menuitem"
									class="picker-item ws-interactive"
									onclick={triggerSkillFromButton}
								>
									<span class="picker-item-lead">
										<span class="slash-menu-glyph ws-mono" aria-hidden="true">$</span>
										<span>Skills ($)</span>
									</span>
								</button>
							{/if}
							<button
								type="button"
								role="menuitem"
								class="picker-item ws-interactive"
								onclick={() => {
									openMenu = null;
									workspaceStore.openInspector('preview');
								}}
							>
								<span class="picker-item-lead">
									<Icons name="globe" size={13} />
									<span>Open app preview</span>
								</span>
							</button>
							<button
								type="button"
								role="menuitem"
								class="picker-item ws-interactive"
								onclick={() => {
									openMenu = null;
									workspaceStore.openBrowser();
								}}
							>
								<span class="picker-item-lead">
									<Icons name="compass" size={13} />
									<span>Open browser</span>
								</span>
							</button>
							<div class="picker-div"></div>
							<button
								type="button"
								role="menuitem"
								class="picker-item ws-interactive"
								onclick={() => {
									openMenu = null;
									const slug = workspaceStore.activeMachineSlug;
									if (slug) {
										void workspaceStore.createSnapshot(slug);
									}
								}}
							>
								<span class="picker-item-lead">
									<Icons name="archive" size={13} />
									<span>Save snapshot</span>
								</span>
							</button>
							{#if activeThread}
								<button
									type="button"
									role="menuitem"
									class="picker-item ws-interactive"
									onclick={() => {
										openMenu = null;
										void workspaceStore.settleThread(activeThread.machine, activeThread.id, true);
									}}
								>
									<span class="picker-item-lead">
										<Icons name="check" size={13} />
										<span>Mark done</span>
									</span>
								</button>
							{/if}
						</div>
					{/if}
				</div>

				{#if isMobile}
					<!-- Mobile: borderless / and $ triggers (idle + idle-streaming for mid-run /btw) + stable settings trigger -->
					{#if !(isStreaming && hasDraft)}
						<button
							type="button"
							class="slash-btn ws-mono ws-interactive"
							class:is-active={slashOpen}
							aria-label="Slash commands"
							aria-expanded={slashOpen}
							title="Slash commands (/)"
							onpointerdown={(e) => e.preventDefault()}
							onclick={triggerSlashFromButton}
						>
							/
						</button>
						{#if availableSkills.length > 0}
							<button
								type="button"
								class="slash-btn ws-mono ws-interactive"
								class:is-active={skillOpen}
								aria-label="Skills"
								aria-expanded={skillOpen}
								title="Skills ($)"
								onpointerdown={(e) => e.preventDefault()}
								onclick={triggerSkillFromButton}
							>
								$
							</button>
						{/if}
					{/if}
					<button
						type="button"
						class="mob-settings-chip ws-interactive"
						aria-label={`Assistant settings (${modelShortDisplay}, ${accessLabel})`}
						aria-expanded={openMenu === 'mobile_settings'}
						onclick={toggleMobileSettings}
					>
						{#if isStreaming}
							<Icons name="shield" size={12} />
							<span class="ctrl-trunc">{modelShortDisplay}</span>
						{:else}
							<span class="ctrl-trunc">{`${modelShortDisplay} · ${accessLabel}`}</span>
						{/if}
						<Icons name="chevron-down" size={12} />
					</button>
				{:else}
					<!-- Desktop: cleanly anchored individual pills with container-query short model fallback -->
					<div class="ctrl-anchor ctrl-anchor--agent">
						<button
							bind:this={agentPickerBtnEl}
							type="button"
							class="ctrl-pill ws-interactive"
							aria-haspopup="dialog"
							aria-expanded={openMenu === 'agent'}
							title={agentDisplay}
							onclick={toggleAgentPicker}
						>
							<span class="ctrl-trunc ctrl-agent-full">{agentDisplay}</span>
							<span class="ctrl-trunc ctrl-agent-short">{modelShortDisplay}</span>
							<Icons name="chevron-down" size={11} />
						</button>
					</div>

					{#if currentWorktree}
						<div class="ctrl-anchor ctrl-anchor--branch">
							<button
								type="button"
								class="ctrl-pill ws-mono ws-interactive"
								aria-expanded={openMenu === 'worktree'}
								title={currentWorktree.branch || currentWorktree.name}
								onclick={() => {
									mentionActive = false;
									openMenu = openMenu === 'worktree' ? null : 'worktree';
								}}
							>
								<Icons name="git-branch" size={12} />
								<span class="ctrl-trunc">{currentWorktree.branch || currentWorktree.name}</span>
								<Icons name="chevron-down" size={11} />
							</button>

							{#if openMenu === 'worktree' && sortedWorktrees.length > 0}
								<div class="picker-menu ws-scroll" role="menu">
									<div class="picker-group-label">Branches</div>
									{#each sortedWorktrees as wt (wt.path)}
										<button
											type="button"
											role="menuitem"
											class="picker-item ws-interactive"
											class:is-selected={wt.path === currentWorktree.path}
											onclick={() => void pickWorktree(wt.path)}
										>
											<span class="wt-item">
												<span class="ws-mono">{wt.branch}</span>
												<span class="wt-path ws-mono">{wt.name}</span>
											</span>
											{#if wt.path === currentWorktree.path}
												<span class="picker-check" aria-hidden="true">
													<Icons name="check" size={12} />
												</span>
											{/if}
										</button>
									{/each}
								</div>
							{/if}
						</div>
					{/if}

					<div class="ctrl-anchor ctrl-anchor--access">
						<button
							type="button"
							class="ctrl-pill ws-interactive"
							aria-expanded={openMenu === 'access'}
							onclick={() => {
								mentionActive = false;
								openMenu = openMenu === 'access' ? null : 'access';
							}}
						>
							<Icons name="shield" size={12} />
							<span>{accessLabel}</span>
							<Icons name="chevron-down" size={11} />
						</button>

						{#if openMenu === 'access'}
							<div class="picker-menu picker-menu--access" role="menu">
								{#each ACCESS_MODES as mode (mode.id)}
									<button
										type="button"
										role="menuitem"
										class="picker-item picker-item--col ws-interactive"
										class:is-selected={mode.id === currentAccess}
										onclick={() => void pickAccess(mode.id)}
									>
										<span class="picker-item-top">
											<span>{mode.label}</span>
											{#if mode.id === currentAccess}
												<span class="picker-check" aria-hidden="true">
													<Icons name="check" size={12} />
												</span>
											{/if}
										</span>
										<span class="picker-item-desc">{mode.desc}</span>
									</button>
								{/each}
							</div>
						{/if}
					</div>
				{/if}
			</div>

			<div class="bar-right">
				{#if isShellDraft}
					<span class="shell-mode-pill ws-mono" title="Runs directly in the machine shell">
						<Icons name="terminal" size={11} />
						<span>Shell</span>
					</span>
				{:else if activeContextTokens > 0 && !isStreaming && !isMobile}
					<span
						class="ctx-meter"
						class:is-warn={contextTone === 'warn'}
						class:is-crit={contextTone === 'crit'}
						title={`${activeContextTokens.toLocaleString()} / ${formatCompactTokens(contextWindowLimit)} context tokens (${contextPct}%)`}
						aria-label={`${activeContextTokens.toLocaleString()} of ${formatCompactTokens(contextWindowLimit)} context tokens (${contextPct}%)`}
					>
						<svg class="ctx-ring" viewBox="0 0 16 16" aria-hidden="true">
							<circle class="ctx-ring-bg" cx="8" cy="8" r="6" />
							<circle
								class="ctx-ring-fg"
								cx="8"
								cy="8"
								r="6"
								stroke-dasharray={37.7}
								stroke-dashoffset={37.7 * (1 - Math.max(0.04, contextPct / 100))}
							/>
						</svg>
						<span class="ws-tabular">{formatCompactTokens(activeContextTokens)}</span>
					</span>
				{/if}

				{#if isStreaming}
					{#if hasDraft}
						{#if !armedAside}
							<div class="steer-seg" role="group" aria-label="Follow-up mode">
								<button
									type="button"
									class="steer-btn ws-interactive"
									class:is-selected={submitStrategy === 'queue'}
									onclick={() => {
										submitStrategy = 'queue';
									}}
								>
									{isMobile ? 'Queue' : 'Send next'}
								</button>
								<button
									type="button"
									class="steer-btn ws-interactive"
									class:is-selected={submitStrategy === 'steer'}
									title="Interrupt current turn (⌘↵)"
									onclick={() => {
										submitStrategy = 'steer';
									}}
								>
									Interrupt
								</button>
							</div>
						{/if}

						<button
							type="button"
							class="stop-btn stop-btn--quiet ws-interactive"
							title="Stop generation (Esc twice)"
							aria-label="Stop generation"
							onclick={() => void workspaceStore.cancelTurn()}
						>
							<Icons name="stop" size={isMobile ? 19 : 17} />
						</button>

						<button
							type="button"
							class="send-btn ws-interactive"
							disabled={!canSubmit}
							aria-label={armedAside
								? 'Ask side question'
								: submitStrategy === 'steer'
									? 'Interrupt turn'
									: 'Send next'}
							title={armedAside ? 'Ask side question (Enter)' : 'Send follow-up'}
							onclick={() => void submit()}
						>
							<Icons name="send" size={isMobile ? 16 : 14} />
						</button>
					{:else}
						<button
							type="button"
							class="stop-btn stop-btn--primary ws-interactive"
							title="Stop generation (Esc twice)"
							aria-label="Stop generation"
							onclick={() => void workspaceStore.cancelTurn()}
						>
							<Icons name="stop" size={isMobile ? 19 : 17} />
						</button>
					{/if}
				{:else}
					<button
						type="button"
						class="send-btn ws-interactive"
						disabled={!canSubmit}
						aria-label={armedAside ? 'Ask side question' : 'Send message'}
						title={armedAside ? 'Ask side question (Enter)' : 'Send (Enter)'}
						onclick={() => void submit('send')}
					>
						<Icons name="send" size={isMobile ? 16 : 14} />
					</button>
				{/if}
			</div>
		</div>
	</div>
</div>

{#if isMobile && openMenu === 'mobile_settings'}
	<button
		type="button"
		class="mob-sheet-scrim"
		aria-label="Close composer settings"
		onclick={closeAllPopovers}
	></button>
	<div class="mob-settings-sheet" role="dialog" aria-label="Assistant settings">
		<div class="mob-sheet-handle" aria-hidden="true"></div>
		<div class="mob-sheet-head">
			<span>Assistant settings</span>
			<button
				type="button"
				class="mob-sheet-done ws-interactive"
				onclick={closeAllPopovers}
			>
				Done
			</button>
		</div>
		<div
			bind:this={mobSheetBodyEl}
			class="mob-sheet-body ws-scroll"
			class:ws-scroll-fade-b={mobSheetFadeBottom}
			onscroll={updateMobSheetFade}
		>
			<div class="mob-sheet-sec mob-sheet-sec--perm">
				<div class="picker-group-label">Permissions</div>
				<div class="mob-perm-seg" role="group" aria-label="Permissions">
					{#each ACCESS_MODES as mode (mode.id)}
						<button
							type="button"
							class="mob-perm-btn ws-interactive"
							class:is-selected={mode.id === currentAccess}
							aria-pressed={mode.id === currentAccess}
							onclick={() => void pickAccess(mode.id)}
						>
							{mode.label}
						</button>
					{/each}
				</div>
				<p class="mob-perm-desc">{activeAccessMode.desc}</p>
			</div>

			<div class="mob-sheet-sec">
				<div class="picker-group-label">
					<span>Agent & model</span>
					{#if groupedPickerModels.length > 4}
						<span class="mob-sec-count ws-tabular">{groupedPickerModels.length} models</span>
					{/if}
				</div>
				{#if availableAgents.length === 0}
					<div class="mp-empty">
						{workspaceStore.initialized ? 'No agents available' : 'Loading models…'}
					</div>
				{:else}
					<div class="mp-mob-card">
						<div
							bind:this={mobAgentsEl}
							class="mp-agents mp-agents--mob"
							class:has-fade-left={mobAgentsFadeLeft}
							class:has-fade-right={mobAgentsFadeRight}
							role="tablist"
							aria-label="Agents"
							onscroll={updateMobAgentsFade}
						>
							{#each availableAgents as ag (ag.kind)}
								{@const isTabActive = pickerAgent?.kind === ag.kind}
								<button
									type="button"
									role="tab"
									aria-selected={isTabActive}
									aria-disabled={!ag.installed}
									disabled={!ag.installed}
									class="mp-agent-tab mp-agent-tab--mob ws-interactive"
									class:is-active={isTabActive}
									onclick={() => selectPickerAgent(ag)}
								>
									<span>{ag.label}</span>
								</button>
							{/each}
						</div>

						{#if showModelSearch}
							<div class="mp-search-wrap mp-search-wrap--mob">
								<span class="mp-search-ico" aria-hidden="true">
									<Icons name="search" size={14} />
								</span>
								<input
									type="search"
									class="mp-search-input mp-search-input--mob"
									placeholder={`Filter ${groupedPickerModels.length} models…`}
									aria-label={`Filter ${pickerAgent?.label ?? 'agent'} models`}
									autocomplete="off"
									spellcheck="false"
									bind:value={modelQuery}
								/>
								{#if modelQuery.length > 0}
									<button
										type="button"
										class="mp-search-clear mp-search-clear--mob ws-interactive"
										aria-label="Clear filter"
										onclick={() => {
											modelQuery = '';
										}}
									>
										<Icons name="x" size={14} />
									</button>
								{/if}
							</div>
						{/if}

						<div
							bind:this={mobModelListEl}
							class="mp-mob-list ws-scroll"
							class:ws-scroll-fade-b={mobModelFadeBottom}
							role="listbox"
							aria-label={`${pickerAgent?.label ?? 'Agent'} models`}
							onscroll={updateMobModelFade}
						>
							{#if filteredModels.visible.length === 0}
								<div class="mp-empty">
									{trimmedModelQuery ? 'No matching models' : 'No models available'}
								</div>
							{:else}
								{#each filteredModels.visible as g, idx (g.key)}
									{@const isSelected = isGroupSelected(g, pickerAgent)}
									{@const meta = groupRowMeta(g)}
									{#if !trimmedModelQuery && pickerHasMainSection && idx > 0 && isMainTierGroup(filteredModels.visible[idx - 1], pickerAgent) && !isMainTierGroup(g, pickerAgent)}
										<div class="mp-section-div" role="separator"></div>
									{/if}
									<button
										type="button"
										role="option"
										aria-selected={isSelected}
										class="mp-row mp-row--mob ws-interactive"
										class:is-selected={isSelected}
										onclick={() => {
											if (pickerAgent) {
												void pickModelGroup(pickerAgent.kind, g);
											}
										}}
									>
										<span class="mp-label" title={g.defaultModel.id}>{groupRowLabel(g)}</span>
										<span class="mp-trail">
											{#if meta}
												<span class="mp-meta">{meta}</span>
											{/if}
											{#if isSelected}
												<span class="mp-check" aria-hidden="true">
													<Icons name="check" size={15} />
												</span>
											{/if}
										</span>
									</button>
								{/each}
							{/if}
						</div>

						{#if filteredModels.hasMore}
							<div class="mp-footer ws-tabular">
								Showing {filteredModels.visible.length} of {filteredModels.total}. Type to filter.
							</div>
						{/if}

						{#if pickerEffortLevels.length > 0}
							{@const activeEff =
								pickerAgent?.kind === currentAgent &&
								pickerEffortGroup &&
								isGroupSelected(pickerEffortGroup, pickerAgent)
									? (currentEffort ?? pickerEffortGroup.defaultEffort ?? pickerEffortLevels[0])
									: (pickerEffortGroup?.defaultEffort ?? pickerEffortLevels[0])}
							<div class="mp-effort-mob">
								<span class="mp-effort-label">Effort</span>
								<div
									class="mp-effort-seg mp-effort-seg--mob"
									style:grid-template-columns={`repeat(${pickerEffortLevels.length}, minmax(0, 1fr))`}
									role="group"
									aria-label="Reasoning effort"
								>
									{#each pickerEffortLevels as lvl (lvl)}
										<button
											type="button"
											class="mp-effort-btn mp-effort-btn--mob ws-interactive"
											class:is-selected={activeEff === lvl}
											aria-pressed={activeEff === lvl}
											onclick={() => void pickEffort(lvl)}
										>
											{formatPickerEffortLabel(lvl, pickerEffortGroup)}
										</button>
									{/each}
								</div>
							</div>
						{/if}
					</div>
				{/if}
			</div>

			{#if sortedWorktrees.length > 0}
				<div class="mob-sheet-sec">
					<div class="picker-group-label">Branch</div>
					{#each sortedWorktrees as wt (wt.path)}
						<button
							type="button"
							class="mob-opt-row ws-interactive"
							class:is-selected={wt.path === currentWorktree?.path}
							onclick={() => void pickWorktree(wt.path)}
						>
							<span class="mob-opt-text">
								<span class="mob-opt-title ws-mono">{wt.branch}</span>
								<span class="mob-opt-desc ws-mono">{wt.name}</span>
							</span>
							{#if wt.path === currentWorktree?.path}
								<span class="picker-check" aria-hidden="true">
									<Icons name="check" size={16} />
								</span>
							{/if}
						</button>
					{/each}
				</div>
			{/if}
		</div>
	</div>
{/if}

<style>
	.composer-wrap {
		position: relative;
		width: 100%;
	}

	.sr-file-input {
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

	.composer-pop {
		position: absolute;
		bottom: calc(100% + 6px);
		left: 0;
		right: 0;
		max-height: 320px;
		overflow-y: auto;
		padding: 6px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 45;
	}

	.composer-pop--slash {
		display: flex;
		flex-direction: column;
		overflow: hidden;
		padding: 0;
	}

	.composer-pop--slash .pop-head {
		flex: none;
		padding: 8px 12px 7px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.pop-list {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		padding: 4px 6px 20px;
	}

	.pop-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 4px 8px 6px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.pop-empty {
		padding: 10px 8px;
		font-size: var(--ws-text-sm);
		color: var(--hk-text-3);
	}

	.pop-row {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		min-height: 32px;
		padding: 4px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-sm);
		cursor: pointer;
		text-align: left;
	}
	.pop-row--slash {
		display: grid;
		grid-template-columns: minmax(264px, 286px) minmax(0, 1fr) auto;
		align-items: baseline;
		column-gap: 20px;
	}
	.pop-row--skill {
		grid-template-columns: minmax(180px, 224px) minmax(0, 1fr) auto;
	}
	.pop-row:hover,
	.pop-row.is-active {
		background: var(--hk-hover);
	}

	.pop-path {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.pop-head-right {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
	}

	.pop-head-hint {
		font-weight: 400;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.pop-head-switch {
		flex: none;
		padding: 2px 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 4px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		line-height: 15px;
		cursor: pointer;
	}
	.pop-head-switch:hover {
		background: var(--hk-hover);
		color: var(--ws-ink);
		border-color: var(--ws-border-hover);
	}

	.pop-group-label {
		padding: 8px 8px 4px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}
	.pop-group-label:first-of-type {
		padding-top: 4px;
	}

	.pop-cmd-wrap {
		display: inline-flex;
		align-items: baseline;
		gap: 6px;
		min-width: 0;
		max-width: 100%;
		overflow: hidden;
	}

	.pop-cmd {
		font-weight: 500;
		color: var(--hk-text);
		white-space: nowrap;
	}

	.pop-aliases {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.pop-arg {
		margin-left: 4px;
		font-weight: 400;
		color: var(--ws-ink-3);
	}

	.pop-desc {
		min-width: 0;
		color: var(--hk-text-2);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.pop-tag {
		flex: none;
		justify-self: end;
		padding: 1px 6px;
		border-radius: 4px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		line-height: 14px;
	}

	.composer-skills-strip {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 6px;
		margin-bottom: 6px;
		min-width: 0;
	}

	.composer-skill-chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		max-width: 100%;
		padding: 2px 4px 2px 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-xs);
		line-height: 18px;
	}

	.composer-skill-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: 500;
	}

	.composer-skill-remove {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 18px;
		height: 18px;
		padding: 0;
		border: 0;
		border-radius: 3px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	.composer-skill-remove:hover {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}

	.composer-aside-armed {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		margin-bottom: 6px;
		padding: 6px 8px 6px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		line-height: 16px;
	}

	.composer-aside-lead {
		display: inline-flex;
		align-items: center;
		gap: 7px;
		min-width: 0;
		overflow: hidden;
	}

	.composer-aside-pill {
		flex: none;
		padding: 1px 6px;
		border: 0;
		border-radius: 4px;
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-xs);
		font-weight: 600;
		line-height: 16px;
	}

	.composer-aside-text {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.composer-aside-cancel {
		flex: none;
		padding: 3px 8px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.composer-aside-cancel:hover {
		background: var(--hk-hover);
		color: var(--ws-ink);
	}

	.slash-menu-glyph {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 13px;
		font-size: 13px;
		font-weight: 600;
		line-height: 1;
		color: var(--ws-ink-2);
	}

	.slash-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 38px;
		height: 44px;
		min-width: 38px;
		min-height: 44px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: 16px;
		font-weight: 600;
		line-height: 1;
		cursor: pointer;
		flex: none;
		box-sizing: border-box;
	}
	.slash-btn:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.slash-btn.is-active {
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
	}

	.composer-fresh {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		margin-bottom: 6px;
		padding: 6px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		line-height: 16px;
	}

	.composer-fresh-lead {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.composer-fresh-undo {
		flex: none;
		padding: 2px 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 5px;
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.composer-fresh-undo:hover {
		background: var(--hk-hover);
	}

	.composer-alert {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		margin-bottom: 6px;
		padding: 6px 8px 6px 10px;
		border: 1px solid color-mix(in srgb, var(--hk-err) 24%, transparent);
		border-radius: var(--ws-radius-sm);
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: var(--ws-text-sm);
		line-height: 16px;
	}

	.composer-alert-lead {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.composer-alert-dismiss {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: inherit;
		cursor: pointer;
		flex: none;
	}
	.composer-alert-dismiss:hover {
		background: color-mix(in srgb, var(--hk-err) 12%, transparent);
	}

	.composer-box {
		position: relative;
		container-type: inline-size;
		container-name: composer;
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-composer-border);
		border-radius: var(--ws-radius-lg);
		background: var(--ws-elevated-bg);
		box-shadow: var(--ws-composer-shadow);
		transition:
			border-color var(--ws-dur-hover) var(--ws-ease),
			box-shadow var(--ws-dur-hover) var(--ws-ease);
	}
	.composer-box:focus-within,
	.composer-box.is-drop-active {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring), var(--ws-composer-shadow);
	}

	.drop-bar {
		display: flex;
		align-items: center;
		gap: 6px;
		height: 32px;
		padding: 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		border-radius: calc(var(--ws-radius-lg) - 1px) calc(var(--ws-radius-lg) - 1px) 0 0;
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
	}

	.att-strip {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 10px 12px 4px;
		overflow-x: auto;
		scrollbar-width: none;
	}
	.att-strip::-webkit-scrollbar {
		display: none;
	}

	.att-chip {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-height: 56px;
		padding: 4px 6px 4px 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		max-width: 220px;
		flex: none;
		overflow: hidden;
	}
	.att-chip.is-error {
		border-color: var(--hk-err);
	}

	.att-thumb-btn {
		display: inline-flex;
		padding: 0;
		border: 0;
		border-radius: 4px;
		background: transparent;
		cursor: zoom-in;
		flex: none;
		overflow: hidden;
	}

	.att-thumb {
		display: block;
		width: 48px;
		height: 48px;
		border-radius: 4px;
		object-fit: cover;
		background: var(--ws-canvas-bg);
		flex: none;
	}
	.att-chip.is-uploading .att-thumb {
		opacity: 0.72;
	}

	.att-file-tile {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 40px;
		height: 40px;
		margin-left: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		flex: none;
	}

	.att-meta {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		max-width: 118px;
	}

	.att-name {
		font-size: var(--ws-text-sm);
		line-height: 16px;
		font-weight: 500;
		color: var(--ws-ink);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.att-size {
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--ws-ink-3);
	}

	.att-err-row {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.att-err-text {
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--hk-err);
	}

	.att-retry {
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		text-decoration: underline;
		cursor: pointer;
	}

	.att-remove {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	.att-remove:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.att-progress {
		position: absolute;
		left: 0;
		right: 0;
		bottom: 0;
		height: 2px;
		background: var(--ws-ink);
		opacity: 0.65;
		transform-origin: left center;
		animation: ws-att-indeterminate 1.1s ease-in-out infinite;
	}

	@keyframes ws-att-indeterminate {
		0% {
			transform: scaleX(0.15) translateX(0);
		}
		50% {
			transform: scaleX(0.55) translateX(45%);
		}
		100% {
			transform: scaleX(0.15) translateX(520%);
		}
	}

	.composer-input {
		width: 100%;
		min-height: 44px;
		max-height: 200px;
		padding: 12px 14px 6px;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		font-family: var(--hk-font-sans);
		font-size: var(--ws-text-base);
		line-height: 1.5;
		resize: none;
		outline: none;
	}
	.composer-wrap.is-hero .composer-input {
		min-height: 56px;
		padding: 14px 16px 8px;
	}
	.composer-input::placeholder {
		color: var(--hk-text-3);
	}

	.composer-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 6px 6px 6px;
		flex-wrap: nowrap;
	}

	.bar-left {
		display: flex;
		align-items: center;
		gap: 4px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.bar-right {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-shrink: 0;
	}

	.ctrl-anchor {
		position: relative;
		flex-shrink: 1;
		min-width: 0;
	}

	.ctrl-anchor--fixed {
		flex: none;
	}

	.ctrl-anchor--agent {
		flex: 0 0 auto;
		min-width: 82px;
	}

	.ctrl-anchor--branch {
		flex: 0 1 auto;
		min-width: 68px;
		max-width: 220px;
	}

	.composer-bar.is-streaming .ctrl-agent-full {
		display: none;
	}
	.composer-bar.is-streaming .ctrl-agent-short {
		display: inline;
	}
	.composer-bar.is-streaming .ctrl-anchor--agent {
		flex: 0 0 auto;
		min-width: 64px;
	}

	.ctrl-anchor--access {
		flex: none;
	}

	.ctrl-agent-short {
		display: none;
	}

	.picker-check {
		display: inline-flex;
		align-items: center;
		color: var(--ws-accent);
		flex: none;
	}

	.plus-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		cursor: pointer;
		flex: none;
	}
	.plus-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ctrl-pill {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 30px;
		max-width: 100%;
		padding: 0 9px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.ctrl-pill:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.ctrl-trunc {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.shell-mode-pill {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 24px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-pill);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		flex: none;
	}

	.ctx-meter {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 7px 0 5px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: default;
		user-select: none;
		flex: none;
	}
	.ctx-meter.is-warn {
		color: var(--hk-warn, #d97706);
	}
	.ctx-meter.is-crit {
		color: var(--hk-err);
	}

	.ctx-ring {
		width: 14px;
		height: 14px;
		transform: rotate(-90deg);
		flex: none;
	}
	.ctx-ring-bg {
		fill: none;
		stroke: color-mix(in srgb, currentColor 20%, transparent);
		stroke-width: 2;
	}
	.ctx-ring-fg {
		fill: none;
		stroke: currentColor;
		stroke-width: 2;
		stroke-linecap: round;
		transition: stroke-dashoffset 200ms var(--ws-ease);
	}

	@container composer (max-width: 599.98px) {
		.ctrl-anchor--branch {
			max-width: 164px;
		}
	}

	@container composer (max-width: 559.98px) {
		.ctrl-agent-full {
			display: none;
		}
		.ctrl-agent-short {
			display: inline;
		}
		.ctrl-anchor--agent {
			flex: 0 1 auto;
			min-width: 64px;
		}
		.ctrl-pill {
			padding: 0 7px;
			gap: 4px;
		}
		.ctrl-anchor--branch {
			max-width: 156px;
		}
		.composer-bar.is-streaming-draft .ctrl-anchor--branch {
			max-width: 88px;
		}
	}

	@container composer (max-width: 479.98px) {
		.ctrl-anchor--branch {
			max-width: 148px;
		}
		.composer-bar.is-streaming-draft .ctrl-anchor--branch {
			display: none;
		}
	}

	@container composer (max-width: 439.98px) {
		.ctx-meter {
			display: none;
		}
	}

	/* Anchored strictly to its own .ctrl-anchor button — zero collision! */
	.picker-menu {
		position: absolute;
		bottom: calc(100% + 6px);
		left: 0;
		min-width: 236px;
		max-width: 300px;
		max-height: 290px;
		overflow-y: auto;
		padding: 4px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 55;
	}
	.composer-wrap.is-hero .picker-menu {
		top: calc(100% + 6px);
		bottom: auto;
	}

	.picker-menu--actions {
		min-width: 210px;
	}

	.picker-menu--access {
		min-width: 256px;
	}

	.picker-group-label {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 6px 8px 4px;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	/* 2-zone Agent & Model Picker (Anchored above outer .composer-frame, flips down on .is-hero) */
	.mp-popover {
		position: absolute;
		bottom: calc(100% + 8px);
		left: 0;
		width: min(456px, calc(100vw - 24px));
		max-height: min(400px, calc(100dvh - 120px));
		display: flex;
		flex-direction: column;
		overflow: hidden;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		z-index: 55;
	}
	.composer-wrap.is-hero .mp-popover {
		top: calc(100% + 8px);
		bottom: auto;
		max-height: min(400px, calc(100dvh - 280px));
	}

	.mp-agents {
		display: flex;
		align-items: center;
		gap: 2px;
		padding: 6px 6px 5px;
		border-bottom: 1px solid var(--ws-border-soft);
		overflow-x: auto;
		flex: none;
		scrollbar-width: none;
	}
	.mp-agents::-webkit-scrollbar {
		display: none;
	}
	.mp-agents.has-fade-right {
		mask-image: linear-gradient(to right, #000 calc(100% - 28px), transparent 100%);
		-webkit-mask-image: linear-gradient(to right, #000 calc(100% - 28px), transparent 100%);
	}
	.mp-agents.has-fade-left {
		mask-image: linear-gradient(to right, transparent 0, #000 28px);
		-webkit-mask-image: linear-gradient(to right, transparent 0, #000 28px);
	}
	.mp-agents.has-fade-left.has-fade-right {
		mask-image: linear-gradient(
			to right,
			transparent 0,
			#000 28px,
			#000 calc(100% - 28px),
			transparent 100%
		);
		-webkit-mask-image: linear-gradient(
			to right,
			transparent 0,
			#000 28px,
			#000 calc(100% - 28px),
			transparent 100%
		);
	}

	.mp-agent-tab {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 28px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		flex: none;
		cursor: pointer;
	}
	.mp-agent-tab:hover:not(:disabled) {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.mp-agent-tab.is-active {
		background: color-mix(in srgb, var(--ws-ink) 8%, transparent);
		color: var(--ws-ink);
		font-weight: 600;
	}
	.mp-agent-tab:disabled {
		opacity: 0.4;
		cursor: not-allowed;
	}

	.mp-search-wrap {
		display: flex;
		align-items: center;
		gap: 7px;
		padding: 5px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}

	.mp-search-ico {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		flex: none;
	}

	.mp-search-input {
		flex: 1 1 auto;
		min-width: 0;
		width: 100%;
		height: 26px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		outline: none;
	}
	.mp-search-input::placeholder {
		color: var(--ws-ink-3);
	}
	.mp-search-input::-webkit-search-cancel-button {
		-webkit-appearance: none;
		appearance: none;
	}

	.mp-search-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	.mp-search-clear:hover {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.mp-list {
		flex: 1 1 auto;
		min-height: 0;
		max-height: min(268px, calc(100vh - 300px));
		overflow-y: auto;
		padding: 4px 4px 14px;
	}
	.mp-list:focus {
		outline: none;
	}

	.mp-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		width: 100%;
		min-height: 32px;
		padding: 5px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-md);
		text-align: left;
		cursor: pointer;
	}
	.mp-row:hover,
	.mp-row.is-highlighted {
		background: var(--ws-hover-canvas);
	}
	.mp-row.is-selected {
		background: var(--ws-selected-row-bg);
		font-weight: 500;
	}
	.mp-row.is-selected.is-highlighted {
		background: color-mix(in srgb, var(--ws-ink) 8%, transparent);
	}

	.mp-label {
		min-width: 0;
		flex: 1 1 auto;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mp-trail {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
		max-width: 46%;
		min-width: 0;
	}

	.mp-meta {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mp-check {
		display: inline-flex;
		align-items: center;
		color: var(--ws-accent);
		flex: none;
	}

	.mp-section-div {
		height: 1px;
		margin: 4px 6px;
		background: var(--ws-border-soft);
	}

	.mp-footer {
		padding: 6px 10px;
		border-top: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		flex: none;
	}

	.mp-effort-footer {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 8px 10px;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-pop-bg);
		flex: none;
	}

	.mp-effort-mob {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 10px 0 2px;
		border-top: 1px solid var(--ws-border-soft);
		background: transparent;
	}

	.mp-effort-label {
		font-size: var(--ws-text-sm);
		line-height: 16px;
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.mp-effort-seg {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		padding: 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-seg-track-bg);
	}

	.mp-effort-seg--mob {
		display: grid;
		width: 100%;
		padding: 3px;
		border-radius: var(--ws-radius-md);
	}

	.mp-effort-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 9px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.mp-effort-btn:hover {
		color: var(--ws-ink);
	}
	.mp-effort-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.mp-effort-btn--mob {
		min-height: 38px;
		height: 38px;
		padding: 0 8px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-sm);
	}

	.mp-empty {
		padding: 14px 10px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		text-align: center;
	}

	.mp-mob-card {
		display: flex;
		flex-direction: column;
		border: 0;
		border-radius: 0;
		background: transparent;
		overflow: visible;
	}

	.mp-agents--mob {
		padding: 2px 24px 6px 0;
		gap: 2px;
		border-bottom: 1px solid var(--ws-border-soft);
		-webkit-overflow-scrolling: touch;
	}

	.mp-agent-tab--mob {
		min-width: 36px;
		min-height: 36px;
		height: 36px;
		padding: 0 7px;
		font-size: var(--ws-text-sm);
	}

	.mp-search-wrap--mob {
		min-height: 40px;
		padding: 2px 2px 2px 4px;
	}

	.mp-search-input--mob {
		font-size: 16px;
		height: 36px;
	}

	.mp-search-clear--mob {
		min-width: 40px;
		min-height: 40px;
		width: 40px;
		height: 40px;
	}

	.mp-mob-list {
		padding: 4px 0 12px;
		max-height: 174px;
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	.mp-row--mob {
		min-height: 38px;
		padding: 5px 10px;
		font-size: var(--ws-text-md);
		background: transparent;
	}
	.mp-row--mob:hover {
		background: transparent;
	}
	.mp-row--mob.is-selected {
		background: var(--ws-selected-row-bg);
	}

	.picker-item {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		width: 100%;
		min-height: 32px;
		padding: 5px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-md);
		cursor: pointer;
		text-align: left;
	}
	.picker-item:hover {
		background: var(--hk-hover);
	}
	.picker-item.is-selected {
		background: color-mix(in srgb, var(--hk-text) 6%, transparent);
		font-weight: 500;
	}

	.picker-item-lead {
		display: inline-flex;
		align-items: center;
		gap: 8px;
	}

	.picker-item--col {
		flex-direction: column;
		align-items: stretch;
		gap: 2px;
		padding: 7px 8px;
	}

	.picker-item-top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		font-weight: 500;
	}

	.picker-item-desc {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--hk-text-3);
	}

	.picker-div {
		height: 1px;
		margin: 4px 0;
		background: var(--ws-border-soft);
	}

	.wt-item {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	.wt-path {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	/* Streaming follow-up & Stop separation */
	.steer-seg {
		display: inline-flex;
		padding: 2px;
		gap: 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-seg-track-bg);
	}

	.steer-btn {
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: calc(var(--ws-radius-sm) - 1px);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.steer-btn:hover {
		color: var(--ws-ink);
	}
	.steer-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.send-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
		cursor: pointer;
		flex: none;
	}
	.send-btn:hover:not(:disabled) {
		opacity: 0.9;
	}
	.send-btn:disabled {
		background: var(--ws-btn-disabled-bg);
		color: var(--ws-btn-disabled-ink);
		opacity: 1;
		cursor: default;
	}

	.stop-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 32px;
		height: 32px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		cursor: pointer;
		flex: none;
	}
	.stop-btn:hover {
		background: var(--ws-hover-canvas);
	}
	.stop-btn--primary {
		background: var(--hk-invert-bg);
		color: var(--hk-invert-text);
	}
	.stop-btn--primary:hover {
		background: var(--hk-invert-bg);
		opacity: 0.9;
	}
	.stop-btn--quiet {
		width: 30px;
		height: 30px;
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		box-sizing: border-box;
	}
	.stop-btn--quiet:hover {
		border-color: var(--ws-border-hover);
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	/* ---------- Mobile Composer (<768px, borderless interior & >=44px touch targets) ---------- */

	.mob-settings-chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		min-height: 44px;
		min-width: 44px;
		height: 44px;
		max-width: 100%;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		box-sizing: border-box;
		min-width: 0;
	}
	.mob-settings-chip:hover,
	.mob-settings-chip:active {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.mob-sheet-scrim {
		position: fixed;
		inset: 0;
		z-index: 115;
		border: 0;
		background: var(--ws-modal-scrim, rgba(0, 0, 0, 0.5));
		cursor: default;
	}

	.mob-settings-sheet {
		position: fixed;
		left: 0;
		right: 0;
		bottom: 0;
		z-index: 120;
		display: flex;
		flex-direction: column;
		max-height: 82dvh;
		padding-bottom: calc(14px + env(safe-area-inset-bottom));
		border-top: 1px solid var(--ws-border-soft);
		border-radius: 16px 16px 0 0;
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
	}

	.mob-sheet-handle {
		flex: none;
		flex-shrink: 0;
		width: 36px;
		height: 4px;
		min-height: 4px;
		margin: 10px auto 2px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-border-hover);
	}

	.mob-sec-count {
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-3);
	}

	.mob-sheet-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 2px 10px 6px 16px;
		border-bottom: 1px solid var(--ws-border-soft);
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--hk-text);
	}

	.mob-sheet-done {
		min-height: 44px;
		padding: 0 12px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-base);
		font-weight: 600;
		cursor: pointer;
	}

	.mob-sheet-body {
		overflow-y: auto;
		padding: 6px 14px 24px;
		display: flex;
		flex-direction: column;
		gap: 0;
	}

	.mob-sheet-sec {
		display: flex;
		flex-direction: column;
		gap: 4px;
		padding: 8px 0;
	}
	.mob-sheet-sec:first-child {
		padding-top: 2px;
	}
	.mob-sheet-sec + .mob-sheet-sec {
		border-top: 1px solid var(--ws-border-soft);
	}
	.mob-sheet-sec .picker-group-label {
		padding: 2px 0 4px;
	}

	.mob-perm-seg {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 1fr));
		gap: 2px;
		padding: 3px;
		border-radius: var(--ws-radius-md);
		background: var(--ws-seg-track-bg);
	}

	.mob-perm-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 38px;
		height: 38px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}
	.mob-perm-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		font-weight: 600;
		box-shadow: var(--ws-seg-shadow);
	}

	.mob-perm-desc {
		margin: 4px 0 0;
		font-size: var(--ws-text-sm);
		line-height: 16px;
		color: var(--ws-ink-3);
	}

	.mob-opt-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		width: 100%;
		min-height: 44px;
		padding: 8px 10px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text);
		font: inherit;
		text-align: left;
		cursor: pointer;
	}
	.mob-opt-row.is-selected {
		background: var(--ws-selected-row-bg);
	}

	.mob-opt-text {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
	}

	.mob-opt-title {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--hk-text);
	}

	.mob-opt-desc {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	@media (max-width: 767.98px) {
		.composer-input {
			font-size: 16px;
		}
		.composer-bar {
			padding: 2px 6px 6px;
			gap: 4px;
		}
		.bar-left {
			gap: 2px;
		}
		.bar-right {
			gap: 6px;
		}
		.plus-btn {
			display: inline-flex;
			align-items: center;
			justify-content: center;
			min-width: 34px;
			min-height: 44px;
			width: 34px;
			height: 44px;
			box-sizing: border-box;
		}
		.slash-btn {
			width: 34px;
			min-width: 34px;
			height: 44px;
			min-height: 44px;
		}
		.pop-head-switch {
			min-width: 28px;
			padding: 3px 8px;
		}
		.mob-settings-chip {
			min-height: 44px;
			height: 44px;
			padding: 0 5px;
			gap: 3px;
		}
		.send-btn,
		.stop-btn {
			position: relative;
			display: inline-flex;
			align-items: center;
			justify-content: center;
			min-width: 36px;
			min-height: 36px;
			width: 36px;
			height: 36px;
			border-radius: var(--ws-radius-sm);
			box-sizing: border-box;
		}
		.send-btn::after,
		.stop-btn::after {
			content: '';
			position: absolute;
			inset: -4px;
		}
		.steer-seg {
			padding: 2px;
		}
		.steer-btn {
			position: relative;
			min-height: 32px;
			height: 32px;
			padding: 0 7px;
			font-size: var(--ws-text-xs);
		}
		.steer-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}
		.picker-item,
		.pop-row {
			min-height: 44px;
		}
		.composer-pop--slash {
			max-height: min(50dvh, 320px);
		}
		.pop-row--slash {
			display: flex;
			flex-wrap: wrap;
			align-items: center;
			row-gap: 2px;
			padding: 8px 10px;
		}
		.pop-row--slash .pop-cmd-wrap {
			order: 0;
			min-width: 0;
			max-width: calc(100% - 64px);
			flex: 1 1 auto;
		}
		.pop-row--slash .pop-tag {
			order: 1;
			margin-left: auto;
		}
		.pop-row--slash .pop-desc {
			order: 2;
			flex: 1 0 100%;
			font-size: var(--ws-text-xs);
			line-height: 1.35;
			white-space: normal;
			display: -webkit-box;
			-webkit-line-clamp: 2;
			line-clamp: 2;
			-webkit-box-orient: vertical;
			overflow: hidden;
		}
		.composer-skill-remove {
			width: 24px;
			height: 24px;
		}
		.composer-aside-armed {
			padding: 6px 6px 6px 10px;
		}
		.composer-aside-cancel {
			min-height: 34px;
			padding: 0 10px;
			font-size: var(--ws-text-sm);
		}
		.att-remove {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
			margin: -4px -6px -4px 0;
		}
		.composer-alert-dismiss {
			min-width: 44px;
			min-height: 44px;
			width: 44px;
			height: 44px;
			margin: -6px -8px -6px 0;
		}
	}
</style>
