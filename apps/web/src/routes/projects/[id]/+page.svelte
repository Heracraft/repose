<script lang="ts" module>
	import type { Revision as Rev, Samples as Smp } from '$lib/api/types';
	/**
	 * What a switch back from another tab can reuse, per project: the
	 * memory sample (a minute old at most, as the poll asks), the config
	 * revisions (read again only when the project names a new one) and the
	 * egress reading (a minute). Questions and the newest events are read
	 * on every mount.
	 */
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- a plain cache, read once per mount
	const kept = new Map<
		string,
		{
			samples?: Smp;
			samplesAt: number;
			revisions?: Rev[];
			egress?: number;
			egressAt: number;
			egressFrom?: string;
		}
	>();
	const keep = (id: string) => {
		let k = kept.get(id);
		if (!k) kept.set(id, (k = { samplesAt: 0, egressAt: 0 }));
		return k;
	};
</script>

<script lang="ts">
	// A project's Overview (DECISIONS I-841; surfaces by the owner, council
	// round 3, system.md "Surfaces"). What waits on you and the agents'
	// conversation stand on the page's ground and lead. The reference stands
	// on wells: the latest events below the conversation, and beside it one
	// well with the agents, the machine's state, size and meters, the
	// connect commands, grants, details and Destroy, the page's end on a
	// phone too. Resize opens in a Dialog and Destroy in a ConfirmDialog.
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import {
		destroyProject,
		resizeProject,
		startProject,
		stopProject,
		listRevisions,
		getSamples,
		listProjectQuestions,
		getUsage,
		patchProject,
		listEventsPage,
		listSays
	} from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { pollWhileVisible } from '$lib/poll';
	import { dateOnly, classMemoryGB, classVCPUs, unsized } from '$lib/format';
	import { billingStore } from '$lib/billing.svelte';
	import { restTier } from '$lib/frozen';
	import CommandList from '$lib/hk/CommandList.svelte';
	import LoadState from '$lib/components/LoadState.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import WaitingCard from '$lib/components/questions/WaitingCard.svelte';
	import MachineCard, { DISK_SIZES_GB } from '$lib/components/project/MachineCard.svelte';
	import AgentsCard from '$lib/components/project/AgentsCard.svelte';
	import StartAgent from '$lib/components/project/StartAgent.svelte';
	import OpenInClaude from '$lib/components/project/OpenInClaude.svelte';
	import OnboardingOverlay from '$lib/components/project/OnboardingOverlay.svelte';
	import {
		autoMode,
		browserStorage,
		dismissed,
		initialStep,
		readSeen,
		writeSeen,
		type OnboardingMode,
		type OnboardingStep
	} from '$lib/components/project/onboarding';
	import Conversation from '$lib/components/project/Conversation.svelte';
	import { AGENT_KINDS, THREAD_READ } from '$lib/thread';
	import DetailsList from '$lib/components/project/DetailsList.svelte';
	import ConnectorsCard from './ConnectorsCard.svelte';
	import LatestEvents, { LATEST_EVENTS } from '$lib/components/project/LatestEvents.svelte';
	import { useProject } from '$lib/components/project/context.svelte';
	import { destroyRefusalMessage, projectHostLabel } from '$lib/components/project/host';
	import { projectsStore } from '$lib/projects.svelte';
	import { latest, type Pt } from '$lib/usage';
	import { notAnsweringSince } from '$lib/answering';
	import type { ProjectEvent, Question, Revision, Samples, Say } from '$lib/api/types';

	const ctx = useProject();
	const id = ctx.id;
	let project = $derived(ctx.project);
	let tier = $derived(project ? restTier(project) : undefined);

	let ready = $state(false);
	let questions = $state<Question[]>([]);
	let events = $state<ProjectEvent[] | undefined>(undefined);
	let oomLatest = $state<ProjectEvent[]>([]);
	let thread = $state<{ says: Say[]; events: ProjectEvent[] }>({ says: [], events: [] });
	let attachWindow = $state<string | undefined>();
	let conversation = $state<Conversation | undefined>();
	let latestEvents = $state<LatestEvents | undefined>();
	let connectorsCard = $state<ConnectorsCard | undefined>();

	function handleQuestionClosed(q: Question) {
		if (q.state === 'answered') conversation?.watchReply();
		else void conversation?.refresh();
		void latestEvents?.refresh();
		if (q.grant) void connectorsCard?.refresh();
		void ctx.refresh();
	}
	let hostLabel = $derived(project ? projectHostLabel(project, projectsStore.list) : undefined);
	/**
	 * The lead has a block to show. WaitingCard and Conversation
	 * each draw a section or nothing (a closing line stays 8 seconds, a
	 * machine that never ran an agent has no conversation), and only they
	 * know which, so the surface is asked what it holds.
	 */
	let leadHolds = $state(true);
	function holds(el: HTMLElement) {
		const read = () => (leadHolds = !!el.querySelector(':scope > section'));
		read();
		const seen = new MutationObserver(read);
		seen.observe(el, { childList: true });
		return { destroy: () => seen.disconnect() };
	}
	const cache = keep(id);
	let revisions = $state<Revision[]>(cache.revisions ?? []);
	let samples = $state<Samples | undefined>(cache.samples);
	let samplesAt = cache.samplesAt;

	async function firstLoad() {
		const freshSamples = Date.now() - samplesAt < 55_000;
		const want = ctx.project?.config_revision_id;
		const haveRevision =
			!!cache.revisions && (!want || revisions.some((r) => r.revision_id === want));
		const [qs, ev, smp, revs, sent, replies, oom] = await Promise.all([
			listProjectQuestions(id).catch(() => [] as Question[]),
			listEventsPage(id, { limit: LATEST_EVENTS })
				.then((r) => r.events)
				.catch(() => undefined),
			freshSamples ? undefined : getSamples(id, '1h').catch(() => undefined),
			haveRevision ? revisions : listRevisions(id).catch(() => [] as Revision[]),
			listSays(id, THREAD_READ).catch(() => [] as Say[]),
			listEventsPage(id, { limit: THREAD_READ, kinds: [...AGENT_KINDS] })
				.then((r) => r.events)
				.catch(() => [] as ProjectEvent[]),
			listEventsPage(id, { limit: 1, kinds: ['oom_killed'] })
				.then((r) => r.events)
				.catch(() => [] as ProjectEvent[])
		]);
		oomLatest = oom;
		thread = { says: sent, events: replies };
		questions = qs;
		events = ev;
		revisions = revs;
		cache.revisions = revs;
		if (smp) {
			samples = smp;
			samplesAt = Date.now();
			cache.samples = smp;
			cache.samplesAt = samplesAt;
		}
		ready = true;
	}

	async function refreshSamples() {
		if (Date.now() - samplesAt < 55_000) return;
		try {
			samples = await getSamples(id, '1h');
			samplesAt = Date.now();
			cache.samples = samples;
			cache.samplesAt = samplesAt;
		} catch {
			// Machine reads "not running" until a sample arrives.
		}
	}

	onMount(() => {
		void firstLoad();
		let first = true;
		return pollWhileVisible(() => {
			if (first) {
				first = false;
				return;
			}
			return refreshSamples();
		});
	});

	let revision = $derived(revisions.find((r) => r.revision_id === project?.config_revision_id));
	$effect(() => {
		const want = project?.config_revision_id;
		if (!ready || !want || revisions.some((r) => r.revision_id === want)) return;
		void listRevisions(id)
			.then((r) => (revisions = cache.revisions = r))
			.catch(() => {});
	});

	let memNow = $derived.by(() => {
		if (project?.state !== 'running') return undefined;
		if (notAnsweringSince(project)) return undefined;
		const pts: Pt[] = (samples?.points ?? []).map((p) => ({
			t: Date.parse(p.ts),
			v: p.mem_used_bytes
		}));
		return latest(pts) ?? project.mem_used_bytes ?? undefined;
	});

	let egressGb = $state<number | undefined>(cache.egress);
	let periodStart = $derived(billingStore.info?.subscription?.period_start);
	$effect(() => {
		const from = periodStart;
		if (!from) return;
		if (cache.egressFrom === from && Date.now() - cache.egressAt < 60_000) return;
		const tomorrow = new Date(Date.now() + 86_400_000).toISOString();
		void getUsage(dateOnly(from), dateOnly(tomorrow))
			.then((days) => {
				egressGb = days.filter((d) => d.project_id === id).reduce((n, d) => n + d.egress_gb, 0);
				Object.assign(cache, { egress: egressGb, egressAt: Date.now(), egressFrom: from });
			})
			.catch(() => {});
	});

	let temporary = $derived(!!project?.expires_at);

	// ---- Onboarding overlay ----
	// A fresh machine opens it once per browser: the walkthrough until a CLI
	// has reached the machine, the Workspace nudge after. Guide, in the
	// Connect head, opens the walkthrough again.
	let guideOpen = $state(false);
	let guideMode = $state<OnboardingMode>('walkthrough');
	let guideStep = $state<OnboardingStep>(0);
	let guideAsked = false;

	function openGuide(mode: OnboardingMode) {
		guideMode = mode;
		guideStep = initialStep();
		guideOpen = true;
	}

	function closeGuide() {
		const storage = browserStorage();
		writeSeen(storage, dismissed(readSeen(storage), guideMode));
	}

	$effect(() => {
		if (guideAsked || !ready || !project) return;
		guideAsked = true;
		const mode = autoMode(project, readSeen(browserStorage()), Date.now());
		if (mode) openGuide(mode);
	});

	async function onKeep() {
		if (!project) return;
		try {
			const kept = await patchProject(project.id, { expires_at: null });
			ctx.set(kept);
			toast.success(`${kept.slug} is no longer temporary.`);
		} catch (err) {
			toastApiError(err, 'Could not keep the machine.');
		}
	}

	// ---- Resize sheet ----
	const GIB = 1024 * 1024 * 1024;
	let showResize = $state(false);
	let largerSizes = $derived(
		project ? DISK_SIZES_GB.filter((s) => s * GIB > project!.volume_bytes) : []
	);
	let resizeTo = $state<number | undefined>(undefined);
	$effect(() => {
		if (!showResize) return;
		if (largerSizes.length === 0) resizeTo = undefined;
		else if (resizeTo === undefined || !largerSizes.includes(resizeTo)) resizeTo = largerSizes[0];
	});

	const CLASSES = ['tiny', 'small', 'large', 'xl'] as const;
	let sizeTo = $state<string | undefined>(undefined);
	let askingSize = $state(false);

	function openResize() {
		resizeTo = largerSizes[0];
		sizeTo = project?.class;
		askingSize = false;
		showResize = true;
	}

	function closeResize() {
		showResize = false;
		askingSize = false;
	}

	function coresText(c: string): string {
		const n = classVCPUs(c);
		return n === 0.5 ? '0.5 core' : `${n} ${n === 1 ? 'core' : 'cores'}`;
	}

	function askSize() {
		if (!project || !sizeTo || sizeTo === project.class) return;
		if (project.state === 'running') askingSize = true;
		else if (project.state === 'stopped') void changeSize();
		else
			toast.error(
				`${project.slug} is ${project.state}; you can change its size once it is running or stopped.`
			);
	}

	async function changeSize() {
		if (!project || !sizeTo) return;
		const to = sizeTo;
		const wasRunning = project.state === 'running';
		askingSize = false;
		try {
			if (wasRunning) {
				ctx.opBusy = 'stop';
				const stopped = await ctx.waitForOp((await stopProject(id, false)).op_id, () => {});
				if (!stopped) return;
			}
			ctx.opBusy = 'resize';
			try {
				ctx.set(await patchProject(id, { class: to }));
			} catch (err) {
				if (err instanceof ApiError && err.code === 'payment_required') await ctx.refuse(err);
				else toastApiError(err, 'Could not change the size.');
			}
			if (wasRunning) {
				ctx.opBusy = 'start';
				await ctx.waitForOp((await startProject(id)).op_id, () => {});
			}
			closeResize();
		} catch (err) {
			toastApiError(err, 'Could not change the size.');
		} finally {
			ctx.opBusy = undefined;
			void ctx.refresh();
		}
	}

	async function submitResize() {
		if (!project || resizeTo === undefined || resizeTo * GIB <= project.volume_bytes) return;
		ctx.opBusy = 'resize';
		try {
			const { op_id } = await resizeProject(id, resizeTo * GIB);
			let grown = false;
			await ctx.waitForOp(op_id, () => {
				grown = true;
			});
			if (grown) await ctx.refresh();
			ctx.opBusy = undefined;
			if (grown) closeResize();
		} catch (err) {
			ctx.opBusy = undefined;
			if (err instanceof ApiError && err.code === 'payment_required') {
				await ctx.refuse(err);
				closeResize();
				return;
			}
			toastApiError(err, 'Could not resize the disk.');
		}
	}

	// ---- Destroy dialog ----
	let askingDestroy = $state(false);
	let destroyWord = $state('');
	let destroyError = $state<string | undefined>(undefined);

	function openDestroy() {
		if (ctx.opBusy) return;
		destroyWord = '';
		destroyError = undefined;
		askingDestroy = true;
	}

	function closeDestroy() {
		askingDestroy = false;
		destroyWord = '';
		destroyError = undefined;
	}

	async function onDestroy() {
		if (ctx.opBusy || !project || destroyWord.trim() !== project.slug) return;
		ctx.opBusy = 'destroy';
		destroyError = undefined;
		try {
			const res = await destroyProject(id);
			toast.success(
				temporary
					? `Destroying ${project.name}. It was temporary, so there is no snapshot to restore.`
					: res.final_snapshot_at_risk
						? `Destroying ${project.name}. ${project.host_name ? `${project.host_name}'s` : "Its host's"} disk pool is nearly full, so the final snapshot may be skipped.`
						: project.host_name
							? `Destroying ${project.name}. Its final snapshot is kept on your host ${project.host_name}; removing the host deletes it.`
							: `Destroying ${project.name}. You can restore it from Recently destroyed for 30 days.`
			);
			await goto(resolve('/projects'));
		} catch (err) {
			ctx.opBusy = undefined;
			const conflict = destroyRefusalMessage(err, project.state);
			if (conflict) {
				destroyError = conflict;
				void ctx.refresh();
				return;
			}
			if (err instanceof ApiError && err.code !== 'internal') {
				destroyError = errorText(err, 'Could not destroy the project.');
				return;
			}
			toastApiError(err, 'Could not destroy the project.');
		}
	}
