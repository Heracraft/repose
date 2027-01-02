<!--
  The Hosts page (DECISIONS I-1366): the machines of your own that run
  your projects. Add, list, remove, which is the whole of it and the same
  three `repose host` has (the dashboard parity rule).

  Add asks which machine it is (I-2659). A Linux machine gets a single-use
  join token and the installer line that carries it, shown once, as the
  API tokens tab shows a token once. A Mac gets one line that installs the
  CLI and runs `repose host add` there: you log in on the Mac, so the line
  holds no key, and the CLI makes the host, so this dialog makes none.
  Remove (I-2773) asks once, naming the machines that go with the host,
  and removes it in that one press whether or not it answers. The line
  that takes repose off the hardware comes after, in a second dialog,
  because it is the step that follows the removal.

  A row has one action cell: a menu when the host has two actions or
  more, the one button when it has one (system.md "Rows").

  Restart (I-1690) is `repose host restart` for a Mac that parks its
  machines (`can_restart`): every machine is saved with its memory, the
  Mac restarts, and they run again at the next login. A machine that
  cannot be parked stops it, and the refusal names it beside Restart
  anyway, which restarts with those machines losing their memory.
-->
<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { resolve } from '$app/paths';
	import {
		listHosts,
		createHost,
		deleteHost,
		restartHost,
		getHostOp,
		setHostFreeze,
		setHostVoice,
		setHostUpdateHold,
		clearHostUpdateHold,
		getHostStorage,
		putHostStorage,
		testHostStorage,
		deleteHostStorage
	} from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { ApiError, errorText } from '$lib/api/errors';
	import { dateTime, gb, heldText, relativeTime } from '$lib/format';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import ActionMenu, { type ActionMenuItem } from '$lib/components/ActionMenu.svelte';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import Segmented from '$lib/hk/Segmented.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { focusAfterRender } from '$lib/focus';
	import { tabStopWhenScrolls } from '$lib/scroller';
	import type { OwnedHost, HostState, HostStorage } from '$lib/api/types';
	import { projectsStore } from '$lib/projects.svelte';
	import { notAnsweringSince } from '$lib/answering';
	import { restTier } from '$lib/frozen';
	import { freezeNote, freezeTo, freezeWarning } from '$lib/hostFreeze';
	import { voiceNote, voiceTo } from '$lib/hostVoice';
	import { checkSlugName, savedAsPreview } from '$lib/names';
	import { pollUntilDone } from '$lib/poll';

	/** A Mac that swaps for want of memory, and the machine to stop (I-2698). */
	function memoryShortText(h: OwnedHost): string {
		const {
			most_held_by: slug,
			most_held_bytes: held,
			other_programs_bytes: others
		} = h.memory_short ?? {};
		const line = `${h.name} is short of memory, so your machines there run slowly.`;
		if (others)
			return `${line} Its other programs hold the most, ${gb(others)}. Activity Monitor on the Mac shows which.`;
		return slug ? `${line} ${slug} holds the most, ${gb(held ?? 0)}. Stop it to free that.` : line;
	}
	/** What takes repose off an x86 box again (I-1590); `repose host rm` prints it too. */
	const X86_UNINSTALL =
		'curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --uninstall';

	let hosts = $state<OwnedHost[] | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let removing = $state<string | undefined>(undefined);
	/** Why the last Remove failed, shown in its dialog. */
	let removeError = $state<string | undefined>(undefined);
	/** The host just removed that still has repose installed on it. */
	let removed = $state<{ name: string; arch: string; machines: number } | undefined>(undefined);
	let reissuing = $state<string | undefined>(undefined);
	let confirming = $state<string | undefined>(undefined);
	/** The host whose Restart is being confirmed, run, or answered. */
	let restartFor = $state<string | undefined>(undefined);
	let restarting = $state(false);
	/** The refusal of the last restart: the machines it could not park. */
	let restartRefusal = $state<string | undefined>(undefined);
	/** What a restart that went ahead said, until the list is read again. */
	let restarted = $state<Record<string, string>>({});
	/** The host whose update hold dialog is open (I-2066). */
	let holdFor = $state<string | undefined>(undefined);
	let holdHours = $state<string | number>('24');
	let holding = $state(false);
	let holdError = $state<string | undefined>(undefined);
	/** The host whose update hold is currently being cleared. */
	let resuming = $state<string | undefined>(undefined);
	/** Offline notices after setting or clearing a hold, until cleared or reloaded. */
	let holdNotice = $state<Record<string, string>>({});

	// Account-wide BYO S3 snapshot storage for owned hosts (I-3048).
	let storage = $state<HostStorage | undefined>(undefined);
	let storageOpen = $state(false);
	let storageBucket = $state('');
	let storageRegion = $state('');
	let storageEndpoint = $state('');
	let storagePrefix = $state('');
	let storageAccessKey = $state('');
	let storageSecretKey = $state('');
	let storageDisableSSE = $state(false);
	let storageSaving = $state(false);
	let storageError = $state<string | undefined>(undefined);
	let storageTesting = $state(false);
	let storageTestResult = $state<{ ok: boolean; text: string } | undefined>(undefined);
	let storageConfirmRemove = $state(false);
	let storageRemoving = $state(false);
	let storageRemoveError = $state<string | undefined>(undefined);

	const HOLD_PRESETS = [
		[24, '24 hours'],
		[48, '48 hours'],
		[168, '7 days']
	] as const;

	// The sheet: the name, then the one view of the join token.
	/** The Add a host sheet is open; the page's title row opens it. */
	let { open = $bindable(false) }: { open?: boolean } = $props();
	/** The machine being added; a Mac's host is made by the CLI on it. */
	let kind = $state<'linux' | 'mac'>('linux');
	const KINDS = [
		{ value: 'linux' as const, label: 'Linux machine' },
		{ value: 'mac' as const, label: 'Mac mini' }
	];
	let name = $state('');
	let saving = $state(false);
	let nameError = $state<string | undefined>(undefined);
	/** A refusal that is not about the name: the plan's limit, no plan. */
	let addError = $state<string | undefined>(undefined);
	let made = $state<OwnedHost | undefined>(undefined);
	let nameField = $state<HTMLInputElement | undefined>(undefined);

	/**
	 * The hosts still yours. The api keeps a removed host's row for the
	 * history, and this list leaves it out, because a host the user
	 * removed is not hardware they have and `repose host ls` leaves it
	 * out too (19c): two surfaces, one answer.
	 */
	let live = $derived((hosts ?? []).filter((h) => h.state !== 'retired' && h.state !== 'lost'));
	let hasDisk = $derived(live.some((h) => (h.disk_bytes ?? 0) > 0));
	let colCount = $derived(hasDisk ? 6 : 5);
	let confirmingHost = $derived(live.find((h) => h.id === confirming));
	let restartingHost = $derived(live.find((h) => h.id === restartFor));
	/** The host whose freeze question is open, and the answer it would give (I-2722). */
	let freezeFor = $state<{ id: string; to: 'on' | 'off' } | undefined>(undefined);
	let freezing = $state(false);
	let freezeError = $state<string | undefined>(undefined);
	let freezeHost = $derived(live.find((h) => h.id === freezeFor?.id));
	/** Host currently toggling voice dictation (I-2819, I-2822). */
	let voicing = $state<string | undefined>(undefined);
	let holdingHost = $derived(live.find((h) => h.id === holdFor));

	/** Hosts seen still installing on this page, and the ones of them
	 * that have joined since: each says once where new projects go
	 * (I-1740), as `repose host add` ends. */
	// Read and written only by load(), never by the markup, so a plain record.
	const seenInstalling: Record<string, true> = {};
	let cameOnline = $state<Record<string, boolean>>({});
	/** The hosts there were when the Mac's line was put on screen; one that
	 * is ready and not among them is the Mac that just joined. */
	let before = $state<string[]>([]);
	let macShown = $derived(open && !made && kind === 'mac');
	let macJoined = $derived(
		macShown ? live.find((h) => h.state === 'ready' && !before.includes(h.id)) : undefined
	);
	/** A host here can still join: the page reads the list again until it
	 * has, so the line comes when it does. */
	let installing = $derived(
		(macShown && !macJoined) || live.some((h) => h.state === 'registering' && !expired(h))
	);

	$effect(() => {
		if (!installing) return;
		let timer: ReturnType<typeof setTimeout> | undefined;
		let stopped = false;
		const tick = async () => {
			await load();
			if (!stopped) timer = setTimeout(tick, 5_000);
		};
		timer = setTimeout(tick, 5_000);
		return () => {
			stopped = true;
			if (timer) clearTimeout(timer);
		};
	});

	/** What `repose host add` ends with (I-1740): with another host
	 * beside it, a new project goes to the one with the most room
	 * (I-1584), so the line says that instead (I-1742). */
	function newProjectsLine(name: string): string {
		return live.length > 1
			? 'Your new projects run on whichever of your hosts has the most room.'
			: `Your new projects run on ${name}.`;
	}

	async function load(opts: { quiet?: boolean } = {}) {
		try {
			const all = await listHosts(opts.quiet ? { passive: true } : {});
			const joined = all.filter((h) => h.state === 'ready' && seenInstalling[h.id]);
			if (joined.length) {
				cameOnline = { ...cameOnline, ...Object.fromEntries(joined.map((h) => [h.id, true])) };
				for (const h of joined) delete seenInstalling[h.id];
			}
			for (const h of all) if (h.state === 'registering') seenInstalling[h.id] = true;
			hosts = all;
			loadError = undefined;
		} catch (err) {
			if (hosts === undefined) loadError = loadErrorText(err, 'Could not load your hosts.');
			else if (!opts.quiet) toastApiError(err, 'Could not load your hosts.');
		}
	}

	async function loadStorage(opts: { quiet?: boolean } = {}) {
		try {
			storage = await getHostStorage({ passive: true });
		} catch (err) {
			if (!opts.quiet && storage === undefined) {
				storage = { configured: false };
			}
			void err;
		}
	}

	onMount(() => {
		void load();
		void loadStorage();
	});

	/** When the hosts and their machines were last read again in passing. */
	let rereadAt = 0;
	/**
	 * Reads the hosts and the projects again without a toast: a machine
	 * destroyed in a terminal, or a host removed there, shows here when you
	 * come back to the tab (I-2773). An account with no host reads nothing.
	 */
	function reread() {
		if (!live.length || Date.now() - rereadAt < 2_000) return;
		rereadAt = Date.now();
		void load({ quiet: true });
		void projectsStore.refresh(0);
	}

	$effect(() => {
		if (!open) reset();
	});

	/** Ends a sentence with a period when it has no final punctuation. */
	function withPeriod(text: string): string {
		const t = text.trim();
		return /[.!?]$/.test(t) ? t : `${t}.`;
	}

	function reset() {
		kind = 'linux';
		name = '';
		saving = false;
		nameError = undefined;
		addError = undefined;
		made = undefined;
	}

	function close() {
		open = false;
		void focusAfterRender('host-add-open');
	}

	function pickKind(k: 'linux' | 'mac') {
		if (k === 'mac') before = live.filter((h) => h.state === 'ready').map((h) => h.id);
		nameError = undefined;
		addError = undefined;
	}

	async function add() {
		if (saving) return;
		const checked = checkSlugName(name, { optional: true });
		if (checked.error) {
			nameError = checked.error;
			nameField?.focus();
			return;
		}
		const n = checked.value;
		nameError = undefined;
		addError = undefined;
		saving = true;
		try {
			made = await createHost(n ? { name: n } : {});
			await load();
			void tick().then(() => document.getElementById('host-done')?.focus());
		} catch (err) {
			if (err instanceof ApiError && err.detail?.reason === 'name_taken') {
				nameError = `You already have a host called ${n}.`;
			} else if (err instanceof ApiError && err.detail?.reason === 'name') {
				nameError = err.message;
			} else {
				// In the dialog, never behind it (ENG-29's sibling,
				// ENG-25). A native dialog opened with showModal() sits
				// in the browser's top layer, which no z-index reaches,
				// so a toast raised while it is open renders under the
				// backdrop: the customer pressed Add, nothing appeared
				// to happen, and the reason — then the plan's one-host limit
				// — was behind the thing they were looking at. The api's
				// sentences say what the plan includes, so they are the
				// ones shown, beside the button that was pressed.
				// The api's sentences end without a period (`Repose has no
				// room for another host right now. Try again later`,
				// ENG-215); the dialog ends them with one. Never
				// capitalised here: some start with the host's name.
				addError = withPeriod(errorText(err, 'Could not add the host.'));
			}
		} finally {
			saving = false;
		}
	}

	function openStorage() {
		storageBucket = storage?.bucket ?? '';
		storageRegion = storage?.region ?? '';
		storageEndpoint = storage?.endpoint ?? '';
		storagePrefix = storage?.prefix ?? '';
		storageAccessKey = '';
		storageSecretKey = '';
		storageDisableSSE = storage?.disable_sse ?? false;
		storageError = undefined;
		storageOpen = true;
	}

	function closeStorage() {
		storageOpen = false;
		storageError = undefined;
		void focusAfterRender('host-storage-open');
	}

	async function onSaveStorage() {
		if (storageSaving) return;
		const bucket = storageBucket.trim();
		const region = storageRegion.trim();
		const endpoint = storageEndpoint.trim();
		const prefix = storagePrefix.trim();
		const access_key_id = storageAccessKey.trim();
		const secret_access_key = storageSecretKey.trim();
		if (!bucket) {
			storageError = 'Enter a bucket name.';
			return;
		}
		if (!region) {
			storageError = 'Enter a region.';
			return;
		}
		if (!storage?.configured && (!access_key_id || !secret_access_key)) {
			storageError = 'Enter your access key ID and secret access key.';
			return;
		}
		storageSaving = true;
		storageError = undefined;
		try {
			storage = await putHostStorage({
				bucket,
				region,
				endpoint: endpoint || undefined,
				prefix: prefix || undefined,
				access_key_id,
				secret_access_key,
				disable_sse: storageDisableSSE
			});
			storageTestResult = undefined;
			storageOpen = false;
			void load({ quiet: true });
			void focusAfterRender('host-storage-open');
		} catch (err) {
			storageError = withPeriod(errorText(err, 'Could not save snapshot storage.'));
		} finally {
			storageSaving = false;
		}
	}

	async function onTestStorage() {
		if (storageTesting) return;
		storageTesting = true;
		storageTestResult = undefined;
		try {
			await testHostStorage();
			storageTestResult = { ok: true, text: 'Bucket check passed.' };
		} catch (err) {
			storageTestResult = {
				ok: false,
				text: withPeriod(errorText(err, 'Bucket check failed.'))
			};
		} finally {
			storageTesting = false;
		}
	}

	function openStorageRemove() {
		storageRemoveError = undefined;
		storageConfirmRemove = true;
	}

	function closeStorageRemove() {
		storageConfirmRemove = false;
		storageRemoveError = undefined;
		void focusAfterRender('host-storage-remove');
	}

	async function onRemoveStorage() {
		if (storageRemoving) return;
		storageRemoving = true;
		storageRemoveError = undefined;
		try {
			storage = await deleteHostStorage();
			storageTestResult = undefined;
			storageConfirmRemove = false;
			void load({ quiet: true });
			void focusAfterRender('host-storage-open');
		} catch (err) {
			storageRemoveError = withPeriod(errorText(err, 'Could not remove snapshot storage.'));
		} finally {
			storageRemoving = false;
		}
	}

	function storageSummary(s: HostStorage): string {
		const parts = [s.bucket, s.region, s.endpoint, s.prefix, s.access_key_hint].filter(Boolean);
		return parts.join(' · ');
	}

	function openRestart(id: string) {
		confirming = undefined;
		holdFor = undefined;
		restartRefusal = undefined;
		restartFor = id;
	}

	function openHold(id: string) {
		confirming = undefined;
		restartFor = undefined;
		holdHours = '24';
		holdError = undefined;
		holdFor = id;
	}

	function closeHold(id: string) {
		holdFor = undefined;
		holdError = undefined;
		void focusAfterRender(`host-actions-${id}`);
	}

	function openFreeze(id: string, to: 'on' | 'off') {
		confirming = undefined;
		restartFor = undefined;
		holdFor = undefined;
		freezeError = undefined;
		freezeFor = { id, to };
	}

	async function onVoice(h: OwnedHost, to: 'on' | 'off') {
		if (voicing) return;
		voicing = h.id;
		try {
			const res = await setHostVoice(h.id, to);
			if (hosts) {
				const nextVoice = res?.voice ?? (h.voice ? { ...h.voice, choice: to } : undefined);
				if (nextVoice) {
					hosts = hosts.map((x) => (x.id === h.id ? { ...x, voice: nextVoice } : x));
				}
			}
			await load();
			void focusAfterRender(`host-actions-${h.id}`);
		} catch (err) {
			toastApiError(err, `Could not change voice dictation on ${h.name}.`);
		} finally {
			voicing = undefined;
		}
	}

	async function onFreeze(h: OwnedHost, to: 'on' | 'off') {
		if (freezing) return;
		freezing = true;
		freezeError = undefined;
		try {
			const res = await setHostFreeze(h.id, to);
			freezeFor = undefined;
			if (hosts) {
				const nextFreeze = res?.freeze ?? (h.freeze ? { ...h.freeze, choice: to } : undefined);
				if (nextFreeze) {
					hosts = hosts.map((x) => (x.id === h.id ? { ...x, freeze: nextFreeze } : x));
				}
			}
			await load();
			void focusAfterRender(`host-actions-${h.id}`);
		} catch (err) {
			freezeError = withPeriod(errorText(err, `Could not change ${h.name}.`));
		} finally {
			freezing = false;
		}
	}

	function hasHold(h: OwnedHost): boolean {
		return !!h.update_hold_until && Date.parse(h.update_hold_until) > Date.now();
	}

	function canHold(h: OwnedHost): boolean {
		return h.state === 'ready' || h.state === 'unreachable';
	}

	function refusedUpdateLine(h: OwnedHost): string | undefined {
		const u = h.last_update;
		if (!u || !u.outcome || u.outcome === 'updated') return undefined;
		const ver = u.version || 'a release';
		if (u.outcome === 'rolled_back') return `Rolled back update ${ver} ${relativeTime(u.at)}.`;
		if (u.outcome === 'selftest_failed')
			return `Refused update ${ver} (selftest failed) ${relativeTime(u.at)}.`;
		return undefined;
	}

	function hostMeta(h: OwnedHost): string {
		return [archWord(h.arch), h.hostd_version].filter(Boolean).join(' · ');
	}

	async function onHold(h: OwnedHost) {
		if (holding) return;
		const raw = String(holdHours ?? '').trim();
		const hours = Number(raw);
		if (!/^\d+$/.test(raw) || hours < 1 || hours > 168) {
			holdError = 'Enter a whole number from 1 to 168.';
			return;
		}
		holdError = undefined;
		holding = true;
		try {
			await setHostUpdateHold(h.id, hours);
			holdFor = undefined;
			if (h.state === 'unreachable') {
				holdNotice = {
					...holdNotice,
					[h.id]: `${h.name} is offline; the hold takes effect when it reconnects.`
				};
			} else {
				const next = { ...holdNotice };
				delete next[h.id];
				holdNotice = next;
			}
			await load();
			void focusAfterRender(`host-actions-${h.id}`);
		} catch (err) {
			if (err instanceof ApiError && err.detail?.reason === 'update_hold_unsupported') {
				holdError = `${h.name} runs an older hostd that cannot hold updates; it can after its next update.`;
			} else if (err instanceof ApiError && err.detail?.reason === 'host_not_registered') {
				holdError = `${h.name} has not joined yet.`;
			} else if (err instanceof ApiError && err.detail?.reason === 'hours') {
				holdError = 'Enter a whole number from 1 to 168.';
			} else {
				holdError = withPeriod(errorText(err, `Could not hold updates on ${h.name}.`));
			}
		} finally {
			holding = false;
		}
	}

	async function onResumeUpdates(h: OwnedHost) {
		if (resuming) return;
		resuming = h.id;
		try {
			await clearHostUpdateHold(h.id);
			if (h.state === 'unreachable') {
				holdNotice = {
					...holdNotice,
					[h.id]: `${h.name} is offline; the change takes effect when it reconnects.`
				};
			} else {
				const next = { ...holdNotice };
				delete next[h.id];
				holdNotice = next;
			}
			await load();
			void focusAfterRender(`host-actions-${h.id}`);
		} catch (err) {
			toastApiError(err, `Could not resume updates on ${h.name}.`);
		} finally {
			resuming = undefined;
		}
	}

	function keepRunning(id: string) {
		restartFor = undefined;
		restartRefusal = undefined;
		void focusAfterRender(`host-actions-${id}`);
	}

	/** Waits for a host op every 2s until it ends. */
	function waitForHostOp(hostID: string, opID: string) {
		return new Promise<Awaited<ReturnType<typeof getHostOp>>>((settle, fail) => {
			pollUntilDone(async () => {
				try {
					const op = await getHostOp(hostID, opID);
					if (op.state === 'done' || op.state === 'error') {
						settle(op);
						return true;
					}
					return false;
				} catch (err) {
					fail(err);
					return true;
				}
			});
		});
	}

	async function onRestart(h: OwnedHost, force: boolean) {
		if (restarting) return;
		restarting = true;
		try {
			const { op_id } = await restartHost(h.id, force);
			const op = await waitForHostOp(h.id, op_id);
			if (op.state === 'error') {
				const e = op.error;
				restartRefusal = typeof e === 'string' ? e : (e?.message ?? `${h.name} did not restart.`);
				return;
			}
			const n = op.result?.parked ?? 0;
			const lost = op.result?.not_parked ?? [];
			restarted = {
				...restarted,
				[h.id]:
					`Parked ${n} ${n === 1 ? 'machine' : 'machines'}; ${h.name} is restarting.` +
					(lost.length
						? ` ${lost.join(', ')} ${lost.length === 1 ? 'starts' : 'start'} fresh.`
						: '')
			};
			restartFor = undefined;
			restartRefusal = undefined;
			await load();
		} catch (err) {
			restartRefusal = errorText(err, `Could not restart ${h.name}.`);
		} finally {
			restarting = false;
		}
	}

	/** What a Restart does to this host's machines, in one sentence. */
	function restartWarning(h: OwnedHost): string {
		// The Mac's own apps may be quit without asking to save (hostd
		// falls back to shutdown -r, I-1690): a loss nobody can undo, so
		// the question says it (review-dash P1 #1).
		const apps =
			" Save your work in the Mac's own apps first: it may restart without waiting for them.";
		if (!h.running_projects) return `No machine is running on it.${apps}`;
		if (h.running_projects === 1)
			return `Its running machine is parked with its memory, then the Mac restarts; the machine runs again when you log in to the Mac.${apps}`;
		return `Its ${h.running_projects} running machines are parked with their memory, then the Mac restarts; they run again when you log in to the Mac.${apps}`;
	}

	function openRemove(id: string) {
		restartFor = undefined;
		holdFor = undefined;
		freezeFor = undefined;
		removeError = undefined;
		confirming = id;
		// The question names the machines on the host, so it reads them now.
		rereadAt = Date.now();
		void load({ quiet: true });
		void projectsStore.refresh(0);
	}

	function keep(id: string) {
		confirming = undefined;
		removeError = undefined;
		void focusAfterRender(`host-actions-${id}`);
	}

	function closeRemoved() {
		removed = undefined;
		void focusAfterRender('host-add-open');
	}

	async function onReissue(h: OwnedHost) {
		if (reissuing || saving) return;
		reissuing = h.id;
		try {
			await deleteHost(h.id);
			if (h.provider === 'mac') {
				// The Mac makes its own host again, under the same name.
				await load();
				open = true;
				name = h.name;
				kind = 'mac';
				pickKind('mac');
				return;
			}
			const next = await createHost({ name: h.name });
			made = next;
			open = true;
			addError = undefined;
			nameError = undefined;
			await load();
			void tick().then(() => document.getElementById('host-done')?.focus());
		} catch (err) {
			toastApiError(err, `Could not create a new join command for ${h.name}.`);
			await load();
		} finally {
			reissuing = undefined;
		}
	}

	async function onRemove(h: OwnedHost) {
		if (removing) return;
		removing = h.id;
		removeError = undefined;
		try {
			// The press destroys the machines the question named and no
			// others: a host that gained one since is refused, read again,
			// and asked about again.
			await deleteHost(h.id, { force: h.projects > 0 });
			confirming = undefined;
			// Repose is still installed on a host that joined, and this is
			// the moment its uninstall line is of use.
			if (h.registered_at && (h.arch === 'aarch64' || h.arch === 'x86_64')) {
				removed = { name: h.name, arch: h.arch, machines: h.projects };
				void tick().then(() =>
					document.querySelector<HTMLElement>('#host-removed-step button')?.focus()
				);
			} else {
				void focusAfterRender('host-add-open');
			}
			await Promise.all([load({ quiet: true }), projectsStore.refresh(0)]);
		} catch (err) {
			// In the dialog, never in a toast behind its backdrop (ENG-25).
			removeError =
				err instanceof ApiError && err.detail?.reason === 'host_has_projects'
					? `You have machines on ${h.name} that this question did not name. Read it again, then remove.`
					: withPeriod(errorText(err, `Could not remove ${h.name}.`));
			await Promise.all([load({ quiet: true }), projectsStore.refresh(0)]);
		} finally {
			removing = undefined;
		}
	}

	/**
	 * The word a user reads for a host's state, the same five
	 * `repose host ls` prints (19c's `hostStateWord`, and
	 * `internal/cli/hosts.go`'s): the two surfaces must not call one
	 * state two things. Lower case, as a project row's state is.
	 *
	 * This is a copy until 19c's `$lib/offlinehost` is on the branch,
	 * and then it is that import.
	 */
	function stateWord(s: HostState): string {
		switch (s) {
			case 'ready':
				return 'online';
			case 'registering':
				return 'waiting';
			case 'unreachable':
				return 'offline';
			case 'draining':
				return 'removing';
			default:
				return 'removed';
		}
	}

	/** What kind of machine it is, in words a customer uses: an aarch64
	 * host is a Mac (review-dash P3 #12). */
	function archWord(arch?: string): string {
		if (arch === 'aarch64') return 'Mac';
		if (arch === 'x86_64') return 'x86';
		return arch ?? '';
	}

	/** The state word, with a restart through repose shown as such
	 * (I-1690 amendment, review-dash P2 #2). */
	function hostWord(h: OwnedHost): string {
		if (h.state === 'ready' && h.restarting_since) return 'restarting';
		if (expired(h)) return 'expired';
		return stateWord(h.state);
	}

	/** A host whose install never finished: it has not joined and its join
	 * token has run out, so it can no longer join (ENG-60). `repose host ls`
	 * says `expired` too. */
	function expired(h: OwnedHost): boolean {
		return (
			h.state === 'registering' &&
			!h.registered_at &&
			!!h.join_token_expires_at &&
			Date.parse(h.join_token_expires_at) < Date.now()
		);
	}

	function tone(s: HostState): 'on' | 'busy' | 'idle' {
		if (s === 'ready') return 'on';
		if (s === 'registering' || s === 'draining') return 'busy';
		return 'idle';
	}

	/** A host under 16 GB, where machines run slow (I-2062). A 16 GB box
	 * reports about 15.5 GiB, so the line starts below 14 GiB. */
	function lowMemory(h: OwnedHost): boolean {
		return h.mem_bytes > 0 && h.mem_bytes < 14 * 2 ** 30;
	}

	/** Its memory and cores, once it has told us; nothing before. */
	function sizeTotal(h: OwnedHost): string {
		const cores = h.cores || h.vcpus;
		return cores
			? `${gb(h.mem_bytes)} · ${cores} ${cores === 1 ? 'core' : 'cores'}`
			: gb(h.mem_bytes);
	}

	/** What is left for machines, the figure placement uses, so the host
	 * with room is plain before a create is refused (ENG-217). */
	function sizeFree(h: OwnedHost): string | undefined {
		return h.free_mem_bytes === undefined ? undefined : `${freeGB(h.free_mem_bytes)} free`;
	}

	/** The phone's one line for both. */
	function size(h: OwnedHost): string {
		return [sizeTotal(h), sizeFree(h)].filter(Boolean).join(' · ');
	}

	/** Free memory as the api's refusal says it: one decimal, no ".0". */
	function freeGB(b: number): string {
		return `${(Math.max(b, 0) / 2 ** 30).toFixed(1).replace(/\.0$/, '')} GB`;
	}

	function hasPool(h: OwnedHost): boolean {
		return !!h.disk_bytes && h.disk_bytes > 0;
	}

	/** What is left of the host's guest disk pool (I-1992). */
	function diskFree(h: OwnedHost): string | undefined {
		return h.disk_free_bytes === undefined ? undefined : `${freeGB(h.disk_free_bytes)} free`;
	}

	/** The pool on the phone's one line, matching `repose host ls` DISK. */
	function diskPool(h: OwnedHost): string {
		return [freeGB(h.disk_bytes ?? 0), diskFree(h)].filter(Boolean).join(' · ');
	}

	/**
	 * What its machines are doing besides running. The ones that stopped
	 * answering are named apart, so the host does not read healthy while
	 * they hang (pass2-dash N5, I-1658). Resting ones are named by tier
	 * (I-1818): paused ones hold their memory, frozen ones have it saved
	 * and given back (review-dash P2 #4). On a Mac, what macOS gives up for
	 * its machines together, in the CLI's word (I-1712).
	 */
	function machineDetail(h: OwnedHost): string[] {
		const mine = (projectsStore.list ?? []).filter((p) => p.host_id === h.id);
		const paused = mine.filter((p) => restTier(p) === 'paused').length;
		const frozen = mine.filter((p) => restTier(p) === 'frozen').length;
		const silent = mine.filter((p) => !!notAnsweringSince(p)).length;
		const mac = mine.filter((p) => p.state === 'running' && !!p.vm);
		return [
			paused ? `${paused} paused` : '',
			frozen ? `${frozen} frozen` : '',
			silent ? `${silent} not answering` : '',
			mac.length ? heldText(mac.reduce((n, p) => n + (p.mem_used_bytes ?? 0), 0)) : ''
		].filter(Boolean);
	}

	/** The phone's one line for its machines. */
	function machines(h: OwnedHost): string {
		const word = h.projects === 1 ? 'machine' : 'machines';
		return [`${h.projects} ${word}`, `${h.running_projects} running`, ...machineDetail(h)].join(
			', '
		);
	}

	/** "nuru", "nuru and velox", "a, b and c", "a, b, c and 2 more". */
	function nameList(names: string[]): string {
		if (names.length <= 1) return names.join('');
		if (names.length <= 3) return `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`;
		return `${names.slice(0, 3).join(', ')} and ${names.length - 3} more`;
	}

	/**
	 * What the confirmation says (I-2773). Removing a host destroys the
	 * machines on it, whether or not it answers: their disks are on that
	 * host and repose has no copy, so the question names them. The names
	 * come from the projects list; when that list and the host's count
	 * disagree, the count is the one said.
	 */
	function removeWarning(h: OwnedHost): string {
		const kept = h.snapshots ?? 0;
		const snaps = kept === 1 ? 'the 1 snapshot' : `the ${kept} snapshots`;
		if (!h.projects) {
			if (!h.registered_at) return `You lose nothing: ${h.name} never joined.`;
			return kept
				? `You have no machines on ${h.name}. You delete ${snaps} kept on it, and repose keeps no copy.`
				: `You have no machines on ${h.name}. To run projects on it again, you add it again.`;
		}
		const on = (projectsStore.list ?? []).filter((p) => p.host_id === h.id).map((p) => p.name);
		const one = h.projects === 1;
		const who =
			on.length === h.projects
				? nameList(on)
				: one
					? 'the machine on it'
					: `the ${h.projects} machines on it`;
		const disks = one ? 'its disk' : 'their disks';
		return kept
			? `You destroy ${who}, ${disks} and ${snaps} kept on ${h.name}. Repose keeps no copy.`
			: `You destroy ${who} and ${disks}. Repose keeps no copy.`;
	}

	/** What the second dialog says: where the host stands, then the one
	 * line that takes repose off it. */
	function removedLine(r: { name: string; arch: string; machines: number }): string {
		const gone =
			r.machines === 1
				? ' and its machine is destroyed'
				: r.machines
					? ` and its ${r.machines} machines are destroyed`
					: '';
		const run =
			r.arch === 'aarch64'
				? 'Run this on the Mac to stop repose and free its disk.'
				: 'Run this there as root to stop repose and free its disk.';
		return `${r.name} is off your account${gone}. ${run}`;
	}

	/** When a host that is not online last answered. An online one is
	 * answering now, which its state says. */
	function heardNote(h: OwnedHost): string | undefined {
		if (!h.last_heartbeat_at || hostWord(h) === 'online') return undefined;
		return `heard ${relativeTime(h.last_heartbeat_at)}`;
	}

	/** A row's actions, in the order the menu lists them. */
	function rowActions(h: OwnedHost): ActionMenuItem[] {
		const items: ActionMenuItem[] = [];
		if (hasHold(h)) {
			items.push({
				label: resuming === h.id ? 'Resuming…' : 'Resume updates',
				id: `host-resume-${h.id}`,
				disabled: resuming === h.id,
				onclick: () => void onResumeUpdates(h)
			});
		} else if (canHold(h)) {
			items.push({
				label: 'Hold updates…',
				id: `host-hold-${h.id}`,
				onclick: () => openHold(h.id)
			});
		}
		const to = freezeTo(h);
		if (to) {
			items.push({
				label: to === 'on' ? 'Turn on freezing…' : 'Turn off freezing…',
				id: `host-freeze-${h.id}`,
				onclick: () => openFreeze(h.id, to)
			});
		}
		const vTo = voiceTo(h);
		if (vTo) {
			items.push({
				label: vTo === 'on' ? 'Turn on voice dictation' : 'Turn off voice dictation',
				id: `host-voice-${h.id}`,
				disabled: voicing === h.id,
				onclick: () => void onVoice(h, vTo)
			});
		}
		if (h.can_restart && h.state === 'ready' && !h.restarting_since) {
			items.push({
				label: 'Restart…',
				id: `host-restart-${h.id}`,
				onclick: () => openRestart(h.id)
			});
		}
		if (h.state === 'registering') {
			items.push({
				label: reissuing === h.id ? 'Creating command…' : 'New join command',
				testid: `host-reissue-${h.id}`,
				disabled: reissuing === h.id,
				onclick: () => void onReissue(h)
			});
		}
		items.push({
			label: 'Remove…',
			id: `host-remove-${h.id}`,
			testid: `host-remove-item-${h.id}`,
			danger: true,
			separatorBefore: items.length > 0,
			onclick: () => openRemove(h.id)
		});
		return items;
	}

	/**
	 * The one step a user runs on the Linux machine they are adding, from the
	 * answer to the mint: the host installer's line with the join bundle
	 * (I-1490). The argument goes through a file so sudo's log keeps no
	 * copy (ENG-206, I-1592); the same line `repose host add` prints.
	 *
	 * `install.command`, a line the operator recorded, comes second: the
	 * one the runbook records is the Mac's (`repose host add --join`),
	 * which a Linux machine cannot run (I-2659).
	 */
	let step = $derived(
		made?.install?.argument
			? `printf '%s\\n' ${made.install.argument} > repose-join && curl -fsSL https://repose.run/install-host.sh | sudo bash -s -- --join-file repose-join`
			: (made?.install?.command ?? '')
	);

	/** The Mac's one line (I-2659). The CLI runs by its path, because the
	 * terminal it was just installed from does not have it on PATH yet. */
	let nameCheck = $derived(checkSlugName(name, { optional: true }));
	let nameSavedAs = $derived(savedAsPreview(name, nameCheck));
	/** A Mac's name is never sent from here, so it is checked as you type. */
	let nameProblem = $derived(nameError ?? (kind === 'mac' ? nameCheck.error : undefined));
	let macStep = $derived(
		'curl -fsSL https://repose.run/install.sh | sh && ~/.local/bin/repose host add' +
			(!nameCheck.error && nameCheck.value ? ` ${nameCheck.value}` : '')
	);
