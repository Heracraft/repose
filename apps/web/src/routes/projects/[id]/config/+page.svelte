<script lang="ts">
	// A project's Config tab (DECISIONS I-841): the base and machine.nix
	// switches, the project's secrets, its webhook routes (I-1110), and on
	// a Nix machine the fragment with Apply in a bar at the window's foot,
	// then the revisions. The menu is gone (I-1698): an Ubuntu machine
	// installs with apt-get, and an earlier menu's entries are listed
	// read-only. The layout above holds the project and the header.
	import { onMount, onDestroy, tick } from 'svelte';
	import { beforeNavigate } from '$app/navigation';
	import { leaveAnyway, leavingAnyway } from '$lib/leave';
	import { MediaQuery } from 'svelte/reactivity';
	import { resolve } from '$app/paths';
	import {
		getConfig,
		putConfig,
		listRevisions,
		applyRevision,
		patchProject,
		getRelay,
		putRelay,
		opLogUrl,
		getOp,
		startProject,
		stopProject
	} from '$lib/api/client';
	import { toast } from 'svelte-sonner';
	import { toastApiError } from '$lib/api/toast';
	import { dateTime } from '$lib/format';
	import { menuEntries } from '$lib/menuSelection';
	import ProjectSecrets from '$lib/components/project/ProjectSecrets.svelte';
	import { useProject } from '$lib/components/project/context.svelte';
	import NixEditor from '$lib/components/NixEditor.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import type { Config, Revision } from '$lib/api/types';

	const ctx = useProject();
	const id = ctx.id;
	let project = $derived(ctx.project);
	// An erofs machine (I-1462) boots the Ubuntu base: no Nix editor, no
	// machine.nix switch, and a newer base waits for a restart (I-1490).
	let erofs = $derived(project?.guest_runtime === 'erofs');

	let config = $state<Config | undefined>(undefined);
	let revisions = $state<Revision[]>([]);
	let loadFailed = $state(false);
	let loadError = $state<string | undefined>(undefined);
	/** The revision a Re-apply was sent for, until its build starts. */
	let reapplying = $state<string | undefined>(undefined);
	let holdSaving = $state(false);
	let personalSaving = $state(false);
	let keepAwakeSaving = $state(false);
	// The agent relay (I-1786): whether this machine's agents may message
	// each other, read from its own route; undefined until it answers, and
	// on an api without the route the row stays hidden.
	let relay = $state<{ on: boolean; messages_24h: number } | undefined>(undefined);
	let relaySaving = $state(false);

	// The newest revisions show; the rest wait behind one toggle.
	const REVISIONS_SHOWN = 8;
	let allRevisions = $state(false);
	let shownRevisions = $derived(allRevisions ? revisions : revisions.slice(0, REVISIONS_SHOWN));

	// From lg the editor opens with room to write (28rem) whatever the
	// fragment's length.
	const wide = new MediaQuery('min-width: 64rem');

	// The Nix editor.
	let fragmentText = $state('');
	let nixDirty = $derived(!!config && fragmentText !== (config.fragment ?? ''));
	let nixOverrideEditable = $state(false);
	// A fragment the menu wrote stays read-only until the reader takes it
	// over, which turns that menu off (the api's "custom fragment" rule).
	let nixReadonly = $derived(!!config?.menu && !nixOverrideEditable);
	// What an earlier menu holds, installed again at every base update
	// (I-1698); an Ubuntu machine lists it and nothing more.
	let oldMenu = $derived(menuEntries(config?.menu));

	// Build/apply state.
	let applying = $state(false);
	let buildLines = $state<string[]>([]);
	let buildDone = $state(false);
	let buildError = $state<string | undefined>(undefined);
	let currentOpId = $state<string | undefined>(undefined);
	/** An op's error without the code the api stores in front of it. */
	function plainError(err: string | undefined): string {
		return (err ?? '').replace(/^menu_failed: /, '').split('\n')[0];
	}
	let eventSource: EventSource | undefined;
	let logEl = $state<HTMLPreElement | undefined>(undefined);

	function fragmentErrorLine(message: string | undefined): number | undefined {
		if (!message) return undefined;
		const m = /fragment\.nix:(\d+):/.exec(message);
		return m ? Number(m[1]) : undefined;
	}

	async function load() {
		try {
			[config, revisions] = await Promise.all([getConfig(id), listRevisions(id)]);
			fragmentText = config?.fragment ?? '';
			loadFailed = false;
		} catch (err) {
			if (!config) {
				loadFailed = true;
				loadError = loadErrorText(err, 'Could not load the config.');
			} else {
				toastApiError(err, 'Could not load the config.');
			}
		}
	}

	// The op an Apply started, kept for this tab (I-1516): a reload, or
	// back then forward, finds it and shows it again while it runs, so the
	// page never offers Apply over an install already under way.
	const opKey = `repose-config-op:${id}`;
	function rememberOp(opId: string | undefined) {
		try {
			if (opId) sessionStorage.setItem(opKey, opId);
			else sessionStorage.removeItem(opKey);
		} catch {
			// Storage refused (a private window): the page works without it.
		}
	}
	async function resumeOp() {
		let opId: string | null = null;
		try {
			opId = sessionStorage.getItem(opKey);
		} catch {
			return;
		}
		if (!opId || currentOpId) return;
		try {
			const op = await getOp(id, opId);
			if (op.state === 'running' || op.state === 'pending') {
				applying = true;
				startBuild(opId);
				return;
			}
		} catch {
			// Gone or unreadable: nothing to show again.
		}
		rememberOp(undefined);
	}

	onMount(() => {
		void load().then(resumeOp);
		void loadRelay();
		// The Apply bar holds the page's primary: the header's Start draws
		// secondary while this tab is open.
		ctx.holdPrimary = true;
		return () => (ctx.holdPrimary = false);
	});

	onDestroy(() => eventSource?.close());

	// An edit not applied yet holds a navigation away (I-578): the bar asks,
	// Stay keeps the page and Leave goes on. Closing the tab gets the
	// browser's own question.
	let dirty = $derived(!applying && nixDirty);
	let heldNavigation = $state<URL | undefined>(undefined);
	let stayButton = $state<HTMLButtonElement | undefined>(undefined);
	beforeNavigate(({ cancel, type, to }) => {
		if (!dirty || leavingAnyway()) return;
		cancel();
		if (type === 'leave' || !to) return;
		heldNavigation = to.url;
		void tick().then(() => stayButton?.focus());
	});
	async function leave() {
		const url = heldNavigation;
		heldNavigation = undefined;
		if (url) await leaveAnyway(url);
	}

	function startBuild(opId: string) {
		currentOpId = opId;
		rememberOp(opId);
		buildLines = [];
		buildDone = false;
		buildError = undefined;
		eventSource?.close();
		void (async () => {
			const url = await opLogUrl(id, opId);
			const es = new EventSource(url);
			eventSource = es;
			es.onmessage = (ev) => {
				const data = JSON.parse(ev.data) as { seq: number; line: string };
				buildLines = [...buildLines, data.line];
				queueMicrotask(() => logEl?.scrollTo(0, logEl.scrollHeight));
			};
			es.addEventListener('done', async () => {
				es.close();
				rememberOp(undefined);
				buildDone = true;
				applying = false;
				try {
					const op = await getOp(id, opId);
					if (op.state === 'error') buildError = plainError(op.error);
				} catch {
					// The revision list below still shows failed/applied.
				}
				await load();
			});
			es.onerror = () => {
				es.close();
				buildDone = true;
				applying = false;
			};
		})();
	}

	async function applyNix() {
		applying = true;
		try {
			const { op_id } = await putConfig(id, { fragment: fragmentText });
			startBuild(op_id);
		} catch (err) {
			applying = false;
			toastApiError(err, 'Could not apply the fragment.');
		}
	}

	// Disabled and relabelled while it is sent, and held with the Apply
	// buttons until the build ends, so a second click cannot start a second
	// build.
	async function reapply(rev: Revision) {
		applying = true;
		reapplying = rev.revision_id;
		try {
			const { op_id } = await applyRevision(id, rev.revision_id);
			startBuild(op_id);
		} catch (err) {
			applying = false;
			toastApiError(err, 'Could not re-apply that revision.');
		} finally {
			reapplying = undefined;
		}
	}

	function editAsNix() {
		nixOverrideEditable = true;
	}

	// The machine.nix switch (DECISIONS I-490) follows the project like the
	// hold flag; a change rebuilds the machine with or without the layer.
	async function togglePersonal(box: HTMLInputElement) {
		if (!project) return;
		const on = box.checked;
		personalSaving = true;
		try {
			ctx.set(await patchProject(id, { personal_opt_out: !on }));
			toast.success(
				on
					? 'machine.nix is on for this machine; it switches in the background.'
					: 'machine.nix is off for this machine; it switches in the background.'
			);
			revisions = await listRevisions(id);
		} catch (err) {
			box.checked = !ctx.project?.personal_opt_out;
			toastApiError(err, 'Could not change the machine.nix switch.');
		} finally {
			personalSaving = false;
		}
	}

	// Effective at once: a machine already resting is woken by the api,
	// and one that is running is not paused again while this is ticked
	// (I-818). The checkbox follows the project, as the two above it do.
	//
	// The label says pause, not awake: "paused" is the first tier of a
	// rest, the word a user reads for it everywhere else, and a machine
	// never paused is never frozen either (I-683, I-1818); "awake" asked
	// them to hold a second model of the same mechanism (I-898). The
	// wire field stays keep_awake.
	async function toggleKeepAwake(box: HTMLInputElement) {
		if (!project) return;
		const next = box.checked;
		keepAwakeSaving = true;
		try {
			project = await patchProject(id, { keep_awake: next });
		} catch (err) {
			box.checked = !!project.keep_awake;
			toastApiError(err, 'Could not change whether this machine is kept from pausing.');
		} finally {
			keepAwakeSaving = false;
		}
	}

	async function loadRelay() {
		try {
			relay = await getRelay(id);
		} catch {
			relay = undefined;
		}
	}

	// A running machine gets the switch at once, with its trigger set; a
	// stopped one at its next start (I-1786).
	async function toggleRelay(box: HTMLInputElement) {
		if (!relay) return;
		const next = box.checked;
		relaySaving = true;
		try {
			relay = await putRelay(id, next);
		} catch (err) {
			box.checked = relay.on;
			toastApiError(
				err,
				'Could not change whether the agents on this machine can message each other.'
			);
		} finally {
			relaySaving = false;
		}
	}

	// Restart for a pending base (I-1490): a running machine is stopped,
	// with no snapshot, and started; a stopped one is started. Asked
	// first, since the machine's processes end.
	let askingRestart = $state(false);
	async function restartForBase() {
		if (!project || ctx.opBusy) return;
		askingRestart = false;
		const running = project.state === 'running';
		ctx.opBusy = running ? 'stop' : 'start';
		try {
			if (running) {
				const stopped = await ctx.waitForOp((await stopProject(id, false)).op_id, () => {});
				if (!stopped) return;
				ctx.opBusy = 'start';
			}
			await ctx.waitForOp((await startProject(id)).op_id, () => {});
		} catch (err) {
			toastApiError(err, 'Could not restart the machine.');
		} finally {
			ctx.opBusy = undefined;
			void ctx.refresh();
		}
	}

	// The checkbox follows the project, not the click: on a refusal it is
	// put back to what the server holds, so it never shows a hold that
	// was not saved.
	async function toggleHold(box: HTMLInputElement) {
		if (!project) return;
		const next = box.checked;
		holdSaving = true;
		try {
			ctx.set(await patchProject(id, { hold_base_updates: next }));
		} catch (err) {
			box.checked = !!ctx.project?.hold_base_updates;
			toastApiError(err, 'Could not change the hold flag.');
		} finally {
			holdSaving = false;
		}
	}