</script>

{#if !project || !ready}
	<div class="min-h-screen">
		<LoadState status="loading" onretry={firstLoad} />
	</div>
{:else}
	{@const agents = project.state === 'running' && (project.signals?.agents.length ?? 0) > 0}
	{@const destroyDesc = temporary
		? 'You delete the disk and get no snapshot: this machine is temporary.'
		: project.host_name
			? `You delete the disk. Your host ${project.host_name} keeps the last snapshot until you remove the host.`
			: 'You delete the disk. We keep the last snapshot for 30 days.'}

	<div class="hk-split">
		<div class="ov-main">
			<!-- The lead, on the page's ground. -->
			<div class="ov-lead" hidden={!leadHolds} use:holds>
				<!-- What waits on you first: an agent is stopped until you answer. -->
				<WaitingCard
					projectId={id}
					pollFailures={ctx.pollFailures}
					bind:questions
					onclosed={handleQuestionClosed}
				/>

				<!-- The agents' conversation: what was said, and the next message. -->
				<Conversation
					bind:this={conversation}
					{project}
					{questions}
					initial={thread}
					pollFailures={ctx.pollFailures}
					bind:attachWindow
				/>
			</div>

			<div class="hk-well">
				<LatestEvents
					bind:this={latestEvents}
					projectId={id}
					bind:events
					pollFailures={ctx.pollFailures}
				/>
			</div>
		</div>

		<aside class="hk-aside" aria-label="Machine and connection">
			<div class="hk-well">
				{#if project.state === 'running' && (agents || project.multiplexer !== 'herdr')}
					<AgentsCard signals={project.signals} {questions} rest={tier}>
						{#snippet action()}
							{#if project.multiplexer !== 'herdr'}
								<StartAgent
									projectId={id}
									defaultAgent={project.agent_default}
									runtime={project.guest_runtime}
									onstarted={() => void ctx.refresh()}
								/>
							{/if}
						{/snippet}
					</AgentsCard>
				{/if}

				<MachineCard
					{project}
					host={hostLabel}
					memUsed={memNow}
					memTotal={samples?.memory_bytes}
					{egressGb}
					busy={!!ctx.opBusy}
					resizeOpen={showResize}
					onresizetoggle={openResize}
					oomEvents={[...oomLatest, ...(events ?? [])]}
				/>

				<section class="hk-section" aria-labelledby="connect-title">
					<div class="hk-section-head">
						<h2 id="connect-title" class="hk-h2-app">Connect</h2>
						<span class="connect-links">
							<button
								type="button"
								class="hk-link hk-link--solo guide-open"
								data-testid="onboarding-guide"
								onclick={() => openGuide('walkthrough')}>Guide</button
							>
							<a class="hk-link hk-link--solo" href={resolve('/docs/[slug]', { slug: 'install' })}
								>Install the CLI</a
							>
						</span>
					</div>
					<OpenInClaude {project} />
					<CommandList
						label="Connect"
						compact
						commands={[
							{
								command: `repose attach ${project.slug}${attachWindow ? ` -w ${attachWindow}` : ''}`,
								what: 'the repose attach command'
							},
							project.state === 'running'
								? { command: `ssh ${project.slug}.repose`, what: 'the ssh command' }
								: { command: `repose ssh ${project.slug}`, what: 'the repose ssh command' },
							{ command: `repose code ${project.slug}`, what: 'the repose code command' }
						]}
					/>
				</section>

				<ConnectorsCard bind:this={connectorsCard} projectId={id} slug={project.slug} />

				<DetailsList {project} {revision} onkeep={onKeep} />

				<!-- The page's end, on a phone too: the one action you cannot undo
			     (system.md "Buttons"). -->
				<section class="hk-section" aria-labelledby="destroy-title" data-testid="destroy-card">
					<div class="hk-section-head">
						<h2 id="destroy-title" class="hk-h2-app">Destroy</h2>
						<button
							type="button"
							id="destroy-open"
							class="hk-btn-danger hk-btn-sm"
							aria-disabled={ctx.opBusy ? 'true' : undefined}
							onclick={openDestroy}>Destroy {project.slug}…</button
						>
					</div>
					<p class="destroy-say">{destroyDesc}</p>
				</section>
			</div>
		</aside>
	</div>

	<OnboardingOverlay
		bind:open={guideOpen}
		mode={guideMode}
		bind:step={guideStep}
		slug={project.slug}
		onclose={closeGuide}
	/>

	<Dialog
		bind:open={showResize}
		title={`Resize ${project.slug}`}
		size="md"
		testid="resize-sheet"
		onclose={closeResize}
	>
		<div class="sheet-stack">
			{#if !unsized(project)}
				<form
					class="sheet-block"
					onsubmit={(e) => {
						e.preventDefault();
						askSize();
					}}
				>
					<fieldset class="size-fs">
						<legend class="hk-field-label">Machine size</legend>
						<div class="size-cards">
							{#each CLASSES as c (c)}
								<label class="size-card" class:size-card--picked={sizeTo === c}>
									<input
										type="radio"
										name="resize-class"
										value={c}
										checked={sizeTo === c}
										onchange={() => {
											sizeTo = c;
											askingSize = false;
										}}
									/>
									<span class="size-name">{c}</span>
									<span class="size-spec">{coresText(c)} · {classMemoryGB(c)} GB</span>
								</label>
							{/each}
						</div>
					</fieldset>

					{#if askingSize}
						<div class="hk-confirm" data-testid="confirm-size">
							<p>
								Changing {project.slug} from {project.class} to {sizeTo} stops every process on it, agents
								included, then starts it again.
							</p>
							<div class="hk-confirm-actions">
								<button
									type="button"
									class="hk-btn-danger hk-btn-sm"
									aria-disabled={ctx.opBusy ? 'true' : undefined}
									onclick={() => void changeSize()}>Stop, change and start</button
								>
								<button
									type="button"
									class="hk-btn-ghost hk-btn-sm"
									onclick={() => (askingSize = false)}>Keep it running</button
								>
							</div>
						</div>
					{:else}
						<div class="block-act">
							<button
								type="submit"
								class="hk-btn hk-btn-sm"
								disabled={!!ctx.opBusy || !sizeTo || sizeTo === project.class}
							>
								{ctx.opBusy === 'stop' || ctx.opBusy === 'start' ? 'Changing…' : 'Change size'}
							</button>
						</div>
					{/if}
				</form>
			{/if}

			<div class="sheet-block" class:sheet-block--sep={!unsized(project)}>
				{#if largerSizes.length === 0}
					<p class="disk-cap" data-testid="disk-largest">
						{DISK_SIZES_GB[DISK_SIZES_GB.length - 1]} GB is the largest disk size.
					</p>
				{:else}
					<form
						class="disk-form"
						onsubmit={(e) => {
							e.preventDefault();
							void submitResize();
						}}
					>
						<label for="resize-to" class="hk-field-label">Grow disk to</label>
						<div class="disk-row">
							<select id="resize-to" class="hk-select" bind:value={resizeTo}>
								{#each largerSizes as s (s)}
									<option value={s}>{s} GB</option>
								{/each}
							</select>
							<button
								type="submit"
								class="hk-btn-secondary"
								disabled={!!ctx.opBusy || resizeTo === undefined}
							>
								{ctx.opBusy === 'resize' ? 'Growing…' : 'Grow disk'}
							</button>
						</div>
						<p class="disk-cap">
							Disks only grow, up to {DISK_SIZES_GB[DISK_SIZES_GB.length - 1]} GB.
						</p>
					</form>
				{/if}
			</div>
		</div>

		{#snippet footer()}
			<button type="button" class="hk-btn-secondary" onclick={closeResize}>Done</button>
		{/snippet}
	</Dialog>

	<ConfirmDialog
		bind:open={askingDestroy}
		title={`Destroy ${project.slug}?`}
		description={destroyDesc}
		confirmLabel="Destroy"
		cancelLabel="Keep it"
		busyLabel="Destroying…"
		tone="danger"
		busy={ctx.opBusy === 'destroy'}
		disabled={!!ctx.opBusy || destroyWord.trim() !== project.slug}
		testid="confirm-destroy"
		onconfirm={() => void onDestroy()}
		onclose={closeDestroy}
	>
		<div class="destroy-confirm">
			<label for="destroy-word" class="hk-field-label">
				Type <span class="destroy-slug">{project.slug}</span> to confirm
			</label>
			<input
				id="destroy-word"
				type="text"
				class="hk-input"
				autocomplete="off"
				spellcheck="false"
				placeholder={project.slug}
				bind:value={destroyWord}
				onkeydown={(e) => {
					if (e.key === 'Enter' && destroyWord.trim() === project.slug && !ctx.opBusy) {
						e.preventDefault();
						void onDestroy();
					}
				}}
			/>
			{#if destroyError}
				<p class="hk-field-error" role="alert" data-testid="destroy-error">{destroyError}</p>
			{/if}
		</div>
	</ConfirmDialog>
{/if}

<style>
	/* The lead, then the events' well, a surface's distance apart. The
	   lead's first heading sits on the line of the aside's first heading,
	   which its well pads 24px down. */
	.ov-main {
		display: grid;
		gap: var(--hk-split-gap);
		min-width: 0;
	}
	.ov-lead {
		min-width: 0;
	}
	@media (min-width: 640px) {
		.ov-lead {
			padding-top: var(--hk-s6);
		}
	}
	.ov-lead > :global(.hk-section:first-child) {
		margin-top: 0;
	}
	.connect-links {
		display: inline-flex;
		align-items: center;
		gap: var(--hk-s3);
		font-size: 0.8125rem;
	}
	.guide-open {
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		cursor: pointer;
	}
	.destroy-say {
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	.destroy-confirm {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
	}
	.destroy-slug {
		font-family: var(--hk-font-mono);
		color: var(--hk-text);
	}

	/* ---- Resize sheet ---- */
	.sheet-stack {
		display: flex;
		flex-direction: column;
		gap: 1.25rem;
	}
	.sheet-block {
		display: flex;
		flex-direction: column;
		gap: 0.75rem;
	}
	.sheet-block--sep {
		padding-top: 1.25rem;
		border-top: 1px solid var(--hk-hairline);
	}
	.size-fs {
		margin: 0;
		padding: 0;
		border: 0;
	}
	.size-fs legend {
		margin-bottom: 0.5rem;
	}
	.size-cards {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 0.5rem;
	}
	.size-card {
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
		background: var(--hk-surface);
		cursor: pointer;
		transition:
			border-color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.size-card input {
		position: absolute;
		opacity: 0;
		pointer-events: none;
	}
	.size-card:hover {
		border-color: var(--hk-control-edge);
	}
	.size-card:has(input:focus-visible) {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
	}
	.size-card--picked {
		border-color: var(--hk-text);
		background: var(--hk-surface-2);
	}
	.size-name {
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.size-spec {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.block-act {
		display: flex;
		justify-content: flex-start;
	}
	.disk-form {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
	}
	.disk-row {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.disk-row .hk-select {
		flex: 1 1 auto;
		min-width: 0;
		font-variant-numeric: tabular-nums;
	}
	.disk-cap {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
</style>
