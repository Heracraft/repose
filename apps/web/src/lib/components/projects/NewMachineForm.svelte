<!--
  New project form inside the shared Dialog (lg). Never pushes the Projects
  list down inline. Workspace mounts this same form as its New machine
  dialog in every host (I-2624): `standalone` is the one switch for a host
  with no repose account, and `link` says where dashboard pages open.
-->
<script lang="ts">
	import { tick } from 'svelte';
	import {
		billingActivateCloudTrial,
		createProject,
		destroyProject,
		listHosts
	} from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { bytes, classMemoryGB, classVCPUs, remoteForApi } from '$lib/format';
	import { hostStateWord } from '$lib/offlinehost';
	import { sentence, waitingForHostText, capacityRefusalText } from '$lib/components/project/host';
	import { withoutBillingURL } from '$lib/refusal';
	import { parseGitHubRepo, suggestMachineSlug } from '$lib/githubRepo';
	import { wordName } from '$lib/machineName';
	import { agentsFor } from '$lib/agents';
	import { defaultClass, fits, freeGB, type PlanRoom } from '$lib/planRoom';
	import { billingStore } from '$lib/billing.svelte';
	import type { CloudTrialStatus, OwnedHost, Placement, Project } from '$lib/api/types';
	import { FEEDBACK_URL } from '$lib/links';
	import Dialog from '$lib/components/Dialog.svelte';
	import GitHubRepoField from './GitHubRepoField.svelte';
	import { dashboardLink, type DashboardLink } from './dashboardLink';
	import {
		namesBillingURL,
		preferReady,
		readyFirst,
		trialOffer,
		waitingHost,
		withoutBillingAddress
	} from './startOptions';

	let {
		open = false,
		title = 'New project',
		taken = [],
		size,
		named,
		room,
		machines = [],
		runtime,
		hostedAllowed = true,
		cloudTrial,
		returnPath = '/projects',
		standalone,
		link = dashboardLink,
		onstop,
		onsaved,
		oncancel
	}: {
		open: boolean;
		/** Dialog heading ("New project" on Dashboard, "New machine" in Workspace). */
		title?: string;
		/** The account's project names, so the name offered is a free one. */
		taken?: string[];
		/** A size or a name from the page's URL (`/projects?new&size=small`). */
		size?: string;
		named?: string;
		/** The plan's memory and what holds it, where the plan meters it (I-1612). */
		room?: PlanRoom;
		/** The account's machines, so a full host of its own names the ones
		 * running there, with a Stop each (I-1654). */
		machines?: Pick<Project, 'id' | 'name' | 'state' | 'host_id' | 'agent_default'>[];
		/** What a new machine runs (GET /me): agy is offered on erofs only (I-1762). */
		runtime?: string;
		/** Whether the plan runs machines on repose's servers (the api's hosted_allowed). */
		hostedAllowed?: boolean;
		/** GET /me's billing.cloud_trial: what a plan refusal can offer beside Billing. */
		cloudTrial?: CloudTrialStatus | null;
		/** Where GitHub connector auth returns after completing. */
		returnPath?: string;
		/** A host with no repose account behind it (a standalone
		 * repose-workspace, Desktop's demo) makes the machine itself. With this
		 * set the form asks the api nothing and leaves out what only an account
		 * has: plan room, Runs on, Agent, Keep it, the GitHub list and the
		 * clone choice. `onsaved` is not called. */
		standalone?: (body: { name: string; class: string; repo?: string }) => Promise<void>;
		/** Where a dashboard page opens; a host outside the dashboard opens it in the browser. */
		link?: DashboardLink;
		/** Stops a machine that holds the plan's memory, as its row's Stop does. */
		onstop?: (id: string) => void;
		onsaved: (p: Project) => void;
		oncancel: () => void;
	} = $props();

	const CLASSES = ['tiny', 'small', 'large', 'xl'] as const;
	const LIVES: { value: number; label: string }[] = [
		{ value: 3600, label: '1 hour' },
		{ value: 4 * 3600, label: '4 hours' },
		{ value: 12 * 3600, label: '12 hours' },
		{ value: 24 * 3600, label: '24 hours' }
	];

	const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || '';

	// svelte-ignore state_referenced_locally
	let offered = $state(named?.trim() || wordName(taken));
	// svelte-ignore state_referenced_locally
	let name = $state(offered);
	// svelte-ignore state_referenced_locally
	let nameIsOurs = $state(!named);
	// svelte-ignore state_referenced_locally
	let chosen = $state<string | undefined>(
		size && (CLASSES as readonly string[]).includes(size) ? size : undefined
	);
	function exceedsPlan(c: string): boolean {
		return !!room && classMemoryGB(c) > room.limitGB;
	}
	let cls = $derived(chosen && !exceedsPlan(chosen) ? chosen : defaultClass(room));
	let free = $derived(freeGB(room));
	let full = $derived(!!room && !fits(room, 'tiny'));
	let repo = $state('');
	let life = $state(0);
	let cloneOnStart = $state(false);
	let cloneTouched = $state(false);
	let cloneBlocked = $state(false);
	let parsedGitHub = $derived(parseGitHubRepo(repo));
	let willClone = $derived(life === 0 && Boolean(parsedGitHub) && cloneOnStart && !cloneBlocked);
	let hosts = $state<OwnedHost[]>([]);
	let hostsRead = $state(false);
	let runsOn = $state<string>('own');
	let saving = $state(false);
	let error = $state<string | undefined>(undefined);
	let agentRefused = $state(false);
	let billingRefusal = $state(false);
	let startingTrial = $state(false);
	let offer = $derived(trialOffer(cloudTrial));
	let feedbackRefusal = $state(false);
	let offerHosted = $state(false);
	let waiting = $state<Project | undefined>(undefined);
	let knownAgent = $derived(machines.find((m) => m.agent_default)?.agent_default);
	let agentChosen = $state<string | undefined>(undefined);
	let agents = $derived(agentsFor(runtime));
	let agent = $derived(
		agentChosen ?? (agents.some((a) => a.id === knownAgent) ? knownAgent : undefined) ?? 'claude'
	);
	let nameField = $state<HTMLInputElement | undefined>();

	// Reset and select the offered name each time the sheet opens.
	let wasOpen = false;
	$effect(() => {
		if (open && !wasOpen) {
			wasOpen = true;
			const nextOffered = named?.trim() || wordName(taken);
			offered = nextOffered;
			name = nextOffered;
			nameIsOurs = !named;
			chosen = size && (CLASSES as readonly string[]).includes(size) ? size : undefined;
			repo = '';
			cloneOnStart = false;
			cloneTouched = false;
			cloneBlocked = false;
			life = 0;
			error = undefined;
			agentRefused = false;
			billingRefusal = false;
			feedbackRefusal = false;
			offerHosted = false;
			waiting = undefined;
			void tick().then(() => {
				nameField?.focus();
				nameField?.select();
			});
		} else if (!open && wasOpen) {
			wasOpen = false;
		}
	});

	let runningKey = $derived(
		machines
			.filter((m) => m.state === 'running')
			.map((m) => m.id)
			.join(',')
	);
	$effect(() => {
		if (!open || standalone) return;
		void runningKey;
		listHosts({ passive: true })
			.then((all) => {
				// Online hosts lead, and a choice left on a host still waiting to
				// join moves to one that is online.
				hosts = readyFirst(all.filter((h) => h.state !== 'retired' && h.state !== 'lost'));
				runsOn = preferReady(hosts, runsOn);
				hostsRead = true;
			})
			.catch(() => (hosts = []));
	});

	function placementBody(v: string): { placement: Placement; host?: string } {
		if (v === 'own' || v === 'hosted') return { placement: v };
		return { placement: 'own', host: v };
	}
	function hostLabel(h: OwnedHost): string {
		return h.state === 'ready' ? h.name : `${h.name} · ${hostStateWord(h.state)}`;
	}
	function coresText(c: string): string {
		const cores = classVCPUs(c);
		return cores === 0.5 ? '0.5 core' : `${cores} ${cores === 1 ? 'core' : 'cores'}`;
	}

	let onOwnHost = $derived(!hostedAllowed || (hosts.length > 0 && runsOn !== 'hosted'));
	let noHost = $derived(!hostedAllowed && hostsRead && hosts.length === 0);
	let tooBig = $derived(!!room && !onOwnHost && !fits(room, cls));

	let target = $derived.by(() => {
		if (!onOwnHost) return undefined;
		if (runsOn === 'own') return hosts.length === 1 ? hosts[0] : undefined;
		return hosts.find((x) => x.id === runsOn);
	});
	// A host that has not joined yet (`registering`) can run nothing: Create
	// waits and the line under the picker says what to do.
	let hostWaiting = $derived(onOwnHost ? waitingHost(hosts, runsOn) : undefined);
	const START_FREE = 1024 * 1024 * 1024;
	let hostFull = $derived.by(() => {
		const h = target;
		if (!h || h.state !== 'ready') return '';
		if (h.room_bytes !== undefined && h.room_bytes < 2 * 1024 * 1024 * 1024)
			return `${h.name}'s running machines hold the memory it gives its machines.`;
		if (h.running_limit && h.running_projects >= h.running_limit)
			return `${h.name} is running as many machines as it can.`;
		if (h.free_mem_bytes !== undefined && h.free_mem_bytes < START_FREE)
			return `${h.name} is full.`;
		return '';
	});
	let hostRoom = $derived.by(() => {
		const h = target;
		if (!h || h.state !== 'ready' || h.free_mem_bytes === undefined) return '';
		const running = h.running_limit
			? `${h.running_projects} of ${h.running_limit} running`
			: `${h.running_projects} running`;
		if (h.room_bytes !== undefined) return `${bytes(h.room_bytes)} room · ${running}`;
		return `${bytes(h.free_mem_bytes)} free · ${running}`;
	});
	let hostRunning = $derived(
		target ? machines.filter((m) => m.host_id === target.id && m.state === 'running') : []
	);
	let hostFullNote = $derived.by(() => {
		const h = target;
		if (!h || !hostFull) return '';
		if (hostRunning.length === 0) {
			const mac = h.room_bytes !== undefined && h.room_bytes < 2 * 1024 * 1024 * 1024;
			const have = mac ? h.room_bytes : h.free_mem_bytes;
			const need = mac ? 2 * 1024 * 1024 * 1024 : START_FREE;
			if (have !== undefined)
				return `${h.name} has ${bytes(have)} free and a machine needs ${bytes(need)}. Free memory on it.`;
		}
		return hostedAllowed
			? `${hostFull} Stop a machine there, or make this one on repose's servers.`
			: `${hostFull} Stop a machine there.`;
	});

	function onRepo(v: string, meta?: { fromPicker: boolean; cloneBlocked?: boolean }) {
		repo = v;
		cloneBlocked = Boolean(meta?.cloneBlocked);
		const gh = parseGitHubRepo(v);
		if (cloneBlocked) {
			cloneOnStart = false;
		} else if (meta?.fromPicker) {
			cloneOnStart = true;
			cloneTouched = true;
		} else if (!cloneTouched) {
			cloneOnStart = Boolean(gh);
		}
		if (nameIsOurs) name = (v.trim() ? suggestMachineSlug(v, taken) : '') || offered;
	}

	async function onsubmit() {
		await create();
	}

	async function useHosted() {
		if (saving) return;
		runsOn = 'hosted';
		const took = waiting;
		waiting = undefined;
		if (took) {
			saving = true;
			try {
				await destroyProject(took.id);
			} catch (err) {
				saving = false;
				toastApiError(err, 'Could not take the waiting machine back.');
				onsaved(took);
				return;
			}
			saving = false;
		}
		await create(took ? 10 : 0);
	}

	// Starts the free trial from a plan refusal, reads the plan again and
	// sends the same form once more.
	async function startTrial() {
		if (startingTrial || saving) return;
		startingTrial = true;
		try {
			await billingActivateCloudTrial();
			await billingStore.refresh({ maxAge: 0 }).catch(() => {});
		} catch (err) {
			toastApiError(err, 'Could not start the free trial.');
			await billingStore.refresh({ maxAge: 0 }).catch(() => {});
			startingTrial = false;
			return;
		}
		startingTrial = false;
		await create();
	}

	async function create(conflictRetries = 0) {
		if (saving || startingTrial || hostFull || noHost || hostWaiting) return;
		const n = name.trim();
		if (n === '') {
			error = 'Name is required.';
			return;
		}
		error = undefined;
		agentRefused = false;
		billingRefusal = false;
		feedbackRefusal = false;
		offerHosted = false;
		saving = true;
		if (standalone) {
			try {
				const r = repo.trim();
				await standalone({ name: n, class: cls, ...(r ? { repo: r } : undefined) });
			} catch (err) {
				error = sentence(
					err instanceof Error && err.message ? err.message : 'Could not create the machine.'
				);
			} finally {
				saving = false;
			}
			return;
		}
		try {
			const remoteUrl =
				life === 0 && repo.trim() !== ''
					? (parsedGitHub?.remoteUrl ?? remoteForApi(repo))
					: undefined;
			const p = await createProject({
				name: n,
				class: cls,
				...(remoteUrl ? { remote_url: remoteUrl } : undefined),
				...(willClone ? { clone: true } : undefined),
				...(life === 0 ? undefined : { expires_in_s: life }),
				...(zone ? { tz: zone } : undefined),
				...(hosts.length === 0 ? undefined : placementBody(runsOn)),
				...(agent
					? {
							agent_default: agent,
							...(!willClone ? { start_agent: true } : undefined)
						}
					: undefined)
			});
			if (p.waiting_for_host?.hosted_allowed && runsOn === 'own') {
				waiting = p;
				return;
			}
			onsaved(p);
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict' && conflictRetries > 0) {
				saving = false;
				await new Promise((r) => setTimeout(r, 1000));
				return create(conflictRetries - 1);
			}
			if (err instanceof ApiError && err.code !== 'internal') {
				// A plan refusal, or any sentence that names the billing page by
				// its address: the address comes out and links follow.
				billingRefusal = err.code === 'payment_required' || namesBillingURL(err.message);
				agentRefused = err.detail?.reason === 'agent_not_on_base';
				const text =
					err.code === 'capacity' && err.detail?.reason === 'no_runtime_host'
						? capacityRefusalText(err)
						: errorText(err, 'Could not create the machine.');
				error = sentence(billingRefusal ? withoutBillingAddress(withoutBillingURL(text)) : text);
				if (err.code === 'capacity' && err.detail?.reason === 'no_runtime_host') {
					offerHosted =
						err.detail?.hosted_allowed === true && hosts.length > 0 && runsOn !== 'hosted';
					feedbackRefusal = !offerHosted;
				}
				if (err.detail?.reason === 'no_own_host' && hosts.length === 0) {
					hostsRead = true;
					error = undefined;
				} else if (err.detail?.reason === 'no_own_host') {
					offerHosted = err.detail?.hosted_allowed === true && runsOn === 'own';
					if (
						!offerHosted &&
						err.detail?.host_count === 1 &&
						err.detail?.host_state === 'unreachable'
					)
						error = `${error} Switch it on, or wake it from sleep.`;
				}
			} else {
				toastApiError(err, 'Could not create the machine.');
				error = 'Could not create it. Try again.';
			}
		} finally {
			saving = false;
		}
	}