</script>

{#if project}
	<section
		class="hk-section hk-col-form"
		aria-labelledby="cfg-machine-title"
		data-testid="config-facts"
	>
		<div class="hk-section-head">
			<h2 id="cfg-machine-title" class="hk-h2-app">Machine</h2>
		</div>

		<dl class="hk-facts">
			<div>
				<dt>Base</dt>
				<dd class="cfg-val">
					<div class="cfg-inline">
						<span class="hk-mono cfg-base">{project.base_version}</span>
						<label class="hk-check">
							<input
								type="checkbox"
								checked={project.hold_base_updates}
								disabled={holdSaving}
								onchange={(e) => void toggleHold(e.currentTarget)}
							/>
							Hold base updates
						</label>
					</div>
					{#if erofs && project.pending_base_version}
						<div class="hk-banner cbase" role="status" data-testid="pending-base">
							<p>
								Base <span class="hk-mono">{project.pending_base_version}</span> is ready and applies
								at the next restart.
							</p>
							<button
								type="button"
								class="hk-banner-action"
								aria-disabled={ctx.opBusy ? 'true' : undefined}
								onclick={() => {
									if (project?.state === 'running') askingRestart = true;
									else void restartForBase();
								}}
								>{ctx.opBusy === 'start' || ctx.opBusy === 'stop'
									? 'Restarting…'
									: 'Restart'}</button
							>
						</div>
					{/if}
				</dd>
			</div>

			{#if !erofs}
				<div>
					<dt>machine.nix</dt>
					<dd class="cfg-val">
						<div class="cfg-inline">
							<label class="hk-check">
								<input
									type="checkbox"
									checked={!project.personal_opt_out}
									disabled={personalSaving}
									onchange={(e) => void togglePersonal(e.currentTarget)}
								/>
								Use your machine.nix on this machine
							</label>
							<a class="hk-link mnix-link" href={resolve('/settings/machine-nix')}
								>Edit machine.nix</a
							>
						</div>
					</dd>
				</div>
			{/if}

			<div>
				<dt>Idle pausing</dt>
				<dd class="cfg-val">
					<label class="hk-check">
						<input
							type="checkbox"
							checked={!!project.keep_awake}
							disabled={keepAwakeSaving}
							onchange={(e) => void toggleKeepAwake(e.currentTarget)}
						/>
						Never pause this machine
					</label>
				</dd>
			</div>

			{#if erofs && relay}
				<div>
					<dt>Agent relay</dt>
					<dd class="cfg-val">
						<label class="hk-check">
							<input
								type="checkbox"
								data-testid="relay-switch"
								checked={relay.on}
								disabled={relaySaving}
								onchange={(e) => void toggleRelay(e.currentTarget)}
							/>
							Let agents on this machine message each other
						</label>
						<p class="cfg-note">
							<span data-testid="relay-count"
								>{relay.messages_24h}
								{relay.messages_24h === 1 ? 'message' : 'messages'} in the last 24 hours</span
							>
							<span aria-hidden="true">·</span>
							<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with a fragment appended -->
							<a
								class="hk-link"
								data-testid="relay-when"
								href={resolve('/docs/[slug]', { slug: 'agents' }) +
									'#agents-that-talk-to-each-other'}>When a change applies</a
							>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						</p>
					</dd>
				</div>
			{/if}

			{#if erofs && oldMenu.length}
				<div>
					<dt>Packages</dt>
					<dd class="cfg-val">
						<p class="cfg-pkg" data-testid="old-menu">
							<span class="hk-mono">{oldMenu.join(', ')}</span>
						</p>
						<p class="cfg-note">Reinstalled from your earlier menu after base updates.</p>
					</dd>
				</div>
			{/if}
		</dl>
	</section>

	<ConfirmDialog
		bind:open={askingRestart}
		title={`Restart ${project.slug}?`}
		description="Running processes end. Your files and service data stay."
		confirmLabel="Restart now"
		cancelLabel="Not now"
		tone="primary"
		busy={ctx.opBusy === 'start' || ctx.opBusy === 'stop'}
		busyLabel="Restarting…"
		onconfirm={() => void restartForBase()}
		onclose={() => (askingRestart = false)}
	/>

	<ProjectSecrets projectId={id} projectName={project?.slug} />
{/if}

{#if !erofs}
	<section class="hk-section packages" aria-labelledby="packages-title">
		<LoadState
			status={project && config ? 'ready' : loadFailed ? 'failed' : 'loading'}
			onretry={load}
			error={loadError}
		>
			{#if project && config}
				<div class="hk-section-head">
					<h2 id="packages-title" class="hk-h2-app">repose.nix</h2>
					{#if config.applied_at}
						<span class="applied">Applied {dateTime(config.applied_at)}</span>
					{/if}
				</div>

				<div class="cpanel">
					{#if nixReadonly}
						<div class="hk-banner" role="status">
							<p>The menu wrote this file. Editing it here turns that menu off.</p>
							<button type="button" class="hk-banner-action" onclick={editAsNix}>Edit as Nix</button
							>
						</div>
					{/if}
					<NixEditor
						bind:value={fragmentText}
						floor={wide.current ? '28rem' : undefined}
						readonly={nixReadonly}
						errorLine={fragmentErrorLine(buildError)}
					/>
				</div>

				{#if currentOpId}
					<section class="build" aria-labelledby="build-title">
						<h3 id="build-title" class="build-title">Build log</h3>
						<div class="hk-code">
							<pre class="hk-code-body build-log" bind:this={logEl}>{buildLines.join('\n')}</pre>
						</div>
						{#if buildDone && buildError}
							<div class="hk-banner hk-banner--err build-result" role="alert">
								<p class="build-error">{buildError}</p>
							</div>
						{:else if buildDone}
							<p class="build-ok" role="status">
								<span class="hk-dot hk-dot--on" aria-hidden="true"></span>Applied.
							</p>
						{/if}
					</section>
				{/if}

				<!-- Held to the foot of the window while the editor is in view
				     (Guide B 12.23). -->
				<div class="hk-bottom-bar cbar">
					{#if heldNavigation}
						<div class="hk-banner cguard" role="alert">
							<p>Unsaved changes. Leave this page anyway?</p>
							<span class="cguard-buttons">
								<button
									type="button"
									class="hk-btn-secondary hk-btn-sm"
									bind:this={stayButton}
									onclick={() => (heldNavigation = undefined)}>Stay</button
								>
								<button type="button" class="hk-btn-ghost hk-btn-sm" onclick={leave}>Leave</button>
							</span>
						</div>
					{/if}
					<span class="cbar-status" role="status">
						{#if applying}
							Building…
						{:else if nixReadonly}
							Written by the menu
						{:else if nixDirty && !heldNavigation}
							<span class="cbar-dirty" data-testid="unsaved">Unsaved changes</span>
						{/if}
					</span>
					<!-- The screen's primary once there is something to apply. -->
					<button
						type="button"
						class={nixDirty ? 'hk-btn' : 'hk-btn-secondary'}
						disabled={applying || nixReadonly || !nixDirty}
						onclick={applyNix}
					>
						{applying ? 'Applying…' : 'Apply'}
					</button>
				</div>
			{/if}
		</LoadState>
	</section>

	{#if project && config}
		<section class="hk-section" aria-labelledby="rev-title">
			<div class="hk-section-head">
				<h2 id="rev-title" class="hk-h2-app">Revisions</h2>
			</div>
			{#if revisions.length === 0}
				<div class="hk-empty-row"><span>No revisions yet.</span></div>
			{:else}
				<ul class="rev-list">
					{#each shownRevisions as rev (rev.revision_id)}
						{@const live = rev.status === 'applied' && rev.revision_id === config?.revision_id}
						<li class="rev">
							<span class="rev-date">{dateTime(rev.created_at)}</span>
							<span class="rev-status"
								>{#if rev.status === 'failed'}<span class="hk-dot hk-dot--err" aria-hidden="true"
									></span>{/if}{live ? 'current' : rev.status}</span
							>
							{#if rev.status !== 'building' && !live}
								<button
									type="button"
									class="hk-btn-ghost hk-btn-sm rev-apply"
									disabled={applying}
									onclick={() => reapply(rev)}
									>{reapplying === rev.revision_id ? 'Re-applying…' : 'Re-apply'}</button
								>
							{/if}
						</li>
					{/each}
				</ul>
				{#if revisions.length > REVISIONS_SHOWN}
					<button
						type="button"
						class="hk-btn-ghost hk-btn-sm revs-toggle"
						aria-expanded={allRevisions}
						onclick={() => (allRevisions = !allRevisions)}
						>{allRevisions ? 'Show fewer' : `Show all ${revisions.length}`}</button
					>
				{/if}
			{/if}
		</section>
	{/if}
{/if}

<style>
	/* ---- Machine settings: read-back facts with their switches ---- */
	.cfg-val {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s1);
	}
	.cfg-inline {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s1) var(--hk-s5);
	}
	.cfg-base {
		font-size: 0.8125rem;
		color: var(--hk-text);
	}
	.cfg-note {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.375rem;
		margin: 0;
		padding-left: 1.5rem;
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.cfg-pkg {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text);
	}
	.cfg-pkg + .cfg-note {
		padding-left: 0;
	}
	.mnix-link {
		font-size: 0.8125rem;
	}
	.cbase {
		margin: var(--hk-s2) 0 0;
	}

	/* ---- Packages ---- */
	.applied {
		font-variant-numeric: tabular-nums;
	}
	.cpanel > :global(.hk-banner) {
		margin-bottom: var(--hk-s4);
	}

	/* ---- Build ---- */
	.build {
		margin-top: var(--hk-group-gap);
	}
	.build-title {
		margin: 0 0 var(--hk-s2);
		font-family: var(--hk-font-sans);
		font-size: 0.875rem;
		font-weight: 500;
	}
	.build-log {
		height: 14rem;
		margin: 0;
		white-space: pre;
	}
	.build-result {
		margin: var(--hk-s3) 0 0;
	}
	.build-error {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
		white-space: pre-wrap;
	}
	.build-ok {
		display: flex;
		align-items: center;
		gap: var(--hk-s2);
		margin: var(--hk-s3) 0 0;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}

	/* ---- Apply bar ---- */
	.cbar-status {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.cbar-dirty {
		color: var(--hk-text);
	}
	.cguard {
		flex-basis: 100%;
		justify-content: space-between;
		margin: 0;
	}
	.cguard-buttons {
		display: flex;
		gap: 0.25rem;
	}

	/* ---- Revisions ---- */
	.rev-list {
		margin: 0;
		padding: 0;
		list-style: none;
		border-bottom: 1px solid var(--hk-hairline);
	}
	.rev {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto auto;
		align-items: center;
		gap: var(--hk-s3);
		min-height: 2.75rem;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.8125rem;
	}
	.rev-date {
		font-variant-numeric: tabular-nums;
		color: var(--hk-text);
	}
	.rev-status {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
		color: var(--hk-text-2);
	}
	.rev-apply {
		margin-right: -0.625rem;
	}
	.revs-toggle {
		margin: var(--hk-s2) 0 0 -0.625rem;
	}
	/* A thumb's 44px, the row's height unchanged. */
	@media (pointer: coarse), (max-width: 639.98px) {
		.mnix-link {
			display: inline-flex;
			align-items: center;
			min-height: 2.75rem;
			margin-block: -0.6875rem;
		}
	}
	/* Forced colours draw a ghost's border: keep it inside the frame. */
	@media (forced-colors: active) {
		.rev-apply {
			margin-inline: 0;
		}
	}
</style>
