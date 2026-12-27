<!--
  The Hosts page (DECISIONS I-1366): the machines of your own that run
  your projects. Add, list, remove, which is the whole of it and the same
  three `repose host` has (the dashboard parity rule).

  Add asks which machine it is (I-2659). A Linux machine gets a single-use
  join token and the installer line that carries it, shown once, as the
  API tokens tab shows a token once. A Mac gets one line that installs the
  CLI and runs `repose host add` there: you log in on the Mac, so the line
  holds no key, and the CLI makes the host, so this dialog makes none.
  Remove is the two-step the other tabs use, and a host still holding
  machines is refused by the api with their names.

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
		setHostUpdateHold,
		clearHostUpdateHold
	} from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { ApiError, errorText } from '$lib/api/errors';
	import { dateTime, gb, heldText, relativeTime } from '$lib/format';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import ActionMenu from '$lib/components/ActionMenu.svelte';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import Segmented from '$lib/hk/Segmented.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { focusAfterRender } from '$lib/focus';
	import { tabStopWhenScrolls } from '$lib/scroller';
	import type { OwnedHost, HostState } from '$lib/api/types';
	import { projectsStore } from '$lib/projects.svelte';
	import { notAnsweringSince } from '$lib/answering';
	import { restTier } from '$lib/frozen';
	import { freezeNote, freezeTo, freezeWarning } from '$lib/hostFreeze';
	import { pollUntilDone } from '$lib/poll';

	const NAME_RE = /^[a-z0-9][a-z0-9-]{0,31}$/;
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

	/**
	 * The hosts still yours. The api keeps a removed host's row for the
	 * history, and this list leaves it out, because a host the user
	 * removed is not hardware they have and `repose host ls` leaves it
	 * out too (19c): two surfaces, one answer.
	 */
	let live = $derived((hosts ?? []).filter((h) => h.state !== 'retired' && h.state !== 'lost'));
	let hasDisk = $derived(live.some((h) => (h.disk_bytes ?? 0) > 0));
	let colCount = $derived(hasDisk ? 7 : 6);
	let confirmingHost = $derived(live.find((h) => h.id === confirming));
	let restartingHost = $derived(live.find((h) => h.id === restartFor));
	/** The host whose freeze question is open, and the answer it would give (I-2722). */
	let freezeFor = $state<{ id: string; to: 'on' | 'off' } | undefined>(undefined);
	let freezing = $state(false);
	let freezeError = $state<string | undefined>(undefined);
	let freezeHost = $derived(live.find((h) => h.id === freezeFor?.id));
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

	async function load() {
		try {
			const all = await listHosts();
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
			else toastApiError(err, 'Could not load your hosts.');
		}
	}

	onMount(() => {
		void load();
	});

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
		const n = name.trim();
		if (n && !NAME_RE.test(n)) {
			nameError = NAME_RULE;
			return;
		}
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
		void focusAfterRender(`host-hold-${id}`);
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
			void focusAfterRender(`host-freeze-${h.id}`);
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
			void focusAfterRender(`host-resume-${h.id}`);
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
			void focusAfterRender(`host-hold-${h.id}`);
		} catch (err) {
			toastApiError(err, `Could not resume updates on ${h.name}.`);
		} finally {
			resuming = undefined;
		}
	}

	function keepRunning(id: string) {
		restartFor = undefined;
		restartRefusal = undefined;
		void focusAfterRender(`host-restart-${id}`);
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

	function keep(id: string) {
		confirming = undefined;
		void focusAfterRender(`host-remove-${id}`);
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
		try {
			await deleteHost(h.id);
			confirming = undefined;
			await load();
			void focusAfterRender('host-add-open');
		} catch (err) {
			// A host still holding machines is refused with their names,
			// which is the sentence to show.
			toastApiError(err, 'Could not remove the host.');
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

	/** Its size, once it has told us; nothing before. */
	function size(h: OwnedHost): string {
		if (!h.mem_bytes) return '—';
		const cores = h.cores || h.vcpus;
		const total = cores ? `${gb(h.mem_bytes)} · ${cores} cores` : gb(h.mem_bytes);
		// What is left for machines, the figure placement uses, so the
		// box with room is plain before a create is refused (ENG-217).
		return h.free_mem_bytes === undefined ? total : `${total} · ${freeGB(h.free_mem_bytes)} free`;
	}

	/** Free memory as the api's refusal says it: one decimal, no ".0". */
	function freeGB(b: number): string {
		return `${(Math.max(b, 0) / 2 ** 30).toFixed(1).replace(/\.0$/, '')} GB`;
	}

	/** The host's shared guest disk pool, matching `repose host ls` DISK (I-1992). */
	function diskPool(h: OwnedHost): string {
		if (!h.disk_bytes || h.disk_bytes <= 0) return '-';
		const total = freeGB(h.disk_bytes);
		return h.disk_free_bytes === undefined ? total : `${total} · ${freeGB(h.disk_free_bytes)} free`;
	}

	function machines(h: OwnedHost): string {
		if (!h.projects) return 'None';
		const word = h.projects === 1 ? 'machine' : 'machines';
		// Running machines that stopped answering are named apart, so the
		// host does not read healthy while they hang (pass2-dash N5,
		// I-1658); the projects list the rail already holds says which.
		const silent = (projectsStore.list ?? []).filter(
			(p) => p.host_id === h.id && !!notAnsweringSince(p)
		).length;
		// Resting ones are named too, by tier (I-1818): paused ones hold
		// their memory, frozen ones have it saved and given back
		// (review-dash P2 #4).
		const mine = (projectsStore.list ?? []).filter((p) => p.host_id === h.id);
		const paused = mine.filter((p) => restTier(p) === 'paused').length;
		const frozen = mine.filter((p) => restTier(p) === 'frozen').length;
		// On a Mac, what macOS gives up for its machines together, in the
		// CLI's word (I-1712).
		const mac = (projectsStore.list ?? []).filter(
			(p) => p.host_id === h.id && p.state === 'running' && !!p.vm
		);
		const held = mac.length
			? `, ${heldText(mac.reduce((n, p) => n + (p.mem_used_bytes ?? 0), 0))}`
			: '';
		return `${h.projects} ${word}, ${h.running_projects} running${paused ? `, ${paused} paused` : ''}${frozen ? `, ${frozen} frozen` : ''}${silent ? `, ${silent} not answering` : ''}${held}`;
	}

	// What the confirmation says. A host that is answering cannot be
	// removed while machines are on it: the api refuses that. A host that
	// has stopped answering can be, which is the only way out of the
	// wedge in ENG-119, and it is the one path where removing a host
	// loses machines -- so the question says how many and that their
	// disks went with it, in the same words `repose host rm` uses
	// (DECISIONS I-1420).
	function removeWarning(h: OwnedHost): string {
		if (h.projects && (h.state === 'unreachable' || h.state === 'lost')) {
			const what = h.projects === 1 ? 'the machine on it' : `the ${h.projects} machines on it`;
			const disks = h.projects === 1 ? 'its disk is' : 'their disks are';
			return `It is not answering, and ${what} cannot be recovered: ${disks} on that host and repose has no copy.${snapshotsGo(h)}`;
		}
		// An answering host still holding machines is refused by the
		// api; the question names them first (review-dash P2 #5).
		const on = (projectsStore.list ?? []).filter((p) => p.host_id === h.id).map((p) => p.name);
		if (on.length)
			return `It still holds ${on.join(', ')}, and a host is removed only once its machines are: remove ${on.length === 1 ? 'it' : 'them'} first.${snapshotsGo(h)}`;
		return `It stops taking your projects, and it joins again only with a new install.${snapshotsGo(h)}`;
	}

	/** What removing it deletes besides machines: the snapshots kept on its
	 * disk, counted (I-1546). */
	function snapshotsGo(h: OwnedHost): string {
		const n = h.snapshots ?? 0;
		if (n === 0) return '';
		return n === 1
			? ' This deletes the 1 snapshot kept on it; repose has no copy.'
			: ` This deletes the ${n} snapshots kept on it; repose has no copy.`;
	}

	function heard(h: OwnedHost): string {
		return h.last_heartbeat_at ? relativeTime(h.last_heartbeat_at) : '—';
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
	const NAME_RULE = '1 to 32 of a-z, 0-9 and -, starting with a letter or digit.';
	/** A Mac's name is never sent from here, so it is checked as you type. */
	let nameProblem = $derived(
		nameError ??
			(kind === 'mac' && name.trim() && !NAME_RE.test(name.trim()) ? NAME_RULE : undefined)
	);
	let macStep = $derived(
		'curl -fsSL https://repose.run/install.sh | sh && ~/.local/bin/repose host add' +
			(NAME_RE.test(name.trim()) ? ` ${name.trim()}` : '')
	);
</script>

<section id="hosts-list" aria-label="Your own hosts">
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
				<p class="empty-copy">
					Run projects on a Linux x86 machine or Mac mini you own.
				</p>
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
							<th scope="col" class="hk-cell-fit hk-desk">Last heard</th>
							<th scope="col" class="hk-cell-act"><span class="hk-sr">Actions</span></th>
						</tr>
					</thead>
					<tbody>
						{#each live as h (h.id)}
							<tr>
								<td class="hk-cell-name host-name-cell">
									<span class="host-name">{h.name}</span>
									{#if hostMeta(h)}<span
											class="hk-row-sub hk-row-sub--always arch"
											data-testid="host-meta">{hostMeta(h)}</span
										>{/if}
									<span class="hk-row-sub"
										><span class="dot" data-tone={expired(h) ? 'idle' : tone(h.state)}
										></span>{hostWord(h)}{#if h.last_heartbeat_at}<span class="nw"
												>&nbsp;· heard {heard(h)}</span
											>{/if}</span
									>
									{#if h.mem_bytes}<span class="hk-row-sub">{size(h)}</span>{/if}
									{#if h.disk_bytes && h.disk_bytes > 0}<span
											class="hk-row-sub"
											data-testid="host-disk-sub"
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
								<td class="hk-cell-fit hk-desk"
									><span class="dot" data-tone={expired(h) ? 'idle' : tone(h.state)}
									></span>{hostWord(h)}</td
								>
								<td class="hk-cell-fit hk-desk">{size(h)}</td>
								{#if hasDisk}
									<td class="hk-cell-fit hk-desk" data-testid="host-disk"
										>{#if h.snapshot_at_risk}<span
												class="hk-dot hk-dot--warn disk-dot"
												aria-hidden="true"
											></span>{/if}{diskPool(h)}</td
									>
								{/if}
								<td class="hk-cell-fit hk-desk">{machines(h)}</td>
								<td class="hk-cell-fit hk-desk">{heard(h)}</td>
								<td class="hk-cell-act host-act">
									<div class="host-act-group">
										{#if hasHold(h)}
											<button
												type="button"
												id={`host-resume-${h.id}`}
												class="hk-btn-ghost hk-btn-sm"
												aria-label={`Resume updates on ${h.name}`}
												aria-disabled={resuming === h.id ? 'true' : undefined}
												aria-busy={resuming === h.id ? 'true' : undefined}
												onclick={() => onResumeUpdates(h)}
												>{resuming === h.id ? 'Resuming…' : 'Resume updates'}</button
											>
										{:else if canHold(h)}
											<button
												type="button"
												id={`host-hold-${h.id}`}
												class="hk-btn-ghost hk-btn-sm"
												aria-haspopup="dialog"
												aria-label={`Hold updates on ${h.name}…`}
												onclick={() => openHold(h.id)}>Hold updates…</button
											>
										{/if}
										{#if freezeTo(h)}
											<button
												type="button"
												id={`host-freeze-${h.id}`}
												class="hk-btn-ghost hk-btn-sm"
												aria-haspopup="dialog"
												aria-label={freezeTo(h) === 'on'
													? `Turn on freezing on ${h.name}…`
													: `Turn off freezing on ${h.name}…`}
												onclick={() => {
													confirming = undefined;
													restartFor = undefined;
													holdFor = undefined;
													freezeError = undefined;
													freezeFor = { id: h.id, to: freezeTo(h)! };
												}}
												>{freezeTo(h) === 'on' ? 'Turn on freezing…' : 'Turn off freezing…'}</button
											>
										{/if}
										{#if h.can_restart && h.state === 'ready' && !h.restarting_since}
											<button
												type="button"
												id={`host-restart-${h.id}`}
												class="hk-btn-ghost hk-btn-sm"
												aria-label={`Restart ${h.name}…`}
												onclick={() => openRestart(h.id)}>Restart…</button
											>
										{/if}
										{#if h.state === 'registering'}
											<ActionMenu
												triggerId={`host-remove-${h.id}`}
												label={`More actions for ${h.name}`}
												items={[
													{
														label: reissuing === h.id ? 'Creating command…' : 'New join command',
														testid: `host-reissue-${h.id}`,
														disabled: reissuing === h.id,
														onclick: () => void onReissue(h)
													},
													{
														label: 'Remove…',
														testid: `host-remove-item-${h.id}`,
														danger: true,
														separatorBefore: true,
														onclick: () => {
															restartFor = undefined;
															holdFor = undefined;
															confirming = h.id;
														}
													}
												]}
											/>
										{:else}
											<button
												type="button"
												id={`host-remove-${h.id}`}
												class="hk-btn-ghost hk-btn-sm"
												aria-label={`Remove ${h.name}…`}
												onclick={() => {
													restartFor = undefined;
													holdFor = undefined;
													confirming = h.id;
												}}>Remove…</button
											>
										{/if}
									</div>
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
				bind:value={name}
				autocomplete="off"
				spellcheck="false"
				placeholder="home-server"
				data-autofocus
				aria-invalid={nameProblem ? 'true' : undefined}
				aria-describedby={nameProblem ? 'hdlg-name-error' : undefined}
			/>
			{#if nameProblem}
				<p id="hdlg-name-error" class="hk-field-error">{nameProblem}</p>
			{/if}
		</div>
		{#if addError}
			<p class="hdlg-refusal hk-field-error" role="alert" data-testid="host-add-error">
				{addError}
			</p>
		{/if}
		{#if kind === 'mac'}
			<p class="hdlg-once hdlg-mac">
				Run this on the Mac, then log in.
			</p>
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
			if (id) void focusAfterRender(`host-freeze-${id}`);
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
	>
		{#if confirmingHost.arch === 'x86_64'}
			<p class="cdlg-note" data-testid="host-uninstall-x86">
				Repose keeps running on it until you run this there as root:
			</p>
			<CodeCopy command={X86_UNINSTALL} what="the uninstall step" oneLine />
		{:else if confirmingHost.arch === 'aarch64'}
			<p class="cdlg-note" data-testid="host-uninstall-mac">
				Repose keeps running on the Mac, with its disks, until you run this there:
			</p>
			<CodeCopy command="repose host rm --local" what="the Mac's uninstall step" oneLine />
		{/if}
	</ConfirmDialog>
{/if}

<style>
	/* The first-run page: one sentence on what a host can be, then the command. */
	.empty-copy {
		margin: var(--hk-s4) 0 var(--hk-s3);
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	.cdlg-note {
		margin: 0 0 var(--hk-s2);
		font-size: 0.8125rem;
		color: var(--hk-text-2);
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
	/* Match hk-table--hover's 10px inset so the trailing ghost button's
	   negative right margin aligns cleanly without clipping or scrolling. */
	.own-hosts-wrap {
		padding-inline: 0.625rem;
		margin-inline: -0.625rem;
	}
	/* Keep host names intact without mid-word breaks on desktop (ENG-434). */
	.host-name-cell {
		overflow-wrap: break-word;
	}
	.host-name {
		display: inline-block;
	}
	@media (min-width: 640px) {
		.own-hosts-table :is(th, td) {
			padding-inline: 0.5rem;
		}
		.own-hosts-table :is(th, td):first-child {
			padding-left: 0;
		}
		.own-hosts-table :is(th, td):last-child {
			padding-right: 0;
		}
		.host-name {
			white-space: nowrap;
		}
	}
	.disk-dot {
		display: inline-block;
		margin-right: 0.375rem;
		vertical-align: 0.0625rem;
	}
	.disk-risk {
		display: flex;
		align-items: center;
		gap: 0.375rem;
	}
	.disk-risk .disk-dot {
		flex: none;
		margin-right: 0;
	}
	.h-field {
		display: grid;
		gap: 0.375rem;
	}
	.h-hold {
		display: grid;
		gap: var(--hk-s4);
	}
	.host-act-group {
		display: inline-flex;
		align-items: center;
		justify-content: flex-end;
	}
	.host-act-group > :global(.hk-btn-ghost:last-child) {
		margin-right: -0.625rem;
	}
	@media (max-width: 639.98px) {
		.host-act {
			width: auto;
			white-space: normal;
			vertical-align: top;
		}
		.host-act-group {
			display: flex;
			flex-direction: column;
			align-items: flex-end;
			gap: var(--hk-s1);
		}
		.host-act-group > :global(.hk-btn-ghost) {
			margin-right: -0.625rem;
		}
	}
	@media (forced-colors: active) {
		.host-act-group > :global(.hk-btn-ghost) {
			margin-right: 0;
		}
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
</style>
