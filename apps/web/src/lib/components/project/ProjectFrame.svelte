<!--
  A project's frame, shared by its six tabs (DECISIONS I-841, I-1216): the crumb,
  the machine's name, Start or Stop, the tabs, and under them what Start or
  Stop has to say (the stop question, a refusal). The head has no status
  line (owner, council round 3): a machine runs many agents, so its state,
  size and uptime are read once, in the Overview's Machine block, and its
  agents in Agents.
  It reads the project and polls it; the tab under it reads the project
  from the context and fetches only its own data. A project that is gone
  is the 404, with a Restore when it was destroyed.
-->
<script lang="ts">
	import type { Snippet } from 'svelte';
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { listEventsPage, listHosts, restoreProject, stopProject } from '$lib/api/client';
	import { EVENT_FILTERS } from '$lib/events';
	import { ApiError } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { isTransitionalState, pollWhileVisible } from '$lib/poll';
	import { clock } from '$lib/clock.svelte';
	import { dateTime } from '$lib/format';
	import { title } from '$lib/title';
	import { diskErrorsReason, platformStopReason } from '$lib/abuse';
	import { bootFallbackReason } from '$lib/bootfail';
	import { stopWarning } from '$lib/busyAgents';
	import { notRestoredText } from '$lib/destroyed';
	import { withoutBillingURL } from '$lib/refusal';
	import PageShell from '$lib/components/PageShell.svelte';
	import ProjectTabs from '$lib/components/ProjectTabs.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { tabOf, type ProjectTab } from './tabs';
	import { splitTicks } from './ticks';
	import {
		baseDownloadText,
		errorBannerText,
		isProjectUUID,
		offlineHostText,
		ownHostName,
		sentence,
		waitingForHostText
	} from './host';
	import ErrorView from '$lib/components/ErrorView.svelte';
	import LoadState from '$lib/components/LoadState.svelte';
	import RestoreNameForm from '$lib/components/RestoreNameForm.svelte';
	import { frozenSince, restTier } from '$lib/frozen';
	import { notAnsweringText } from '$lib/answering';
	import { notFound } from '$lib/notFound.svelte';
	import { ProjectState, provideProject } from './context.svelte';
	import type { OwnedHost, PaymentRequiredReason, Project } from '$lib/api/types';

	let { id, children }: { id: string; children: Snippet } = $props();

	// svelte-ignore state_referenced_locally
	const ctx = provideProject(new ProjectState(id));

	onMount(() => {
		const stopClock = clock.use();
		const stopPoll = pollWhileVisible(ctx.refresh, {
			interval: () => (ctx.opBusy || isTransitionalState(ctx.project?.state) ? 2_500 : 10_000)
		});
		return () => {
			stopClock();
			stopPoll();
			ctx.destroy();
		};
	});

	let project = $derived(ctx.project);
	let canonicalizing = $derived(!isProjectUUID(id));
	// When opened via /projects/<slug> (ENG-432), replace the URL with the
	// canonical UUID once the project resolves, preserving sub-tabs, query, and hash.
	$effect(() => {
		if (!project || project.id === id) return;
		const slugBase = resolve('/projects/[id]', { id });
		const uuidBase = resolve('/projects/[id]', { id: project.id });
		const rest = page.url.pathname.startsWith(slugBase)
			? page.url.pathname.slice(slugBase.length)
			: '';
		// eslint-disable-next-line svelte/no-navigation-without-resolve -- uuidBase comes from resolve()
		void goto(`${uuidBase}${rest}${page.url.search}${page.url.hash}`, { replaceState: true });
	});
	let tab = $derived(tabOf(page.url.pathname, id));
	/** Each tab's body column (system.md "Widths"). The frame stays wide for
	    all seven, so the name, Stop and the tabs never move between them. */
	const TAB_COLUMN: Record<ProjectTab, 'wide' | 'list' | 'form'> = {
		Overview: 'wide',
		Browser: 'wide',
		Usage: 'wide',
		Triggers: 'list',
		Events: 'list',
		Snapshots: 'list',
		Config: 'list'
	};

	/**
	 * The account's own hosts by id, read only while this machine's host
	 * is quiet (I-1370), so the banner can name how long the Mac has been
	 * silent. Empty otherwise, so healthy pages issue no extra `/hosts` read.
	 */
	let ownHosts = $state(new Map<string, OwnedHost>());
	// Deliberately not $state: writing ownHosts must not re-trigger this
	// effect when an account owns no host.
	let hostsAsked = false;
	$effect(() => {
		if (!project?.host_unreachable) {
			if (hostsAsked) {
				hostsAsked = false;
				ownHosts = new Map();
			}
			return;
		}
		if (hostsAsked) return;
		hostsAsked = true;
		listHosts({ passive: true })
			.then((hosts) => {
				ownHosts = new Map(hosts.map((h) => [h.id, h]));
			})
			// Nothing to say: the banner still names `project.host_name` when present.
			.catch(() => {});
	});

	let errorReason = $derived(project ? errorBannerText(project) : '');
	/** The create waits for the account's host to finish installing (I-1700). */
	let waitingReason = $derived(project ? waitingForHostText(project) : '');
	/** Its host has no Ubuntu yet, and the create waits for it (I-2677). */
	let downloading = $derived(project ? baseDownloadText(project) : '');
	let abuseReason = $derived(project ? platformStopReason(project) : '');
	let diskErrors = $derived(project ? diskErrorsReason(project) : '');
	let bootReason = $derived(project ? bootFallbackReason(project) : '');
	/**
	 * Whether the Errors filter has anything for this project, read only
	 * while the error banner shows: its link opened "0 events" for a
	 * failure that records none, such as a create the host refused
	 * (review-dash P1-2, I-1654). Until it answers the link is left off.
	 */
	let errorsListed = $state(false);
	let errorsAskedFor = '';
	$effect(() => {
		if (!errorReason) {
			errorsAskedFor = '';
			errorsListed = false;
			return;
		}
		if (errorsAskedFor === errorReason) return;
		errorsAskedFor = errorReason;
		listEventsPage(id, { limit: 1, kinds: [...EVENT_FILTERS.errors] })
			.then((p) => (errorsListed = (p.total ?? p.events.length) > 0))
			.catch(() => (errorsListed = false));
	});
	/** Its guestd has been silent for about three minutes (I-1652). */
	let silent = $derived(project ? notAnsweringText(project, clock.now) : '');
	let showCapacityBanner = $derived(
		ctx.startBanner === 'capacity' &&
			(!errorReason || (ctx.capacityMessage ?? 'No capacity right now.') !== errorReason)
	);

	/**
	 * The sentence `repose stop` asks before it ends an agent's turn, or ""
	 * when nothing would be interrupted (I-614).
	 */
	let stopEnds = $derived(stopWarning(project));
	let askingStop = $state(false);

	/** The button a step under way shows in the header, waiting. */
	const WAITING: Partial<Record<Project['state'], string>> = {
		creating: 'Creating…',
		building: 'Building…',
		starting: 'Starting…',
		stopping: 'Stopping…',
		restoring: 'Restoring…',
		destroying: 'Destroying…'
	};

	async function onStart() {
		await ctx.start();
	}

	/** Restarts a running machine whose disk may be read-only after its host's
	 * disk pool filled (I-1992): stop without snapshot, then start to trigger e2fsck. */
	async function onRestartDisk() {
		if (ctx.opBusy) return;
		ctx.opBusy = 'stop';
		try {
			const { op_id } = await stopProject(id, false);
			// Hold opBusy across the await boundary so no second click slips in
			// between stop completing and start beginning.
			const stopped = await ctx.waitForOp(op_id, () => {});
			if (!stopped) {
				ctx.opBusy = undefined;
				return;
			}
			ctx.opBusy = undefined;
			const started = await ctx.start();
			if (!started) await ctx.refresh();
		} catch (err) {
			ctx.opBusy = undefined;
			toastApiError(err, 'Could not restart the project.');
		}
	}

	function onStopPressed() {
		if (ctx.opBusy) return;
		askingStop = true;
	}

	// Off by default on a temporary machine, whose snapshots go when it
	// does (ENG-69); a click is the user's choice either way.
	let snapChoice = $state<boolean | undefined>(undefined);
	let stopSnapshotFirst = $derived(snapChoice ?? !project?.expires_at);

	async function onStop() {
		if (ctx.opBusy) return;
		askingStop = false;
		ctx.opBusy = 'stop';
		try {
			const { op_id } = await stopProject(id, stopSnapshotFirst);
			void ctx.waitForOp(op_id, () => {
				ctx.opBusy = undefined;
				void ctx.refresh();
			});
		} catch (err) {
			ctx.opBusy = undefined;
			toastApiError(err, 'Could not stop the project.');
		}
	}

	/** The link a payment_required reason wants, on the billing page. */
	function refusalLink(reason?: PaymentRequiredReason): string {
		switch (reason) {
			case 'subscription_required':
				return 'Choose a plan';
			case 'plan_limit':
				return 'Upgrade';
			case 'disk_limit':
				return 'Change plan';
			case 'egress_limit':
				return 'See usage';
			case 'past_due':
				return 'Update card';
			case 'suspended':
				return 'Pay the invoice';
			default:
				return 'Billing';
		}
	}

	let goneError = $state<string | undefined>(undefined);
	let goneBusy = $state(false);

	async function restoreGone(name: string) {
		if (!ctx.gone) return;
		goneBusy = true;
		goneError = undefined;
		try {
			const res = await restoreProject({ project_id: ctx.gone.id, name });
			const left = notRestoredText(res.not_restored);
			toast.success(
				`Restoring ${res.name} from its snapshot of ${dateTime(res.snapshot_created_at)}.`,
				left ? { description: left } : undefined
			);
			await goto(resolve('/projects/[id]', { id: res.project_id }));
		} catch (err) {
			if (
				err instanceof ApiError &&
				err.code === 'conflict' &&
				err.detail?.reason === 'name_taken'
			) {
				goneError = `A project called ${String(err.detail?.name ?? name)} already exists; pick another name.`;
			} else if (err instanceof ApiError && err.code === 'invalid') {
				goneError = err.message;
			} else {
				toastApiError(err, 'Could not restore the project.');
			}
		} finally {
			goneBusy = false;
		}
	}

	// The rail marks no place current while this frame draws a 404.
	$effect(() => {
		if (!ctx.notFound) return;
		notFound.on = true;
		return () => {
			notFound.on = false;
		};
	});

	// The tab's name leads the title, then the project's: "Events ·
	// job-board · repose"; Overview is the project's name alone.
	let pageTitle = $derived(
		project
			? title(tab === 'Overview' ? project.name : `${tab} · ${project.name}`)
			: ctx.notFound
				? title('Not found')
				: title(tab === 'Overview' ? 'Project' : tab)
	);
	/** One primary a view (system.md "Buttons"): a tab with its own creating
	    action (Add trigger, Create snapshot, Config's Add secret and Apply)
	    holds it, and Start is a secondary there. */
	let headClass = $derived(
		ctx.holdPrimary || tab === 'Triggers' || tab === 'Snapshots' ? 'hk-btn-secondary' : 'hk-btn'
	);
	// Start, Restart and Wake take `headClass`; Stop and a waiting step never fill.
	$effect(() => {
		ctx.headFilled =
			headClass === 'hk-btn' &&
			!!project &&
			(project.state === 'stopped' ||
				project.state === 'error' ||
				(project.state === 'running' &&
					(!!silent || !!diskErrors || restTier(project) === 'frozen')));
	});
	let hasNotes = $derived(
		ctx.startBanner === 'payment_required' ||
			showCapacityBanner ||
			!!errorReason ||
			!!waitingReason ||
			!!downloading ||
			!!project?.host_unreachable ||
			!!abuseReason ||
			!!diskErrors ||
			!!bootReason ||
			!!silent
	);
