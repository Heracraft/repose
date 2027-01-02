<script lang="ts">
	import WorkMark from '$lib/workspace/components/shell/WorkMark.svelte';
	import { leadName } from '$lib/workspace/goals';
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		contextMeter,
		contextMeterText,
		formatTokenCount,
		isCompactionTurn,
		offersCompact,
		takesCompactFocus
	} from '$lib/workspace/compaction';
	import {
		accountNote,
		dismissNote,
		formatAgeBrief,
		limitFor,
		meterWords,
		usageAgeMinutes,
		rowFigures,
		type UsageMeter,
		holdQueues,
		readDismissedNotes,
		threadHold
	} from '$lib/workspace/usageLimits';
	import { alternateFollowUpFor, followUpFor, takesSteer } from '$lib/workspace/followUp';
	import {
		applyDeskPointer,
		deskPointerFor,
		isWholeMention,
		type DeskPointer
	} from '$lib/workspace/deskPointer';
	import { usageAccounts } from '$lib/workspace/usageAccounts.svelte';
	import { formatWorkspaceError } from '$lib/workspace/errorCopy';
	import { NO_MACHINE_MESSAGE } from '$lib/workspace/newMachine';
	import { isMachineTransitional, machineWakeWords } from '$lib/workspace/machineState';
	import { formatShortcut } from '$lib/workspace/shortcuts';
	import {
		formatShortcutCompact,
		isApplePlatform,
		matchesPress,
		parseCombo
	} from '$lib/workspace/shortcutCatalog';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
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
		workspaceStore,
		type ThreadTarget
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
	import { contextMenuTarget, type ContextMenuInput } from '$lib/workspace/contextMenu.svelte';
	import { menuOrNull } from '$lib/workspace/contextMenuRows';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import { agentLogins } from '$lib/workspace/agentLogins.svelte';
	import { agentCliName, canLogIn, loginActionLabel } from '$lib/workspace/agentLogins';
	import {
		enableVoiceHost,
		transcribeVoice,
		warmVoice
	} from '$lib/workspace/api';
	import {
		extractVoiceErrorReason,
		formatVoiceFailure,
		voiceStatusStore
	} from '$lib/workspace/voiceStatus.svelte';
	import {
		browserSupportsVoiceCapture,
		formatVoiceElapsed,
		insertTranscriptAtCursor,
		startVoiceRecorder,
		VOICE_SHORTCUT_EVENT,
		type VoiceRecorderHandle,
		type VoiceShortcutDetail
	} from '$lib/workspace/voice';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl from '../shell/SegmentedControl.svelte';

	let {
		hero = false,
		threadTarget,
		pane = 'main',
		onPreviewImage
	}: {
		hero?: boolean;
		threadTarget?: ThreadTarget;
		pane?: 'main' | 'split';
		onPreviewImage?: (
			images: AttachmentRef[],
			clicked: AttachmentRef,
			triggerEl: HTMLElement
		) => void;
	} = $props();

	let target = $derived(threadTarget);
	let isSplit = $derived(pane === 'split');
	let isFocusedPane = $derived((workspaceStore.focusedPane ?? 'main') === pane);
	let isDraft = $derived(isSplit ? false : workspaceStore.draftNewThread);
	let draft = $derived(
		target ? workspaceStore.getComposerDraft(target) : workspaceStore.composerDraft
	);
	let sendingMessage = $derived(
		target ? workspaceStore.isSendingMessage(target) : workspaceStore.sendingMessage
	);
	let freshSessionArmed = $derived(
		target ? workspaceStore.isFreshSessionArmed(target) : workspaceStore.freshSessionArmed
	);

	function setDraft(value: string, opts?: { fromRollback?: boolean }): void {
		if (target) {
			workspaceStore.setComposerDraft(value, target);
		} else {
			workspaceStore.composerDraft = value;
		}
		if (!opts?.fromRollback) {
			workspaceStore.noteComposerUserEdit?.(machineSlug);
			if (value.trim().length > 0) {
				workspaceStore.prewakeMachineForCompose?.(machineSlug);
			}
		}
	}

	function addAttachmentToStore(att: ComposerAttachment): void {
		if (target) workspaceStore.addComposerAttachment(att, target);
		else workspaceStore.addComposerAttachment(att);
	}

	function updateAttachmentInStore(localId: string, patch: Partial<ComposerAttachment>): void {
		if (target) workspaceStore.updateComposerAttachment(localId, patch, target);
		else workspaceStore.updateComposerAttachment(localId, patch);
	}

	function removeAttachmentFromStore(localId: string): void {
		if (target) workspaceStore.removeComposerAttachment(localId, target);
		else workspaceStore.removeComposerAttachment(localId);
	}

	function currentStoreAttachments(): ComposerAttachment[] {
		return target ? workspaceStore.getComposerAttachments(target) : workspaceStore.composerAttachments;
	}

	const mobileQuery = new MediaQuery('max-width: 767.98px');
	let isMobile = $derived(mobileQuery.current);
	const touchDeviceQuery = new MediaQuery('pointer: coarse');
	let isTouchDevice = $derived(touchDeviceQuery.current);

	const MAX_VISIBLE_MODELS = 40;
	const MODEL_SEARCH_THRESHOLD = 8;
	const MOB_INITIAL_MODELS = 5;

	const ACCESS_MODES: readonly {
		id: AccessMode;
		label: string;
		shortLabel: string;
		desc: string;
	}[] = [
		{
			id: 'full',
			label: 'YOLO',
			shortLabel: 'YOLO',
			desc: 'Skip tool and command approvals; connector grants still ask'
		},
		{
			id: 'supervised',
			label: 'Ask first',
			shortLabel: 'Ask',
			desc: 'Prompt before edits and shell commands'
		},
		{
			id: 'plan',
			label: 'Plan only',
			shortLabel: 'Plan',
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
	const uploadControllersById: Record<string, AbortController> = {};
	let failedThumbIds = $state<Record<string, boolean>>({});
	let composerAlert = $state<string | null>(null);
	let composerAlertTimer: ReturnType<typeof setTimeout> | null = null;

	function showComposerAlert(msg: string, opts?: { sticky?: boolean }): void {
		composerAlert = msg;
		if (composerAlertTimer) {
			clearTimeout(composerAlertTimer);
			composerAlertTimer = null;
		}
		if (!opts?.sticky) {
			composerAlertTimer = setTimeout(() => {
				composerAlert = null;
				composerAlertTimer = null;
			}, 6000);
		}
	}

	function dismissComposerAlert(): void {
		composerAlert = null;
		keptVoiceRecording = null;
		if (composerAlertTimer) {
			clearTimeout(composerAlertTimer);
			composerAlertTimer = null;
		}
	}

	// ---------- Host GPU Voice Dictation (I-2819, I-2822) ----------
	interface KeptVoiceRecording {
		wav: Blob;
		target: ThreadTarget;
		selStart: number;
		selEnd: number;
	}

	let voiceStatus = $derived(voiceStatusStore.status);
	let voicePhase = $state<'idle' | 'recording' | 'transcribing'>('idle');
	let voiceLevel = $state(0);
	let voiceElapsedMs = $state(0);
	let voiceWaitingDownload = $state(false);
	let keptVoiceRecording = $state<KeptVoiceRecording | null>(null);
	let voiceRecorder: VoiceRecorderHandle | null = null;
	let voiceAbort: AbortController | null = null;
	let voiceWaitTimer: ReturnType<typeof setTimeout> | null = null;
	let activeDictationTarget: ThreadTarget | null = null;
	let activeDictationSelStart = 0;
	let activeDictationSelEnd = 0;

	let voiceAvailable = $derived(Boolean(voiceStatus?.available));
	let voiceOffline = $derived(voiceStatus?.state === 'offline');
	let voiceHostName = $derived(voiceStatus?.host_name || 'your Mac');

	$effect(() => {
		voiceStatusStore.init();
	});

	// Plug into the global Workspace shortcut pipeline (⌘⇧D tap/hold, Esc cancel).
	$effect(() => {
		if (typeof window === 'undefined') return;
		const onVoiceShortcut = (ev: Event): void => {
			const custom = ev as CustomEvent<VoiceShortcutDetail>;
			const detail = custom.detail;
			if (!detail || detail.handled) return;
			const ownsActive = voicePhase !== 'idle';
			if (!ownsActive && !isFocusedPane) return;
			if (detail.action === 'cancel') {
				if (voicePhase === 'recording' || voicePhase === 'transcribing') {
					detail.handled = true;
					void cancelVoiceDictation();
				}
				return;
			}
			if (!voiceAvailable) return;
			if (detail.action === 'press') {
				detail.handled = true;
				if (voicePhase === 'idle') void startVoiceDictation();
				else if (voicePhase === 'recording') void stopVoiceDictation();
			} else if (detail.action === 'release') {
				if (voicePhase === 'recording') {
					detail.handled = true;
					void stopVoiceDictation();
				}
			}
		};
		window.addEventListener(VOICE_SHORTCUT_EVENT, onVoiceShortcut);
		return () => {
			window.removeEventListener(VOICE_SHORTCUT_EVENT, onVoiceShortcut);
		};
	});

	$effect(() => {
		return () => {
			if (voiceRecorder) {
				void voiceRecorder.cancel();
				voiceRecorder = null;
			}
			voiceAbort?.abort();
			voiceAbort = null;
			if (voiceWaitTimer) {
				clearTimeout(voiceWaitTimer);
				voiceWaitTimer = null;
			}
		};
	});

	function snapshotComposerTarget(): ThreadTarget {
		if (target) return { machine: target.machine, threadId: target.threadId };
		return {
			machine: workspaceStore.activeMachineSlug,
			threadId: workspaceStore.draftNewThread
				? '__draft__'
				: (workspaceStore.activeThreadId ?? '__none__')
		};
	}

	function sameComposerTarget(a: ThreadTarget, b: ThreadTarget): boolean {
		return a.machine === b.machine && a.threadId === b.threadId;
	}

	function appendDictatedTextToTarget(
		text: string,
		dest: ThreadTarget,
		capturedStart: number,
		capturedEnd: number
	): void {
		const clean = text.trim();
		if (!clean) return;
		const current = workspaceStore.getComposerDraft(dest);
		const stillOnTarget = sameComposerTarget(dest, snapshotComposerTarget());
		const selStart = stillOnTarget
			? (textareaEl?.selectionStart ?? current.length)
			: Math.min(capturedStart, current.length);
		const selEnd = stillOnTarget
			? (textareaEl?.selectionEnd ?? current.length)
			: Math.min(capturedEnd, current.length);
		const { nextDraft, nextCursor } = insertTranscriptAtCursor(current, selStart, selEnd, clean);
		workspaceStore.setComposerDraft(nextDraft, dest);
		workspaceStore.noteComposerUserEdit?.(dest.machine);
		if (nextDraft.trim().length > 0) {
			workspaceStore.prewakeMachineForCompose?.(dest.machine);
		}
		if (stillOnTarget) {
			requestAnimationFrame(() => {
				syncHeight();
				if (textareaEl) {
					textareaEl.focus();
					textareaEl.setSelectionRange(nextCursor, nextCursor);
				}
			});
		}
	}

	function clearVoiceWaitBanner(): void {
		voiceWaitingDownload = false;
		if (voiceWaitTimer) {
			clearTimeout(voiceWaitTimer);
			voiceWaitTimer = null;
		}
	}

	async function waitForDownloadReady(signal: AbortSignal): Promise<'ready' | 'failed' | 'timeout' | 'aborted'> {
		const deadline = Date.now() + 10 * 60_000;
		voiceWaitTimer = setTimeout(() => {
			if (!signal.aborted) voiceWaitingDownload = true;
		}, 1000);
		try {
			while (!signal.aborted && Date.now() < deadline) {
				await new Promise<void>((resolve) => {
					const t = setTimeout(resolve, 2000);
					signal.addEventListener(
						'abort',
						() => {
							clearTimeout(t);
							resolve();
						},
						{ once: true }
					);
				});
				if (signal.aborted) return 'aborted';
				const st = await voiceStatusStore.refresh(true);
				if (st.state === 'on' && st.ready) return 'ready';
				if (st.state === 'error' || st.state === 'no_room' || st.state === 'offline' || !st.available) {
					return 'failed';
				}
			}
			return signal.aborted ? 'aborted' : 'timeout';
		} finally {
			clearVoiceWaitBanner();
		}
	}

	async function runVoiceTranscription(
		wav: Blob,
		hadSpeech: boolean,
		dest: ThreadTarget,
		selStart: number,
		selEnd: number,
		opts?: { fromRetry?: boolean }
	): Promise<void> {
		if (!hadSpeech || wav.size <= 44) {
			voicePhase = 'idle';
			voiceElapsedMs = 0;
			return;
		}
		voicePhase = 'transcribing';
		voiceLevel = 0;
		const ac = new AbortController();
		voiceAbort = ac;
		try {
			// If retrying from an error/no_room/installing host, advance the host first.
			if (opts?.fromRetry) {
				const st = await voiceStatusStore.refresh(true);
				if (ac.signal.aborted) return;
				if (st.state === 'error' || st.state === 'no_room' || st.state === 'installing') {
					await warmVoice(dest.machine || undefined);
				}
			}

			// If the host is currently downloading the model, wait cleanly without blocking Send.
			if (voiceStatusStore.status?.state === 'installing') {
				const waitRes = await waitForDownloadReady(ac.signal);
				if (waitRes === 'aborted') return;
				if (waitRes !== 'ready') {
					keptVoiceRecording = { wav, target: dest, selStart, selEnd };
					showComposerAlert(
						formatVoiceFailure(null, voiceHostName, voiceStatusStore.status?.state),
						{ sticky: true }
					);
					return;
				}
			}

			let res;
			try {
				res = await transcribeVoice(wav, {
					machine: dest.machine || undefined,
					signal: ac.signal
				});
			} catch (err) {
				if (err instanceof DOMException && err.name === 'AbortError') return;
				if (extractVoiceErrorReason(err) === 'voice_installing') {
					const waitRes = await waitForDownloadReady(ac.signal);
					if (waitRes === 'aborted') return;
					if (waitRes !== 'ready') {
						keptVoiceRecording = { wav, target: dest, selStart, selEnd };
						showComposerAlert(
							formatVoiceFailure(err, voiceHostName, voiceStatusStore.status?.state),
							{ sticky: true }
						);
						return;
					}
					res = await transcribeVoice(wav, {
						machine: dest.machine || undefined,
						signal: ac.signal
					});
				} else {
					throw err;
				}
			}
			if (ac.signal.aborted) return;
			const transcript = (res.transcript ?? '').trim();
			if (!transcript) {
				keptVoiceRecording = null;
				showComposerAlert('No speech heard.');
				return;
			}
			keptVoiceRecording = null;
			dismissComposerAlert();
			appendDictatedTextToTarget(transcript, dest, selStart, selEnd);
		} catch (err) {
			if (err instanceof DOMException && err.name === 'AbortError') return;
			keptVoiceRecording = { wav, target: dest, selStart, selEnd };
			showComposerAlert(
				formatVoiceFailure(err, voiceHostName, voiceStatusStore.status?.state),
				{ sticky: true }
			);
		} finally {
			if (voiceAbort === ac) voiceAbort = null;
			clearVoiceWaitBanner();
			voicePhase = 'idle';
			voiceElapsedMs = 0;
		}
	}

	function retryKeptVoiceRecording(): void {
		const kept = keptVoiceRecording;
		if (!kept || voicePhase !== 'idle') return;
		composerAlert = null;
		void runVoiceTranscription(kept.wav, true, kept.target, kept.selStart, kept.selEnd, {
			fromRetry: true
		});
	}

	async function startVoiceDictation(): Promise<void> {
		if (!voiceAvailable || voicePhase !== 'idle') return;
		if (voiceOffline) {
			showComposerAlert(`You can't dictate while ${voiceHostName} is offline.`);
			return;
		}
		if (!browserSupportsVoiceCapture()) {
			showComposerAlert('Allow the microphone in your browser settings.');
			return;
		}
		dismissComposerAlert();
		const capturedTarget = snapshotComposerTarget();
		const currentText = workspaceStore.getComposerDraft(capturedTarget);
		activeDictationTarget = capturedTarget;
		activeDictationSelStart = textareaEl?.selectionStart ?? currentText.length;
		activeDictationSelEnd = textareaEl?.selectionEnd ?? currentText.length;
		voiceElapsedMs = 0;
		voiceLevel = 0;
		try {
			voiceRecorder = await startVoiceRecorder({
				onLevel: (lvl) => {
					voiceLevel = lvl;
				},
				onElapsedMs: (ms) => {
					voiceElapsedMs = ms;
				},
				onAutoStop: (wav) => {
					voiceRecorder = null;
					const dest = activeDictationTarget ?? snapshotComposerTarget();
					void runVoiceTranscription(
						wav,
						wav.size > 44,
						dest,
						activeDictationSelStart,
						activeDictationSelEnd
					);
				}
			});
			voicePhase = 'recording';
			// First tap on a preloaded Mac turns voice on after the browser allows the mic,
			// then warms the model in parallel while the user speaks (I-2822).
			const st = voiceStatusStore.status;
			if (st?.state === 'preloaded' && st.host_id) {
				const hostId = st.host_id;
				voiceStatusStore.markActivated();
				void enableVoiceHost(hostId).then(() => warmVoice(capturedTarget.machine || undefined));
			} else {
				void warmVoice(capturedTarget.machine || undefined);
			}
		} catch (err) {
			voiceRecorder = null;
			voicePhase = 'idle';
			const msg = err instanceof Error && err.message ? err.message : 'Could not open the microphone.';
			showComposerAlert(msg);
		}
	}

	async function stopVoiceDictation(): Promise<void> {
		if (voicePhase !== 'recording' || !voiceRecorder) return;
		const rec = voiceRecorder;
		voiceRecorder = null;
		const dest = activeDictationTarget ?? snapshotComposerTarget();
		const selStart = activeDictationSelStart;
		const selEnd = activeDictationSelEnd;
		const { wav, durationMs, hasSpeech } = await rec.stop();
		if (!hasSpeech || durationMs < 250) {
			voicePhase = 'idle';
			voiceLevel = 0;
			voiceElapsedMs = 0;
			if (durationMs >= 250) {
				showComposerAlert('No speech heard.');
			}
			return;
		}
		await runVoiceTranscription(wav, hasSpeech, dest, selStart, selEnd);
	}

	async function cancelVoiceDictation(): Promise<void> {
		if (voiceRecorder) {
			const rec = voiceRecorder;
			voiceRecorder = null;
			await rec.cancel();
		}
		voiceAbort?.abort();
		voiceAbort = null;
		clearVoiceWaitBanner();
		voicePhase = 'idle';
		voiceLevel = 0;
		voiceElapsedMs = 0;
	}

	function isSafeRasterImageFile(file: File): boolean {
		const mime = (file.type ?? '').split(';')[0].trim().toLowerCase();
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

	let attachments = $derived(
		target ? workspaceStore.getComposerAttachments(target) : workspaceStore.composerAttachments
	);
	let readyAttachments = $derived(attachments.filter((a) => a.upload_state === 'ready'));
	let hasUploadingAttachment = $derived(attachments.some((a) => a.upload_state === 'uploading'));
	let hasErrorAttachment = $derived(attachments.some((a) => a.upload_state === 'error'));

	let openMenu = $state<
		'actions' | 'agent' | 'worktree' | 'access' | 'mobile_settings' | 'context' | null
	>(
		null
	);
	// What the person picked for this thread; null is the default (followUp.ts).
	let submitStrategy = $state<'queue' | 'steer' | null>(null);
	$effect(() => {
		void workspaceStore.activeThreadId;
		submitStrategy = null;
	});
	// A manual compaction takes no steer: a follow-up waits for it, and Stop ends it.
	let manualCompacting = $derived.by(() => {
		const last = activeThread?.turns[activeThread.turns.length - 1];
		return Boolean(isStreaming && last?.streaming && isCompactionTurn(last));
	});
	let mentionedFiles = $state<string[]>([]);

	// @file autocomplete state
	let mentionActive = $state(false);
	let mentionStart = $state(-1);
	let mentionQuery = $state('');
	let mentionResults = $state<string[]>([]);
	let mentionIndex = $state(0);
	let mentionTimer: ReturnType<typeof setTimeout> | null = null;
	let mentionAbort: AbortController | null = null;

	// "this file" and "this page" point at what stands beside the thread, which its agent cannot
	// see. The composer offers the shown file (or the previewed address) as a mention; Tab or a
	// click takes it, Esc turns it down for this draft, and nothing attaches by itself.
	let pointerDismissed = $state<string | null>(null);
	let deskPointer = $derived.by((): DeskPointer | null => {
		if (target || isMobile || !draft) return null;
		const mode = workspaceStore.inspectorMode;
		const tab = mode === 'file' ? workspaceStore.activeFileTab : undefined;
		const preview = mode === 'preview' ? workspaceStore.previewTarget : undefined;
		const found = deskPointerFor(
			draft,
			{
				file:
					tab && tab.path && tab.machine === machineSlug
						? { path: tab.path, worktree: tab.worktree }
						: null,
				page: preview?.kind === 'port' ? { port: preview.port, path: preview.path } : null
			},
			{ root: currentWorktree?.path || activeThread?.worktree || undefined }
		);
		return found && found.label !== pointerDismissed ? found : null;
	});
	$effect(() => {
		void workspaceStore.activeThreadId;
		if (draft.trim() === '') pointerDismissed = null;
	});

	function acceptDeskPointer(): void {
		const pointer = deskPointer;
		if (!pointer) return;
		const caret = textareaEl?.selectionStart ?? draft.length;
		const next = applyDeskPointer(draft, caret, pointer);
		setDraft(next.draft);
		if (pointer.mention && !mentionedFiles.includes(pointer.mention)) {
			mentionedFiles = [...mentionedFiles, pointer.mention];
		}
		caretPos = next.caret;
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			textareaEl.focus();
			textareaEl.setSelectionRange(next.caret, next.caret);
		});
	}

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
	let mobAgentsEl = $state<HTMLDivElement | null>(null);
	let mobAgentsFadeLeft = $state(false);
	let mobAgentsFadeRight = $state(false);
	let mobModelsExpanded = $state(false);
	let mobSheetBodyEl = $state<HTMLDivElement | null>(null);
	let mobSheetFadeBottom = $state(false);
	let composerBoxEl = $state<HTMLDivElement | null>(null);
	let attStripEl = $state<HTMLDivElement | null>(null);
	let attCanScrollLeft = $state(false);
	let attCanScrollRight = $state(false);
	let plusBtnEl = $state<HTMLButtonElement | null>(null);
	let agentPickerBtnEl = $state<HTMLButtonElement | null>(null);
	let accessBtnEl = $state<HTMLButtonElement | null>(null);
	let accessMenuLeft = $state(0);

	function syncAccessMenuLeft(): void {
		if (!composerBoxEl || !accessBtnEl) return;
		const boxRect = composerBoxEl.getBoundingClientRect();
		const btnRect = accessBtnEl.getBoundingClientRect();
		const rawLeft = Math.max(0, btnRect.left - boxRect.left);
		const maxLeft = Math.max(0, boxRect.width - 260);
		accessMenuLeft = Math.round(Math.min(rawLeft, maxLeft));
	}

	function syncAttStripScroll(): void {
		const el = attStripEl;
		if (!el) {
			attCanScrollLeft = false;
			attCanScrollRight = false;
			return;
		}
		attCanScrollLeft = el.scrollLeft > 4;
		attCanScrollRight = el.scrollWidth - el.clientWidth - el.scrollLeft > 4;
	}

	function scrollAttStrip(dir: -1 | 1): void {
		const el = attStripEl;
		if (!el) return;
		el.scrollBy({ left: dir * 220, behavior: 'smooth' });
	}

	$effect(() => {
		const count = attachments.length;
		const el = attStripEl;
		void count;
		if (!el) {
			attCanScrollLeft = false;
			attCanScrollRight = false;
			return;
		}
		requestAnimationFrame(syncAttStripScroll);
		if (typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(syncAttStripScroll);
		ro.observe(el);
		return () => ro.disconnect();
	});

	// Local override for permissions when composing before a thread exists; stays in sync with store's Shift+Tab cycling.
	let draftAccess = $derived<AccessMode>(workspaceStore.draftAccessMode ?? 'full');

	let availableAgents = $derived(
		target
			? (workspaceStore.agentsForMachine?.(target.machine) ?? workspaceStore.agents)
			: workspaceStore.agents
	);
	// Gemini CLI is omitted from the Workspace composer picker while backend/CLI
	// support and existing Gemini threads keep working via availableAgents.
	let pickerAgents = $derived<AgentOption[]>(
		availableAgents.filter((a) => a.kind !== 'gemini')
	);

	let activeThread = $derived(
		target
			? workspaceStore.getThreadDetail(target)
			: workspaceStore.draftNewThread
				? undefined
				: workspaceStore.activeThread
	);
	let threadSummary = $derived(
		target ? workspaceStore.getThreadSummary(target) : workspaceStore.activeThreadSummary
	);
	let isStreaming = $derived((activeThread?.status ?? threadSummary?.status) === 'working');
	let isWaitingBackground = $derived(
		Boolean(activeThread?.status === 'working' && activeThread?.waiting_background)
	);
	let hasRunningBackgroundSubagents = $derived.by(() => {
		if (!activeThread || activeThread.status !== 'working') return false;
		if (activeThread.waiting_background) return true;
		const turns = Array.isArray(activeThread.turns) ? activeThread.turns : [];
		for (let i = turns.length - 1; i >= Math.max(0, turns.length - 3); i--) {
			const steps = turns[i]?.steps;
			if (
				Array.isArray(steps) &&
				steps.some((s) => s.kind === 'subagent' && s.status === 'running')
			) {
				return true;
			}
		}
		return false;
	});
	let currentAgent = $derived<AgentKind>(
		target
			? workspaceStore.getAgentFor(target)
			: (activeThread?.agent ?? workspaceStore.draftAgent)
	);
	let supportsLiveSteer = $derived(takesSteer(currentAgent));
	let followUp = $derived(
		followUpFor(currentAgent, activeThread, submitStrategy, shortcutPrefs.defaultFollowUp)
	);
	let alternateFollowUp = $derived(alternateFollowUpFor(currentAgent, activeThread, followUp));
	let sendKeyLabel = $derived(
		shortcutPrefs.sendKey === 'mod-enter' ? formatShortcut('⌘↵') : formatShortcut('↵')
	);
	let altSendKeyLabel = $derived(shortcutPrefs.formatPrimary('send-alternate'));
	// The other follow-up's key, short enough to sit inside the Steer / Send next control.
	let altSendKeyHint = $derived(
		formatShortcutCompact(shortcutPrefs.primaryCombo('send-alternate') ?? '')
	);
	let currentModel = $derived<string>(
		target
			? workspaceStore.getModelFor(target)
			: (activeThread?.model ?? workspaceStore.draftModel)
	);
	let currentAccess = $derived<AccessMode>(
		activeThread?.access_mode ?? threadSummary?.access_mode ?? draftAccess
	);
	let currentEffort = $derived<EffortLevel | undefined>(
		target ? workspaceStore.getEffortFor(target) : workspaceStore.activeEffort
	);
	let currentModelOption = $derived<AgentModelOption | undefined>(
		target ? workspaceStore.getModelOptionFor(target) : workspaceStore.currentModelOption
	);
	let machineSlug = $derived(target?.machine ?? workspaceStore.activeMachineSlug);
	let pendingApprovals = $derived(
		target
			? workspaceStore.getPendingApprovals(target)
			: workspaceStore.draftNewThread
				? []
				: workspaceStore.activePendingApprovals
	);
	let targetLeadGoal = $derived(
		target
			? workspaceStore.goals?.find(
					(g) => g.machine === target.machine && g.lead_thread_id === target.threadId
				)
			: workspaceStore.activeGoal
	);

	let pickerEffortGroup = $derived.by<ModelVariantGroup | undefined>(() => {
		const ag = pickerAgent;
		if (!ag) return undefined;
		if (ag.kind === currentAgent) {
			const match = groupedPickerModels.find((g) => g.members.some((m) => m.id === currentModel));
			if (match) return match;
		}
		// Never follow hover (`modelHighlightIdx`): toggling `.mp-effort-footer`
		// inside the bottom-anchored `.mp-popover` shifts rows under the pointer
		// and causes an oscillation loop on agents with mixed effort/non-effort
		// models (Antigravity).
		return (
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

	async function validateRasterImageFile(file: File): Promise<string | null> {
		if (file.size === 0) return 'File is empty.';
		const mime = (file.type ?? '').split(';')[0].trim().toLowerCase();
		const name = file.name.toLowerCase();
		const isPng = mime === 'image/png' || name.endsWith('.png');
		const isJpeg = mime === 'image/jpeg' || mime === 'image/jpg' || /\.jpe?g$/i.test(name);
		const isGif = mime === 'image/gif' || name.endsWith('.gif');
		const isWebp = mime === 'image/webp' || name.endsWith('.webp');

		if (typeof file.slice === 'function') {
			try {
				const buf = await file.slice(0, 16).arrayBuffer();
				const b = new Uint8Array(buf);
				if (isPng) {
					const hasPngSig =
						b.length >= 8 &&
						b[0] === 0x89 &&
						b[1] === 0x50 &&
						b[2] === 0x4e &&
						b[3] === 0x47 &&
						b[4] === 0x0d &&
						b[5] === 0x0a &&
						b[6] === 0x1a &&
						b[7] === 0x0a;
					// Valid PNG requires at least signature + IHDR + IEND (>= 33 bytes).
					if (!hasPngSig || file.size < 33) {
						return 'Invalid image.';
					}
				} else if (isJpeg) {
					const hasJpegSig = b.length >= 3 && b[0] === 0xff && b[1] === 0xd8 && b[2] === 0xff;
					if (!hasJpegSig || file.size < 16) {
						return 'Invalid image.';
					}
				} else if (isGif) {
					const hasGifSig =
						b.length >= 4 && b[0] === 0x47 && b[1] === 0x49 && b[2] === 0x46 && b[3] === 0x38;
					if (!hasGifSig || file.size < 14) {
						return 'Invalid image.';
					}
				} else if (isWebp) {
					const hasWebpSig =
						b.length >= 12 &&
						b[0] === 0x52 &&
						b[1] === 0x49 &&
						b[2] === 0x46 &&
						b[3] === 0x46 &&
						b[8] === 0x57 &&
						b[9] === 0x45 &&
						b[10] === 0x42 &&
						b[11] === 0x50;
					if (!hasWebpSig || file.size < 16) {
						return 'Invalid image.';
					}
				}
			} catch {
				// Fall through to decode check if slice/arrayBuffer is unavailable.
			}
		}

		if (typeof createImageBitmap === 'function') {
			try {
				const bmp = await createImageBitmap(file);
				bmp.close();
			} catch {
				return 'Invalid image.';
			}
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

		if (file.size === 0) {
			const msg = 'File is empty.';
			delete retryFilesById[localId];
			if (existingLocalId) {
				updateAttachmentInStore(localId, {
					upload_state: 'error',
					error_message: msg
				});
			} else {
				addAttachmentToStore({
					local_id: localId,
					name: file.name,
					kind: 'file',
					is_image: false,
					mime: file.type || 'application/octet-stream',
					size: 0,
					size_bytes: 0,
					upload_state: 'error',
					error_message: msg
				});
			}
			showComposerAlert(msg);
			return;
		}

		if (isImage) {
			const imgErr = await validateRasterImageFile(file);
			if (imgErr) {
				delete retryFilesById[localId];
				if (existingLocalId) {
					updateAttachmentInStore(localId, {
						is_image: false,
						object_url: undefined,
						data_url: undefined,
						upload_state: 'error',
						error_message: imgErr
					});
				} else {
					addAttachmentToStore({
						local_id: localId,
						name: file.name,
						kind: 'image',
						is_image: false,
						mime: file.type || 'image/png',
						size: file.size,
						size_bytes: file.size,
						upload_state: 'error',
						error_message: imgErr
					});
				}
				showComposerAlert(`${file.name}: ${imgErr}`);
				return;
			}
		}

		retryFilesById[localId] = file;
		if (failedThumbIds[localId]) {
			const next = { ...failedThumbIds };
			delete next[localId];
			failedThumbIds = next;
		}

		let createdObjectUrl: string | undefined;
		if (existingLocalId) {
			updateAttachmentInStore(localId, {
				upload_state: 'uploading',
				error_message: undefined
			});
		} else {
			if (isImage && typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
				try {
					createdObjectUrl = URL.createObjectURL(file);
				} catch {
					createdObjectUrl = undefined;
				}
			}
			const optimistic: ComposerAttachment = {
				local_id: localId,
				name: file.name,
				kind: isImage ? 'image' : 'file',
				is_image: isImage,
				mime: file.type || (isImage ? 'image/png' : 'application/octet-stream'),
				size: file.size,
				size_bytes: file.size,
				object_url: createdObjectUrl,
				upload_state: 'uploading'
			};
			addAttachmentToStore(optimistic);

			if (
				!createdObjectUrl &&
				isImage &&
				file.size <= MAX_OPTIMISTIC_PREVIEW_BYTES &&
				typeof FileReader !== 'undefined'
			) {
				const reader = new FileReader();
				reader.onload = () => {
					if (typeof reader.result !== 'string') return;
					const current = currentStoreAttachments().find(
						(a) => a.local_id === localId
					);
					if (current && current.upload_state === 'uploading') {
						updateAttachmentInStore(localId, {
							data_url: reader.result
						});
					}
				};
				reader.readAsDataURL(file);
			}
		}

		uploadControllersById[localId]?.abort();
		const controller = new AbortController();
		uploadControllersById[localId] = controller;

		try {
			const targetMachine = workspaceStore.machines.find((m) => m.slug === slug);
			if (targetMachine?.resting || workspaceStore.isMachineWaking?.(slug)) {
				await workspaceStore.ensureMachineAwakeForComposer?.(slug);
				if (controller.signal.aborted) return;
			}
			let uploaded: Awaited<ReturnType<typeof api.uploadAttachment>> | undefined;
			const uploadDelays = [250, 650, 1400] as const;
			for (let attempt = 0; attempt <= uploadDelays.length; attempt++) {
				try {
					uploaded = await api.uploadAttachment(slug, file, {
						signal: controller.signal
					});
					break;
				} catch (uploadErr) {
					const retryable =
						attempt < uploadDelays.length &&
						uploadErr instanceof api.WorkspaceApiError &&
						(uploadErr.code === 'workspace_dial_failed' ||
							uploadErr.code === 'machine_not_running' ||
							uploadErr.code === 'upstream_unreachable');
					if (!retryable || controller.signal.aborted) {
						throw uploadErr;
					}
					if (uploadErr.code === 'machine_not_running') {
						await workspaceStore.ensureMachineAwakeForComposer?.(slug);
					} else {
						await new Promise<void>((r) => setTimeout(r, uploadDelays[attempt]));
					}
				}
			}
			const { attachment } = uploaded!;
			if (uploadControllersById[localId] === controller) {
				delete uploadControllersById[localId];
			}
			if (controller.signal.aborted) return;
			delete retryFilesById[localId];
			updateAttachmentInStore(localId, {
				...attachment,
				data_url: undefined,
				object_url: undefined,
				upload_state: 'ready',
				error_message: undefined
			});
		} catch (err) {
			if (uploadControllersById[localId] === controller) {
				delete uploadControllersById[localId];
			}
			if (
				controller.signal.aborted ||
				(err instanceof DOMException && err.name === 'AbortError') ||
				(err instanceof Error && err.name === 'AbortError')
			) {
				return;
			}
			const msg = formatWorkspaceError(err, 'Upload failed');
			updateAttachmentInStore(localId, {
				upload_state: 'error',
				error_message: msg
			});
			showComposerAlert(msg);
		}
	}

	function enqueueFiles(files: File[]): void {
		if (files.length === 0) return;
		let remainingSlots = MAX_ATTACHMENTS - currentStoreAttachments().length;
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
		if (accepted > 0) {
			workspaceStore.noteComposerUserEdit?.(machineSlug);
			workspaceStore.prewakeMachineForCompose?.(machineSlug);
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
		if (e.defaultPrevented) return;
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
						needsName && (blob.type ?? '').toLowerCase().startsWith('image/')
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
			removeAttachmentFromStore(att.local_id);
			return;
		}
		void uploadSingleFile(file, att.local_id);
	}

	function removeAttachment(att: ComposerAttachment): void {
		const controller = uploadControllersById[att.local_id];
		if (controller) {
			delete uploadControllersById[att.local_id];
			controller.abort();
		}
		delete retryFilesById[att.local_id];
		if (failedThumbIds[att.local_id]) {
			const next = { ...failedThumbIds };
			delete next[att.local_id];
			failedThumbIds = next;
		}
		removeAttachmentFromStore(att.local_id);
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

	/**
	 * A right-click on an attached file. The text field beside it keeps the
	 * browser's menu (spelling, paste). A chip that can only be removed has no menu.
	 */
	function attachmentContextMenu(
		att: ComposerAttachment,
		canView: boolean
	): ContextMenuInput[] | null {
		return menuOrNull([
			canView && {
				type: 'item',
				id: 'view-attachment',
				label: 'View',
				icon: 'maximize',
				run: () => {
					const focused = document.activeElement;
					if (focused instanceof HTMLElement) openComposerLightbox(att, focused);
				}
			},
			att.upload_state === 'error' &&
				Boolean(retryFilesById[att.local_id]) && {
					type: 'item',
					id: 'retry-attachment',
					label: 'Retry',
					icon: 'refresh',
					run: () => retryAttachment(att)
				},
			{
				type: 'item',
				id: 'remove-attachment',
				label: 'Remove',
				icon: 'x',
				run: () => removeAttachment(att)
			}
		]);
	}

	async function pickEffort(level: EffortLevel): Promise<void> {
		const targetAg = pickerAgent;
		const targetGroup = pickerEffortGroup;
		const resolved = targetGroup ? resolveVariantForEffort(targetGroup, level) : null;
		const targetModel = resolved?.model;
		if (targetAg && targetModel && (targetAg.kind !== currentAgent || targetModel.id !== currentModel)) {
			if (!target) {
				workspaceStore.setDraftAgentModel(targetAg.kind, targetModel.id, level);
			}
			if (activeThread || target) {
				try {
					const patch = {
						agent: targetAg.kind,
						model: targetModel.id,
						effort: level
					};
					if (target) {
						await workspaceStore.updateThreadSettings(patch, target);
					} else {
						await workspaceStore.updateThreadSettings(patch);
					}
					return;
				} catch (err) {
					toast.error(err instanceof Error ? err.message : 'Failed to update effort');
					return;
				}
			}
			return;
		}
		if (target) {
			await workspaceStore.setEffort(level, target);
		} else {
			await workspaceStore.setEffort(level);
		}
	}

	let pickerAgent = $derived.by<AgentOption | undefined>(() => {
		const exact = pickerAgents.find((a) => a.kind === pickerAgentKind && a.installed);
		if (exact) return exact;
		const current = pickerAgents.find((a) => a.kind === currentAgent && a.installed);
		if (current) return current;
		return pickerAgents.find((a) => a.installed) ?? pickerAgents[0];
	});

	// An agent the machine reports as logged out: a mark on its tab, and the
	// login under the tabs once it is picked. The tab stays selectable.
	function agentLoggedOut(kind: AgentKind): boolean {
		const entry = agentLogins.find(machineSlug, kind);
		return !!entry && canLogIn(entry) && entry.login === 'not_logged_in';
	}
	let pickerLoggedOut = $derived(pickerAgent ? agentLoggedOut(pickerAgent.kind) : false);

	function logInPickerAgent(): void {
		if (!pickerAgent || !machineSlug) return;
		const kind = pickerAgent.kind;
		closeAllPopovers();
		agentLogins.open(machineSlug, kind);
	}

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

	function resolveBrandKind(
		modelId?: string,
		provider?: string,
		label?: string,
		fallbackAgent?: AgentKind
	): string {
		const hay = `${modelId ?? ''} ${label ?? ''}`.toLowerCase();
		if (hay.includes('claude')) return 'claude';
		if (hay.includes('gemini')) return 'gemini';
		if (
			hay.includes('gpt') ||
			hay.includes('codex') ||
			/(?:^|[\s/_-])o[134](?:[\s._-]|$)/.test(hay)
		) {
			return 'openai';
		}
		if (hay.includes('orchestrator') || hay.includes('antigravity')) return 'antigravity';
		if (hay.includes('deepseek')) return 'deepseek';
		const prov = (provider ?? '').trim().toLowerCase();
		if (prov.includes('anthropic')) return 'claude';
		if (prov.includes('google') || prov.includes('gemini')) return 'gemini';
		if (prov.includes('openai')) return 'openai';
		if (prov.includes('deepseek')) return 'deepseek';
		if (prov.includes('ollama')) return 'ollama';
		return fallbackAgent ?? '';
	}

	function rowBrandKind(g: ModelVariantGroup, agent?: AgentOption): string {
		return resolveBrandKind(g.defaultModel.id, g.provider, g.label, agent?.kind);
	}

	function shortAgentLabel(ag: AgentOption): string {
		switch (ag.kind) {
			case 'claude':
				return 'Claude';
			case 'codex':
				return 'Codex';
			case 'agy':
				return 'Antigravity';
			case 'gemini':
				return 'Gemini';
			case 'opencode':
				return 'opencode';
			case 'pi':
				return 'pi';
			default:
				return ag.label;
		}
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

	let mobileVisibleModels = $derived.by(() => {
		const all = filteredModels.visible;
		if (trimmedModelQuery || mobModelsExpanded || all.length <= MOB_INITIAL_MODELS) return all;
		const short = all.slice(0, MOB_INITIAL_MODELS);
		// The short list keeps every row that says a figure, so the set that is
		// free shows beside the one that runs low.
		let at = short.length - 1;
		for (const g of all.slice(MOB_INITIAL_MODELS)) {
			if (!pickerRowFigures[g.key]) continue;
			while (at > 0 && pickerRowFigures[short[at].key]) at -= 1;
			if (at <= 0) break;
			short[at] = g;
			at -= 1;
		}
		return short;
	});

	/** The worktree the phone's branch select picked for a new thread. */
	let pickedWorktree = $state('');
	$effect(() => {
		void machineSlug;
		void activeThread?.id;
		return () => {
			pickedWorktree = '';
		};
	});

	let currentWorktree = $derived.by(() => {
		const list = workspaceStore.gitState?.worktrees ?? [];
		if (!activeThread) {
			return (
				list.find((w) => w.path === pickedWorktree) ?? list.find((w) => w.is_primary) ?? list[0]
			);
		}
		const wtPath = activeThread.worktree ?? workspaceStore.gitState?.active_worktree;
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
			if (!activeThread && !target) {
				await workspaceStore.createThread({
					agent: currentAgent,
					model: currentModel || undefined,
					effort: currentEffort,
					worktree: pickedWorktree || undefined,
					access_mode: mode,
					prompt: trimmed
				});
			} else {
				const sendOpts = {
					mode: isStreaming && !isWaitingBackground ? followUp : ('send' as const),
					effort: currentEffort
				};
				if (target) {
					await workspaceStore.sendMessage(trimmed, sendOpts, target);
				} else {
					await workspaceStore.sendMessage(trimmed, sendOpts);
				}
			}
			return;
		}
		toast(`Mode: ${label}`);
	}

	async function handleEffortSlash(arg: string): Promise<void> {
		const hit = currentVariantHit;
		const levels = hit?.group.variants
			? hit.group.effortLevels
			: (currentModelOption?.effort_levels ?? []);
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
						: norm === 'xhigh' || norm === 'extra' || norm === 'extra-high' || norm === 'extra high'
							? 'xhigh'
							: norm === 'max'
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
		if (target) {
			await workspaceStore.setEffort(mapped, target);
		} else {
			await workspaceStore.setEffort(mapped);
		}
		toast(`Effort: ${formatPickerEffortLabel(mapped, hit?.group)}`);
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
					setDraft('/btw ');
					requestAnimationFrame(() => {
						if (!textareaEl) return;
						const len = draft.length;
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
				void workspaceStore.refreshAgents?.();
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
				if (!activeThread && !target) {
					toast('Start a thread before using /clear');
					return;
				}
				if (target) workspaceStore.armFreshSession(target);
				else workspaceStore.armFreshSession();
				textareaEl?.focus();
			}
		},
		{
			name: '/compact',
			description: 'Compact conversation context',
			category: 'thread',
			argHint: '[what to keep]',
			insertOnPick: true,
			run: async (arg) => {
				if (target) await workspaceStore.compactThread(arg, target);
				else await workspaceStore.compactThread(arg);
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
			description: 'Set reasoning effort (low, medium, high, xhigh, max)',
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
			// `/goal` itself stays the agent's own: Claude and Codex each have one. Typing it finds this too.
			name: '/new-goal',
			matches: ['/goal'],
			description: 'Start a goal, with steps and workers',
			category: 'workspace',
			argHint: '[what should get done]',
			run: (arg) => workspaceStore.openStartGoalDialog({ text: arg.trim() || undefined })
		},
		{
			name: '/done',
			aliases: ['/settle'],
			description: 'Mark current thread done',
			category: 'workspace',
			run: async () => {
				const m = activeThread?.machine ?? target?.machine;
				const id = activeThread?.id ?? target?.threadId;
				if (!m || !id) {
					toast('No active thread');
					return;
				}
				await workspaceStore.settleThread(m, id, true);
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
				const slug = machineSlug;
				if (!slug) return;
				await workspaceStore.createSnapshot(slug);
			}
		},
		{
			name: '/thaw',
			aliases: ['/wake'],
			description: 'Resume or thaw this machine',
			category: 'workspace',
			run: async () => {
				const slug = machineSlug;
				if (slug) await workspaceStore.runLifecycle(slug, 'wake');
			}
		},
		{
			name: '/freeze',
			description: 'Freeze this machine',
			category: 'workspace',
			run: async () => {
				const slug = machineSlug;
				if (slug) await workspaceStore.runLifecycle(slug, 'freeze');
			}
		}
	];

	let availableSkills = $derived<SlashCommandOption[]>(
		workspaceStore.slashCommands.filter((item) => item.category === 'skill')
	);

	let allSlashCommands = $derived.by<SlashCommand[]>(() => {
		// `/compact` waits for a focus only when the thread's agent takes one.
		const compactFocus = takesCompactFocus(activeThread);
		const builtins: SlashCommand[] = builtinSlashCommands.map((c) =>
			c.name === '/compact' && !compactFocus
				? { ...c, argHint: undefined, insertOnPick: false }
				: c
		);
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
					if (!activeThread && !target) {
						await workspaceStore.createThread({
							agent: currentAgent,
							model: currentModel || undefined,
							effort: currentEffort,
							worktree: pickedWorktree || undefined,
							access_mode: draftAccess,
							prompt
						});
					} else {
						const sendOpts = {
							mode: isStreaming && !isWaitingBackground ? followUp : ('send' as const),
							effort: currentEffort
						};
						if (target) {
							await workspaceStore.sendMessage(prompt, sendOpts, target);
						} else {
							await workspaceStore.sendMessage(prompt, sendOpts);
						}
					}
				}
			});
		}
		return [...builtins, ...dynamic];
	});

	$effect(() => {
		const machine = machineSlug;
		const agent = currentAgent;
		const worktree = currentWorktree?.path;
		if (!machine || !agent) return;
		if (target && machine !== workspaceStore.activeMachineSlug) return;
		void workspaceStore.refreshCommandsForAgent(agent, worktree);
	});

	// `/compact` is listed only for a thread whose agent can compact; typed anyway, it answers why not.
	let slashMatches = $derived(
		matchSlashCommands(allSlashCommands, draft).filter(
			(c) =>
				(c.name !== '/compact' || offersCompact(activeThread)) &&
				(c.name !== '/new-goal' || workspaceStore.goalsSupportedOn(machineSlug))
		)
	);

	let slashOpen = $derived(
		slashMatches.length > 0 && !mentionActive && slashDismissedDraft !== draft
	);

	let showSlashCategories = $derived.by(() => {
		const parsed = parseSlashInput(draft);
		return Boolean(parsed && !parsed.hasSpace && parsed.bare === '');
	});

	let skillTrigger = $derived(parseDollarSkillTrigger(draft, caretPos));

	let skillMatches = $derived(
		skillTrigger ? matchDollarSkills(availableSkills, skillTrigger.query) : []
	);

	let skillOpen = $derived(
		Boolean(skillTrigger) &&
			skillMatches.length > 0 &&
			!mentionActive &&
			!slashOpen &&
			skillDismissedDraft !== draft
	);

	let deskPointerShown = $derived(
		Boolean(deskPointer) && !mentionActive && !slashOpen && !skillOpen && !openMenu
	);

	let referencedSkills = $derived(extractActiveDollarSkills(draft, availableSkills));

	let armedAside = $derived(getArmedAsideDraft(draft));

	function syncCaret(): void {
		if (!textareaEl) {
			caretPos = draft.length;
			return;
		}
		caretPos = textareaEl.selectionStart ?? draft.length;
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
		if (draft.trim() === '/') {
			setDraft('');
			caretPos = 0;
			return;
		}
		setDraft('/');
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
		setDraft(next);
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
		const currentDraft = draft;
		const active = parseDollarSkillTrigger(currentDraft, caretPos);
		if (active && active.query === '') {
			const next = currentDraft.slice(0, active.start) + currentDraft.slice(active.end);
			setDraft(next);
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
				? (textareaEl.selectionStart ?? currentDraft.length)
				: currentDraft.length;
		const before = currentDraft.slice(0, pos);
		const after = currentDraft.slice(pos);
		const needsSpace = before.length > 0 && !/[\s([{,:;]$/.test(before);
		const insert = needsSpace ? ' $' : '$';
		const next = `${before}${insert}${after}`;
		const nextPos = before.length + insert.length;
		setDraft(next);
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
		const { nextDraft, nextCaret } = insertDollarSkillToken(draft, trigger, skill.name);
		setDraft(nextDraft);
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
		const next = removeDollarSkillToken(draft, skillName);
		setDraft(next);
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
		setDraft(armed.question);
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
		const minH = hero ? 54 : 38;
		const next = Math.min(200, Math.max(minH, textareaEl.scrollHeight));
		textareaEl.style.height = `${next}px`;
	}

	$effect(() => {
		void draft;
		void hero;
		syncHeight();
	});

	let activeDecisionKey = $derived.by(() => {
		if (!activeThread || isDraft) return '';
		const pending = pendingApprovals[0];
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
				draft.trim() === '' &&
				attachments.length === 0
			) {
				textareaEl.blur();
			}
		}
	});

	$effect(() => {
		void (target?.threadId ?? workspaceStore.activeThreadId);
		void isDraft;
		dismissComposerAlert();
	});

	let seenFocusNonce = workspaceStore.composerFocusNonce;
	$effect(() => {
		const nonce = workspaceStore.composerFocusNonce;
		if (nonce === seenFocusNonce) return;
		seenFocusNonce = nonce;
		if (nonce > 0 && isFocusedPane && textareaEl) {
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
			mobSheetFadeBottom = false;
			return;
		}
		void pickerAgents.length;
		void filteredModels.visible.length;
		void mobModelsExpanded;
		void sortedWorktrees.length;
		updateMobAgentsFade();
		updateMobSheetFade();
		const raf = requestAnimationFrame(() => {
			updateMobAgentsFade();
			updateMobSheetFade();
		});
		if (typeof ResizeObserver === 'undefined') {
			return () => cancelAnimationFrame(raf);
		}
		const ro = new ResizeObserver(() => {
			updateMobAgentsFade();
			updateMobSheetFade();
		});
		if (mobAgentsEl) ro.observe(mobAgentsEl);
		if (mobSheetBodyEl) ro.observe(mobSheetBodyEl);
		return () => {
			cancelAnimationFrame(raf);
			ro.disconnect();
		};
	});

	function closeAllPopovers(): void {
		openMenu = null;
		mentionActive = false;
		modelQuery = '';
		mobModelsExpanded = false;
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
			pickerAgents.find((a) => a.kind === currentAgent && a.installed)?.kind ??
			pickerAgents.find((a) => a.installed)?.kind ??
			pickerAgents[0]?.kind ??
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
		if (rootEl) {
			const room = window.innerHeight - rootEl.getBoundingClientRect().bottom - 16;
			rootEl.style.setProperty('--mp-room', `${Math.max(200, Math.floor(room))}px`);
		}
		openMenu = 'agent';
		void workspaceStore.refreshAgents?.();
		focusDesktopPicker();
	}

	// Another part of the page asked for the picker (a turn a usage limit ended).
	let seenPickerNonce = workspaceStore.modelPickerNonce;
	$effect(() => {
		const nonce = workspaceStore.modelPickerNonce;
		if (nonce === seenPickerNonce) return;
		seenPickerNonce = nonce;
		if (!isFocusedPane) return;
		// After the click that asked: a click outside the composer closes its menus.
		const timer = setTimeout(() => {
			if (isMobile) {
				if (openMenu !== 'mobile_settings') toggleMobileSettings();
			} else if (openMenu !== 'agent') {
				toggleAgentPicker();
			}
		}, 0);
		return () => clearTimeout(timer);
	});

	function toggleMobileSettings(): void {
		mentionActive = false;
		if (openMenu === 'mobile_settings') {
			openMenu = null;
			modelQuery = '';
			mobModelsExpanded = false;
			modelListNavActive = false;
			return;
		}
		pickerAgentKind = initialPickerAgent();
		modelQuery = '';
		mobModelsExpanded = false;
		modelHighlightIdx = 0;
		modelListNavActive = false;
		openMenu = 'mobile_settings';
		void workspaceStore.refreshAgents?.();
	}

	function selectPickerAgent(ag: AgentOption): void {
		if (!ag.installed) return;
		pickerAgentKind = ag.kind;
		modelQuery = '';
		mobModelsExpanded = false;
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
			if (slashOpen) slashDismissedDraft = draft;
			if (skillOpen) skillDismissedDraft = draft;
		}
	}

	function handleWindowKeyDown(e: KeyboardEvent): void {
		if (!isFocusedPane) return;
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
				e.stopImmediatePropagation();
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
			e.stopImmediatePropagation();
			modelQuery = '';
			modelHighlightIdx = 0;
			return;
		}
		if (openMenu || mentionActive) {
			const prevMenu = openMenu;
			e.preventDefault();
			e.stopImmediatePropagation();
			closeAllPopovers();
			if (prevMenu === 'actions') {
				plusBtnEl?.focus({ preventScroll: true });
			} else if (prevMenu === 'access') {
				accessBtnEl?.focus({ preventScroll: true });
			} else if (prevMenu === 'context') {
				ctxBtnEl?.focus({ preventScroll: true });
			} else if (mentionActive) {
				textareaEl?.focus({ preventScroll: true });
			}
		}
	}

	$effect(() => {
		if (typeof window === 'undefined') return;
		if (!openMenu && !mentionActive) return;
		window.addEventListener('keydown', handleWindowKeyDown, true);
		return () => {
			window.removeEventListener('keydown', handleWindowKeyDown, true);
		};
	});

	function checkMentionTrigger(): void {
		if (!textareaEl) return;
		const pos = textareaEl.selectionStart ?? 0;
		const before = draft.slice(0, pos);
		const match = /(^|\s)@([^\s@]*)$/.exec(before);
		if (!match) {
			mentionActive = false;
			mentionStart = -1;
			return;
		}
		const query = match[2] ?? '';
		// A mention that is already whole, with a full stop after it, asks the list nothing.
		if (isWholeMention(query, mentionedFiles)) {
			mentionActive = false;
			mentionStart = -1;
			return;
		}
		openMenu = null;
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
		const slug = machineSlug;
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
		const current = draft;
		const needsSpace = current.length > 0 && !/\s$/.test(current);
		setDraft(`${current}${needsSpace ? ' ' : ''}@`);
		requestAnimationFrame(() => {
			if (!textareaEl) return;
			const len = draft.length;
			textareaEl.focus();
			textareaEl.setSelectionRange(len, len);
			checkMentionTrigger();
		});
	}

	function insertMention(filePath: string): void {
		if (!textareaEl || mentionStart < 0) return;
		const pos = textareaEl.selectionStart ?? draft.length;
		const before = draft.slice(0, mentionStart);
		const after = draft.slice(pos);
		const insertion = `@${filePath} `;
		setDraft(`${before}${insertion}${after}`);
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
			setDraft(`${cmd.name} `);
			requestAnimationFrame(() => {
				if (!textareaEl) return;
				const len = draft.length;
				textareaEl.focus();
				textareaEl.setSelectionRange(len, len);
			});
			return;
		}
		openMenu = null;
		const typed = draft;
		setDraft('');
		try {
			await cmd.run(arg);
		} catch (err) {
			// The command did not run: hand back what the person typed.
			if (typed.trim() && !draft) {
				setDraft(typed, { fromRollback: true });
				slashDismissedDraft = typed;
			}
			toast.error(formatWorkspaceError(err, `Command ${cmd.name} failed`));
		}
	}

	async function submit(forcedMode?: 'send' | 'steer' | 'interrupt' | 'queue'): Promise<void> {
		if (isTransitionalMachine) return;
		const raw = draft.trim();
		const outgoingAtts: AttachmentRef[] = readyAttachments.map((a) => {
			const canonicalUrl = a.url && !api.isEphemeralPreviewUrl(a.url) ? a.url : undefined;
			return {
				id: a.id,
				name: a.name,
				kind: a.kind,
				path: a.path,
				mime: a.mime,
				size: a.size ?? a.size_bytes,
				size_bytes: a.size_bytes ?? a.size,
				is_image: a.is_image,
				preview_url: a.preview_url || canonicalUrl,
				url: canonicalUrl,
				width: a.width,
				height: a.height
			};
		});
		if (!raw && outgoingAtts.length === 0) {
			if (hasErrorAttachment) {
				showComposerAlert('Remove the failed attachment to send.');
			} else if (hasUploadingAttachment) {
				showComposerAlert('Wait for attachments to finish uploading.');
			}
			return;
		}

		// No machine can receive this: say so instead of dropping the task.
		if (!activeMachine && workspaceStore.machines.length === 0) {
			showComposerAlert(NO_MACHINE_MESSAGE);
			return;
		}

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
					if (hasActiveMachineWakeError) return;
					closeAllPopovers();
					await executeSlash(exactSlash, parsed.arg, false);
					return;
				}
			}
		}

		if (hasErrorAttachment) {
			showComposerAlert('Remove the failed attachment to send.');
			return;
		}
		if (hasUploadingAttachment) {
			showComposerAlert('Wait for attachments to finish uploading.');
			return;
		}

		if (sendingMessage || hasActiveMachineWakeError) return;

		closeAllPopovers();

		if (raw && outgoingAtts.length === 0) {
			if (raw.startsWith('!') && raw.length > 1) {
				const shellCmd = raw.slice(1).trim();
				if (shellCmd) {
					setDraft('');
					try {
						if (target) await workspaceStore.runShellCommand(shellCmd, target);
						else await workspaceStore.runShellCommand(shellCmd);
					} catch (err) {
						toast.error(formatWorkspaceError(err, 'The command did not run'));
						if (!draft.trim()) setDraft(raw, { fromRollback: true });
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

		const mode = forcedMode ?? (isStreaming && !isWaitingBackground ? followUp : 'send');
		const mentions = mentionedFiles.filter((f) => raw.includes(`@${f}`));
		try {
			if (!activeThread && !target) {
				await workspaceStore.createThread({
					agent: currentAgent,
					model: currentModel || undefined,
					effort: currentEffort,
					worktree: pickedWorktree || undefined,
					access_mode: draftAccess,
					prompt: raw,
					mentions: mentions.length > 0 ? mentions : undefined,
					attachments: outgoingAtts.length > 0 ? outgoingAtts : undefined
				});
			} else {
				const sendOpts = {
					mode,
					effort: currentEffort,
					mentions: mentions.length > 0 ? mentions : undefined,
					attachments: outgoingAtts.length > 0 ? outgoingAtts : undefined
				};
				if (target) {
					await workspaceStore.sendMessage(raw, sendOpts, target);
				} else {
					await workspaceStore.sendMessage(raw, sendOpts);
				}
			}
			mentionedFiles = [];
			mentionActive = false;
			dismissComposerAlert();
		} catch (err) {
			const msg = err instanceof Error ? err.message : 'Failed to send message';
			if (/attachment.*(?:not found|expired)/i.test(msg)) {
				for (const att of readyAttachments) {
					removeAttachmentFromStore(att.local_id);
				}
				showComposerAlert('Attachments expired after 24 hours and were removed. Re-attach to send.');
			} else if (!(machineSlug && workspaceStore.wakeError?.slug === machineSlug)) {
				showComposerAlert(msg);
			}
		}
	}

	function composerMatches(e: KeyboardEvent, id: 'recall' | 'send-alternate' | 'toggle-follow-up'): boolean {
		const apple = isApplePlatform();
		for (const combo of shortcutPrefs.combosFor(id)) {
			const presses = parseCombo(combo);
			if (presses.length === 1 && matchesPress(e, presses[0], apple)) return true;
		}
		return false;
	}

	function handleKeyDown(e: KeyboardEvent): void {
		if (e.key === 'Escape' && voicePhase === 'recording') {
			e.preventDefault();
			e.stopPropagation();
			void cancelVoiceDictation();
			return;
		}
		if (e.altKey && !e.metaKey && !e.ctrlKey && !e.shiftKey && e.code === 'Space' && voiceAvailable) {
			e.preventDefault();
			e.stopPropagation();
			if (voicePhase === 'recording') void stopVoiceDictation();
			else if (voicePhase === 'idle') void startVoiceDictation();
			return;
		}
		if (
			composerMatches(e, 'recall') &&
			draft.trim() === '' &&
			attachments.length === 0 &&
			(activeThread?.queue.some((q) => !q.peer_origin) ?? false)
		) {
			e.preventDefault();
			e.stopPropagation();
			if (target) void workspaceStore.recallLatestQueued(target);
			else void workspaceStore.recallLatestQueued();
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
				if (draft.trim() === '/') {
					setDraft('');
					caretPos = 0;
				} else {
					slashDismissedDraft = draft;
				}
				return;
			}
			if (e.key === 'Tab') {
				e.preventDefault();
				const cmd = slashMatches[slashIndex];
				if (cmd) {
					slashDismissedDraft = null;
					const next = cmd.insertOnPick || cmd.argHint ? `${cmd.name} ` : cmd.name;
					setDraft(next);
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
				skillDismissedDraft = draft;
				return;
			}
			if (e.key === 'Tab' || (e.key === 'Enter' && !e.shiftKey)) {
				e.preventDefault();
				const sk = skillMatches[skillIndex];
				if (sk) insertDollarSkill(sk);
				return;
			}
		}

		if (deskPointerShown && !e.altKey && !e.metaKey && !e.ctrlKey && !e.shiftKey) {
			if (e.key === 'Tab') {
				e.preventDefault();
				acceptDeskPointer();
				return;
			}
			if (e.key === 'Escape') {
				e.preventDefault();
				e.stopPropagation();
				pointerDismissed = deskPointer?.label ?? null;
				return;
			}
		}

		if (e.key === 'Escape' && (openMenu || mentionActive)) {
			e.preventDefault();
			closeAllPopovers();
			return;
		}

		if (
			isStreaming &&
			!armedAside &&
			!isWaitingBackground &&
			!manualCompacting &&
			composerMatches(e, 'toggle-follow-up')
		) {
			e.preventDefault();
			submitStrategy = followUp === 'queue' ? 'steer' : 'queue';
			return;
		}

		if (composerMatches(e, 'send-alternate')) {
			e.preventDefault();
			void submit(
				isStreaming && !isWaitingBackground ? alternateFollowUp : 'send'
			);
			return;
		}

		if (shortcutPrefs.sendKey === 'mod-enter') {
			if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && !e.shiftKey && !e.altKey) {
				e.preventDefault();
				void submit();
			}
			return;
		}

		if (e.key === 'Enter' && !e.shiftKey && !e.metaKey && !e.ctrlKey && !e.altKey && !isTouchDevice) {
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
		if (!target) {
			workspaceStore.setDraftAgentModel(agent, resolved.model.id, resolved.effort);
		}
		if (activeThread || target) {
			try {
				const patch = {
					agent,
					model: resolved.model.id,
					...(resolved.effort ? { effort: resolved.effort } : {})
				};
				if (target) {
					await workspaceStore.updateThreadSettings(patch, target);
				} else {
					await workspaceStore.updateThreadSettings(patch);
				}
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'Failed to switch model');
			}
		}
	}

	async function pickWorktree(path: string): Promise<void> {
		if (openMenu !== 'mobile_settings') openMenu = null;
		if (activeThread || target) {
			try {
				if (target) {
					await workspaceStore.updateThreadSettings({ worktree: path }, target);
				} else {
					await workspaceStore.updateThreadSettings({ worktree: path });
				}
			} catch (err) {
				toast.error(err instanceof Error ? err.message : 'Failed to switch branch');
			}
		} else {
			pickedWorktree = path;
			await workspaceStore.refreshGit(path);
		}
	}

	async function pickAccess(mode: AccessMode): Promise<void> {
		if (openMenu !== 'mobile_settings') openMenu = null;
		workspaceStore.draftAccessMode = mode;
		if (activeThread || target) {
			try {
				if (target) {
					await workspaceStore.updateThreadSettings({ access_mode: mode }, target);
				} else {
					await workspaceStore.updateThreadSettings({ access_mode: mode });
				}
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

	let currentAgentLabel = $derived(
		availableAgents.find((a) => a.kind === currentAgent)?.label || 'The agent'
	);

	let modelBaseDisplay = $derived.by(() => {
		const opt = availableAgents.find((a) => a.kind === currentAgent);
		return (
			(currentVariantHit?.group.variants
				? currentVariantHit.group.label
				: formatModelName(currentModel, opt ? [opt] : undefined)) ||
			(opt ? shortAgentLabel(opt) : currentAgent)
		);
	});

	let activeModelBrandKind = $derived.by(() => {
		const hit = currentVariantHit;
		if (hit) {
			return resolveBrandKind(
				hit.group.defaultModel.id,
				hit.group.provider,
				hit.group.label,
				currentAgent
			);
		}
		const opt = currentModelOption;
		return resolveBrandKind(currentModel, opt?.provider, opt?.label, currentAgent);
	});

	let agentDisplay = $derived.by(() => {
		const opt = availableAgents.find((a) => a.kind === currentAgent);
		const agentLabel = opt?.label ?? currentAgent;
		const base = modelBaseDisplay ? `${agentLabel} · ${modelBaseDisplay}` : agentLabel;
		return nonDefaultEffortLabel ? `${base} · ${nonDefaultEffortLabel}` : base;
	});

	let modelShortDisplay = $derived(
		nonDefaultEffortLabel ? `${modelBaseDisplay} (${nonDefaultEffortLabel})` : modelBaseDisplay
	);

	let accessLabel = $derived(
		ACCESS_MODES.find((m) => m.id === currentAccess)?.label ?? 'YOLO'
	);

	let mobileCompactModel = $derived.by(() => {
		const raw = modelBaseDisplay;
		const trimmed = raw
			.replace(/^(?:Gemini\s+\d+(?:\.\d+)?\s+|Claude\s+|OpenAI\s+)/i, '')
			.trim();
		return trimmed || raw;
	});

	let mobileCompactAccess = $derived(
		currentAccess === 'full' ? 'YOLO' : currentAccess === 'plan' ? 'Plan' : 'Ask'
	);

	let mobileChipSuffix = $derived.by(() => {
		if (isStreaming) return '';
		if (currentAccess !== 'full') return mobileCompactAccess;
		if (nonDefaultEffortLabel) return nonDefaultEffortLabel;
		return '';
	});

	let activeMachine = $derived(
		target
			? workspaceStore.machines.find((m) => m.slug === target.machine)
			: workspaceStore.activeMachine
	);
	let isRestingMachine = $derived(
		Boolean(activeMachine && activeMachine.state === 'running' && activeMachine.resting)
	);
	let isStoppedMachine = $derived(
		Boolean(
			activeMachine && (activeMachine.state === 'stopped' || activeMachine.state === 'destroyed')
		)
	);
	let isTransitionalMachine = $derived(isMachineTransitional(activeMachine));

	let placeholderText = $derived.by(() => {
		if (armedAside) return 'Ask a read-only side question…';
		if (isWaitingBackground) return 'Message while background tasks run…';
		if (manualCompacting) return 'Send next…';
		if (queuesAtLimit) return 'Add to the queue…';
		// A goal's page has this one field, and it goes to the goal's lead.
		if (activeThread && targetLeadGoal) {
			return targetLeadGoal.finished_at
				? 'Ask a question or add more to this goal…'
				: `Add work or message ${leadName(activeThread)}…`;
		}
		if (isStreaming) return supportsLiveSteer ? 'Steer or send next…' : 'Send next or interrupt…';
		if (isTransitionalMachine && machineSlug) return `Draft a prompt while ${machineSlug} starts…`;
		if (isRestingMachine && machineSlug)
			return `Send to ${machineWakeWords(activeMachine).verb.toLowerCase()} ${machineSlug}…`;
		if (isStoppedMachine && machineSlug) return `Start ${machineSlug} to send a message…`;
		if (machineSlug) return `Ask ${machineSlug} anything…`;
		return 'Ask anything…';
	});

	let isShellDraft = $derived(draft.trimStart().startsWith('!'));
	let runningShell = $derived(workspaceStore.runningShellCommand(target));

	// The meter shows what the agent reported and nothing guessed
	// (docs/interfaces/workspace-compaction.md).
	let meter = $derived(contextMeter(activeThread));
	let canCompactNow = $derived(
		offersCompact(activeThread) && !isStreaming && (activeThread?.turns.length ?? 0) > 0
	);
	let compactTakesFocus = $derived(takesCompactFocus(activeThread));
	// A thread the daemon holds until a time queues what it is sent.
	let limitNowMs = $derived(usageAccounts.now(machineSlug, workspaceStore.nowMs));
	let queuesAtLimit = $derived(holdQueues(activeThread, limitNowMs));

	// What the chosen agent's account says before a send: it refuses work, work
	// now costs money, or a window is nearly used. One list per machine feeds
	// every thread and the new-thread composer. A held thread's card already
	// says it, and a `near` note the person closed stays away for that window.
	let dismissedNotes = $state(readDismissedNotes(globalThis.localStorage));
	let usageNote = $derived.by(() => {
		if (threadHold(activeThread)) return undefined;
		const note = accountNote(
			usageAccounts.list(machineSlug),
			currentAgent,
			currentModel,
			limitNowMs
		);
		return note && !(note.kind === 'near' && dismissedNotes.includes(note.key)) ? note : undefined;
	});
	// A tab's hover text: the model that would run on that agent is refused now.
	// The dot stays the login's alone; the list under the models says the limit.
	// Usage sits in the model's own row, so the picker is no taller than without
	// it. Each limit shows once in a tab: on the chosen model when it draws on
	// that limit, else on the first row that does. Antigravity's Gemini models
	// and its Claude and GPT models are two limits, Claude's plan and its Fable
	// limit are two. No other row says anything, pointed at or not.
	let pickerAccounts = $derived(usageAccounts.list(machineSlug));
	let pickerRowFigures = $derived.by(() => {
		const ag = pickerAgent;
		if (!ag) return {};
		return rowFigures(
			pickerAccounts,
			ag.kind,
			filteredModels.visible.map((g) => {
				const selected = isGroupSelected(g, ag);
				return { key: g.key, model: selected && currentModel ? currentModel : g.defaultModel.id, selected };
			}),
			limitNowMs
		);
	});
	const USAGE_RING = 2 * Math.PI * 5;
	function usageRingOffset(m: UsageMeter): number {
		const used = m.state === 'stopped' ? 1 : Math.min(1, Math.max(0, (m.percent ?? 0) / 100));
		return USAGE_RING * (1 - used);
	}

	// The age of the tab's figure and a way to read it again. Only the agents
	// that can be asked have one: the others speak when a provider refuses.
	let usageAgeMins = $derived(usageAgeMinutes(pickerAccounts, pickerAgent?.kind, limitNowMs));
	let usagePressed = $state(false);
	// The icon turns for a read the opening started too, and long enough to be
	// seen when the daemon answers at once from a read seconds old.
	let usageReading = $derived(usagePressed || usageAccounts.reading(machineSlug));
	async function readUsageAgain(): Promise<void> {
		if (usageReading) return;
		usagePressed = true;
		try {
			await Promise.all([
				usageAccounts.refresh(machineSlug, { pressed: true }),
				new Promise((done) => setTimeout(done, 600))
			]);
		} finally {
			usagePressed = false;
		}
	}
	$effect(() => {
		// Each opening asks for a fresh read, at most once a minute.
		if (openMenu === 'agent' || openMenu === 'mobile_settings') void usageAccounts.refresh(machineSlug);
	});
	function agentAtLimit(ag: AgentOption): boolean {
		const model = ag.kind === currentAgent ? currentModel : ag.default_model;
		return Boolean(limitFor(usageAccounts.list(machineSlug), ag.kind, model, limitNowMs));
	}
	function openUsage(): void {
		mentionActive = false;
		if (isMobile) {
			if (openMenu !== 'mobile_settings') toggleMobileSettings();
		} else if (openMenu !== 'agent') {
			toggleAgentPicker();
		}
	}
	let compactFocus = $state('');
	let compacting = $state(false);
	let ctxBtnEl = $state<HTMLButtonElement | null>(null);

	/** The popover opens with the cursor where the person acts: what to keep, or Compact. */
	function focusContextPop(node: HTMLElement): void {
		node.querySelector<HTMLElement>('.ctx-pop-input, .ctx-pop-form button')?.focus({
			preventScroll: true
		});
	}

	async function compactFromMeter(): Promise<void> {
		if (compacting) return;
		compacting = true;
		try {
			const instructions = compactTakesFocus ? compactFocus : undefined;
			if (target) {
				await workspaceStore.compactThread(instructions, target);
			} else {
				await workspaceStore.compactThread(instructions);
			}
			compactFocus = '';
			openMenu = null;
			workspaceStore.setFocusedPane?.(pane);
			workspaceStore.focusComposer();
		} catch (err) {
			toast.error(formatWorkspaceError(err, 'Compaction did not start.'));
		} finally {
			compacting = false;
		}
	}

	let hasDraft = $derived(draft.trim().length > 0 || attachments.length > 0);

	let hasActiveMachineWakeError = $derived(
		Boolean(machineSlug && workspaceStore.wakeError?.slug === machineSlug)
	);

	let canSubmit = $derived.by(() => {
		if (hasActiveMachineWakeError || isTransitionalMachine) return false;
		if (armedAside) {
			return armedAside.question.length > 0;
		}
		return (
			(draft.trim().length > 0 || readyAttachments.length > 0) &&
			!hasUploadingAttachment &&
			!hasErrorAttachment &&
			!sendingMessage
		);
	});
</script>

<svelte:window onclick={handleWindowClick} />

{#snippet rowUsage(g: ModelVariantGroup)}
	{@const f = pickerRowFigures[g.key]}
	{#if f}
		{@const m = f.meter}
		<span class="mp-usage ws-tabular" data-usage data-state={m.state} title={f.full}>
			<svg class="mp-usage-ring" viewBox="0 0 14 14" aria-hidden="true">
				<circle class="mp-usage-ring-bg" cx="7" cy="7" r="5" />
				{#if m.state === 'stopped' || (m.percent ?? 0) > 0}
					<circle
						class="mp-usage-ring-fg"
						cx="7"
						cy="7"
						r="5"
						stroke-dasharray={USAGE_RING}
						stroke-dashoffset={usageRingOffset(m)}
					/>
				{/if}
			</svg>
			<span aria-hidden="true">{meterWords(m)}</span>
			<span class="mp-usage-full">{f.full}</span>
		</span>
	{/if}
{/snippet}

{#snippet usageRead()}
	{#if usageAgeMins !== undefined && pickerAgent}
		{@const age = formatAgeBrief(usageAgeMins)}
		{@const name = `Read ${shortAgentLabel(pickerAgent)} usage again${age ? `, last read ${age} ago` : ''}`}
		<button
			type="button"
			class="mp-usage-read ws-interactive ws-tabular"
			class:is-reading={usageReading}
			data-testid="usage-read"
			aria-label={name}
			aria-busy={usageReading}
			title={name}
			onclick={() => void readUsageAgain()}
		>
			{#if age}<span>{age}</span>{/if}
			<span class="mp-usage-read-ico" aria-hidden="true"><Icons name="refresh" size={11} /></span>
		</button>
	{/if}
{/snippet}

<div
	class="composer-wrap"
	class:is-hero={hero}
	data-pane={pane}
	bind:this={rootEl}
	role="presentation"
	onpointerdown={() => workspaceStore.setFocusedPane?.(pane)}
	onfocusin={() => workspaceStore.setFocusedPane?.(pane)}
	ondragenter={handleDragEnter}
	ondragover={handleDragOver}
	ondragleave={handleDragLeave}
	ondrop={handleDrop}
	onpaste={handlePaste}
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
	{:else if deskPointerShown && deskPointer}
		<!-- "this file" or "this page" in the draft: what stands beside the thread, as a mention. -->
		<button
			type="button"
			class="composer-point ws-interactive"
			aria-label={deskPointer.kind === 'file'
				? `Mention ${deskPointer.mention}`
				: `Add ${deskPointer.label}`}
			data-testid="composer-desk-pointer"
			data-kind={deskPointer.kind}
			onpointerdown={(e) => e.preventDefault()}
			onclick={acceptDeskPointer}
		>
			<span class="composer-point-what ws-mono">{deskPointer.label}</span>
			<kbd class="ws-kbd composer-point-key">Tab</kbd>
		</button>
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

	{#if freshSessionArmed}
		<div class="composer-fresh" role="status">
			<span class="composer-fresh-lead">
				<Icons name="refresh" size={12} />
				<span>Next message starts a fresh session. Earlier messages stay visible.</span>
			</span>
			<button
				type="button"
				class="composer-fresh-undo ws-interactive"
				onclick={() =>
					target ? workspaceStore.clearFreshSession(target) : workspaceStore.clearFreshSession()}
			>
				Keep session
			</button>
		</div>
	{/if}

	{#if runningShell}
		<div class="shell-run" role="status" data-testid="shell-running">
			<span class="ws-text-shimmer">Running</span>
			<code class="shell-run-cmd ws-mono">{runningShell.command}</code>
		</div>
	{/if}

	{#if voiceWaitingDownload}
		<div class="shell-run" role="status" data-testid="voice-downloading">
			<span class="ws-text-shimmer">Downloading the speech model to {voiceHostName}</span>
		</div>
	{/if}

	{#if composerAlert}
		<div class="composer-alert" role="alert">
			<span class="composer-alert-lead">
				<Icons name="alert" size={13} />
				<span>{composerAlert}</span>
			</span>
			<span class="composer-alert-actions">
				{#if keptVoiceRecording && voicePhase === 'idle'}
					<button
						type="button"
						class="composer-alert-retry ws-interactive"
						onclick={retryKeptVoiceRecording}
					>
						Retry
					</button>
				{/if}
				<button
					type="button"
					class="composer-alert-dismiss ws-interactive"
					aria-label="Dismiss alert"
					onclick={dismissComposerAlert}
				>
					<Icons name="x" size={12} />
				</button>
			</span>
		</div>
	{/if}

	<div class="composer-box composer-frame" bind:this={composerBoxEl} class:is-drop-active={isDropActive}>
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
						const slug = machineSlug;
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
				{#if activeThread || target}
					<button
						type="button"
						role="menuitem"
						class="picker-item ws-interactive"
						onclick={() => {
							openMenu = null;
							const m = activeThread?.machine ?? target?.machine;
							const id = activeThread?.id ?? target?.threadId;
							if (m && id) {
								void workspaceStore.settleThread(m, id, true);
							}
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

		{#if openMenu === 'context' && meter}
			{@const meterText = contextMeterText(meter)}
			<div class="ctx-pop" role="dialog" aria-label="Context" use:focusContextPop>
				<p class="ctx-pop-size ws-tabular">{meterText}</p>
				{#if meter.autoCompactAt}
					<p class="ctx-pop-note ws-tabular">
						{currentAgentLabel} compacts at {formatTokenCount(meter.autoCompactAt)}.
					</p>
				{/if}
				{#if canCompactNow}
					<form
						class="ctx-pop-form"
						onsubmit={(e) => {
							e.preventDefault();
							void compactFromMeter();
						}}
					>
						{#if compactTakesFocus}
							<input
								class="hk-input ctx-pop-input"
								type="text"
								aria-label="What to keep (optional)"
								placeholder="What to keep"
								maxlength="2000"
								autocomplete="off"
								bind:value={compactFocus}
							/>
						{/if}
						<button
							type="submit"
							class="hk-btn hk-btn-sm"
							disabled={compacting}
							aria-busy={compacting}
						>
							Compact
						</button>
					</form>
				{/if}
			</div>
		{/if}

		{#if !isMobile && openMenu === 'access'}
			<div
				class="picker-menu picker-menu--access"
				style:left={`${accessMenuLeft}px`}
				role="menu"
			>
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

		{#if !isMobile && openMenu === 'agent'}
			<div class="mp-popover" role="dialog" aria-label="Choose agent and model">
				{#if pickerAgents.length === 0}
					<div class="mp-empty">
						<span class:ws-text-shimmer={!workspaceStore.initialized}>
							{workspaceStore.initialized ? 'No agents available' : 'Loading models…'}
						</span>
					</div>
				{:else}
					<!-- Zone 1: Compact pill agent switcher strip with tiny brand logos -->
					<div
						class="mp-agents"
						role="tablist"
						aria-label="Agents"
					>
						{#each pickerAgents as ag (ag.kind)}
							{@const isTabActive = pickerAgent?.kind === ag.kind}
							<button
								type="button"
								role="tab"
								aria-selected={isTabActive}
								aria-disabled={!ag.installed}
								disabled={!ag.installed}
								class="mp-agent-tab ws-interactive"
								class:is-active={isTabActive}
								title={!ag.installed
									? `${ag.label} is not installed`
									: agentLoggedOut(ag.kind)
										? `${ag.label}, not logged in`
										: agentAtLimit(ag)
											? `${ag.label}, at a usage limit`
											: ag.label}
								onfocus={() => {
									modelListNavActive = false;
								}}
								onclick={() => selectPickerAgent(ag)}
							>
								<AgentBrandIcon kind={ag.kind} size={13} class="mp-brand-ico" />
								<span class="mp-agent-tab-label">{shortAgentLabel(ag)}</span>
								{#if ag.installed && agentLoggedOut(ag.kind)}
									<span class="mp-login-dot" aria-hidden="true"></span>
								{/if}
							</button>
						{/each}
					</div>

					{#if pickerLoggedOut && pickerAgent}
						<div class="mp-login">
							<span class="mp-login-say">Not logged in</span>
							<button
								type="button"
								class="mp-login-btn ws-interactive"
								aria-label={loginActionLabel(agentCliName(pickerAgent.kind, pickerAgent.label))}
								onclick={logInPickerAgent}>Log in</button
							>
						</div>
					{/if}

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

					<!-- Zone 2b: Airy model list with tiny provider logos -->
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
							<!-- A logged-out agent lists no models: the login row above says why. -->
							{#if !pickerLoggedOut || trimmedModelQuery}
								<div class="mp-empty">
									{trimmedModelQuery ? 'No matching models' : 'No models available'}
								</div>
							{/if}
						{:else}
							{#each filteredModels.visible as g, idx (g.key)}
								{@const isSelected = isGroupSelected(g, pickerAgent)}
								{@const isHighlighted = idx === modelHighlightIdx}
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
									<span class="mp-row-lead">
										<span class="mp-row-brand" aria-hidden="true">
											<AgentBrandIcon kind={rowBrandKind(g, pickerAgent)} size={14} />
										</span>
										<span class="mp-label" title={g.defaultModel.id}>{groupRowLabel(g)}</span>
									</span>
									<span class="mp-trail">
										{@render rowUsage(g)}
										{#if g.isDefault}
											<span class="mp-default-pill">Default</span>
										{/if}
										{#if isSelected}
											<span class="mp-check" aria-hidden="true">
												<Icons name="check" size={13} />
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
							{@render usageRead()}
							<SegmentedControl
								options={pickerEffortLevels.map((lvl) => ({
									value: lvl,
									label: formatPickerEffortLabel(lvl, pickerEffortGroup)
								}))}
								value={activeEff}
								ariaLabel="Reasoning effort"
								role="group"
								size="xs"
								onchange={(lvl) => void pickEffort(lvl)}
							/>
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
			<div class="att-strip-wrap" class:has-overflow={attCanScrollLeft || attCanScrollRight}>
				{#if attCanScrollLeft || attCanScrollRight || attachments.length > 4}
					<div class="att-strip-head">
						<span class="att-strip-count ws-tabular">
							{attachments.length} {attachments.length === 1 ? 'file' : 'files'} attached
						</span>
						{#if attCanScrollLeft || attCanScrollRight}
							<div class="att-strip-nav">
								<button
									type="button"
									class="att-scroll-btn ws-interactive"
									disabled={!attCanScrollLeft}
									aria-label="Scroll attachments left"
									onclick={() => scrollAttStrip(-1)}
								>
									<Icons name="chevron-left" size={12} />
								</button>
								<button
									type="button"
									class="att-scroll-btn ws-interactive"
									disabled={!attCanScrollRight}
									aria-label="Scroll attachments right"
									onclick={() => scrollAttStrip(1)}
								>
									<Icons name="chevron-right" size={12} />
								</button>
							</div>
						{/if}
					</div>
				{/if}
				<div
					bind:this={attStripEl}
					class="att-strip"
					aria-label="Attached files"
					onscroll={syncAttStripScroll}
				>
					{#each attachments as att (att.local_id)}
						{@const isImg = isSafeImageAttachment(att)}
						{@const rawThumbSrc =
							att.upload_state === 'ready'
								? att.preview_url || att.url || ''
								: att.object_url || att.data_url || att.preview_url || att.url || ''}
						{@const thumbSrc =
							api.needsAttachmentHydration?.() && rawThumbSrc.startsWith('/api/v1/')
								? ''
								: rawThumbSrc}
						{@const showThumb =
							att.upload_state !== 'error' &&
							isImg &&
							Boolean(thumbSrc) &&
							!failedThumbIds[att.local_id]}
						{@const sizeLabel = formatBytes(att.size_bytes ?? att.size)}
						{@const errReason = att.error_message || 'Upload failed'}
						{@const canRetry = Boolean(retryFilesById[att.local_id])}
						<div
							class="att-chip"
							class:att-chip--image={isImg}
							class:att-chip--file={!isImg}
							class:is-uploading={att.upload_state === 'uploading'}
							class:is-error={att.upload_state === 'error'}
							use:contextMenuTarget={{
								label: 'Attachment actions',
								build: () =>
									attachmentContextMenu(
										att,
										showThumb && att.upload_state === 'ready' && Boolean(onPreviewImage)
									)
							}}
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
										<span class="att-err-text" title={errReason}>{errReason}</span>
										{#if canRetry}
											<button
												type="button"
												class="att-retry ws-interactive"
												onclick={() => retryAttachment(att)}
											>
												Retry
											</button>
										{/if}
									</span>
								{:else if sizeLabel}
									<span class="att-size ws-tabular">
										{#if att.upload_state === 'uploading'}<WorkMark size={11} />{/if}
										{sizeLabel}
									</span>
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
						</div>
					{/each}
				</div>
			</div>
		{/if}

		<textarea
			bind:this={textareaEl}
			class="composer-input ws-scroll"
			rows="1"
			spellcheck="true"
			placeholder={placeholderText}
			value={draft}
			onfocus={() => {
				openMenu = null;
				syncCaret();
			}}
			oninput={(e) => {
				setDraft(e.currentTarget.value);
				caretPos = e.currentTarget.selectionStart ?? e.currentTarget.value.length;
				slashDismissedDraft = null;
				skillDismissedDraft = null;
				if (e.currentTarget.value.trimStart().startsWith('/')) {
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
						bind:this={plusBtnEl}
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
						<Icons name="plus" size={isMobile ? 16 : 15} strokeWidth={isMobile ? 1.7 : 1.6} />
					</button>
				</div>

				{#if isMobile}
					<!-- Mobile: ultra-sleek bottom bar (+ menu, compact tonal model pill, send) -->
					<button
						type="button"
						class="mob-settings-chip ws-interactive"
						aria-label={`Switch model (${modelShortDisplay}, ${accessLabel})`}
						aria-expanded={openMenu === 'mobile_settings'}
						onclick={toggleMobileSettings}
					>
						<span class="mob-chip-brand" aria-hidden="true">
							<AgentBrandIcon kind={activeModelBrandKind} size={13} />
						</span>
						<span class="mob-chip-model">{mobileCompactModel}</span>
						{#if mobileChipSuffix}
							<span class="mob-chip-sep" aria-hidden="true">·</span>
							<span class="mob-chip-mode">{mobileChipSuffix}</span>
						{/if}
						<span class="mob-chip-chev" aria-hidden="true">
							<Icons name="chevron-down" size={11} />
						</span>
					</button>
				{:else}
					<!-- Desktop: borderless whisper-tonal model pill with tiny brand logo -->
					<div class="ctrl-anchor ctrl-anchor--agent">
						<button
							bind:this={agentPickerBtnEl}
							type="button"
							class="ctrl-pill ctrl-pill--model ws-interactive"
							aria-haspopup="dialog"
							aria-expanded={openMenu === 'agent'}
							title={agentDisplay}
							onclick={toggleAgentPicker}
						>
							<span class="ctrl-brand" aria-hidden="true">
								<AgentBrandIcon kind={activeModelBrandKind} size={13} />
							</span>
							<span class="ctrl-trunc ctrl-model-name">{modelBaseDisplay}</span>
							{#if nonDefaultEffortLabel}
								<span class="ctrl-effort-suffix">{nonDefaultEffortLabel}</span>
							{/if}
							<span class="ctrl-chev" aria-hidden="true">
								<Icons name="chevron-down" size={11} />
							</span>
						</button>
					</div>

					<div class="ctrl-anchor ctrl-anchor--access">
						<button
							bind:this={accessBtnEl}
							type="button"
							class="ctrl-pill ctrl-pill--access ws-interactive"
							class:is-nondefault={currentAccess !== 'full'}
							aria-haspopup="menu"
							aria-expanded={openMenu === 'access'}
							title={`Permissions: ${accessLabel}`}
							onclick={() => {
								mentionActive = false;
								if (openMenu === 'access') {
									openMenu = null;
								} else {
									syncAccessMenuLeft();
									openMenu = 'access';
								}
							}}
						>
							<span>{accessLabel}</span>
							<span class="ctrl-chev" aria-hidden="true">
								<Icons name="chevron-down" size={11} />
							</span>
						</button>
					</div>
				{/if}
			</div>

			<div class="bar-right">
				{#if usageNote && !isShellDraft && !(isMobile && isStreaming && hasDraft)}
					<span class="usage-note" data-kind={usageNote.kind} data-testid="usage-note">
						<button
							type="button"
							class="usage-note-btn ws-interactive ws-tabular"
							aria-haspopup="dialog"
							aria-label={`${usageNote.text}. Show usage limits`}
							title={usageNote.text}
							onclick={openUsage}
						>
							{#if usageNote.kind === 'limit'}
								<span class="usage-note-dot" aria-hidden="true"></span>
							{/if}
							<span>{isMobile ? usageNote.short : usageNote.text}</span>
						</button>
						{#if usageNote.kind === 'near'}
							<button
								type="button"
								class="usage-note-x ws-interactive"
								aria-label="Hide until this limit resets"
								title="Hide until this limit resets"
								onclick={() => {
									if (usageNote) dismissedNotes = dismissNote(globalThis.localStorage, usageNote.key);
								}}
							>
								<Icons name="x" size={11} />
							</button>
						{/if}
					</span>
				{/if}
				{#if isShellDraft}
					<span class="shell-mode-pill ws-mono" title="Runs directly in the machine shell">
						<Icons name="terminal" size={11} />
						<span>Shell</span>
					</span>
				{:else if meter && !(isMobile && ((isStreaming && hasDraft) || voicePhase === 'recording'))}
					<!-- A phone with a draft and a running turn has no room: the follow-up controls win. -->
					{@const meterText = contextMeterText(meter)}
					<div class="ctrl-anchor ctrl-anchor--fixed">
						<button
							bind:this={ctxBtnEl}
							type="button"
							class="ctx-meter ws-interactive"
							aria-haspopup="dialog"
							aria-expanded={openMenu === 'context'}
							aria-label={`Context: ${meterText}`}
							title={`Context: ${meterText}`}
							onclick={() => {
								mentionActive = false;
								openMenu = openMenu === 'context' ? null : 'context';
							}}
						>
							{#if meter.ratio !== undefined}
								<svg class="ctx-ring" viewBox="0 0 16 16" aria-hidden="true">
									<circle class="ctx-ring-bg" cx="8" cy="8" r="6" />
									<circle
										class="ctx-ring-fg"
										cx="8"
										cy="8"
										r="6"
										stroke-dasharray={37.7}
										stroke-dashoffset={37.7 * (1 - Math.max(0.04, meter.ratio))}
									/>
								</svg>
							{/if}
							<span class="ctx-count ws-tabular" class:is-alone={meter.ratio === undefined}>
								{formatTokenCount(meter.tokens)}
							</span>
						</button>
					</div>
				{/if}

				{#if voiceAvailable && voicePhase === 'recording'}
					<div class="voice-live" role="group" aria-label="Voice dictation active">
						<span class="voice-bars" aria-hidden="true">
							<span
								class="voice-bar"
								style={`transform: scaleY(${0.28 + voiceLevel * 0.52})`}
							></span>
							<span
								class="voice-bar"
								style={`transform: scaleY(${0.35 + voiceLevel * 0.65})`}
							></span>
							<span
								class="voice-bar"
								style={`transform: scaleY(${0.25 + voiceLevel * 0.75})`}
							></span>
							<span
								class="voice-bar"
								style={`transform: scaleY(${0.32 + voiceLevel * 0.48})`}
							></span>
						</span>
						<span class="voice-time ws-tabular">{formatVoiceElapsed(voiceElapsedMs)}</span>
						<button
							type="button"
							class="voice-ghost-btn ws-interactive"
							title="Cancel (Esc)"
							aria-label="Cancel"
							onclick={() => void cancelVoiceDictation()}
						>
							<Icons name="x" size={14} />
						</button>
						<button
							type="button"
							class="send-btn ws-interactive"
							title={`Done (${shortcutPrefs.formatPrimary('dictate') || formatShortcut('⌥⇧D')})`}
							aria-label="Done"
							onclick={() => void stopVoiceDictation()}
						>
							<Icons name="check" size={isMobile ? 16 : 14} />
						</button>
					</div>
				{:else}
					{#if voiceAvailable && voicePhase === 'transcribing'}
						<span
							class="voice-ghost-btn is-busy"
							role="status"
							aria-busy="true"
							aria-label="Transcribing"
						>
							<WorkMark size={isMobile ? 16 : 14} />
						</span>
					{:else if voiceAvailable}
						<button
							type="button"
							class="voice-ghost-btn ws-interactive"
							class:is-offline={voiceOffline}
							aria-label="Dictate"
							aria-disabled={voiceOffline ? 'true' : undefined}
							title={voiceStatus?.host_name
								? `Dictate on ${voiceStatus.host_name} (${shortcutPrefs.formatPrimary('dictate') || formatShortcut('⌥⇧D')})`
								: `Dictate (${shortcutPrefs.formatPrimary('dictate') || formatShortcut('⌥⇧D')})`}
							onclick={() => void startVoiceDictation()}
						>
							<Icons name="mic" size={isMobile ? 16 : 15} strokeWidth={isMobile ? 1.7 : 1.6} />
						</button>
					{/if}

					{#if isStreaming}
					{#if hasDraft}
						{#if !armedAside && !isWaitingBackground && !manualCompacting}
							{@const steerKey = followUp !== 'queue' ? sendKeyLabel : altSendKeyLabel}
							{@const queueKey = followUp === 'queue' ? sendKeyLabel : altSendKeyLabel}
							<!-- Enter sends the picked side. The other side names the key that sends it once. -->
							{@const steerHint = followUp !== 'queue' ? '' : altSendKeyHint}
							{@const queueHint = followUp === 'queue' ? '' : altSendKeyHint}
							{@const steerOpt = {
								value: 'steer' as const,
								label: supportsLiveSteer || hasRunningBackgroundSubagents ? 'Steer' : 'Interrupt',
								keys: isMobile ? undefined : steerHint || undefined,
								title:
									supportsLiveSteer || hasRunningBackgroundSubagents
										? `Send live without stopping current work or subagents${steerKey ? ` (${steerKey})` : ''}`
										: `Interrupt current turn${steerKey ? ` (${steerKey})` : ''}`
							}}
							{@const queueOpt = {
								value: 'queue' as const,
								label: isMobile ? 'Queue' : 'Send next',
								keys: isMobile ? undefined : queueHint || undefined,
								title: `Queue for the next turn${queueKey ? ` (${queueKey})` : ''}`
							}}
							<SegmentedControl
								options={supportsLiveSteer ? [steerOpt, queueOpt] : [queueOpt, steerOpt]}
								value={followUp === 'queue' ? 'queue' : 'steer'}
								ariaLabel="Follow-up mode"
								role="group"
								size="xs"
								onchange={(next) => {
									submitStrategy = next;
								}}
							/>
						{/if}

						<button
							type="button"
							class="stop-btn stop-btn--quiet ws-interactive"
							title={hasRunningBackgroundSubagents
								? 'Stop turn and background tasks (Esc twice)'
								: 'Stop generation (Esc twice)'}
							aria-label={hasRunningBackgroundSubagents
								? 'Stop turn and background tasks'
								: 'Stop generation'}
							onclick={() =>
								void (target ? workspaceStore.cancelTurn(target) : workspaceStore.cancelTurn())}
						>
							<Icons name="stop" size={isMobile ? 19 : 17} />
						</button>

						<button
							type="button"
							class="send-btn ws-interactive"
							class:is-sending={sendingMessage}
							disabled={!canSubmit}
							aria-busy={sendingMessage ? 'true' : undefined}
							aria-label={sendingMessage
								? 'Sending message'
								: armedAside
									? 'Ask side question'
									: isWaitingBackground
										? 'Send message'
										: followUp !== 'queue'
											? supportsLiveSteer
												? 'Steer turn'
												: 'Interrupt turn'
											: 'Send next'}
							title={sendingMessage
								? 'Sending...'
								: armedAside
									? 'Ask side question (Enter)'
									: isWaitingBackground
										? 'Send message while background tasks run (Enter)'
										: 'Send follow-up'}
							onclick={() => void submit()}
						>
							{#if sendingMessage}
								<WorkMark size={isMobile ? 16 : 14} />
							{:else}
								<Icons name="send" size={isMobile ? 16 : 14} />
							{/if}
						</button>
					{:else}
						<button
							type="button"
							class="stop-btn stop-btn--primary ws-interactive"
							title={hasRunningBackgroundSubagents
								? 'Stop turn and background tasks (Esc twice)'
								: 'Stop generation (Esc twice)'}
							aria-label={hasRunningBackgroundSubagents
								? 'Stop turn and background tasks'
								: 'Stop generation'}
							onclick={() =>
								void (target ? workspaceStore.cancelTurn(target) : workspaceStore.cancelTurn())}
						>
							<Icons name="stop" size={isMobile ? 19 : 17} />
						</button>
					{/if}
				{:else}
					<button
						type="button"
						class="send-btn ws-interactive"
						class:is-sending={sendingMessage}
						disabled={!canSubmit}
						aria-busy={sendingMessage ? 'true' : undefined}
						aria-label={sendingMessage
							? 'Sending message'
							: armedAside
								? 'Ask side question'
								: 'Send message'}
						title={sendingMessage
							? 'Sending...'
							: armedAside
								? 'Ask side question (Enter)'
								: 'Send (Enter)'}
						onclick={() => void submit('send')}
					>
						{#if sendingMessage}
							<WorkMark size={isMobile ? 16 : 14} />
						{:else}
							<Icons name="send" size={isMobile ? 16 : 14} />
						{/if}
					</button>
				{/if}
				{/if}
			</div>
		</div>
	</div>
</div>

{#if isMobile && openMenu === 'mobile_settings'}
	<button
		type="button"
		class="mob-sheet-scrim"
		aria-label="Close model picker"
		onclick={closeAllPopovers}
	></button>
	<div class="mob-settings-sheet" role="dialog" aria-label="Switch model">
		<div class="mob-sheet-handle" aria-hidden="true"></div>
		<div class="mob-sheet-head">
			<span class="mob-sheet-title">Switch model</span>
			{@render usageRead()}
			<button
				type="button"
				class="mob-sheet-done ws-interactive"
				onclick={closeAllPopovers}
			>
				Done
			</button>
		</div>

		{#if pickerAgents.length > 0}
			<div
				bind:this={mobAgentsEl}
				class="mp-agents mp-agents--mob"
				class:has-fade-left={mobAgentsFadeLeft}
				class:has-fade-right={mobAgentsFadeRight}
				role="tablist"
				aria-label="Agents"
				onscroll={updateMobAgentsFade}
			>
				{#each pickerAgents as ag (ag.kind)}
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
						<AgentBrandIcon kind={ag.kind} size={13} class="mp-brand-ico" />
						<span>{shortAgentLabel(ag)}</span>
						{#if ag.installed && agentLoggedOut(ag.kind)}
							<span class="mp-login-dot" aria-hidden="true"></span>
						{/if}
					</button>
				{/each}
			</div>

			{#if pickerLoggedOut && pickerAgent}
				<div class="mp-login mp-login--mob">
					<span class="mp-login-say">Not logged in</span>
					<button
						type="button"
						class="mp-login-btn ws-interactive"
						aria-label={loginActionLabel(agentCliName(pickerAgent.kind, pickerAgent.label))}
						onclick={logInPickerAgent}>Log in</button
					>
				</div>
			{/if}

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
		{/if}

		<div
			bind:this={mobSheetBodyEl}
			class="mob-sheet-body ws-scroll"
			class:ws-scroll-fade-b={mobSheetFadeBottom}
			onscroll={updateMobSheetFade}
		>
			{#if pickerAgents.length === 0}
				<div class="mp-empty">
					<span class:ws-text-shimmer={!workspaceStore.initialized}>
							{workspaceStore.initialized ? 'No agents available' : 'Loading models…'}
						</span>
				</div>
			{:else}
				<div
					class="mp-mob-list"
					role="listbox"
					aria-label={`${pickerAgent?.label ?? 'Agent'} models`}
				>
					{#if mobileVisibleModels.length === 0}
						{#if !pickerLoggedOut || trimmedModelQuery}
							<div class="mp-empty">
								{trimmedModelQuery ? 'No matching models' : 'No models available'}
							</div>
						{/if}
					{:else}
						{#each mobileVisibleModels as g, idx (g.key)}
							{@const isSelected = isGroupSelected(g, pickerAgent)}
							{#if !trimmedModelQuery && pickerHasMainSection && idx > 0 && isMainTierGroup(mobileVisibleModels[idx - 1], pickerAgent) && !isMainTierGroup(g, pickerAgent)}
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
								<span class="mp-row-lead">
									<span class="mp-row-brand" aria-hidden="true">
										<AgentBrandIcon kind={rowBrandKind(g, pickerAgent)} size={15} />
									</span>
									<span class="mp-label" title={g.defaultModel.id}>{groupRowLabel(g)}</span>
								</span>
								<span class="mp-trail">
									{@render rowUsage(g)}
									{#if g.isDefault}
										<span class="mp-default-pill">Default</span>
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

				{#if !trimmedModelQuery && filteredModels.visible.length > MOB_INITIAL_MODELS}
					<button
						type="button"
						class="mp-mob-more-btn ws-interactive ws-tabular"
						aria-expanded={mobModelsExpanded}
						onclick={() => {
							mobModelsExpanded = !mobModelsExpanded;
						}}
					>
						<span>
							{mobModelsExpanded
								? 'Show fewer models'
								: `Show all ${filteredModels.visible.length} models`}
						</span>
						<span class="mp-mob-more-chev" class:is-open={mobModelsExpanded} aria-hidden="true">
							<Icons name="chevron-down" size={13} />
						</span>
					</button>
				{/if}

				{#if filteredModels.hasMore}
					<div class="mp-footer ws-tabular">
						Showing {filteredModels.visible.length} of {filteredModels.total}. Type to filter.
					</div>
				{/if}
			{/if}
		</div>

		<div class="mob-sheet-footer">
			{#if pickerEffortLevels.length > 0}
				{@const activeEff =
					pickerAgent?.kind === currentAgent &&
					pickerEffortGroup &&
					isGroupSelected(pickerEffortGroup, pickerAgent)
						? (currentEffort ?? pickerEffortGroup.defaultEffort ?? pickerEffortLevels[0])
						: (pickerEffortGroup?.defaultEffort ?? pickerEffortLevels[0])}
				<div class="mob-ctrl-row">
					<span class="mob-ctrl-label">Effort</span>
					<SegmentedControl
						options={pickerEffortLevels.map((lvl) => ({
							value: lvl,
							label: formatPickerEffortLabel(lvl, pickerEffortGroup)
						}))}
						value={activeEff}
						ariaLabel="Reasoning effort"
						role="group"
						size="md"
						onchange={(lvl) => void pickEffort(lvl)}
					/>
				</div>
			{/if}

			<div class="mob-ctrl-row">
				<span class="mob-ctrl-label">Mode</span>
				<SegmentedControl
					options={ACCESS_MODES.map((mode) => ({
						value: mode.id,
						label: mode.shortLabel
					}))}
					value={currentAccess}
					ariaLabel="Permissions mode"
					role="group"
					size="md"
					onchange={(id) => void pickAccess(id)}
				/>
			</div>

			{#if sortedWorktrees.length > 1}
				<div class="mob-ctrl-row">
					<label class="mob-ctrl-label" for="mob-branch-select">Branch</label>
					<div class="mob-branch-select-wrap">
						<span class="mob-branch-ico" aria-hidden="true">
							<Icons name="git-branch" size={12} />
						</span>
						<select
							id="mob-branch-select"
							class="mob-branch-select ws-mono ws-interactive"
							aria-label="Switch branch"
							value={currentWorktree?.path ?? ''}
							onchange={(e) => {
								const nextPath = (e.currentTarget as HTMLSelectElement).value;
								if (nextPath) void pickWorktree(nextPath);
							}}
						>
							{#each sortedWorktrees as wt (wt.path)}
								<option value={wt.path}>{wt.branch}</option>
							{/each}
						</select>
						<span class="mob-branch-chev" aria-hidden="true">
							<Icons name="chevron-down" size={12} />
						</span>
					</div>
				</div>
			{/if}
		</div>
	</div>
{/if}

<style>
	.composer-wrap {
		position: relative;
		width: 100%;
		max-width: calc(var(--ws-prose-max, 720px) - 20px);
		margin-inline: auto;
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
	.pop-row.is-active {
		background: var(--hk-hover);
	}
	@media (hover: hover) and (pointer: fine) {
		.pop-row:hover {
			background: var(--hk-hover);
		}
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
	@media (hover: hover) and (pointer: fine) {
		.pop-head-switch:hover {
			background: var(--hk-hover);
			color: var(--ws-ink);
			border-color: var(--ws-border-hover);
		}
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

	/* A mention the draft's own words ask for ("this file"), where the file list would open. */
	.composer-point {
		position: absolute;
		bottom: calc(100% + 6px);
		left: 0;
		z-index: 45;
		display: inline-flex;
		align-items: center;
		gap: 8px;
		max-width: 100%;
		height: 28px;
		box-sizing: border-box;
		padding: 0 5px 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-pop-bg);
		box-shadow: var(--ws-pop-shadow);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		line-height: 18px;
		cursor: pointer;
	}
	.composer-point:focus-visible {
		outline: none;
		box-shadow: var(--ws-focus-ring);
	}
	@media (hover: hover) and (pointer: fine) {
		.composer-point:hover {
			border-color: var(--ws-border-strong);
		}
	}
	.composer-point-what {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: 500;
	}
	.composer-point-key {
		flex: none;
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
	@media (hover: hover) and (pointer: fine) {
		.composer-skill-remove:hover {
			background: var(--hk-hover);
			color: var(--ws-ink);
		}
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
		background: var(--ws-control-bg);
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
	@media (hover: hover) and (pointer: fine) {
		.composer-aside-cancel:hover {
			background: var(--hk-hover);
			color: var(--ws-ink);
		}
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
		background: var(--ws-control-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.composer-fresh-undo:hover {
			background: var(--ws-control-hover-bg);
		}
	}

	.shell-run {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		padding: 2px 6px 6px;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}
	.shell-run-cmd {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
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

	.composer-alert-actions {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.composer-alert-retry {
		padding: 2px 6px;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.composer-alert-retry:hover {
			text-decoration: underline;
		}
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
	@media (hover: hover) and (pointer: fine) {
		.composer-alert-dismiss:hover {
			background: color-mix(in srgb, var(--hk-err) 12%, transparent);
		}
	}

	.composer-box {
		position: relative;
		container-type: inline-size;
		container-name: composer;
		display: flex;
		flex-direction: column;
		border: 1px solid var(--ws-composer-border);
		border-radius: 16px;
		background: var(--ws-composer-bg);
		box-shadow: var(--ws-composer-shadow);
		transition:
			border-color var(--ws-dur-hover) var(--ws-ease),
			box-shadow var(--ws-dur-hover) var(--ws-ease);
	}
	.composer-box:focus-within,
	.composer-box.is-drop-active {
		border-color: var(--ws-composer-focus-border);
		box-shadow: var(--ws-composer-focus-shadow);
	}

	.drop-bar {
		display: flex;
		align-items: center;
		gap: 6px;
		height: 32px;
		padding: 0 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		border-radius: 15px 15px 0 0;
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
	}

	.att-strip-wrap {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	.att-strip-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 12px 0;
	}

	.att-strip-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.att-strip-nav {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}

	.att-scroll-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 22px;
		height: 22px;
		padding: 0;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-muted);
		color: var(--ws-ink-2);
		cursor: pointer;
	}
	.att-scroll-btn:disabled {
		opacity: 0.4;
		cursor: default;
	}

	.att-strip {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 10px 12px 6px;
		overflow-x: auto;
		scrollbar-width: thin;
		scrollbar-color: var(--ws-scroll-thumb) transparent;
	}
	.att-strip-head + .att-strip {
		padding-top: 6px;
	}
	.att-strip::-webkit-scrollbar {
		height: 5px;
	}
	.att-strip::-webkit-scrollbar-track {
		background: transparent;
	}
	.att-strip::-webkit-scrollbar-thumb {
		background: var(--ws-scroll-thumb);
		border-radius: var(--ws-radius-pill);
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
		background: var(--ws-control-bg);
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
		background: var(--ws-control-bg);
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
		min-width: 0;
	}

	.att-err-text {
		font-size: var(--ws-text-xs);
		line-height: 14px;
		color: var(--hk-err);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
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
	@media (hover: hover) and (pointer: fine) {
		.att-remove:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.composer-input {
		width: 100%;
		min-height: 38px;
		max-height: 200px;
		padding: 13px 15px 6px;
		border: 0;
		background: transparent;
		color: var(--hk-text);
		font-family: var(--hk-font-sans);
		font-size: var(--ws-text-base);
		line-height: 1.5;
		resize: none;
		outline: none;
		box-shadow: none;
	}
	.composer-input:focus,
	.composer-input:focus-visible {
		outline: none;
		box-shadow: none;
	}
	.composer-wrap.is-hero .composer-input {
		min-height: 54px;
		padding: 15px 16px 8px;
	}
	.composer-input::placeholder {
		color: var(--hk-text-3);
	}

	.composer-bar {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 5px 8px 8px;
		flex-wrap: nowrap;
	}

	.bar-left {
		display: flex;
		align-items: center;
		gap: 3px;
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
		flex: 0 1 auto;
		min-width: 64px;
	}

	.ctrl-anchor--access {
		flex: none;
	}

	.picker-check {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink);
		flex: none;
	}

	.plus-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.plus-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.plus-btn:active {
		transform: scale(0.94);
	}
	.plus-btn[aria-expanded='true'] {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.ctrl-pill {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		max-width: 100%;
		padding: 0 8px;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12.5px;
		font-weight: 500;
		letter-spacing: -0.005em;
		cursor: pointer;
		white-space: nowrap;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.ctrl-pill--model {
		color: var(--ws-ink);
	}
	.ctrl-pill--access {
		color: var(--ws-ink-3);
		font-size: 12px;
	}
	.ctrl-pill--access.is-nondefault {
		color: var(--ws-ink-2);
	}
	@media (hover: hover) and (pointer: fine) {
		.ctrl-pill:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.ctrl-pill:active {
		transform: scale(0.97);
	}
	.ctrl-pill[aria-expanded='true'] {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}

	.ctrl-brand {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		color: var(--ws-ink-2);
		opacity: 0.9;
	}
	.ctrl-pill:hover .ctrl-brand,
	.ctrl-pill[aria-expanded='true'] .ctrl-brand {
		color: var(--ws-ink);
		opacity: 1;
	}

	.ctrl-model-name {
		min-width: 0;
	}

	.ctrl-effort-suffix {
		flex: none;
		font-size: 11.5px;
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	.ctrl-chev {
		display: inline-flex;
		align-items: center;
		flex: none;
		color: var(--ws-ink-3);
		opacity: 0.78;
		transition: transform 150ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.ctrl-pill[aria-expanded='true'] .ctrl-chev {
		transform: rotate(180deg);
		opacity: 1;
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
		cursor: pointer;
		user-select: none;
		flex: none;
	}
	.ctx-meter[aria-expanded='true'] {
		background: var(--ws-hover-canvas);
		color: var(--ws-ink-2);
	}
	.ctx-count.is-alone {
		padding-left: 2px;
	}
	@media (pointer: coarse) {
		.ctx-meter {
			position: relative;
		}
		.ctx-meter::after {
			content: '';
			position: absolute;
			inset: -9px -6px;
		}
	}

	/* Context popover: the true size, when the agent compacts, and Compact with an optional focus. */
	.ctx-pop {
		position: absolute;
		bottom: calc(100% + 8px);
		right: 0;
		display: flex;
		flex-direction: column;
		gap: 2px;
		width: max-content;
		max-width: min(322px, calc(100vw - 32px));
		padding: 10px 12px;
		border: 1px solid var(--ws-border-strong);
		border-radius: 12px;
		background: var(--ws-pop-bg);
		-webkit-backdrop-filter: var(--ws-glass-blur);
		backdrop-filter: var(--ws-glass-blur);
		box-shadow: var(--ws-pop-shadow);
		transform-origin: bottom right;
		animation: mp-pop-in 150ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)) both;
		z-index: 55;
	}
	.composer-wrap.is-hero .ctx-pop {
		top: calc(100% + 8px);
		bottom: auto;
		transform-origin: top right;
	}
	.ctx-pop-size,
	.ctx-pop-note {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink);
		white-space: nowrap;
	}
	.ctx-pop-note {
		color: var(--ws-ink-3);
	}
	.usage-note {
		display: inline-flex;
		align-items: center;
		min-width: 0;
		flex: 0 1 auto;
	}
	.usage-note-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		height: 26px;
		padding: 0 7px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-sm);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		cursor: pointer;
	}
	.usage-note-btn > span:last-child {
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.usage-note[data-kind='limit'] .usage-note-btn {
		color: var(--ws-ink-2);
	}
	.usage-note-dot {
		width: 6px;
		height: 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
	}
	.usage-note-x {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		margin-left: -4px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.usage-note-btn:hover,
		.usage-note-x:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	@media (pointer: coarse) {
		.usage-note-x::after {
			content: '';
			position: absolute;
			inset: -10px -6px;
		}
	}
	.ctx-pop-form {
		display: flex;
		align-items: stretch;
		gap: 6px;
		width: min(296px, calc(100vw - 110px));
		margin-top: 8px;
	}
	/* No focus to type: the button sits alone, at its own width. */
	.ctx-pop-form:not(:has(.ctx-pop-input)) {
		width: auto;
	}
	@media (prefers-reduced-motion: reduce) {
		.ctx-pop {
			animation: none;
		}
	}
	/* 16px keeps iOS from zooming the page when the field takes the cursor. */
	@media (pointer: coarse) {
		.ctx-pop-input {
			font-size: 16px;
		}
	}
	.ctx-pop-input {
		flex: 1;
		min-width: 0;
		min-height: 1.875rem;
		background: var(--hk-field);
	}
	.ctx-pop-form .hk-btn {
		height: auto;
		min-height: 1.875rem;
	}

	.ctx-ring {
		width: 14px;
		height: 14px;
		transform: rotate(-90deg);
		flex: none;
	}
	.ctx-ring-bg {
		fill: none;
		stroke: var(--ws-border-strong);
		stroke-width: 2;
	}
	.ctx-ring-fg {
		fill: none;
		stroke: currentColor;
		stroke-width: 2;
		stroke-linecap: round;
		transition: stroke-dashoffset 200ms var(--ws-ease);
	}

	@container composer (max-width: 559.98px) {
		.ctrl-pill {
			padding: 0 6px;
			gap: 4px;
		}
		/* No room for the key beside Send next; its tooltip still names it. */
		.bar-right :global(.ws-sc-keys) {
			display: none;
		}
	}

	/* A narrow composer keeps the meter: the ring alone when there is one, the count when not. */
	@container composer (max-width: 439.98px) {
		.ctx-meter {
			padding: 0 5px;
		}
		.ctx-count:not(.is-alone) {
			display: none;
		}
	}

	/* Anchored strictly to its own .ctrl-anchor button — zero collision! */
	.picker-menu {
		position: absolute;
		bottom: calc(100% + 8px);
		left: 0;
		min-width: 232px;
		max-width: 300px;
		max-height: min(420px, calc(100dvh - 180px));
		overflow-y: auto;
		padding: 5px;
		border: 1px solid var(--ws-border-strong);
		border-radius: 12px;
		background: var(--ws-pop-bg);
		-webkit-backdrop-filter: var(--ws-glass-blur);
		backdrop-filter: var(--ws-glass-blur);
		box-shadow: var(--ws-pop-shadow);
		transform-origin: bottom left;
		animation: mp-pop-in 150ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)) both;
		z-index: 55;
	}
	.composer-wrap.is-hero .picker-menu {
		top: calc(100% + 8px);
		bottom: auto;
		max-height: min(380px, calc(100dvh - 280px));
		transform-origin: top left;
		animation-name: mp-pop-in-down;
	}

	.picker-menu--actions {
		min-width: 224px;
	}

	.picker-menu--access {
		min-width: 256px;
	}

	/* Sleek floating glass Model Picker (Desktop — Cursor / Raycast / Linear calibre) */
	.mp-popover {
		position: absolute;
		bottom: calc(100% + 8px);
		left: 0;
		width: min(416px, calc(100vw - 24px));
		max-height: min(416px, calc(100dvh - 120px));
		display: flex;
		flex-direction: column;
		overflow: hidden;
		border: 1px solid var(--ws-border-strong);
		border-radius: 14px;
		background: var(--ws-pop-bg);
		-webkit-backdrop-filter: var(--ws-glass-blur);
		backdrop-filter: var(--ws-glass-blur);
		box-shadow: var(--ws-pop-shadow);
		transform-origin: bottom left;
		animation: mp-pop-in 150ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)) both;
		z-index: 55;
	}
	.composer-wrap.is-hero .mp-popover {
		top: calc(100% + 8px);
		bottom: auto;
		/* The room under the composer, measured when the picker opens: it never runs off the screen. */
		max-height: min(416px, var(--mp-room, calc(100dvh - 280px)));
		transform-origin: top left;
		animation-name: mp-pop-in-down;
	}

	@keyframes mp-pop-in {
		from {
			opacity: 0;
			transform: scale(0.96) translateY(4px);
		}
		to {
			opacity: 1;
			transform: scale(1) translateY(0);
		}
	}

	@keyframes mp-pop-in-down {
		from {
			opacity: 0;
			transform: scale(0.96) translateY(-4px);
		}
		to {
			opacity: 1;
			transform: scale(1) translateY(0);
		}
	}

	.mp-agents {
		display: flex;
		align-items: center;
		justify-content: space-between;
		flex-wrap: nowrap;
		gap: 3px;
		padding: 7px 8px;
		border-bottom: 1px solid var(--ws-border-soft);
		overflow-x: auto;
		scrollbar-width: none;
		flex: none;
	}
	.mp-agents::-webkit-scrollbar {
		display: none;
	}

	.mp-agent-tab {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 0;
		gap: 5px;
		height: 26px;
		padding: 0 9px;
		border: 0;
		border-radius: 7px;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: 12px;
		font-weight: 500;
		letter-spacing: -0.005em;
		white-space: nowrap;
		flex: none;
		cursor: pointer;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			box-shadow var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mp-agent-tab :global(.mp-brand-ico) {
		flex: none;
		opacity: 0.78;
	}
	.mp-agent-tab-label {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}
	@media (hover: hover) and (pointer: fine) {
		.mp-agent-tab:hover:not(:disabled):not(.is-active) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mp-agent-tab:hover:not(:disabled) :global(.mp-brand-ico) {
			opacity: 1;
		}
	}
	.mp-agent-tab:active:not(:disabled) {
		transform: scale(0.97);
	}
	.mp-agent-tab.is-active {
		background: var(--ws-tab-active-bg);
		color: var(--ws-ink);
		font-weight: 550;
		box-shadow: var(--ws-tab-active-shadow);
	}
	.mp-agent-tab.is-active :global(.mp-brand-ico) {
		opacity: 1;
	}
	.mp-agent-tab:disabled {
		opacity: 0.38;
		cursor: not-allowed;
	}

	/* The picked agent is logged out: the state and its one action, under the tabs. */
	.mp-login-dot {
		width: 5px;
		height: 5px;
		margin-left: auto;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-status-approval);
		flex: none;
	}
	.mp-login {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 5px 8px 5px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		flex: none;
	}
	.mp-login--mob {
		min-height: 40px;
		padding: 4px 12px 4px 16px;
	}
	.mp-login-say {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-2);
	}
	.mp-login-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	@media (hover: hover) and (pointer: fine) {
		.mp-login-btn:hover {
			background: var(--ws-hover-canvas);
		}
	}
	@media (pointer: coarse) {
		.mp-login-btn::after {
			content: '';
			position: absolute;
			inset: -8px -4px;
		}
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
		height: 24px;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 12.5px;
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
		border-radius: 6px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.mp-search-clear:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	.mp-list {
		flex: 1 1 auto;
		min-height: 0;
		max-height: min(272px, calc(100dvh - 300px));
		overflow-y: auto;
		overscroll-behavior: contain;
		display: flex;
		flex-direction: column;
		gap: 1px;
		padding: 5px 6px 8px;
	}
	.mp-list:focus {
		outline: none;
	}

	.mp-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		width: 100%;
		min-height: 34px;
		height: 34px;
		padding: 0 10px;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-ink);
		font: inherit;
		font-size: 13px;
		letter-spacing: -0.005em;
		text-align: left;
		cursor: pointer;
		flex: none;
		box-sizing: border-box;
		transition: background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.mp-row:hover {
			background: var(--ws-hover-canvas);
		}
	}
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

	.mp-row-lead {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.mp-row-brand {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		flex: none;
		color: var(--ws-ink-2);
		opacity: 0.82;
	}
	.mp-row.is-selected .mp-row-brand,
	.mp-row.is-highlighted .mp-row-brand {
		color: var(--ws-ink);
		opacity: 1;
	}
	@media (hover: hover) and (pointer: fine) {
		.mp-row:hover .mp-row-brand {
			color: var(--ws-ink);
			opacity: 1;
		}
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
		min-width: 0;
	}

	.mp-usage {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-width: 0;
		font-size: var(--ws-text-xs);
		line-height: 16px;
		font-weight: 400;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.mp-usage-ring {
		width: 12px;
		height: 12px;
		transform: rotate(-90deg);
		flex: none;
	}
	.mp-usage-ring-bg {
		fill: none;
		stroke: var(--ws-border-strong);
		stroke-width: 2;
	}
	.mp-usage-ring-fg {
		fill: none;
		stroke: currentColor;
		stroke-width: 2;
	}
	.mp-usage[data-state='near'],
	.mp-usage[data-state='paying'] {
		color: var(--ws-ink-2);
	}
	.mp-usage[data-state='near'] .mp-usage-ring-fg,
	.mp-usage[data-state='stopped'] {
		color: var(--ws-status-approval);
	}
	/* The whole sentence, for a screen reader: the short one beside it is hidden from it. */
	.mp-usage-full {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.mp-usage-read {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 20px;
		margin-left: auto;
		padding: 0 4px;
		border: 0;
		border-radius: 5px;
		background: transparent;
		color: var(--ws-ink-3);
		font: inherit;
		font-size: var(--ws-text-xs);
		line-height: 16px;
		cursor: pointer;
	}
	.mp-usage-read-ico {
		display: inline-flex;
	}
	.mp-usage-read.is-reading .mp-usage-read-ico {
		opacity: 0.5;
	}
	@media (hover: hover) {
		.mp-usage-read:hover {
			color: var(--ws-ink);
			background: var(--ws-hover-canvas);
		}
	}
	@media (pointer: coarse) {
		.mp-usage-read::after {
			content: '';
			position: absolute;
			inset: -12px -10px;
		}
	}

	.mp-default-pill {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: 999px;
		background: color-mix(in srgb, var(--ws-ink) 6%, transparent);
		color: var(--ws-ink-3);
		font-size: 10.5px;
		font-weight: 500;
		line-height: 1;
		white-space: nowrap;
	}

	.mp-check {
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink);
		flex: none;
	}

	.mp-section-div {
		height: 1px;
		margin: 4px 8px;
		background: var(--ws-border-soft);
		flex: none;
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
		padding: 7px 10px;
		border-top: 1px solid var(--ws-border-soft);
		background: transparent;
		flex: none;
	}

	.mp-effort-label {
		font-size: 12px;
		line-height: 16px;
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	.mp-empty {
		padding: 16px 12px;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		text-align: center;
	}

	/* Mobile Model Picker Sheet — Single-row scrollable pill rail & clean 42px rows */
	.mp-agents--mob {
		display: flex;
		align-items: center;
		justify-content: flex-start;
		gap: 6px;
		padding: 2px 16px 10px;
		border-bottom: 1px solid var(--ws-border-soft);
		overflow-x: auto;
		flex-wrap: nowrap;
		flex: none;
		scrollbar-width: none;
		-webkit-overflow-scrolling: touch;
	}

	.mp-agents--mob::-webkit-scrollbar {
		display: none;
	}
	.mp-agents--mob.has-fade-right {
		mask-image: linear-gradient(to right, #000 calc(100% - 28px), transparent 100%);
		-webkit-mask-image: linear-gradient(to right, #000 calc(100% - 28px), transparent 100%);
	}
	.mp-agents--mob.has-fade-left {
		mask-image: linear-gradient(to right, transparent 0, #000 28px);
		-webkit-mask-image: linear-gradient(to right, transparent 0, #000 28px);
	}
	.mp-agents--mob.has-fade-left.has-fade-right {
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

	.mp-agent-tab--mob {
		position: relative;
		height: 32px;
		padding: 0 11px;
		gap: 6px;
		border: 0;
		border-radius: 999px;
		background: color-mix(in srgb, var(--ws-ink) 5%, transparent);
		color: var(--ws-ink-2);
		font-size: 13px;
		font-weight: 500;
		flex: none;
		box-sizing: border-box;
	}
	.mp-agent-tab--mob::after {
		content: '';
		position: absolute;
		inset: -6px -2px;
	}
	.mp-agent-tab--mob.is-active {
		font-weight: 600;
	}

	.mp-search-wrap--mob {
		min-height: 40px;
		padding: 4px 16px;
	}

	.mp-search-input--mob {
		font-size: 16px;
		height: 34px;
	}

	.mp-search-clear--mob {
		min-width: 36px;
		min-height: 36px;
		width: 36px;
		height: 36px;
	}

	.mp-mob-list {
		display: flex;
		flex-direction: column;
		gap: 2px;
		padding: 6px 10px 4px;
	}

	.mp-mob-more-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 5px;
		width: 100%;
		height: 38px;
		margin-top: 2px;
		padding: 0 12px;
		border: 0;
		border-radius: 10px;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 13px;
		font-weight: 500;
		cursor: pointer;
		box-sizing: border-box;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mp-mob-more-btn::after {
		content: '';
		position: absolute;
		inset: -4px 0;
	}
	@media (hover: hover) and (pointer: fine) {
		.mp-mob-more-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.mp-mob-more-btn:active {
		transform: scale(0.98);
		background: var(--ws-hover-canvas);
		color: var(--ws-ink);
	}
	.mp-mob-more-chev {
		display: inline-flex;
		align-items: center;
		flex: none;
		transition: transform 160ms var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mp-mob-more-chev.is-open {
		transform: rotate(180deg);
	}

	.mp-row--mob {
		min-height: 42px;
		height: 42px;
		padding: 0 10px;
		gap: 10px;
		border-radius: 10px;
		font-size: 14px;
		background: transparent;
	}
	.mp-row--mob.is-selected {
		background: var(--ws-sheet-selected-bg, var(--ws-selected-row-bg));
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
	@media (hover: hover) and (pointer: fine) {
		.picker-item:hover {
			background: var(--hk-hover);
		}
	}
	.picker-item.is-selected {
		background: color-mix(in srgb, var(--hk-text) 6%, transparent);
		font-weight: 500;
	}

	.picker-item-lead {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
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

	.send-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		padding: 0;
		border: 1px solid transparent;
		border-radius: 999px;
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		box-sizing: border-box;
		cursor: pointer;
		flex: none;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.send-btn:hover:not(:disabled) {
			opacity: 0.9;
		}
	}
	.send-btn:active:not(:disabled) {
		transform: scale(0.94);
	}
	.send-btn:disabled {
		border-color: var(--ws-btn-disabled-border);
		background: var(--ws-btn-disabled-bg);
		color: var(--ws-btn-disabled-ink);
		opacity: 1;
		cursor: default;
	}
	.send-btn.is-sending:disabled {
		cursor: progress;
	}
	.send-btn :global(.ws-work-mark) {
		color: inherit;
	}

	/* Borderless ghost button matching .plus-btn on the composer's own surface. */
	.voice-ghost-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		padding: 0;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.voice-ghost-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.voice-ghost-btn:active {
		transform: scale(0.94);
	}
	.voice-ghost-btn.is-offline {
		opacity: 0.45;
	}
	.voice-ghost-btn.is-busy {
		cursor: default;
		color: var(--ws-ink-2);
	}

	/* Flat inline monochrome recording strip: no nested pill surface, no blue, single primary circle. */
	.voice-live {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}
	.voice-bars {
		display: inline-flex;
		align-items: center;
		gap: 2.5px;
		height: 14px;
		padding-left: 2px;
	}
	.voice-bar {
		width: 2px;
		height: 14px;
		border-radius: 999px;
		background: var(--ws-ink-2);
		transform-origin: center;
		transition: transform 80ms linear;
	}
	.voice-time {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		min-width: 28px;
		text-align: right;
	}

	.stop-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 30px;
		height: 30px;
		padding: 0;
		border: 0;
		border-radius: 999px;
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		cursor: pointer;
		flex: none;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	@media (hover: hover) and (pointer: fine) {
		.stop-btn:hover {
			background: var(--ws-hover-canvas);
		}
		.stop-btn--primary:hover {
			background: var(--ws-invert-bg);
			opacity: 0.9;
		}
		.stop-btn--quiet:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}
	.stop-btn:active {
		transform: scale(0.94);
	}
	.stop-btn--primary {
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
	}
	.stop-btn--quiet {
		width: 30px;
		height: 30px;
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-surface-muted);
		color: var(--ws-ink);
		box-sizing: border-box;
	}

	/* ---------- Mobile Composer (<768px, sleek Apple/Claude native feel & 44px touch targets) ---------- */

	.mob-settings-chip {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 32px;
		max-width: 100%;
		padding: 0 10px 0 9px;
		border: 0;
		border-radius: 999px;
		background: var(--ws-chip-tonal-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: 12.5px;
		font-weight: 500;
		letter-spacing: -0.005em;
		cursor: pointer;
		box-sizing: border-box;
		min-width: 0;
		transition:
			transform var(--ws-dur-press, 140ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1)),
			color var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-settings-chip::after {
		content: '';
		position: absolute;
		inset: -6px -4px;
	}
	@media (hover: hover) and (pointer: fine) {
		.mob-settings-chip:hover {
			background: var(--ws-chip-tonal-hover-bg);
			color: var(--ws-ink);
		}
	}
	.mob-settings-chip:active {
		background: var(--ws-chip-tonal-hover-bg);
		color: var(--ws-ink);
		transform: scale(0.97);
	}

	.mob-chip-brand {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: none;
		color: var(--ws-ink);
		opacity: 0.9;
	}

	.mob-chip-model {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--ws-ink);
		font-weight: 500;
	}

	.mob-chip-sep {
		flex: none;
		color: var(--ws-ink-2);
	}

	.mob-chip-mode {
		flex: none;
		white-space: nowrap;
		font-size: 12px;
		color: var(--ws-ink-2);
	}

	.mob-chip-chev {
		display: inline-flex;
		align-items: center;
		flex: none;
		color: var(--ws-ink-2);
		opacity: 1;
	}

	.mob-sheet-scrim {
		position: fixed;
		inset: 0;
		z-index: 115;
		border: 0;
		background: var(--ws-modal-scrim, rgba(0, 0, 0, 0.5));
		cursor: default;
		animation: mob-scrim-in 180ms ease-out both;
	}

	.mob-settings-sheet {
		position: fixed;
		left: 0;
		right: 0;
		bottom: 0;
		z-index: 120;
		display: flex;
		flex-direction: column;
		max-height: 84dvh;
		overflow: hidden;
		border-top: 1px solid var(--ws-border-strong);
		border-radius: 20px 20px 0 0;
		background: var(--ws-pop-bg);
		-webkit-backdrop-filter: var(--ws-glass-blur);
		backdrop-filter: var(--ws-glass-blur);
		box-shadow: var(--ws-pop-shadow);
		animation: mob-sheet-in 260ms var(--ws-ease-drawer, cubic-bezier(0.32, 0.72, 0, 1)) both;
	}

	@keyframes mob-scrim-in {
		from {
			opacity: 0;
		}
		to {
			opacity: 1;
		}
	}

	@keyframes mob-sheet-in {
		from {
			transform: translateY(100%);
		}
		to {
			transform: translateY(0);
		}
	}

	.mob-sheet-handle {
		flex: none;
		flex-shrink: 0;
		width: 36px;
		height: 4px;
		min-height: 4px;
		margin: 9px auto 5px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-sheet-handle-bg, var(--ws-border-hover));
	}

	.mob-sheet-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		padding: 2px 16px 10px;
		flex: none;
	}

	.mob-sheet-title {
		font-size: 15px;
		font-weight: 600;
		letter-spacing: -0.01em;
		color: var(--ws-ink);
	}

	.mob-sheet-done {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 4px;
		border: 0;
		border-radius: 8px;
		background: transparent;
		color: var(--ws-accent);
		font: inherit;
		font-size: 14px;
		font-weight: 600;
		cursor: pointer;
		transition: opacity var(--ws-dur-hover, 120ms) var(--ws-ease-out, cubic-bezier(0.23, 1, 0.32, 1));
	}
	.mob-sheet-done::after {
		content: '';
		position: absolute;
		inset: -7px -10px;
	}
	.mob-sheet-done:active {
		opacity: 0.65;
	}

	.mob-sheet-body {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: 2px 0 8px;
		display: flex;
		flex-direction: column;
	}
	.mob-sheet-body.ws-scroll-fade-b {
		-webkit-mask-image: linear-gradient(
			to bottom,
			#000 calc(100% - 32px),
			rgba(0, 0, 0, 0.4) calc(100% - 12px),
			transparent 100%
		);
		mask-image: linear-gradient(
			to bottom,
			#000 calc(100% - 32px),
			rgba(0, 0, 0, 0.4) calc(100% - 12px),
			transparent 100%
		);
	}

	.mob-sheet-footer {
		flex: none;
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 10px 16px max(14px, env(safe-area-inset-bottom, 0px));
		border-top: 1px solid var(--ws-border-soft);
	}

	.mob-ctrl-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-height: 34px;
	}

	.mob-ctrl-label {
		font-size: 13px;
		font-weight: 500;
		color: var(--ws-ink-2);
		flex: none;
	}

	.mob-branch-select-wrap {
		position: relative;
		display: inline-flex;
		align-items: center;
		max-width: 220px;
		min-width: 0;
	}
	.mob-branch-ico {
		position: absolute;
		left: 10px;
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		pointer-events: none;
	}
	.mob-branch-chev {
		position: absolute;
		right: 9px;
		display: inline-flex;
		align-items: center;
		color: var(--ws-ink-3);
		pointer-events: none;
	}
	.mob-branch-select {
		appearance: none;
		-webkit-appearance: none;
		height: 34px;
		max-width: 100%;
		padding: 0 28px 0 28px;
		border: 1px solid var(--ws-border-strong);
		border-radius: 8px;
		background: var(--ws-seg-track-bg);
		color: var(--ws-ink);
		font-size: 13px;
		font-weight: 500;
		line-height: 1;
		text-overflow: ellipsis;
		overflow: hidden;
		white-space: nowrap;
		cursor: pointer;
	}
	@media (pointer: coarse) {
		.mob-branch-select {
			font-size: 16px;
			height: 36px;
		}
	}
	.mob-branch-select:focus-visible {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	@media (pointer: coarse) {
		.composer-input,
		.mp-search-input {
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.composer-wrap {
			max-width: none;
			padding-bottom: max(12px, env(safe-area-inset-bottom, 0px));
		}
		.composer-box {
			border-radius: 18px;
		}
		.drop-bar {
			border-radius: 17px 17px 0 0;
		}
		.composer-input {
			font-size: 16px;
			padding: 12px 14px 6px;
		}
		.composer-bar {
			padding: 4px 8px 8px;
			gap: 6px;
		}
		.bar-left {
			gap: 5px;
		}
		.bar-right {
			gap: 6px;
		}
		.plus-btn {
			position: relative;
			display: inline-flex;
			align-items: center;
			justify-content: center;
			width: 32px;
			height: 32px;
			border-radius: 999px;
			color: var(--ws-ink-2);
			box-sizing: border-box;
		}
		.plus-btn::after {
			content: '';
			position: absolute;
			inset: -6px;
		}
		.plus-btn:active {
			transform: scale(0.94);
			background: var(--ws-hover-canvas);
		}
		.pop-head-switch {
			min-width: 28px;
			padding: 3px 8px;
		}
		.send-btn,
		.stop-btn {
			position: relative;
			display: inline-flex;
			align-items: center;
			justify-content: center;
			width: 32px;
			height: 32px;
			min-width: 32px;
			min-height: 32px;
			border-radius: 999px;
			box-sizing: border-box;
		}
		.send-btn::after,
		.stop-btn::after {
			content: '';
			position: absolute;
			inset: -6px;
		}
		.voice-ghost-btn {
			position: relative;
			width: 32px;
			height: 32px;
			min-width: 32px;
			min-height: 32px;
		}
		.voice-ghost-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0 -6px -6px;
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

	@media (prefers-reduced-motion: reduce) {
		.mp-popover,
		.picker-menu,
		.mob-sheet-scrim,
		.mob-settings-sheet {
			animation: none;
		}
		.send-btn:active:not(:disabled),
		.stop-btn:active,
		.plus-btn:active,
		.ctrl-pill:active,
		.mp-agent-tab:active:not(:disabled),
		.mob-settings-chip:active,
		.mp-mob-more-btn:active {
			transform: none;
		}
	}
</style>
