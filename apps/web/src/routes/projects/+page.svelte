<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { listDestroyed, listHosts, listProjects, listQuestions } from '$lib/api/client';
	import { ApiError } from '$lib/api/errors';
	import { billingStore } from '$lib/billing.svelte';
	import { planRoom } from '$lib/planRoom';
	import { projectsStore } from '$lib/projects.svelte';
	import { title } from '$lib/title';
	import {
		parsePlanLimitHolders,
		pickFreezeSwapOptions,
		withoutBillingURL,
		type FreezeSwapOption
	} from '$lib/refusal';
	import { PollFailure } from '$lib/api/toast';
	import { isTransitionalState, pollWhileVisible } from '$lib/poll';
	import {
		classMemoryGB,
		dateTime,
		gb,
		normalizeRemoteDisplay,
		price,
		relativeTime,
		sinceLabel,
		sizeText,
		tempLeft,
		unsized,
		upLabel,
		uptime
	} from '$lib/format';
	import { clock } from '$lib/clock.svelte';
	import PageShell from '$lib/components/PageShell.svelte';
	import StateDot from '$lib/components/StateDot.svelte';
	import InfoTooltip from '$lib/components/InfoTooltip.svelte';
	import Frost from '$lib/components/Frost.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import CommandList from '$lib/hk/CommandList.svelte';
	import { INSTALL_COMMAND } from '$lib/links';
	import { splitTicks } from '$lib/components/project/ticks';
	import {
		capacityRefusalText,
		hostCell,
		offlineHostText,
		ownHostName,
		projectRowReason
	} from '$lib/components/project/host';
	import { DISK_FULL_PERCENT, diskPercent } from '$lib/disk';
	import { DESTROYED_PAGE } from '$lib/destroyed';
	import RecentlyDestroyed from '$lib/components/RecentlyDestroyed.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import WaitingCard from '$lib/components/questions/WaitingCard.svelte';
	import { pendingQuestions } from '$lib/questions.svelte';
	import AgentChips from '$lib/components/projects/AgentChips.svelte';
	import { agentsFact } from '$lib/components/projects/agentSummary';
	import NewMachineForm from '$lib/components/projects/NewMachineForm.svelte';
	import NoPlanStartDialog from '$lib/components/projects/NoPlanStartDialog.svelte';
	import { needsPlan, trialOffer } from '$lib/components/projects/startOptions';
	import RecentActivity from '$lib/components/projects/RecentActivity.svelte';
	import { runRowAction, type RowAction } from '$lib/components/projects/actions';
	import {
		FILTERS,
		FILTER_LABELS,
		BAND_LABELS,
		PROJECTS_SHOWN,
		TOOLBAR_FROM,
		byHeldOrder,
		holdsMemory,
		idSetKey,
		lastActive,
		listSearch,
		band,
		listView,
		matchesOnRemote,
		orderProjects,
		filterChosen,
		readFilter,
		readQuery,
		type Band,
		type Filter
	} from '$lib/projectList';
	import type { DestroyedProject, OwnedHost, Project, Question } from '$lib/api/types';
	import { frozenSince, restingSince, restTier } from '$lib/frozen';
	import { notAnsweringSince, notAnsweringText, sizedDownShort } from '$lib/answering';
	import { stateNotes } from '$lib/stateNote';
	import { stopWarning } from '$lib/busyAgents';
	import { focusAfterRender } from '$lib/focus';
	import { tabStopWhenScrolls } from '$lib/scroller';
	import { inDash } from '$lib/dash';

	let projects = $state<Project[] | undefined>(undefined);
	let loadFailed = $state(false);
	let loadError = $state<string | undefined>(undefined);
	let destroyedNewest = $state<DestroyedProject[]>([]);
	let destroyedOlder = $state<DestroyedProject[]>([]);
	let destroyedDone = $state(false);
	let lastDestroyed = 0;

	const destroyed = $derived.by(() => {
		const byId = new Map([...destroyedOlder, ...destroyedNewest].map((d) => [d.id, d]));
		return [...byId.values()].sort((a, b) =>
			a.destroyed_at < b.destroyed_at ? 1 : a.destroyed_at > b.destroyed_at ? -1 : 0
		);
	});
	const destroyedHasMore = $derived(
		!destroyedDone && (destroyedOlder.length > 0 || destroyedNewest.length >= DESTROYED_PAGE)
	);

	async function moreDestroyed() {
		const last = destroyed[destroyed.length - 1];
		if (!last) return;
		const page = await listDestroyed({ before: last.id, limit: DESTROYED_PAGE });
		destroyedOlder = [...destroyedOlder, ...page];
		if (page.length < DESTROYED_PAGE) destroyedDone = true;
	}

	let me = $derived(billingStore.me);
	let holdActive = $derived(
		!!me?.waitlist?.hold_until && new Date(me.waitlist.hold_until).getTime() > Date.now()
	);

	let activitySettled = $state(false);
	let destroyedSettled = $state(false);

	const dash = inDash();
	const release = dash.hold();
	$effect(() => {
		if (loadFailed || (activitySettled && destroyedSettled)) release();
	});
	$effect(() => release);

	let ownHosts = $state(new Map<string, OwnedHost>());
	let ownPlanHosts = $state<number | undefined>(undefined);
	$effect(() => {
		if (projects?.length !== 0 || me?.billing.plan !== 'own' || ownPlanHosts !== undefined) return;
		listHosts({ passive: true })
			.then(
				(hs) =>
					(ownPlanHosts = hs.filter((h) => h.state !== 'retired' && h.state !== 'lost').length)
			)
			.catch(() => {});
	});

	let questions = $state<Question[]>([]);
	let questionsFor = $derived(
		questions.reduce(
			(m, q) => m.set(q.project_id, (m.get(q.project_id) ?? 0) + 1),
			new Map<string, number>()
		)
	);

	const listFailure = new PollFailure('Could not load projects.');

	async function readOwnHosts(list: Project[]) {
		if (!list.some((p) => p.host_unreachable)) {
			if (ownHosts.size > 0) ownHosts = new Map();
			return;
		}
		try {
			const hosts = await listHosts({ passive: true });
			ownHosts = new Map(hosts.map((h) => [h.id, h]));
		} catch {
			// The row still names the host from the project's own fields.
		}
	}

	async function refresh() {
		const first = projects === undefined;
		try {
			if (first) {
				const [list, qs] = await Promise.all([
					listProjects(),
					listQuestions('pending', { passive: true }).catch(() => undefined),
					billingStore.refresh({ maxAge: 30_000 })
				]);
				if (qs) {
					questions = qs;
					pendingQuestions.set(qs);
				}
				projects = list;
			} else {
				projects = await listProjects();
			}
			if (projects.length === 0) activitySettled = true;
			projectsStore.set(projects);
			await readOwnHosts(projects);
			loadFailed = false;
			listFailure.ok();
		} catch (err) {
			if (projects === undefined) {
				loadFailed = true;
				loadError = loadErrorText(err, 'Could not load projects.');
			}
			listFailure.fail(err, projects === undefined);
			return;
		}
		const side = first ? undefined : refreshQuestions();
		if (first || Date.now() - lastDestroyed >= 60_000) {
			try {
				destroyedNewest = await listDestroyed();
				lastDestroyed = Date.now();
			} catch {
				destroyedNewest = [];
			}
			destroyedSettled = true;
		}
		if (!first && projects.length === 0) await billingStore.refresh({ passive: false });
		await side;
	}

	async function refreshQuestions() {
		try {
			questions = await listQuestions('pending');
			pendingQuestions.set(questions);
		} catch {
			// The list is the page; the questions come with the next poll.
		}
	}

	const reason = (p: Project): string => projectRowReason(p);
	let showHost = $derived((projects ?? []).some((p) => !!ownHostName(p, ownHosts)));
	let sizeHead = $derived((projects ?? []).some(unsized) ? 'Memory' : 'Size');

	onMount(() => {
		const stopClock = clock.use();
		const stopPoll = pollWhileVisible(refresh, {
			interval: () =>
				Object.keys(pending).length > 0 ||
				(projects ?? []).some((p) => isTransitionalState(p.state))
					? 2_500
					: 10_000
		});
		return () => {
			stopClock();
			stopPoll();
		};
	});

	let creating = $state(page.url.searchParams.has('new'));

	// An account with no plan, no live pass and no online host of its own
	// gets the ways to start in place of a form that would end in a 402.
	// Its hosts are read once the account says it has no plan, and again
	// at each New project, so a host that joined since counts.
	let noPlanStatus = $derived(
		!!me &&
			me.billing.status === 'none' &&
			!(me.billing.pass?.active && new Date(me.billing.pass.ends_at).getTime() > Date.now())
	);
	let gateHosts = $state<OwnedHost[] | undefined>(undefined);
	async function readGateHosts() {
		try {
			gateHosts = await listHosts({ passive: true });
		} catch {
			// Unread hosts count as none: the dialog still names Hosts.
			gateHosts ??= [];
		}
	}
	$effect(() => {
		if (noPlanStatus && gateHosts === undefined) void readGateHosts();
	});
	let gatePending = $derived(noPlanStatus && gateHosts === undefined);
	let gated = $derived(noPlanStatus && !!gateHosts && needsPlan(me, gateHosts));
	let startOpen = $derived(creating && gated);

	async function openNew() {
		if (noPlanStatus) await readGateHosts();
		creating = true;
	}

	let formOpen = $derived(creating && !gated && !gatePending);

	function closeForm() {
		creating = false;
		if (page.url.searchParams.has('new')) {
			// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a one-off copy, read once
			const rest = new URLSearchParams(page.url.searchParams);
			for (const k of ['new', 'size', 'name']) rest.delete(k);
			const qs = rest.toString();
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- starts with resolve()
			void goto(`${resolve('/projects')}${qs ? `?${qs}` : ''}`, {
				replaceState: true,
				noScroll: true,
				keepFocus: true
			});
		}
		void focusAfterRender('new-machine-open');
	}

	function onWindowKey(e: KeyboardEvent) {
		if (e.key !== 'n' || e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return;
		const t = e.target as HTMLElement | null;
		if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return;
		if (formOpen || startOpen) return;
		e.preventDefault();
		void openNew();
	}

	async function created(p: Project) {
		creating = false;
		if (projects) {
			projects = [...projects, p];
			projectsStore.set(projects);
		}
		void billingStore.refresh({ maxAge: 0 }).catch(() => {});
		await goto(resolve('/projects/[id]', { id: p.id }));
	}

	let pending = $state<Record<string, RowAction>>({});

	function actionFor(p: Project): RowAction | undefined {
		if (pending[p.id]) return pending[p.id];
		if (p.state === 'running' && notAnsweringSince(p)) return 'start';
		if (p.state === 'running' && p.resting?.tier === 'frozen') return 'wake';
		if (p.state === 'running') return 'stop';
		if (p.state === 'stopped' || p.state === 'error') return 'start';
		return undefined;
	}

	/** Stop confirmation dialog target (replaces inline row confirm). */
	let askingStop = $state<Project | undefined>(undefined);

	const stopNow = (p: Project) => void act(p, 'stop');

	function pressed(p: Project, action: RowAction) {
		if (action === 'stop' && stopWarning(p)) {
			askingStop = p;
			return;
		}
		void act(p, action);
	}

	let refusal = $state<
		| {
				message: string;
				reason?: string;
				target?: Project;
				targetAction?: RowAction;
				projects: { slug: string; id: string; can_freeze?: boolean }[];
				swapOptions: FreezeSwapOption[];
		  }
		| undefined
	>(undefined);

	function explainRefusal(err: ApiError, target?: Project, targetAction?: RowAction) {
		const detail = err.detail ?? {};
		const reason = typeof detail.reason === 'string' ? detail.reason : undefined;
		const holders = parsePlanLimitHolders(detail);
		let named: { slug: string; id: string; can_freeze?: boolean }[];
		if (holders.length > 0) {
			named = holders.map((h) => ({ id: h.id, slug: h.slug, can_freeze: h.can_freeze }));
		} else {
			const slugs = Array.isArray(detail.projects)
				? detail.projects.filter((x): x is string => typeof x === 'string')
				: [];
			named = slugs.flatMap((slug) => {
				const q = (projects ?? []).find((x) => x.slug === slug);
				return q ? [{ slug, id: q.id, can_freeze: false }] : [];
			});
		}
		const swapOptions = target
			? pickFreezeSwapOptions(holders, target.slug, detail, target.class)
			: [];
		refusal = { message: err.message, reason, target, targetAction, projects: named, swapOptions };
	}

	async function swapFreezeNow(target: Project, action: RowAction, victimIds: string[]) {
		if (pending[target.id] || victimIds.length === 0) return;
		pending = { ...pending, [target.id]: action };
		try {
			const ok = await runRowAction(action, target, victimIds);
			if (ok) refusal = undefined;
		} catch (err) {
			if (err instanceof ApiError && err.code === 'payment_required')
				explainRefusal(err, target, action);
			else if (err instanceof ApiError && (err.code === 'capacity' || err.code === 'host_busy'))
				refusal = {
					message: err.code === 'host_busy' ? err.message : capacityRefusalText(err),
					projects: [],
					swapOptions: []
				};
			else throw err;
		} finally {
			await refresh();
			const rest = { ...pending };
			delete rest[target.id];
			pending = rest;
		}
	}

	async function act(p: Project, action: RowAction) {
		askingStop = undefined;
		if (pending[p.id]) return;
		pending = { ...pending, [p.id]: action };
		try {
			refusal = undefined;
			await runRowAction(action, p);
		} catch (err) {
			if (err instanceof ApiError && err.code === 'payment_required')
				explainRefusal(err, p, action);
			else if (err instanceof ApiError && (err.code === 'capacity' || err.code === 'host_busy'))
				refusal = {
					message: err.code === 'host_busy' ? err.message : capacityRefusalText(err),
					projects: [],
					swapOptions: []
				};
			else throw err;
		} finally {
			await refresh();
			const rest = { ...pending };
			delete rest[p.id];
			pending = rest;
		}
	}

	function disk(p: Project): { pct: number; used: string; title: string } | undefined {
		const pct = diskPercent(p);
		if (pct === null || p.root_used_bytes === undefined || p.root_size_bytes === undefined) {
			return undefined;
		}
		return {
			pct,
			used: gb(p.root_used_bytes),
			title: `${gb(p.root_used_bytes)} of ${gb(p.root_size_bytes)}`
		};
	}

	let summaryParts = $derived.by(() => {
		if (!projects || projects.length === 0) return [];
		const awake = projects.filter(holdsMemory);
		const n = projects.length;
		const broken = projects.filter((p) => p.state === 'error').length;
		const paused = awake.filter((p) => restTier(p) === 'paused').length;
		const frozen = awake.filter((p) => restTier(p) === 'frozen').length;
		const running = awake.length - paused - frozen;
		return [
			awake.length === 0 ? 'No machines running' : running > 0 ? `${running} running` : '',
			paused > 0 ? `${paused} paused` : '',
			frozen > 0 ? `${frozen} frozen` : '',
			broken > 0 ? `${broken} in error` : '',
			`${n} ${n === 1 ? 'project' : 'projects'}`
		].filter(Boolean);
	});

	const waitingOn = (p: Project) => !!questionsFor.get(p.id);

	let filter = $derived(readFilter(page.url.searchParams));
	let chosen = $derived(filterChosen(page.url.searchParams));
	let query = $derived(readQuery(page.url.searchParams));
	let typed = $state<string | undefined>(undefined);
	let searchBox = $derived(typed ?? query);
	let debounce: ReturnType<typeof setTimeout> | undefined;

	let held = $state<string[]>([]);
	let heldBands = $state(new Map<string, Band>());
	let orderKey = $derived(idSetKey(projects ?? []));
	$effect(() => {
		void orderKey;
		untrack(() => {
			const ordered = orderProjects(projects ?? [], waitingOn);
			held = ordered.map((p) => p.id);
			heldBands = new Map(ordered.map((p) => [p.id, band(p, waitingOn(p))]));
		});
	});
	const bandOf = (p: Project): Band => heldBands.get(p.id) ?? band(p, waitingOn(p));

	let showAll = $state(false);
	let view = $derived(
		listView([...(projects ?? [])].sort(byHeldOrder(held)), {
			filter,
			chosen,
			query,
			waiting: waitingOn,
			bandOf,
			cap: showAll ? Number.POSITIVE_INFINITY : PROJECTS_SHOWN
		})
	);
	let drawn = $derived(view.groups.reduce((n, g) => n + g.rows.length, 0));
	let capped = $derived(view.folded > 0 ? 0 : view.matched - drawn);
	/**
	 * The rows that want you lead the Active band under its head, with no
	 * head of their own: their "1 question" badge already says it (owner,
	 * 2026-12-06). So a head counts them in with Active.
	 */
	const shownBand = (b: Band): Band => (b === 'waiting' ? 'up' : b);
	let waitingDrawn = $derived(view.groups[0]?.band === 'waiting');
	/** Band heads, where more than one band is drawn. */
	let heads = $derived(new Set(view.groups.map((g) => shownBand(g.band))).size > 1);
	/**
	 * The head over one band, or undefined where it says what the filter
	 * control already says (I-896). The band under Active holds running,
	 * paused and frozen machines alike, so its head is the filter's word,
	 * never "Running" over a frozen row (council round 2). Where rows that
	 * want you lead it, the head sits over them.
	 */
	function headFor(b: Band): string | undefined {
		const shown = shownBand(b);
		if (!heads || shown === view.filter) return undefined;
		if (b === 'up' && waitingDrawn) return undefined;
		return shown === 'up' ? FILTER_LABELS.up : BAND_LABELS[shown];
	}
	/** The rows a head counts: Active's count takes in the rows that want you. */
	function headCount(b: Band): number {
		const shown = shownBand(b);
		return view.groups
			.filter((g) => shownBand(g.band) === shown)
			.reduce((n, g) => n + g.rows.length, 0);
	}

	let filterCounts = $derived.by(() => {
		const all = projects ?? [];
		const off = all.filter((p) => bandOf(p) === 'off').length;
		return {
			up: all.length - off,
			off,
			all: all.length
		} as Record<Filter, number>;
	});

	let toolbar = $derived((projects?.length ?? 0) > TOOLBAR_FROM || view.resting > 0);
	function filterHref(f: Filter): string {
		return `${resolve('/projects')}${listSearch(page.url.searchParams, f, searchBox)}`;
	}

	function onSearch(value: string) {
		typed = value;
		clearTimeout(debounce);
		debounce = setTimeout(() => {
			const search = listSearch(page.url.searchParams, chosen ? filter : undefined, value);
			// eslint-disable-next-line svelte/no-navigation-without-resolve -- starts with resolve()
			void goto(`${resolve('/projects')}${search}`, {
				keepFocus: true,
				noScroll: true,
				replaceState: true
			});
			typed = undefined;
		}, 200);
	}

	function actionWord(p: Project, a: RowAction): string {
		if (pending[p.id] === 'stop') return 'Stopping…';
		if (pending[p.id] === 'wake') return 'Thawing…';
		if (pending[p.id] === 'start') return p.state === 'running' ? 'Restarting…' : 'Starting…';
		if (a === 'stop') return 'Stop';
		if (a === 'wake') return 'Thaw';
		return p.state === 'running' ? 'Restart' : 'Start';
	}

	$effect(() => () => clearTimeout(debounce));
</script>

{#snippet ticks(text: string)}{#each splitTicks(text) as part, i (i)}{#if part.code}<code
				>{part.text}</code
			>{:else}{part.text}{/if}{/each}{/snippet}

<!-- The state cell: the dot and its word, then one 12px line of what the
     state means right now. -->
{#snippet stateCell(p: Project)}
	{@const frozen = restingSince(p)}
	{@const tier = restTier(p)}
	{@const notes = stateNotes(p)}
	<span class="state-head">
		<StateDot
			state={p.state}
			frozen={tier === 'frozen'}
			paused={tier === 'paused'}
			silent={!!notAnsweringSince(p)}
		/>
		{#if notes.length > 0}
			<!-- Long resting/parked explanations stay behind a quiet info icon
			     in the list so rows keep uniform height (I-2743, amending I-1682
			     and I-2022); MachineCard still shows the full sentence. -->
			<InfoTooltip
				lines={notes.map((n) => n.text)}
				label={`State details for ${p.name}`}
				testid="row-state-note"
				waits={p.resting?.waits_for ?? p.parked?.waits_for}
				notFrozen={p.resting?.not_frozen}
			/>
		{/if}
	</span>
	{#if frozen}
		<span class="sub">{sinceLabel(frozen, 'for', clock.now)}</span>
	{:else if p.state === 'running' && !p.idle}
		<span class="sub">{upLabel(p.started_at, clock.now)}</span>
	{:else if p.state === 'stopped'}
		<span class="sub"
			>{p.started_at
				? `last run ${relativeTime(lastActive(p))}`
				: `made ${relativeTime(p.created_at)}`}</span
		>
	{/if}
	{#if p.state === 'running' && p.idle && !frozen}
		<!-- Nobody on it for a day, holding its memory against the plan
		     (I-262, I-289, I-617). Muted, not amber: status colour stays
		     in badges, dots and banners (I-837).

		     I-826 printed this beside the freeze duration, outside the
		     chain above, so each fact got said once. Two durations in a
		     22.5% cell is what they read as, though: "frozen for 2h29m
		     unused 74h30m" ran the row into the table's own scrollbar,
		     and the second figure does not change what the reader does.
		     A frozen machine is almost always unused, so the freeze is
		     the one to show, as the project page already does
		     (MachineCard) — I-896. -->
		<span class="sub">unused {uptime(p.idle.since)}</span>
	{/if}
	<!-- A newer base waiting for the restart (I-1522) is on the project's
	     page, not here: a third line made the row tall for a fact you act
	     on from that page (owner, 2026-12-06). -->
	{#if sizedDownShort(p)}
		<!-- Started smaller than its size on a Mac (I-1680, review-dash P3 #8). -->
		<span class="sub" data-testid="row-sized-down">started at {sizedDownShort(p)}</span>
	{/if}
	{#if notAnsweringSince(p)}
		<!-- Its guestd has been silent for about three minutes (I-1652):
		     the row's button is Restart, which is the way back. -->
		<span class="sub sub--reason" data-testid="row-not-answering"
			>{notAnsweringText(p, clock.now)}</span
		>
	{/if}
	{#if p.host_unreachable}
		<!-- A host going unreachable takes every machine on it at once.
		     A host the user owns is named, with how long it has been
		     quiet: they are the one who turns it back on (I-1370). -->
		<span class="sub" data-testid="row-host-offline">{offlineHostText(p, ownHosts, clock.now)}</span
		>
	{/if}
	{#if p.expires_at}
		<span class="sub">{tempLeft(p.expires_at)}</span>
	{/if}
	{#if reason(p)}
		<span class="sub sub--reason">{@render ticks(reason(p))}</span>
	{/if}
{/snippet}

{#snippet diskCell(p: Project)}
	{@const d = disk(p)}
	{#if d}
		<span title={d.title}>{d.pct >= DISK_FULL_PERCENT ? `${d.pct}% full` : d.used}</span>
	{/if}
{/snippet}

{#snippet actionButton(p: Project)}
	{@const a = actionFor(p)}
	{#if a}
		{@const word = actionWord(p, a)}
		<button
			type="button"
			class="hk-btn-ghost hk-btn-sm row-action"
			aria-disabled={pending[p.id] ? 'true' : undefined}
			aria-label="{word} {p.name}"
			onclick={() => pressed(p, a)}>{word}</button
		>
	{/if}
{/snippet}

{#snippet questionsBadge(p: Project)}
	{@const n = questionsFor.get(p.id)}
	{#if n}
		<span class="hk-badge hk-badge--warn">{n} question{n === 1 ? '' : 's'}</span>
	{/if}
{/snippet}

{#snippet ledeLine()}
	{#if projects === undefined}
		&nbsp;
	{:else if summaryParts.length > 0}
		<span class="summary-line">
			{#each summaryParts as part, i (part)}
				{#if i > 0}<span aria-hidden="true" class="summary-sep">·</span>{/if}<span class="nw"
					>{part}</span
				>
			{/each}
		</span>
	{/if}
{/snippet}

<svelte:head>
	<title>{title('Projects')}</title>
</svelte:head>

<svelte:window onkeydown={onWindowKey} />

<PageShell title="Projects" width="list" lede={ledeLine}>
	{#snippet action()}
		<button
			type="button"
			id="new-machine-open"
			class="hk-btn hk-btn-sm"
			aria-keyshortcuts="n"
			title="New project (n)"
			onclick={openNew}>New project</button
		>
	{/snippet}

	<NewMachineForm
		open={formOpen}
		taken={(projects ?? []).map((p) => p.name)}
		size={page.url.searchParams.get('size') ?? undefined}
		named={page.url.searchParams.get('name') ?? undefined}
		room={planRoom(billingStore.mode, billingStore.info, projects)}
		machines={projects ?? []}
		hostedAllowed={me?.billing.plan !== 'own'}
		cloudTrial={me?.billing.cloud_trial}
		onstop={(id) => {
			const p = (projects ?? []).find((x) => x.id === id);
			if (p) pressed(p, 'stop');
		}}
		onsaved={created}
		oncancel={closeForm}
	/>

	<NoPlanStartDialog
		open={startOpen}
		cloudTrial={me?.billing.cloud_trial}
		ownTrialDays={me?.billing.own_trial?.ends_at ? 0 : (me?.billing.own_trial?.days ?? 0)}
		waitingHost={gateHosts?.find((h) => h.state === 'registering')?.name}
		onstarted={() => (creating = true)}
		onclose={closeForm}
	/>

	<ConfirmDialog
		open={!!askingStop}
		title={askingStop ? `Stop ${askingStop.slug}?` : 'Stop machine?'}
		description={askingStop ? stopWarning(askingStop) : undefined}
		confirmLabel="Stop anyway"
		cancelLabel="Keep it running"
		tone="danger"
		testid="confirm-stop"
		onconfirm={() => {
			if (askingStop) stopNow(askingStop);
		}}
		onclose={() => (askingStop = undefined)}
	/>

	<LoadState
		status={projects !== undefined ? 'ready' : loadFailed ? 'failed' : 'loading'}
		onretry={refresh}
		error={loadError}
	>
		{#if me?.billing.status === 'suspended'}
			<div
				class="hk-banner hk-banner--err pay-banner"
				role="alert"
				data-testid="projects-suspended"
			>
				<p>
					Your account is suspended. <a href={resolve('/billing')}>Update card and pay</a>
				</p>
			</div>
		{:else if me?.billing.status === 'past_due'}
			<div class="hk-banner pay-banner" role="status" data-testid="projects-past-due">
				<p>Your last payment failed. <a href={resolve('/billing')}>Update card</a></p>
			</div>
		{/if}

		{#if projects && projects.length === 0}
			{@const hasPass = !!me?.billing.pass?.active}
			{@const endedPass = !hasPass && me?.billing.pass ? me.billing.pass : undefined}
			{@const banner =
				me?.waitlist && holdActive && me.waitlist.hold_until
					? 'held'
					: me?.waitlist
						? 'waitlist'
						: me?.billing.status === 'none' && !hasPass && endedPass
							? 'ended-pass'
							: me?.billing.status === 'none' && !hasPass
								? 'none'
								: me?.billing.plan === 'own' && ownPlanHosts === 0
									? 'own-no-host'
									: undefined}
			<div class="empty">
				{#if banner === 'held' && me?.waitlist?.hold_until}
					<div class="hk-banner hk-banner--ok" role="status" data-testid="seat-held">
						<p>
							Your seat is held until {dateTime(me.waitlist.hold_until)}.
							<a href={resolve('/billing')}>Choose a plan</a> before then.
						</p>
					</div>
				{:else if banner === 'waitlist' && me?.waitlist}
					<div class="hk-banner hk-banner--info" role="status" data-testid="waitlist-place">
						<p>
							repose is full. You’re number {me.waitlist.position} on the waitlist; we’ll email
							{me.email} when a seat frees, and you’ll have 72 hours to choose a plan.
						</p>
					</div>
				{:else if banner === 'ended-pass' && endedPass}
					{@const passDay = new Date(endedPass.ends_at).toLocaleDateString('en-GB', {
						day: 'numeric',
						month: 'long',
						timeZone: 'UTC'
					})}
					{@const passTitle = endedPass.plan.charAt(0).toUpperCase() + endedPass.plan.slice(1)}
					<div class="hk-empty-row" data-testid="pass-ended-projects">
						<span
							>Your {passTitle}
							{endedPass.kind === 'cloud_trial' ? 'free trial' : 'pass'} ended on
							{passDay}. Snapshots stay 30 days; choose a plan to start machines again.</span
						>
						<a href={resolve('/billing')} class="hk-btn-secondary hk-btn-sm">Choose a plan</a>
					</div>
				{:else if banner === 'none'}
					{@const freeHosts = me?.limits.hosts ?? 0}
					{@const trialDays = me?.billing.own_trial?.ends_at
						? 0
						: (me?.billing.own_trial?.days ?? 0)}
					{@const cardless = me?.billing.cloud_trial?.eligible ? me.billing.cloud_trial : undefined}
					{@const cloudTrial = billingStore.info?.plans.find((p) => p.id !== 'own')?.trial_days}
					{@const own = billingStore.info?.plans.find((p) => p.id === 'own')}
					<div class="hk-empty-row" data-testid="no-plan">
						<span
							>{#if cardless}Your first cloud machine starts a {cardless.days}-day free trial with no
								card{#if freeHosts > 0}, or run on a Linux x86 machine or Mac mini you own, {trialDays
										? `${trialDays} days free`
										: 'in your trial'}{/if}.{:else if freeHosts > 0}Your first machine runs on
								repose's servers, {cloudTrial ? `${cloudTrial} days free` : 'free at first'}, or on
								a Linux x86 machine or Mac mini you own, {trialDays
									? `${trialDays} days free`
									: 'in your trial'}.{:else if own}Your first machine needs a plan: repose's
								servers, {cloudTrial ? `${cloudTrial} days free` : 'free at first'}, or Own hardware
								at {price(own.price_cents)} a month for a Linux x86 machine or Mac mini you own.{:else}Choose
								a plan before your first machine can start. Seven days free, card at checkout.{/if}</span
						>
						<span class="no-plan-actions">
							<a href={resolve('/billing')} class="hk-btn-secondary hk-btn-sm"
								>{cardless
									? 'Start free trial'
									: freeHosts > 0
										? 'Start a cloud trial'
										: 'Choose a plan'}</a
							>
							{#if trialOffer(me?.billing.cloud_trial) === 'github'}
								<!-- eslint-disable svelte/no-navigation-without-resolve -- starts with resolve() -->
								<a
									href={`${resolve('/connectors/connect/[kind]', { kind: 'github' })}?return=/projects`}
									class="hk-btn-secondary hk-btn-sm"
									data-testid="no-plan-connect-github-banner"
									>No card? Connect GitHub for a free trial</a
								>
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
							{/if}
							{#if freeHosts > 0}
								<a href={resolve('/hosts')} class="hk-btn-secondary hk-btn-sm"
									>Add a Linux machine or Mac mini</a
								>
							{/if}
						</span>
					</div>
				{:else if banner === 'own-no-host' && !formOpen}
					<div class="hk-empty-row" data-testid="own-no-host">
						<span>Own hardware runs your machines on a host of your own.</span>
						<a href={resolve('/hosts')} class="hk-btn-secondary hk-btn-sm"
							>Add a Linux machine or Mac mini</a
						>
					</div>
				{/if}
				<div class="hk-empty-row">
					<span>No projects yet.</span>
					<a href={resolve('/docs')} class="hk-more empty-more">Quickstart</a>
				</div>
				<CommandList
					class="empty-commands"
					label="Commands"
					commands={banner === 'own-no-host'
						? [
								{ command: INSTALL_COMMAND, what: 'the install command' },
								{ command: 'repose login', what: 'repose login' },
								{
									command: 'repose host add',
									what: 'repose host add',
									note: 'on the Linux machine or Mac mini'
								},
								{ command: 'cd <your-project>', what: 'your project folder', copy: false },
								{ command: 'repose run', what: 'repose run' }
							]
						: [
								{ command: INSTALL_COMMAND, what: 'the install command' },
								{ command: 'cd <your-project>', what: 'your project folder', copy: false },
								{ command: 'repose login && repose run', what: 'the login and run commands' }
							]}
				/>
			</div>
		{:else if projects}
			{#if refusal}
				<div class="hk-banner refusal" role="status" data-testid="row-refusal">
					<p>
						{withoutBillingURL(refusal.message)}
						{#if refusal.reason}
							<a href={resolve('/billing')}>See your plan</a>
						{/if}
					</p>
					{#if refusal.swapOptions.length > 0 || refusal.projects.length > 0}
						<div class="refusal-stops">
							{#if refusal.target}
								{@const target = refusal.target}
								{#each refusal.swapOptions as opt (opt.key)}
									<button
										type="button"
										class="hk-btn hk-btn-sm"
										disabled={!!pending[target.id]}
										onclick={() =>
											void swapFreezeNow(target, refusal?.targetAction ?? 'start', opt.ids)}
										>{opt.label}</button
									>
								{/each}
							{/if}
							{#each refusal.projects as named (named.id)}
								<button
									type="button"
									class="hk-btn-secondary hk-btn-sm"
									disabled={!!pending[named.id]}
									onclick={() =>
										stopNow((projects ?? []).find((q) => q.id === named.id) ?? ({} as Project))}
									>Stop {named.slug}</button
								>
							{/each}
						</div>
					{/if}
				</div>
			{/if}

			<!-- One measured column, in production's order: what waits on you,
			     the list (the page's centrepiece), what the agents did last,
			     what you destroyed. On a wide screen, what the agents did moves
			     to a column on the right of the list. -->
			<div class="pmain">
				<div class="pcol">
					<WaitingCard bind:questions limit={1} />

					<section class="hk-section list" aria-label="Projects">
						<!-- A search and the state filters, once the list is long enough
						     to need them; both live in the URL. -->
						{#if toolbar}
							<div class="ptools">
								<input
									type="search"
									class="hk-input hk-input--search pt-search"
									aria-label="Search projects"
									placeholder="Search"
									value={searchBox}
									oninput={(e) => onSearch(e.currentTarget.value)}
								/>
								<nav aria-label="Filter projects" class="hk-seg--links pt-filter">
									{#each FILTERS as f (f)}
										<!-- eslint-disable svelte/no-navigation-without-resolve -- filterHref starts with resolve() -->
										<a
											href={filterHref(f)}
											aria-current={view.filter === f ? 'page' : undefined}
											data-sveltekit-noscroll
											data-sveltekit-keepfocus
											data-sveltekit-replacestate
											>{FILTER_LABELS[f]}<span class="pt-cnt" aria-hidden="true"
												>{filterCounts[f]}</span
											></a
										>
										<!-- eslint-enable svelte/no-navigation-without-resolve -->
									{/each}
								</nav>
							</div>
						{/if}

						{#if drawn === 0}
							<div class="hk-empty-row" data-testid="no-matches">
								<span>No project matches.</span>
								<a href={resolve('/projects')} class="hk-link">Clear</a>
							</div>
						{:else}
							<!-- From a 600px column, a table, laid out by the column's width
							     (@container dash, I-841). Where it scrolls sideways it is a
							     named region with a tab stop. Past one band, each band has
							     a head row; Running ends on the stopped machines that ran
							     last and a link to the rest. -->
							<div class="hk-table-wrap ptable-wrap" use:tabStopWhenScrolls={'Projects'}>
								<table
									class="hk-table hk-table--hover ptable"
									class:ptable--host={showHost}
									class:ptable--restart={(projects ?? []).some((p) => !!notAnsweringSince(p))}
								>
									<thead>
										<tr>
											<th scope="col" class="c-name">Project</th>
											<th scope="col" class="c-state">State</th>
											{#if showHost}
												<th scope="col" class="c-host">Host</th>
											{/if}
											<th scope="col" class="c-size">{sizeHead}</th>
											<th scope="col" class="c-agents">Agents</th>
											<th scope="col" class="c-disk hk-num-col">Disk</th>
											<th scope="col" class="c-act"><span class="hk-sr">Actions</span></th>
										</tr>
									</thead>
									{#each view.groups as g (g.band)}
										<tbody data-band={g.band}>
											{#if headFor(g.band)}
												<tr class="band-row">
													<th scope="rowgroup" colspan={showHost ? 7 : 6}>
														<span class="hk-group-label band-head" data-band={g.band}
															>{headFor(g.band)}<span class="hk-count">{headCount(g.band)}</span
															></span
														>
													</th>
												</tr>
											{/if}
											{#each g.rows as p, i (p.id)}
												{@const remote = p.remote_url ? normalizeRemoteDisplay(p.remote_url) : ''}
												{@const frozen = frozenSince(p)}
												<tr
													class="prow"
													class:prow--rest={p.state === 'stopped'}
													data-frost-on={frozen ? 'row' : undefined}
												>
													<td class="c-name">
														<span class="pname-line">
															<!-- The name's ::after covers the row, so a click
															     anywhere in it opens the project. -->
															<a
																href={resolve('/projects/[id]', { id: p.id })}
																class="pname"
																title={p.state === 'stopped' && remote ? remote : undefined}
																>{p.name}</a
															>
															{#if p.expires_at}
																<!-- repose run --temp (I-347): destroyed with no snapshot. -->
																<span class="hk-badge hk-badge--outline">temporary</span>
															{/if}
															{@render questionsBadge(p)}
														</span>
														{#if remote}
															<!-- A stopped row hides its remote, unless the search
															     matched on it and nothing else. -->
															<span
																class="premote"
																class:premote--hit={matchesOnRemote(p, query)}
																title={remote}>{remote}</span
															>
														{/if}
														{#if frozen}<Frost kind="row" since={frozen} n={i} />{/if}
													</td>
													<td class="c-state">{@render stateCell(p)}</td>
													{#if showHost}
														{@const h = hostCell(p, ownHosts)}
														<td class="c-host" title={h !== '-' ? h : undefined}>
															<span class={h === '-' ? 'muted' : 'hk-mono'} data-testid="row-host"
																>{h}</span
															>
														</td>
													{/if}
													<td class="c-size whitespace-nowrap" data-testid="row-size">
														{#if unsized(p)}
															<!-- No size on a host of the account's own: what it
															     uses while it runs (I-1632). -->
															<span class={sizeText(p) ? 'hk-num' : 'muted'}
																>{sizeText(p) || '-'}</span
															>
														{:else}
															<span class="hk-mono">{p.class}</span
															>{#if classMemoryGB(p.class)}<span class="muted"
																	>&nbsp;· {classMemoryGB(p.class)} GB</span
																>{/if}
														{/if}
													</td>
													<td class="c-agents">
														<AgentChips
															agents={p.signals?.agents}
															asked={!!questionsFor.get(p.id)}
															rest={restTier(p)}
														/>
													</td>
													<td class="c-disk hk-num-col whitespace-nowrap">{@render diskCell(p)}</td>
													<td class="c-act">{@render actionButton(p)}</td>
												</tr>
											{/each}
										</tbody>
									{/each}
								</table>
							</div>

							<!-- Below a 600px column, stacked rows: the name and its Start or
							     Stop on the first line, the state and the figures on the second. -->
							<div class="mlist">
								{#each view.groups as g (g.band)}
									{#if headFor(g.band)}
										<p
											class="hk-group-label band-head mband"
											id="mband-{g.band}"
											data-band={g.band}
										>
											{headFor(g.band)}<span class="hk-count">{headCount(g.band)}</span>
										</p>
									{/if}
									<ul
										class="mgroup"
										data-band={g.band}
										aria-label={headFor(g.band) ? undefined : 'Projects'}
										aria-labelledby={headFor(g.band) ? `mband-${g.band}` : undefined}
									>
										{#each g.rows as p, i (p.id)}
											{@const agents = p.signals?.agents ?? []}
											{@const frozen = restingSince(p)}
											{@const frost = frozenSince(p)}
											{@const tier = restTier(p)}
											{@const notes = stateNotes(p)}
											{@const d = disk(p)}
											{@const h = showHost ? hostCell(p, ownHosts) : ''}
											{@const facts = [
												frozen ? sinceLabel(frozen, 'for', clock.now) : '',
												p.state === 'stopped'
													? p.started_at
														? `last run ${relativeTime(lastActive(p))}`
														: `made ${relativeTime(p.created_at)}`
													: '',
												sizeText(p),
												agentsFact(agents),
												d ? (d.pct >= DISK_FULL_PERCENT ? `${d.pct}% full` : d.used) : ''
											].filter(Boolean)}
											<li class="mrow" data-frost-on={frost ? 'row' : undefined}>
												<div class="mrow-line">
													<span class="mrow-name">
														<a href={resolve('/projects/[id]', { id: p.id })} class="pname"
															>{p.name}</a
														>
														{#if p.expires_at}<span class="hk-badge hk-badge--outline"
																>temporary</span
															>{/if}
														{@render questionsBadge(p)}
													</span>
													{@render actionButton(p)}
												</div>
												{#if p.remote_url && matchesOnRemote(p, query)}
													<span class="premote">{normalizeRemoteDisplay(p.remote_url)}</span>
												{/if}
												<div class="mrow-meta">
													<span class="state-head">
														<StateDot
															state={p.state}
															frozen={tier === 'frozen'}
															paused={tier === 'paused'}
															silent={!!notAnsweringSince(p)}
														/>
														{#if notes.length > 0}
															<InfoTooltip
																lines={notes.map((n) => n.text)}
																label={`State details for ${p.name}`}
																testid="mrow-state-note"
																waits={p.resting?.waits_for ?? p.parked?.waits_for}
																notFrozen={p.resting?.not_frozen}
															/>
														{/if}
													</span>
													{#if h}
														<span aria-hidden="true">·</span><span
															class={h === '-' ? '' : 'hk-mono'}
															data-testid="row-host">{h}</span
														>
													{/if}
													{#each facts as f (f)}<span aria-hidden="true">·</span><span class="mfact"
															>{f}</span
														>{/each}
												</div>
												<!-- A temporary machine's countdown and the unused warning
												     are losses the reader cannot undo, so the stacked row
												     carries them as the table's state cell does. -->
												{#if p.expires_at || (p.state === 'running' && p.idle && !frozen) || p.host_unreachable || reason(p) || notAnsweringSince(p) || sizedDownShort(p)}
													<div class="mrow-sub">
														<!-- The phone row carries the Mac's facts the table's state
														     cell does (review-dash-2 P3 7). -->
														{#if sizedDownShort(p)}<span data-testid="mrow-sized-down"
																>started at {sizedDownShort(p)}</span
															>{/if}
														{#if notAnsweringSince(p)}<span data-testid="row-not-answering"
																>{notAnsweringText(p, clock.now)}</span
															>{/if}
														{#if p.host_unreachable}<span data-testid="row-host-offline"
																>{offlineHostText(p, ownHosts, clock.now)}</span
															>{/if}
														{#if p.state === 'running' && p.idle && !frozen}<span
																>unused {uptime(p.idle.since)}</span
															>{/if}
														{#if p.expires_at}<span>{tempLeft(p.expires_at)}</span>{/if}
														{#if reason(p)}<span>{@render ticks(reason(p))}</span>{/if}
													</div>
												{/if}
												{#if frost}<Frost kind="row" since={frost} n={i} />{/if}
											</li>
										{/each}
									</ul>
								{/each}
							</div>
						{/if}

						<!-- Stopped and All grow to 100 (I-569), so they are capped like
						     every other growing list on the dashboard. -->
						{#if capped > 0 || (showAll && view.matched > PROJECTS_SHOWN)}
							<div class="pmore">
								<button
									type="button"
									class="hk-btn-ghost hk-btn-sm"
									onclick={() => (showAll = !showAll)}
								>
									{showAll ? 'Show fewer' : `Show all ${view.matched}`}
								</button>
								{#if capped > 0}
									<span>{drawn} of {view.matched}</span>
								{/if}
							</div>
						{/if}
					</section>
				</div>

				<aside class="pside" aria-label="Activity">
					<RecentActivity
						{projects}
						pending={questions}
						onsettled={() => (activitySettled = true)}
					/>
				</aside>
				<div class="pdest">
					{#if activitySettled}
						<RecentlyDestroyed
							{destroyed}
							hasMore={destroyedHasMore}
							onmore={moreDestroyed}
							liveSlugs={(projects ?? []).map((p) => p.slug)}
							onrestored={() => void refresh()}
						/>
					{/if}
				</div>
			</div>
		{/if}
	</LoadState>
</PageShell>

<style>
	.summary-line {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 0.375rem;
		font-variant-numeric: tabular-nums;
	}
	.summary-sep {
		color: var(--hk-text-4);
	}
	.nw {
		white-space: nowrap;
	}
	.pmain,
	.pcol,
	.pside,
	.pdest {
		min-width: 0;
	}

	/* A wide screen (a column of 1440px and up, so a window near 1800px
	   beside the rail): the list keeps its 864px and Recent activity takes
	   a 384px column on its right, 64px away; Recently destroyed stays
	   under the list. The page's frame grows to hold both. */
	@container dash (min-width: 90rem) {
		:global(.page-shell.page-shell--dash.page-shell--list:has(.pside)) {
			max-width: calc(var(--hk-w-list) + var(--hk-s16) + 24rem);
		}
		.pmain {
			display: grid;
			grid-template-columns: minmax(0, var(--hk-w-list)) 24rem;
			grid-template-areas: 'col side' 'dest side';
			grid-template-rows: auto 1fr;
			column-gap: var(--hk-s16);
			align-items: start;
		}
		.pcol {
			grid-area: col;
		}
		.pside {
			grid-area: side;
		}
		.pdest {
			grid-area: dest;
		}
		.pside > :global(:first-child) {
			margin-top: 0;
		}
	}

	/* The list is the page's centrepiece, as it is in production: rows
	   with room, a hover fill and a frozen row's frost that hang 10px past
	   the text on each side. */
	.list {
		--hk-row-bleed: 0.625rem;
	}

	/* ---- The table (from a 600px column) ----
	   The column, not the window, decides (I-841): at 1024 the rail leaves
	   the page 700px. Disk joins at 680px and Size at 800px, so Start and
	   Stop always fit. */
	.ptable-wrap {
		display: none;
	}
	.ptable .c-size,
	.ptable .c-disk {
		display: none;
	}
	@container dash (min-width: 600px) {
		.ptable-wrap {
			display: block;
		}
		.mlist {
			display: none;
		}
	}
	@container dash (min-width: 680px) {
		.ptable .c-disk {
			display: table-cell;
		}
	}
	@container dash (min-width: 800px) {
		.ptable .c-size {
			display: table-cell;
		}
	}
	.ptable td {
		padding-top: 0.875rem;
		padding-bottom: 0.875rem;
		vertical-align: top;
	}
	/* A fixed column cannot grow, and nothing here wrapped or clipped,
	   so content wider than its share ran into the next cell and pushed
	   the table into its own horizontal scrollbar — which also gave it a
	   stray tab stop (tabStopWhenScrolls). The three cells whose content
	   is set by the machine rather than by the user clip instead. The
	   name's cell is left alone: its own ring and the frost are children
	   of it, and `.premote` already ellipses (I-896). */
	.ptable :is(.c-state, .c-size, .c-agents, .c-disk) {
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.ptable .c-host {
		overflow-wrap: anywhere;
	}
	/* A frozen row's frost is 18px tall and sits at the row's foot, so
	   the text above it needs more than 14px of clearance to stay clear
	   of it (DESIGN-LANGUAGE, "Frost"). */
	.ptable tr[data-frost-on='row'] td {
		padding-bottom: 1.25rem;
	}
	/* Fixed widths, so a filter or a search never moves the columns:
	   Disk and the action are sized to their content, the rest share
	   what is left. */
	.ptable {
		table-layout: fixed;
	}
	/* A hidden column keeps its width in a fixed table, so it has none. */
	.ptable .c-size,
	.ptable .c-disk {
		width: 0;
	}
	/* Production's shares, with the agents' column a little wider now that
	   it says what each agent does ("claude, pi paused"). */
	.ptable .c-name {
		width: 36%;
	}
	.ptable .c-state {
		width: 26%;
	}
	.ptable .c-agents {
		width: 22%;
	}
	.ptable--host .c-name {
		width: 29%;
	}
	.ptable--host .c-state {
		width: 23%;
	}
	.ptable--host .c-host {
		width: 15%;
	}
	.ptable--host .c-agents {
		width: 20%;
	}
	@container dash (min-width: 680px) {
		.ptable .c-disk {
			width: 5.25rem;
		}
		.ptable .c-state {
			width: 24%;
		}
		.ptable--host .c-name {
			width: 26%;
		}
		.ptable--host .c-state {
			width: 21%;
		}
		.ptable--host .c-host {
			width: 14%;
		}
		.ptable--host .c-agents {
			width: 18%;
		}
	}
	@container dash (min-width: 800px) {
		.ptable .c-name {
			width: 28%;
		}
		.ptable .c-state {
			width: 21%;
		}
		.ptable .c-size {
			width: 13.5%;
		}
		.ptable .c-agents {
			width: 20%;
		}
		.ptable--host .c-name {
			width: 20%;
		}
		.ptable--host .c-state {
			width: 21%;
		}
		.ptable--host .c-host {
			width: 12%;
		}
		.ptable--host .c-size {
			width: 12.5%;
		}
		.ptable--host .c-agents {
			width: 16.5%;
		}
	}
	.ptable .c-act {
		width: 4.75rem;
		padding-left: 1.5rem;
		text-align: right;
		white-space: nowrap;
	}
	/* Restart, on a machine that stopped answering (I-1652), is wider
	   than Stop or Start. */
	.ptable--restart .c-act {
		width: 6.75rem;
	}
	.ptable td.c-act {
		padding-top: 0.6875rem;
		padding-bottom: 0;
	}
	.prow {
		position: relative;
	}
	.pname-line,
	.mrow-name {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.5rem;
		min-width: 0;
	}
	.pname {
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
		text-decoration: none;
	}
	.prow:hover .pname,
	.mrow:hover .pname {
		text-decoration: underline;
		text-decoration-color: color-mix(in srgb, currentColor 35%, transparent);
		text-underline-offset: 3px;
	}
	/* The name's link covers its row; the row's action sits above it. */
	.pname::after {
		content: '';
		position: absolute;
		inset: 0;
	}
	.pname:focus-visible {
		outline: none;
	}
	/* The row has no side padding, so the ring takes the hover fill's
	   shape, --hk-row-bleed outside it, and clears the name, the remote and
	   the action (review r1 dash-r1-3). */
	.pname:focus-visible::after {
		inset: 0 calc(-1 * var(--hk-row-bleed));
		border-radius: var(--hk-radius-sm);
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
	}
	.premote {
		display: block;
		/* Was 22rem, which is wider than the name's column below about a
		   980px container, so the ellipsis never fired and the cell
		   clipped the remote mid-character instead (I-896). */
		max-width: 100%;
		margin-top: 0.125rem;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	.state-head {
		display: inline-flex;
		align-items: center;
		gap: 0.3125rem;
		max-width: 100%;
	}
	.c-state :global(.state) {
		font-size: 0.875rem;
	}
	.sub {
		display: block;
		margin-top: 0.125rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.sub--reason {
		max-width: 14rem;
		white-space: normal;
	}
	.muted {
		color: var(--hk-text-3);
	}
	/* Always visible, above the row's link, its text flush with the
	   frame's edge like every ghost on the page. The scroll box's inset
	   (hk-table-wrap) is at least the ghost's 10px, so the pull stays inside it and the table does not scroll sideways when the
	   button takes focus. */
	.row-action {
		position: relative;
		z-index: 1;
		margin-right: -0.625rem;
	}
	/* Forced colours draw the ghost's border: keep it inside the frame. */
	@media (forced-colors: active) {
		.row-action,
		.mrow .row-action,
		.pmore .hk-btn-ghost {
			margin-inline: 0;
		}
	}
	/* ---- Band heads ----
	   A label over its rows (hk-group-label): 24px over, 8px under, and
	   the rows' own rule beneath it. */
	.band-row th {
		padding: var(--hk-s6) 0 var(--hk-s2);
		border-bottom: 0;
	}
	/* One hairline between every two rows, across bands too: the shared
	   table drops the first row's rule in each tbody, which left a band
	   with no head flush against the band above it. */
	.ptable tbody + tbody tr:first-child:not(.band-row) td {
		border-top: 1px solid var(--hk-hairline);
	}
	.ptable tbody:first-of-type .band-row th {
		padding-top: var(--hk-s4);
	}
	.band-head {
		display: block;
	}
	.mband {
		padding: var(--hk-s6) 0 var(--hk-s2);
	}
	.mband:first-child {
		padding-top: var(--hk-s2);
	}

	/* ---- Stopped rows: one line each ----
	   An account is mostly stopped machines, so a stopped row takes one
	   line: the name, and "last run" beside the state. Its remote is in
	   the name's title, and the search still finds it. */
	.ptable .prow--rest td {
		padding-top: 0.625rem;
		padding-bottom: 0.625rem;
	}
	.ptable .prow--rest td.c-act {
		padding-top: 0.375rem;
	}
	.prow--rest .premote:not(.premote--hit) {
		display: none;
	}
	/* One line where the cell has room for it. Where it does not -- the
	   Host column at a 1024 window leaves the state 147px, and "stopped
	   last run 42m ago" needs 200 -- "last run" goes under the state
	   rather than being cut to "last r...". The gap is the state's own
	   right margin, so a wrapped line starts flush with the dot. */
	.prow--rest .c-state :global(.state) {
		margin-right: 0.5rem;
	}
	.prow--rest .sub {
		display: inline;
		margin: 0;
	}
	.prow--rest .sub:not(.sub--reason) {
		white-space: nowrap;
	}

	/* ---- The toolbar: search and filter on one line, at every width ---- */
	.ptools {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s2) var(--hk-s3);
		margin-bottom: var(--hk-s4);
	}
	.pt-search {
		flex: 1 1 8.5rem;
		max-width: 18rem;
		height: 2rem;
		min-height: 2rem;
		font-size: 0.8125rem;
	}
	.pt-filter {
		flex: none;
		width: auto;
	}
	.pt-cnt {
		margin-left: 0.25rem;
		font-size: 0.75rem;
		font-weight: 400;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.pt-filter > a[aria-current='page'] .pt-cnt {
		color: var(--hk-text-2);
	}
	@media (max-width: 639.98px) {
		.pt-search {
			flex: 1 1 0;
			min-width: 6.5rem;
			max-width: none;
			padding-block: 0.25rem;
			font-size: 0.875rem;
		}
		.pt-filter > a {
			height: 1.625rem;
			min-height: 1.625rem;
			padding: 0 0.5rem;
			font-size: 0.75rem;
		}
		.pt-cnt {
			font-size: 0.6875rem;
		}
	}

	/* ---- Stacked rows (below 640px) ---- */
	.mgroup {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	/* One rule where two sections meet: right under the questions, the
	   first row leaves its top rule to the questions' last one. */
	:global(#questions) + .list:not(:has(.ptools)) .mrow:first-child {
		border-top: 0;
	}
	.mrow {
		position: relative;
		isolation: isolate;
		min-height: 3.5rem;
		padding: 0.625rem 0;
		border-top: 1px solid var(--hk-hairline);
	}
	/* The table row's hover fill (hk-table--hover), --hk-row-bleed past
	   the row on each side. It paints over the frost, which comes before
	   it, and under the text. */
	.mrow::after {
		content: '';
		position: absolute;
		inset: 0 calc(-1 * var(--hk-row-bleed));
		z-index: -1;
		border-radius: var(--hk-radius-sm);
		pointer-events: none;
	}
	@media (hover: hover) and (pointer: fine) {
		.mrow:hover::after {
			background: var(--hk-hover);
		}
	}
	.mrow .pname {
		font-size: 0.9375rem;
	}
	.mrow-line {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
	}
	.mrow-line :global(.row-action) {
		margin-block: -0.5rem;
	}
	.mrow-meta {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.125rem 0.375rem;
		margin-top: 0.125rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}
	/* A fact is one unit: "claude +1" never breaks at its space. */
	.mfact {
		white-space: nowrap;
	}
	.mrow-meta :global(.state) {
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.mrow-meta :global(.state[data-frozen]) {
		color: var(--hk-ice-ink);
	}
	.mrow-sub {
		display: flex;
		flex-wrap: wrap;
		gap: 0 0.75rem;
		margin-top: 0.25rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
	}

	/* ---- Pager / Refusal / Empty ---- */
	.pmore {
		display: flex;
		align-items: center;
		gap: var(--hk-s3);
		margin-top: var(--hk-s2);
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.pmore .hk-btn-ghost {
		margin-left: -0.625rem;
	}
	@media (forced-colors: active) {
		.pmore .hk-btn-ghost {
			margin-inline: 0;
		}
	}
	.refusal,
	.pay-banner {
		margin-bottom: var(--hk-s6);
	}
	@media (max-width: 1023.98px) {
		.pay-banner {
			display: none;
		}
	}
	.refusal-stops {
		display: flex;
		flex-wrap: wrap;
		gap: var(--hk-s2);
		margin-top: var(--hk-s2);
	}
	.empty {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s5);
	}
	/* Adjacent ruled rows share one hairline instead of drawing two stacked rules. */
	.empty > .hk-empty-row + .hk-empty-row {
		margin-top: calc(-1 * var(--hk-s5));
		border-top: 0;
	}
	.no-plan-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--hk-s2);
	}
</style>