</script>

<Dialog
	{open}
	{title}
	size="lg"
	{onsubmit}
	onclose={oncancel}
	autofocus={false}
	testid="new-machine-form"
>
	{#snippet footer()}
		<button type="button" class="hk-btn-ghost" onclick={oncancel}>Cancel</button>
		<button
			type="submit"
			class={tooBig ? 'hk-btn-secondary' : 'hk-btn'}
			aria-disabled={saving || startingTrial || hostFull || noHost || hostWaiting
				? 'true'
				: undefined}>{saving ? 'Creating…' : 'Create'}</button
		>
	{/snippet}

	<div class="nmstack">
		<div class="nmfield">
			<label for="nm-name" class="hk-field-label">Name</label>
			<input
				id="nm-name"
				class="hk-input nmname"
				autocomplete="off"
				spellcheck="false"
				data-autofocus
				aria-invalid={error && !agentRefused ? 'true' : undefined}
				aria-describedby={error ? 'nm-error' : undefined}
				bind:this={nameField}
				bind:value={name}
				oninput={() => (nameIsOurs = false)}
			/>
		</div>

		{#if !onOwnHost}
			<fieldset class="nmfield nmsize-group">
				<div class="nmlabel-row">
					<legend class="hk-field-label">Size</legend>
					{#if room && fits(room, cls)}
						<span class="nmhint">{free} GB of {room.limitGB} GB free</span>
					{/if}
				</div>
				<div class="nmsizes" role="radiogroup" aria-label="Size">
					{#each CLASSES as c (c)}
						{@const selected = cls === c}
						{@const disallowed = exceedsPlan(c)}
						{@const over = !disallowed && !!room && !fits(room, c)}
						<label
							class="nmsize-card"
							class:nmsize-card--on={selected}
							class:nmsize-card--over={over}
							class:nmsize-card--disabled={disallowed}
						>
							<input
								type="radio"
								name="nm-size"
								value={c}
								checked={selected}
								disabled={disallowed}
								onchange={() => {
									if (!disallowed) chosen = c;
								}}
							/>
							<span class="nmsize-name">{c}</span>
							<span class="nmsize-spec"
								>{coresText(c)} · {classMemoryGB(c)} GB{#if disallowed}
									· Plus+{/if}</span
							>
						</label>
					{/each}
				</div>
			</fieldset>
		{/if}

		{#if hosts.length > 1 || (hosts.length === 1 && hostedAllowed)}
			<div class="nmfield">
				<div class="nmlabel-row">
					<label for="nm-host" class="hk-field-label">Runs on</label>
					{#if hostRoom}<span class="nmhint">{hostRoom}</span>{/if}
				</div>
				<select id="nm-host" class="hk-select" bind:value={runsOn}>
					{#if hosts.length === 1}
						<option value="own">{hostLabel(hosts[0])}</option>
					{:else}
						<option value="own">Any of your hosts</option>
						{#each hosts as h (h.id)}
							<option value={h.id}>{hostLabel(h)}</option>
						{/each}
					{/if}
					{#if hostedAllowed}<option value="hosted">repose's servers</option>{/if}
				</select>
				{#if hostWaiting}
					<p class="nmhelp" role="status" data-testid="nm-host-waiting">
						Waiting for this host to join. Run the join command on that machine.
						<a class="hk-link" {...link('/hosts')}>Hosts</a>
					</p>
				{/if}
			</div>
		{:else if hostWaiting}
			<p class="nmhelp" role="status" data-testid="nm-host-waiting">
				Waiting for {hostWaiting.name} to join. Run the join command on that machine.
				<a class="hk-link" {...link('/hosts')}>Hosts</a>
			</p>
		{/if}

		{#if !standalone}
			<div class="nmfield">
				<label for="nm-agent" class="hk-field-label">Agent</label>
				<select id="nm-agent" class="hk-select" bind:value={() => agent, (v) => (agentChosen = v)}>
					{#each agents as a (a.id)}
						<option value={a.id}>{a.name}</option>
					{/each}
					<option value="">No agent</option>
				</select>
			</div>

			<div class="nmfield">
				<label for="nm-life" class="hk-field-label">Keep it</label>
				<select id="nm-life" class="hk-select" bind:value={life}>
					<option value={0}>Until you destroy it</option>
					{#each LIVES as l (l.value)}
						<option value={l.value}>{l.label}</option>
					{/each}
				</select>
			</div>
		{/if}

		{#if standalone}
			<div class="nmfield">
				<GitHubRepoField
					{open}
					account={false}
					value={repo}
					disabled={saving}
					onselect={(v, meta) => onRepo(v, meta)}
				/>
			</div>
		{:else if life === 0}
			<div class="nmfield">
				<GitHubRepoField
					{open}
					{link}
					value={repo}
					disabled={saving}
					onselect={(v, meta) => onRepo(v, meta)}
				/>
				{#if parsedGitHub && !cloneBlocked}
					<label class="hk-check nmrc">
						<input
							type="checkbox"
							bind:checked={cloneOnStart}
							onchange={() => (cloneTouched = true)}
							data-testid="nm-clone-repo"
						/>
						Clone this repository when the machine starts
					</label>
				{/if}
				<p id="nm-repo-help" class="nmhelp">
					{#if willClone}
						Clones <code class="hk-mono">{parsedGitHub?.fullName}</code> on first start. Start your agent
						once the machine is up.
					{:else}
						You link a local clone to this machine when you run <code class="hk-mono"
							>repose run</code
						>.
					{/if}
				</p>
			</div>
		{:else}
			<p class="nmhelp" data-testid="nm-temp-note">
				You get no snapshot on a temporary machine, and it takes no repository.
			</p>
		{/if}

		{#if room && !error && !onOwnHost && !fits(room, cls)}
			<div class="nmroom" data-testid="nm-room">
				<p>
					{full
						? `Your plan's ${room.limitGB} GB is in use. Stop a machine to make one here.`
						: `${cls === 'xl' ? 'An' : 'A'} ${cls} machine needs ${classMemoryGB(cls)} GB; ${free} GB is free.`}
				</p>
				{#if full && onstop}
					<div class="nmstops">
						{#each room.holders as h (h.id)}
							<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={() => onstop(h.id)}
								>Stop {h.name}</button
							>
						{/each}
					</div>
				{/if}
			</div>
		{/if}

		{#if hostFull && !error}
			<div class="nmroom" data-testid="nm-host-full">
				<p>{hostFullNote}</p>
				{#if (onstop && hostRunning.length > 0) || hostedAllowed}
					<div class="nmstops">
						{#if onstop}
							{#each hostRunning as m (m.id)}
								<button
									type="button"
									class="hk-btn-secondary hk-btn-sm"
									onclick={() => onstop(m.id)}>Stop {m.name}</button
								>
							{/each}
						{/if}
						{#if hostedAllowed}
							<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={useHosted}
								>Make it on repose's servers</button
							>
						{/if}
					</div>
				{/if}
			</div>
		{/if}

		{#if noHost}
			<div class="nmroom" data-testid="nm-no-host">
				<p>You have no host of your own yet.</p>
				<div class="nmstops">
					<a {...link('/hosts')} class="hk-btn-secondary hk-btn-sm">Add a Linux box or Mac mini</a>
				</div>
			</div>
		{/if}

		{#if error}
			<p id="nm-error" class="hk-field-error" data-testid="new-machine-error">
				{error}
				{#if billingRefusal}
					<a {...link('/billing')} data-testid="nm-choose-plan">Choose a plan</a>
					{#if offer === 'github'}
						<a
							{...link('/connectors/connect/github', `?return=${encodeURIComponent(returnPath)}`)}
							data-testid="nm-connect-github">No card? Connect GitHub for a free trial</a
						>
					{/if}
				{/if}
				{#if feedbackRefusal}
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- the feedback board is off-site -->
					<a href={FEEDBACK_URL}>Tell us on the feedback board</a>
				{/if}
			</p>
			{#if billingRefusal && offer === 'start'}
				<div class="nmstops">
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						data-testid="nm-start-trial"
						aria-disabled={startingTrial ? 'true' : undefined}
						onclick={startTrial}>{startingTrial ? 'Starting trial…' : 'Start free trial'}</button
					>
				</div>
			{/if}
			{#if offerHosted}
				<div class="nmstops" data-testid="nm-offer-hosted">
					<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={useHosted}
						>Make it on repose's servers</button
					>
				</div>
			{/if}
		{/if}

		{#if waiting}
			<div class="nmroom" role="status" data-testid="nm-waiting">
				<p>{waitingForHostText(waiting)}</p>
				<div class="nmstops">
					<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={useHosted}
						>Make it on repose's servers</button
					>
					<button
						type="button"
						class="hk-btn-ghost hk-btn-sm"
						onclick={() => {
							const p = waiting;
							waiting = undefined;
							if (p) onsaved(p);
						}}>Wait for it</button
					>
				</div>
			</div>
		{/if}
	</div>
</Dialog>

<style>
	.nmstack {
		display: flex;
		flex-direction: column;
		gap: 1.25rem;
	}
	.nmfield {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	.nmfield .hk-field-label {
		margin: 0;
		padding: 0;
	}
	.nmlabel-row {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.5rem;
	}
	.nmhint {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.nmname {
		font-family: var(--hk-font-mono);
	}
	.nmsizes {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: 0.5rem;
	}
	.nmsize-card {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: 0.125rem;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius);
		background: var(--hk-field);
		cursor: pointer;
		transition:
			border-color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.nmsize-card input {
		position: absolute;
		opacity: 0;
		pointer-events: none;
	}
	.nmsize-card:hover:not(.nmsize-card--disabled) {
		border-color: var(--hk-border-strong);
	}
	.nmsize-card--on {
		border-color: var(--hk-text);
		background: var(--hk-field-on);
	}
	.nmsize-card:has(input:focus-visible) {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
	}
	.nmsize-card--over:not(.nmsize-card--on) {
		opacity: 0.65;
	}
	.nmsize-card--disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}
	.nmsize-name {
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.nmsize-spec {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.nmrc {
		margin-top: 0.25rem;
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.nmroom {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
		padding: 0.75rem 0.875rem;
		border-radius: var(--hk-radius);
		background: var(--hk-surface-2);
		font-size: 0.8125rem;
		color: var(--hk-text-2);
	}
	.nmroom p {
		margin: 0;
	}
	/* The notice row is a tint, so its buttons step up from it (I-2623). */
	.nmroom :global(.hk-btn-secondary:not(:disabled, [aria-disabled='true'])) {
		background: var(--hk-field);
	}
	.nmroom :global(.hk-btn-secondary:not(:disabled, [aria-disabled='true']):hover) {
		background: var(--hk-field-on);
	}
	.nmstops {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.nmhelp {
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.45;
		color: var(--hk-text-3);
	}
</style>