</script>

<svelte:window onfocus={reread} />
<svelte:document
	onvisibilitychange={() => {
		if (document.visibilityState === 'visible') reread();
	}}
/>

<section id="hosts-list" class="hosts-list" aria-label="Your own hosts">
	<LoadState
		status={hosts !== undefined ? 'ready' : loadError ? 'failed' : 'loading'}
		error={loadError}
		onretry={load}
		shape="rows"
	>
		{#if hosts && live.length === 0}
			<!-- A first-run page (system.md "Empty states"): the row, then its one command. -->
			<div class="hk-col-form" data-testid="hosts-empty">
				<div class="hk-empty-row">
					<h2 class="hk-empty-title">You have no hosts of your own.</h2>
					<a class="hk-link hk-link--solo" href={resolve('/docs/[slug]', { slug: 'own-hardware' })}
						>Own hardware docs</a
					>
				</div>
				<p class="empty-copy">Run projects on a Linux x86 machine or Mac mini you own.</p>
				<CodeCopy command="repose host add" what="the add host command" prompt />
			</div>
		{:else if hosts}
			<div class="hk-table-wrap own-hosts-wrap" use:tabStopWhenScrolls={'Your own hosts'}>
				<table
					class="hk-table hk-list own-hosts-table"
					data-testid="own-hosts"
					aria-label="Your own hosts"
				>
					<thead>
						<tr>
							<th scope="col">Name</th>
							<th scope="col" class="hk-cell-fit hk-desk">State</th>
							<th scope="col" class="hk-cell-fit hk-desk">Size</th>
							{#if hasDisk}
								<th scope="col" class="hk-cell-fit hk-desk">Disk</th>
							{/if}
							<th scope="col" class="hk-cell-fit hk-desk">Machines</th>
							<th scope="col" class="hk-cell-act"><span class="hk-sr">Actions</span></th>
						</tr>
					</thead>
					<tbody>
						{#each live as h (h.id)}
							{@const actions = rowActions(h)}
							{@const detail = h.projects ? machineDetail(h) : []}
							{@const heardLine = heardNote(h)}
							<tr>
								<td class="hk-cell-name host-name-cell">
									<span class="host-name">{h.name}</span>
									{#if hostMeta(h)}<span
											class="hk-row-sub hk-row-sub--always arch"
											data-testid="host-meta">{hostMeta(h)}</span
										>{/if}
									<span class="hk-row-sub"
										><span class="dot" data-tone={expired(h) ? 'idle' : tone(h.state)}
										></span>{hostWord(h)}{#if heardLine}<span class="nw">&nbsp;· {heardLine}</span
											>{/if}</span
									>
									{#if h.mem_bytes}<span class="hk-row-sub">{size(h)}</span>{/if}
									{#if hasPool(h)}<span class="hk-row-sub" data-testid="host-disk-sub"
											>{#if h.snapshot_at_risk}<span
													class="hk-dot hk-dot--warn disk-dot"
													aria-hidden="true"
												></span>{/if}Disk {diskPool(h)}</span
										>{/if}
									{#if h.projects}<span class="hk-row-sub">{machines(h)}</span>{/if}
									{#if lowMemory(h)}<span
											class="hk-row-sub hk-row-sub--always low-mem"
											data-testid="host-low-memory">Under 16 GB: your machines will be slow.</span
										>{/if}
								</td>
								<td class="hk-cell-fit hk-desk" data-testid="host-state"
									><span class="dot" data-tone={expired(h) ? 'idle' : tone(h.state)}
									></span>{hostWord(h)}{#if heardLine}<span
											class="hk-row-sub hk-row-sub--always state-sub">{heardLine}</span
										>{/if}</td
								>
								<td class="hk-cell-fit hk-desk" data-testid="host-size"
									>{#if h.mem_bytes}{sizeTotal(h)}{#if sizeFree(h)}<span
												class="hk-row-sub hk-row-sub--always">{sizeFree(h)}</span
											>{/if}{:else}<span class="nil">-</span>{/if}</td
								>
								{#if hasDisk}
									<td class="hk-cell-fit hk-desk" data-testid="host-disk"
										>{#if hasPool(h)}<span class="disk-fig"
												>{#if h.snapshot_at_risk}<span
														class="hk-dot hk-dot--warn disk-flag"
														aria-hidden="true"
													></span>{/if}{freeGB(h.disk_bytes ?? 0)}</span
											>{#if diskFree(h)}<span class="hk-row-sub hk-row-sub--always"
													>{diskFree(h)}</span
												>{/if}{:else}<span class="nil">-</span>{/if}</td
									>
								{/if}
								<td class="hk-cell-fit hk-desk" data-testid="host-machines"
									>{#if h.projects}{h.running_projects} of {h.projects} running{#if detail.length}<span
												class="hk-row-sub hk-row-sub--always mach-detail"
												>{#each detail as d, i (d)}<span class="nw">{d}</span>{i < detail.length - 1
														? ', '
														: ''}{/each}</span
											>{/if}{:else}<span class="nil">None</span>{/if}</td
								>
								<td class="hk-cell-act host-act">
									{#if actions.length > 1}
										<ActionMenu
											triggerId={`host-actions-${h.id}`}
											label={`More actions for ${h.name}`}
											items={actions}
										/>
									{:else}
										<button
											type="button"
											id={`host-actions-${h.id}`}
											class="hk-btn-ghost hk-btn-sm"
											aria-haspopup="dialog"
											aria-label={`Remove ${h.name}…`}
											onclick={() => openRemove(h.id)}>Remove…</button
										>
									{/if}
								</td>
							</tr>
							{#if h.snapshot_at_risk}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted disk-risk" data-testid="host-disk-risk">
											<span class="hk-dot hk-dot--warn disk-dot" aria-hidden="true"></span>Disk pool
											is nearly full; a destroy on {h.name} may skip its final snapshot.
										</p>
									</td>
								</tr>
							{/if}
							{#if h.memory_short}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted disk-risk" data-testid="host-memory-short">
											<span class="hk-dot hk-dot--warn disk-dot" aria-hidden="true"
											></span>{memoryShortText(h)}
										</p>
									</td>
								</tr>
							{/if}
							{#if expired(h)}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" data-testid="host-expired">
											{h.name} never finished installing. Remove it and add it again.
										</p>
									</td>
								</tr>
							{/if}
							{#if cameOnline[h.id]}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" role="status" data-testid="host-online">
											{newProjectsLine(h.name)}
										</p>
									</td>
								</tr>
							{/if}
							{#if restarted[h.id]}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" role="status" data-testid="host-restarted">
											{restarted[h.id]}
										</p>
									</td>
								</tr>
							{/if}
							{#if freezeNote(h)}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" data-testid="host-freeze-note">{freezeNote(h)}</p>
									</td>
								</tr>
							{/if}
							{#if voiceNote(h)}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" data-testid="host-voice-note">{voiceNote(h)}</p>
									</td>
								</tr>
							{/if}
							{#if hasHold(h)}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" data-testid="host-update-hold">
											Updates held until {dateTime(h.update_hold_until!)}, except security releases.
										</p>
									</td>
								</tr>
							{/if}
							{#if holdNotice[h.id]}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" role="status" data-testid="host-hold-notice">
											{holdNotice[h.id]}
										</p>
									</td>
								</tr>
							{/if}
							{#if refusedUpdateLine(h)}
								<tr class="note-row">
									<td colspan={colCount}>
										<p class="restarted" data-testid="host-update-refused">
											{refusedUpdateLine(h)}
										</p>
									</td>
								</tr>
							{/if}
						{/each}
					</tbody>
				</table>
			</div>
		{/if}
		{#if hosts && (live.length > 0 || storage?.configured)}
			<div class="storage-row" data-testid="host-storage-row">
				<div class="storage-copy">
					<h3 class="storage-title">Off-host snapshot storage</h3>
					{#if storage?.configured}
						<p class="storage-meta" data-testid="host-storage-summary">
							{storageSummary(storage)}
						</p>
					{:else}
						<p class="storage-meta" data-testid="host-storage-summary">
							Snapshots stay on each host's disk.
						</p>
					{/if}
					{#if storageTestResult}
						<div
							class="hk-banner storage-banner {storageTestResult.ok
								? 'hk-banner--ok'
								: 'hk-banner--err'}"
							role={storageTestResult.ok ? 'status' : 'alert'}
							data-testid="host-storage-test-result"
						>
							<p>{storageTestResult.text}</p>
						</div>
					{/if}
				</div>
				<div class="storage-actions">
					{#if storage?.configured}
						<button
							type="button"
							id="host-storage-test"
							class="hk-btn-ghost hk-btn-sm"
							disabled={storageTesting}
							onclick={onTestStorage}
						>
							{storageTesting ? 'Testing…' : 'Test'}
						</button>
						<button
							type="button"
							id="host-storage-open"
							class="hk-btn-ghost hk-btn-sm"
							aria-haspopup="dialog"
							onclick={openStorage}
						>
							Edit…
						</button>
						<button
							type="button"
							id="host-storage-remove"
							class="hk-btn-ghost hk-btn-sm"
							aria-haspopup="dialog"
							onclick={openStorageRemove}
						>
							Remove…
						</button>
					{:else}
						<button
							type="button"
							id="host-storage-open"
							class="hk-btn-ghost hk-btn-sm"
							aria-haspopup="dialog"
							onclick={openStorage}
						>
							Configure…
						</button>
					{/if}
				</div>
			</div>
		{/if}
	</LoadState>
</section>

{#snippet doneFooter()}
	<button type="button" id="host-done" class="hk-btn" onclick={close}>Done</button>
{/snippet}

<Dialog
	bind:open
	title={made ? made.name : 'Add a host'}
	size="md"
	onsubmit={made || kind === 'mac' ? undefined : add}
	submitLabel={made || kind === 'mac' ? undefined : 'Add'}
	busy={saving}
	busyLabel="Adding…"
	footer={made || kind === 'mac' ? doneFooter : undefined}
	testid="host-dialog"
	onclose={close}
>
	{#if !made}
		<div class="hdlg-kind">
			<Segmented
				options={KINDS}
				bind:value={kind}
				name="host-kind"
				label="The machine you are adding"
				onchange={pickKind}
			/>
		</div>
		<div class="h-field">
			<label for="hdlg-name" class="hk-field-label">Name (optional)</label>
			<input
				id="hdlg-name"
				class="hk-input"
				bind:this={nameField}
				bind:value={name}
				oninput={() => {
					nameError = undefined;
					addError = undefined;
				}}
				autocomplete="off"
				spellcheck="false"
				placeholder="home-server"
				data-autofocus
				aria-invalid={nameProblem ? 'true' : undefined}
				aria-describedby={nameProblem
					? 'hdlg-name-error'
					: nameSavedAs
						? 'hdlg-name-saved'
						: undefined}
			/>
			{#if nameProblem}
				<p id="hdlg-name-error" class="hk-field-error">{nameProblem}</p>
			{:else if nameSavedAs}
				<p id="hdlg-name-saved" class="hk-field-help">
					Saved as <span class="hk-mono">{nameSavedAs}</span>
				</p>
			{/if}
		</div>
		{#if addError}
			<p class="hdlg-refusal hk-field-error" role="alert" data-testid="host-add-error">
				{addError}
			</p>
		{/if}
		{#if kind === 'mac'}
			<p class="hdlg-once hdlg-mac">Run this on the Mac, then log in.</p>
			<div data-testid="host-install-mac">
				<CodeCopy command={macStep} what="the Mac install step" oneLine />
			</div>
			{#if macJoined}
				<p class="hdlg-online hdlg-mac" role="status" data-testid="host-dialog-online">
					Connected. {newProjectsLine(macJoined.name)}
				</p>
			{/if}
		{/if}
	{:else}
		{#if cameOnline[made.id]}
			<p class="hdlg-online" role="status" data-testid="host-dialog-online">
				{newProjectsLine(made.name)}
			</p>
		{/if}
		{#if step}
			<p class="hdlg-once">Run this on the Linux machine. You see it once, and it works once.</p>
			<div data-testid="host-install">
				<CodeCopy command={step} what="the install step" oneLine />
			</div>
			<p class="hdlg-facts">
				<a class="hk-link" href={resolve('/docs/[slug]', { slug: 'own-hardware' })}
					>What this does</a
				>
			</p>
		{:else if made.join_token}
			<p class="hdlg-once">This is its join token. You see it once, and it works once.</p>
			<div data-testid="host-token">
				<CodeCopy command={made.join_token} what="the join token" />
			</div>
			<p class="hdlg-facts">
				<a class="hk-link" href={resolve('/docs/[slug]', { slug: 'own-hardware' })}
					>What to do with it</a
				>
			</p>
		{:else}
			<p class="hdlg-once">
				{made.name} was added, but this repose sent nothing to install it with.
			</p>
			<p class="hdlg-facts">
				<a class="hk-link" href={resolve('/docs/[slug]', { slug: 'own-hardware' })}
					>Adding your own hardware</a
				>
			</p>
		{/if}
	{/if}
</Dialog>

{#if holdingHost}
	<Dialog
		open={!!holdingHost}
		title={`Hold updates on ${holdingHost.name}`}
		description="Keep new hostd releases off this host for 1 to 168 hours. Security releases still install."
		size="sm"
		onsubmit={() => holdingHost && onHold(holdingHost)}
		submitLabel="Hold updates"
		busy={holding}
		busyLabel="Holding…"
		testid="host-hold-dialog"
		onclose={() => holdingHost && closeHold(holdingHost.id)}
	>
		<div class="h-hold">
			<div class="hk-seg--buttons hk-seg--sm" role="group" aria-label="Preset hold length">
				{#each HOLD_PRESETS as [hrs, label] (hrs)}
					<button
						type="button"
						aria-pressed={String(holdHours ?? '').trim() === String(hrs)}
						onclick={() => {
							holdHours = String(hrs);
							holdError = undefined;
						}}>{label}</button
					>
				{/each}
			</div>
			<div class="h-field">
				<label for="hdlg-hold-hours" class="hk-field-label">Hours</label>
				<input
					id="hdlg-hold-hours"
					class="hk-input"
					type="number"
					inputmode="numeric"
					min="1"
					max="168"
					step="1"
					bind:value={holdHours}
					data-autofocus
					aria-invalid={holdError ? 'true' : undefined}
					aria-describedby={holdError ? 'hdlg-hold-error' : 'hdlg-hold-note'}
				/>
				{#if holdError}
					<p id="hdlg-hold-error" class="hk-field-error" role="alert" data-testid="host-hold-error">
						{holdError}
					</p>
				{:else if holdingHost.state === 'unreachable'}
					<p id="hdlg-hold-note" class="hk-field-note" data-testid="host-hold-offline-note">
						{holdingHost.name} is offline; the hold takes effect when it reconnects.
					</p>
				{:else}
					<p id="hdlg-hold-note" class="hk-field-note">1 to 168 hours.</p>
				{/if}
			</div>
		</div>
	</Dialog>
{/if}

{#if freezeHost && freezeFor}
	<ConfirmDialog
		open={!!freezeHost}
		title={freezeFor.to === 'on'
			? `Freeze idle machines on ${freezeHost.name}?`
			: `Stop freezing machines on ${freezeHost.name}?`}
		description={freezeWarning(freezeHost, freezeFor.to)}
		confirmLabel={freezeFor.to === 'on' ? 'Turn on' : 'Turn off'}
		tone="primary"
		busy={freezing}
		busyLabel="Saving…"
		testid="confirm-freeze-host"
		onconfirm={() => freezeHost && freezeFor && onFreeze(freezeHost, freezeFor.to)}
		onclose={() => {
			const id = freezeFor?.id;
			freezeFor = undefined;
			if (id) void focusAfterRender(`host-actions-${id}`);
		}}
	>
		{#if freezeError}
			<p class="hk-field-error" role="alert" data-testid="host-freeze-error">{freezeError}</p>
		{/if}
	</ConfirmDialog>
{/if}

{#if restartingHost}
	<ConfirmDialog
		open={!!restartingHost}
		title={`Restart ${restartingHost.name}?`}
		description={restartRefusal ? undefined : restartWarning(restartingHost)}
		confirmLabel={restartRefusal ? 'Restart anyway' : 'Restart'}
		cancelLabel="Cancel"
		tone={restartRefusal ? 'danger' : 'primary'}
		busy={restarting}
		busyLabel="Restarting…"
		testid="confirm-restart-host"
		onconfirm={() => restartingHost && onRestart(restartingHost, !!restartRefusal)}
		onclose={() => restartingHost && keepRunning(restartingHost.id)}
	>
		{#if restartRefusal}
			<p class="hk-field-error" role="alert" data-testid="host-restart-refused">{restartRefusal}</p>
		{/if}
	</ConfirmDialog>
{/if}

{#if confirmingHost}
	<ConfirmDialog
		open={!!confirmingHost}
		title={`Remove ${confirmingHost.name}?`}
		description={removeWarning(confirmingHost)}
		confirmLabel="Remove"
		cancelLabel="Keep it"
		tone="danger"
		busy={removing === confirmingHost.id}
		busyLabel="Removing…"
		testid="confirm-remove-host"
		onconfirm={() => confirmingHost && onRemove(confirmingHost)}
		onclose={() => confirmingHost && keep(confirmingHost.id)}
		children={removeError ? removeErrorLine : undefined}
	/>
{/if}

<!-- Passed only while there is an error, so the question has no empty
     body under its sentence. -->
{#snippet removeErrorLine()}
	<p class="hk-field-error dlg-error" role="alert" data-testid="host-remove-error">
		{removeError}
	</p>
{/snippet}

{#snippet removedFooter()}
	<button type="button" class="hk-btn" onclick={closeRemoved}>Done</button>
{/snippet}

{#if removed}
	<Dialog
		open={true}
		title={`${removed.name} removed`}
		size="md"
		phone="card"
		footer={removedFooter}
		autofocus={false}
		testid="host-removed-dialog"
		onclose={closeRemoved}
	>
		<p class="hdlg-once">{removedLine(removed)}</p>
		{#if removed.arch === 'aarch64'}
			<div id="host-removed-step" data-testid="host-uninstall-mac">
				<CodeCopy command="repose host rm --local" what="the Mac uninstall command" oneLine />
			</div>
		{:else}
			<div id="host-removed-step" data-testid="host-uninstall-x86">
				<CodeCopy command={X86_UNINSTALL} what="the Linux uninstall command" oneLine />
			</div>
		{/if}
	</Dialog>
{/if}

<Dialog
	bind:open={storageOpen}
	title={storage?.configured ? 'Edit snapshot storage' : 'Configure snapshot storage'}
	description="Store snapshots from your own hosts in an S3-compatible bucket so they survive a dead host."
	size="lg"
	onsubmit={onSaveStorage}
	submitLabel="Save"
	busy={storageSaving}
	busyLabel="Saving…"
	testid="host-storage-dialog"
	onclose={closeStorage}
>
	<div class="hk-fields">
		<div class="storage-pair">
			<div class="h-field">
				<label for="hs-bucket" class="hk-field-label">Bucket</label>
				<input
					id="hs-bucket"
					class="hk-input"
					bind:value={storageBucket}
					autocomplete="off"
					spellcheck="false"
					placeholder="my-repose-snapshots"
					data-autofocus
				/>
			</div>
			<div class="h-field">
				<label for="hs-region" class="hk-field-label">Region</label>
				<input
					id="hs-region"
					class="hk-input"
					bind:value={storageRegion}
					autocomplete="off"
					spellcheck="false"
					placeholder="us-east-1"
				/>
			</div>
		</div>
		<div class="storage-pair">
			<div class="h-field">
				<label for="hs-endpoint" class="hk-field-label">Endpoint (optional, for R2, B2 or MinIO)</label>
				<input
					id="hs-endpoint"
					class="hk-input"
					bind:value={storageEndpoint}
					autocomplete="off"
					spellcheck="false"
					placeholder="https://account.r2.cloudflarestorage.com"
				/>
			</div>
			<div class="h-field">
				<label for="hs-prefix" class="hk-field-label">Prefix (optional)</label>
				<input
					id="hs-prefix"
					class="hk-input"
					bind:value={storagePrefix}
					autocomplete="off"
					spellcheck="false"
					placeholder="repose/"
				/>
			</div>
		</div>
		<div class="storage-pair">
			<div class="h-field">
				<label for="hs-access-key" class="hk-field-label">
					{storage?.configured ? 'Access key ID (optional)' : 'Access key ID'}
				</label>
				<input
					id="hs-access-key"
					class="hk-input"
					bind:value={storageAccessKey}
					autocomplete="off"
					spellcheck="false"
					placeholder={storage?.access_key_hint ?? 'AKIA...'}
				/>
			</div>
			<div class="h-field">
				<label for="hs-secret-key" class="hk-field-label">
					{storage?.configured
						? 'Secret access key (blank keeps existing)'
						: 'Secret access key'}
				</label>
				<input
					id="hs-secret-key"
					type="password"
					class="hk-input"
					bind:value={storageSecretKey}
					autocomplete="new-password"
					spellcheck="false"
				/>
			</div>
		</div>
		<label class="hk-check">
			<input id="hs-disable-sse" type="checkbox" bind:checked={storageDisableSSE} />
			<span>Skip server-side encryption header (for R2/MinIO)</span>
		</label>
		{#if storageError}
			<p class="hk-field-error dlg-error" role="alert" data-testid="host-storage-error">
				{storageError}
			</p>
		{/if}
	</div>
</Dialog>

{#if storageConfirmRemove}
	<ConfirmDialog
		open={storageConfirmRemove}
		title="Remove off-host snapshot storage?"
		description="Your existing snapshots stay in your bucket. New snapshots on your hosts stay on their disks."
		confirmLabel="Remove"
		cancelLabel="Cancel"
		tone="danger"
		busy={storageRemoving}
		busyLabel="Removing…"
		testid="confirm-remove-host-storage"
		onconfirm={onRemoveStorage}
		onclose={closeStorageRemove}
		children={storageRemoveError ? storageRemoveErrorLine : undefined}
	/>
{/if}

{#snippet storageRemoveErrorLine()}
	<p class="hk-field-error dlg-error" role="alert" data-testid="host-storage-remove-error">
		{storageRemoveError}
	</p>
{/snippet}

<style>
	/* The first-run page: one sentence on what a host can be, then the command. */
	.empty-copy {
		margin: var(--hk-s4) 0 var(--hk-s3);
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	/* A line about the host above it: no rule between the two. */
	.note-row td {
		padding-top: 0;
		border-top: 0;
	}
	.restarted {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.dot {
		display: inline-block;
		width: 0.4375rem;
		height: 0.4375rem;
		margin-right: 0.4375rem;
		border-radius: 50%;
		background: transparent;
		box-shadow: inset 0 0 0 1.5px var(--hk-control-edge);
		vertical-align: 0.0625rem;
	}
	.dot[data-tone='on'] {
		background: var(--hk-text);
		box-shadow: none;
	}
	.dot[data-tone='busy'] {
		background: var(--hk-warn-dot);
		box-shadow: none;
	}
	.nw {
		white-space: nowrap;
	}
	.arch {
		font-family: var(--hk-font-mono);
	}
	/* The inset holds the row's action, which hangs past the text edge
	   so its mark ends on the rule, and its focus ring. */
	.own-hosts-wrap {
		padding-inline: 0.625rem;
		margin-inline: -0.625rem;
	}
	/* The table fits its frame at every width, so nothing scrolls
	   sideways (I-2773). The four fact columns need 36rem at their widest,
	   and the name takes what they leave; in a frame under 47.5rem that
	   would be less than 11rem, so there the list is the phone's: the name
	   over its lines. */
	.hosts-list {
		container-type: inline-size;
	}
	/* Cells hold two lines, so each starts at the row's top and first
	   lines share a baseline. The 30px action centres on that first line. */
	.own-hosts-table td {
		vertical-align: top;
	}
	/* When a host that is not online was last heard: under its word,
	   past the dot. */
	.state-sub {
		padding-left: 0.875rem;
	}
	/* The machines' detail is as wide as its words up to 11rem, then wraps
	   between facts, so one busy host cannot widen the table. */
	.mach-detail {
		width: max-content;
		max-width: 11rem;
		white-space: normal;
	}
	.nil {
		color: var(--hk-text-3);
	}
	/* The amber mark hangs in the gutter, so the figures under Disk keep
	   one left edge. */
	.disk-fig {
		position: relative;
	}
	.disk-flag {
		position: absolute;
		left: -0.75rem;
		top: 0.375rem;
	}
	.host-act :global(.am-trigger) {
		margin-right: -0.5rem;
	}
	@media (forced-colors: active) {
		.host-act :global(.am-trigger) {
			margin-right: 0;
		}
	}
	@container (max-width: 47.49rem) {
		.own-hosts-table thead {
			position: absolute;
			width: 1px;
			height: 1px;
			overflow: hidden;
			clip: rect(0, 0, 0, 0);
			white-space: nowrap;
		}
		.own-hosts-table :is(th, td).hk-desk {
			display: none;
		}
		.own-hosts-table .hk-row-sub {
			display: block;
		}
		.own-hosts-table tbody tr:first-child td {
			border-top: 1px solid var(--hk-hairline);
		}
	}
	.disk-dot {
		display: inline-block;
		margin-right: 0.375rem;
		vertical-align: 0.0625rem;
	}
	/* The mark sits on the note's first line when the note wraps. */
	.disk-risk {
		display: flex;
		align-items: flex-start;
		gap: 0.375rem;
	}
	.disk-risk .disk-dot {
		flex: none;
		margin: 0.40625rem 0 0;
	}
	.dlg-error {
		margin: 0;
		text-wrap: pretty;
	}
	.h-field {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: 0.375rem;
	}
	.h-field .hk-field-help {
		margin: 0;
	}
	.h-hold {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--hk-s4);
	}
	.hdlg-once {
		margin: 0 0 0.75rem;
		font-size: 0.875rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.hdlg-online {
		margin: 0 0 1rem;
		padding: 0.5rem 0.75rem;
		border: 1px solid var(--hk-hairline);
		border-radius: 6px;
		font-size: 0.875rem;
		color: var(--hk-text);
	}
	.hdlg-kind {
		margin-bottom: 1rem;
	}
	.hdlg-mac {
		margin-top: 1rem;
	}
	.hdlg-refusal {
		margin: 0.75rem 0 0;
		line-height: 1.25rem;
		text-wrap: pretty;
	}
	.hdlg-facts {
		margin: 0.75rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.low-mem {
		color: var(--hk-warn);
	}
	.storage-row {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-start;
		justify-content: space-between;
		gap: var(--hk-s3) var(--hk-s4);
		margin-top: var(--hk-s5);
		padding-top: var(--hk-s4);
		border-top: 1px solid var(--hk-hairline);
	}
	.storage-copy {
		min-width: 0;
		flex: 1 1 18rem;
	}
	.storage-title {
		margin: 0;
		font-family: var(--hk-font-sans);
		font-size: 0.875rem;
		font-weight: 500;
		line-height: 1.25rem;
		color: var(--hk-text);
	}
	.storage-meta {
		margin: 0.25rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-2);
		overflow-wrap: anywhere;
	}
	.storage-actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
	}
	.storage-pair {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--hk-s3);
	}
	@media (max-width: 639.98px) {
		.storage-actions {
			margin-inline-start: -0.5rem;
		}
		.storage-pair {
			grid-template-columns: minmax(0, 1fr);
		}
	}
	.storage-banner {
		margin-top: var(--hk-s3);
	}
</style>