</script>

{#snippet ticks(text: string)}{#each splitTicks(text) as part, i (i)}{#if part.code}<code
				>{part.text}</code
			>{:else}{part.text}{/if}{/each}{/snippet}

<svelte:head>
	<title>{pageTitle}</title>
</svelte:head>

<!-- One height for every state's actions (a check and Stop, or a lone
     Start), so the tabs never move with the state. -->
{#snippet headActions()}
	<div class="acts">
		{#if project?.state === 'stopped'}
			<button
				type="button"
				class="{headClass} hk-btn-sm"
				aria-disabled={ctx.opBusy ? 'true' : undefined}
				onclick={onStart}
			>
				{ctx.opBusy === 'start' ? 'Starting…' : 'Start'}
			</button>
		{:else if project?.state === 'error'}
			<!-- POST /start restarts a machine in error on its newest
			     configuration (lifecycle.md). -->
			<button
				type="button"
				class="{headClass} hk-btn-sm"
				aria-disabled={ctx.opBusy ? 'true' : undefined}
				onclick={onStart}
			>
				{ctx.opBusy === 'start' ? 'Restarting…' : 'Restart'}
			</button>
		{:else if project?.state === 'running' && (silent || diskErrors)}
			<!-- Not answering (I-1652) or read-only disk after pool full (I-1992):
			     the way back is a restart, so the header offers that. -->
			<button
				type="button"
				class="{headClass} hk-btn-sm"
				aria-disabled={ctx.opBusy ? 'true' : undefined}
				onclick={silent ? onStart : onRestartDisk}
			>
				{ctx.opBusy === 'start' || ctx.opBusy === 'stop' ? 'Restarting…' : 'Restart'}
			</button>
		{:else if project?.state === 'running'}
			{#if restTier(project) === 'frozen'}
				<button
					type="button"
					class="{headClass} hk-btn-sm"
					aria-disabled={ctx.opBusy ? 'true' : undefined}
					onclick={() => void ctx.wake()}
				>
					{ctx.opBusy === 'wake' || ctx.opBusy === 'swap' ? 'Thawing…' : 'Thaw'}
				</button>
			{/if}
			<button
				type="button"
				class="hk-btn-secondary hk-btn-sm"
				aria-disabled={ctx.opBusy ? 'true' : undefined}
				onclick={onStopPressed}
			>
				{ctx.opBusy === 'stop' ? 'Stopping…' : 'Stop'}
			</button>
		{:else if project && WAITING[project.state]}
			<!-- A step under way: the button that will come back, waiting. -->
			<button type="button" class="hk-btn-secondary hk-btn-sm" aria-disabled="true"
				>{WAITING[project.state]}</button
			>
		{/if}
	</div>
{/snippet}

{#snippet projectTabs()}
	<ProjectTabs {id} />
{/snippet}

{#if ctx.notFound}
	<ErrorView status={404} title={ctx.notCreated ? 'Not created' : 'Not found'}>
		{#if ctx.notCreated}
			<p data-testid="not-created">{ctx.notCreated}.</p>
		{:else if ctx.gone}
			<p class="gone">Destroyed {dateTime(ctx.gone.destroyed_at)}.</p>
			<div class="gone-form">
				<RestoreNameForm
					id={ctx.gone.id}
					bind:value={ctx.goneName}
					error={goneError}
					busy={goneBusy}
					autofocus={false}
					onsubmit={(n) => void restoreGone(n)}
				/>
			</div>
		{/if}
	</ErrorView>
{:else}
	<!-- The h1 stays a name while the project loads: "Loading…" as the
	     page's heading is what a screen reader announced as its title. -->
	<PageShell
		title={project?.name ?? 'Project'}
		crumbs={[{ label: 'Projects', href: resolve('/projects') }]}
		tabs={projectTabs}
		column={TAB_COLUMN[tab]}
		frozen={project ? frozenSince(project) : undefined}
		action={headActions}
	>
		{#if hasNotes}
			<div class="notes">
				{#if ctx.startBanner === 'payment_required'}
					<div
						class="hk-banner hk-banner--err"
						role="alert"
						data-testid="refusal"
						data-reason={ctx.refusal?.reason ?? 'unknown'}
					>
						<p>
							{ctx.refusal
								? withoutBillingURL(ctx.refusal.message)
								: 'A plan is needed before a machine can start.'}
							<a href={resolve('/billing')}>{refusalLink(ctx.refusal?.reason)}</a>
						</p>
						{#if ctx.refusal && (ctx.refusal.swapOptions.length > 0 || ctx.refusal.projects.length > 0)}
							<div class="refusal-stops">
								{#each ctx.refusal.swapOptions as opt (opt.key)}
									<button
										type="button"
										class="hk-btn hk-btn-sm"
										aria-disabled={ctx.opBusy ? 'true' : undefined}
										onclick={() => void ctx.swapFreezeAndOpen(opt)}
										>{ctx.opBusy === 'swap' && ctx.opBusyKey === opt.key
											? `Freezing ${opt.slugs.join(', ')}…`
											: opt.label}</button
									>
								{/each}
								{#each ctx.refusal.projects as named (named.id)}
									<button
										type="button"
										class="hk-btn-secondary hk-btn-sm"
										aria-disabled={ctx.opBusy ? 'true' : undefined}
										onclick={() => ctx.stopNamed(named)}>Stop {named.slug}</button
									>
								{/each}
							</div>
						{/if}
					</div>
				{:else if showCapacityBanner}
					<div class="hk-banner" role="status" data-testid="capacity-refusal">
						<p>{@render ticks(ctx.capacityMessage ?? 'No capacity right now.')}</p>
					</div>
				{/if}
				{#if errorReason}
					<div class="hk-banner hk-banner--err" role="alert" data-testid="last-error">
						<p>
							{@render ticks(errorReason)}
							{#if errorsListed}
								<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with a query appended -->
								<a
									href={resolve('/projects/[id]/events', { id }) + '?events_kind=errors'}
									data-testid="last-error-link">Errors</a
								>
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
							{/if}
						</p>
					</div>
				{/if}
				{#if waitingReason}
					<div class="hk-banner" role="status" data-testid="waiting-for-host">
						<p>{waitingReason}</p>
					</div>
				{/if}
				{#if downloading}
					<!-- No live region: it changes every few seconds. -->
					<div class="hk-banner hk-banner--info" data-testid="base-download">
						<p>{downloading}</p>
					</div>
				{/if}
				{#if project?.host_unreachable}
					<div class="hk-banner" role="status" data-testid="host-unreachable">
						<p>
							{#if ownHostName(project, ownHosts)}
								{offlineHostText(project, ownHosts, clock.now)}.
							{:else}
								The server running this machine is not answering.
							{/if}
						</p>
					</div>
				{/if}
				{#if silent}
					<!-- The one way back is a restart, the header's button, and it
					     costs what is in the machine's memory (I-1652, I-1658). -->
					<div class="hk-banner hk-banner--err" role="alert" data-testid="not-answering">
						<p>{silent}. Restart starts it again; what was in its memory is lost.</p>
					</div>
				{/if}
				{#if abuseReason}
					<div class="hk-banner" role="status" data-testid="abuse-stop">
						<p>{abuseReason}</p>
					</div>
				{/if}
				{#if diskErrors}
					<div class="hk-banner hk-banner--err" role="alert" data-testid="disk-errors">
						<p>{sentence(diskErrors)} Restart checks and repairs the disk.</p>
					</div>
				{/if}
				{#if bootReason}
					<div class="hk-banner" role="status" data-testid="boot-fallback">
						<p>{bootReason}</p>
					</div>
				{/if}
			</div>
		{/if}
		{#if !project && ctx.loadFailed}
			<div class="min-h-screen">
				<LoadState status="failed" onretry={ctx.refresh} error={ctx.loadError} />
			</div>
		{:else if canonicalizing}
			<div class="min-h-screen">
				<LoadState status="loading" onretry={ctx.refresh} />
			</div>
		{:else}
			{#if !project}
				<div class="min-h-screen">
					<LoadState status="loading" onretry={ctx.refresh} />
				</div>
			{/if}
			<!-- The tab mounts with the frame, so its own reads go out with the
			     project's, but it is drawn only once the header is: what it
			     paints then is new, never moved (layout shift, I-664). -->
			<div hidden={!project} class="contents">
				{@render children()}
			</div>
		{/if}
	</PageShell>

	<ConfirmDialog
		bind:open={askingStop}
		title={`Stop ${project?.slug ?? 'this machine'}?`}
		description={stopEnds ||
			`You can start ${project?.slug ?? 'this machine'} again when you need it.`}
		confirmLabel={stopEnds ? 'Stop anyway' : 'Stop'}
		cancelLabel="Keep it running"
		tone="danger"
		busy={ctx.opBusy === 'stop'}
		busyLabel="Stopping…"
		testid="confirm-stop"
		onconfirm={() => void onStop()}
		onclose={() => (askingStop = false)}
	>
		<label class="hk-check stop-snap">
			<input type="checkbox" bind:checked={() => stopSnapshotFirst, (v) => (snapChoice = v)} />
			Take a snapshot first
		</label>
	</ConfirmDialog>
{/if}

<style>
	.acts {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}
	.stop-snap {
		font-size: 0.875rem;
		color: var(--hk-text);
	}
	.notes {
		display: grid;
		gap: var(--hk-s2);
		margin-bottom: var(--hk-s6);
	}
	.notes :global(.hk-banner) {
		margin: 0;
	}
	.refusal-stops {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.gone {
		margin: 0;
	}
	.gone-form {
		margin-top: var(--hk-s4);
		max-width: var(--hk-w-form);
	}
</style>
