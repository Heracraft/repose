<!--
  New project on /projects (DECISIONS I-1602, I-1612, amending I-1354): one field
  and one button. The name is filled in and selected, so Create, or
  Enter, makes the machine at once; typing replaces it. Everything else
  has the default `repose run` gives and is shown as one line under the
  field, which opens Options: size, how long to keep it, where it runs
  (only for an account that owns a host, I-1390, I-1584) and the
  repository. A machine that runs on a host of the account's own has no
  size (I-1632), so Size is there only for repose's servers.

  `POST /projects` is what the first `repose run` in a checkout calls,
  and nothing in it sends code to a machine: a project made here is an
  empty machine, and Repository is the remote a later `repose run` in
  that checkout looks it up by, not a repository to clone (I-1354). A
  typed repository names the machine after itself while the name is
  still the one offered. The api refuses a remote beside a lifetime, so
  the field gives way to the one sentence that says why.

  The api holds the name rule, the duplicates, the plan and placement;
  its sentence is the one shown, the form keeps what was typed, and a
  refusal opens Options, where every other choice is.
-->
<script lang="ts">
	import { resolve } from '$app/paths';
	import { onMount } from 'svelte';
	import { createProject, destroyProject, listHosts } from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { bytes, classMemoryGB, classVCPUs, normalizeRemoteDisplay } from '$lib/format';
	import { hostStateWord } from '$lib/offlinehost';
	import { sentence, waitingForHostText } from '$lib/components/project/host';
	import { withoutBillingURL } from '$lib/refusal';
	import { repoName, wordName } from '$lib/machineName';
	import { agentsFor, agentName } from '$lib/agents';
	import { defaultClass, fits, freeGB, type PlanRoom } from '$lib/planRoom';
	import type { OwnedHost, Placement, Project } from '$lib/api/types';
	import { capacityRefusalText } from '$lib/components/project/host';
	import { FEEDBACK_URL } from '$lib/links';

	let {
		taken = [],
		size,
		named,
		room,
		machines = [],
		runtime,
		hostedAllowed = true,
		onstop,
		onsaved,
		oncancel
	}: {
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
		/** Whether the plan runs machines on repose's servers (the api's
		 * hosted_allowed): false on the Own hardware plan, where they are
		 * never offered, as the CLI offers them only when the api says so. */
		hostedAllowed?: boolean;
		/** Stops a machine that holds the plan's memory, as its row's Stop does. */
		onstop?: (id: string) => void;
		onsaved: (p: Project) => void;
		oncancel: () => void;
	} = $props();

	/** interfaces/README.md's classes, in the order the docs table has them. */
	const CLASSES = ['tiny', 'small', 'large', 'xl'];
	/** `repose run --temp`'s range, 10 minutes to 24 hours (I-347). */
	const LIVES: { value: number; label: string }[] = [
		{ value: 3600, label: '1 hour' },
		{ value: 4 * 3600, label: '4 hours' },
		{ value: 12 * 3600, label: '12 hours' },
		{ value: 24 * 3600, label: '24 hours' }
	];

	// This browser's zone, which is the laptop's zone for the user who is
	// at both: what the CLI sends from the laptop (I-198).
	const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || '';

	// svelte-ignore state_referenced_locally
	const offered = named?.trim() || wordName(taken);
	let name = $state(offered);
	/** The name is still the one offered, so a repository may rename it. */
	// svelte-ignore state_referenced_locally
	let nameIsOurs = $state(!named);
	// The size the user chose (Options, or the link's `size`). Until they
	// choose, it is the api's own default, which `repose run` gets, or
	// the largest class the plan has room for now when that one would be
	// refused (I-1612). It follows the plan as machines stop and start.
	// svelte-ignore state_referenced_locally
	let chosen = $state<string | undefined>(size && CLASSES.includes(size) ? size : undefined);
	let cls = $derived(chosen ?? defaultClass(room));
	let free = $derived(freeGB(room));
	/** Nothing fits beside what runs now: the form says so before Enter. */
	let full = $derived(!!room && !fits(room, 'tiny'));
	let repo = $state('');
	/** 0 keeps the machine; anything else makes it temporary. */
	let life = $state(0);
	let hosts = $state<OwnedHost[]>([]);
	/** /hosts has answered, so an empty list means no host. */
	let hostsRead = $state(false);
	/** `own` is the api's default; `hosted` is repose's servers; a host's id names that host (I-1584). */
	let runsOn = $state<string>('own');
	let options = $state(false);
	let saving = $state(false);
	let error = $state<string | undefined>(undefined);
	/** The refusal is about the agent, not the name: the Name field is not marked. */
	let agentRefused = $state(false);
	let billingRefusal = $state(false);
	/** The refusal leaves nothing to do but tell us (no_runtime_host
	 * with no other place to try): the feedback board, as the CLI says. */
	let feedbackRefusal = $state(false);
	/** The account's own host refused the create, or the create waits
	 * for it to install, and the plan runs machines on repose's servers:
	 * the form offers them instead (I-1740). */
	let offerHosted = $state(false);
	/** The create that waits for its host, while the form offers repose's
	 * servers instead of the wait (I-1740). */
	let waiting = $state<Project | undefined>(undefined);
	/** The agent the machine starts (I-1702): the one the account's
	 * machines already use, or, with none to go by, the form asks. '' is
	 * none. */
	let knownAgent = $derived(machines.find((m) => m.agent_default)?.agent_default);
	let agentChosen = $state<string | undefined>(undefined);
	let agents = $derived(agentsFor(runtime));
	let agent = $derived(
		agentChosen ?? (agents.some((a) => a.id === knownAgent) ? knownAgent : undefined) ?? 'claude'
	);
	let remoteControl = $state(false);
	let nameField = $state<HTMLInputElement | undefined>();

	onMount(() => {
		nameField?.focus();
		nameField?.select();
	});

	// A side read: an account that owns no host gets the form without
	// Runs on, and so does one whose /hosts did not answer. Read again
	// whenever the running machines change, so a Stop from the host-full
	// note clears it once the host has the room (I-1654).
	let runningKey = $derived(
		machines
			.filter((m) => m.state === 'running')
			.map((m) => m.id)
			.join(',')
	);
	$effect(() => {
		void runningKey;
		listHosts({ passive: true })
			.then((all) => {
				hosts = all.filter((h) => h.state !== 'retired' && h.state !== 'lost');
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
	function sizeLabel(c: string): string {
		const cores = classVCPUs(c);
		return `${c} · ${cores} ${cores === 1 ? 'core' : 'cores'} · ${classMemoryGB(c)} GB`;
	}

	/** It goes to a host of the account's own, where a machine has no
	 * size and shares the host's memory (I-1630, I-1632): no Size field,
	 * no size in the summary, and the plan's memory does not apply. */
	let onOwnHost = $derived(!hostedAllowed || (hosts.length > 0 && runsOn !== 'hosted'));
	/** A plan with no place but a host of its own, and no host yet: the
	 * form says so before Create, with the one way to add one, and asks
	 * no size (cr-customer P3-3). */
	let noHost = $derived(!hostedAllowed && hostsRead && hosts.length === 0);
	/** The plan would refuse this size now (I-1612). */
	let tooBig = $derived(!!room && !onOwnHost && !fits(room, cls));

	/** The one host of the account's own this would go to, when that is
	 * known before Create: the only host, or the one chosen. */
	let target = $derived.by(() => {
		if (!onOwnHost) return undefined;
		if (runsOn === 'own') return hosts.length === 1 ? hosts[0] : undefined;
		return hosts.find((x) => x.id === runsOn);
	});
	/** A machine starts on a host that shares at 1 GB free (I-1630). */
	const START_FREE = 1024 * 1024 * 1024;
	/** Why the host would refuse now, in the api's terms (I-1640, I-1630),
	 * or '' while it has room. */
	let hostFull = $derived.by(() => {
		const h = target;
		if (!h || h.state !== 'ready') return '';
		// A Mac host starts a machine against the room its
		// running machines leave, down to 2 GB (I-1666, review-dash-2 P3 8).
		if (h.room_bytes !== undefined && h.room_bytes < 2 * 1024 * 1024 * 1024)
			return `${h.name}'s running machines hold the memory it gives its machines.`;
		if (h.running_limit && h.running_projects >= h.running_limit)
			return `${h.name} is running as many machines as it can.`;
		if (h.free_mem_bytes !== undefined && h.free_mem_bytes < START_FREE)
			return `${h.name} is full.`;
		return '';
	});
	/** What the host has, for the summary: "3.2 GB free · 2 of 3 running". */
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
	/** The host-full note in full: with machines running there, stop one
	 * (or, where the plan runs machines on repose's servers, make this one
	 * there); with none, stopping frees nothing, so what it has free, what
	 * a machine needs, and to free memory on it (cr-customer P3-4). */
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

	/** Where it runs, in the summary's words; '' for an account with no host. */
	let whereWords = $derived.by(() => {
		if (hosts.length === 0) return '';
		if (runsOn === 'hosted') return "on repose's servers";
		if (runsOn === 'own')
			return hosts.length === 1 ? `on ${hostLabel(hosts[0])}` : 'on any of your hosts';
		const h = hosts.find((x) => x.id === runsOn);
		return h ? `on ${hostLabel(h)}` : '';
	});
	let summary = $derived(
		[
			onOwnHost ? '' : sizeLabel(cls),
			// The plan's room is said once: here, or in the note under
			// the line when this size does not fit (ENG-233).
			room && !onOwnHost && fits(room, cls)
				? `${free} GB of your plan's ${room.limitGB} GB free`
				: '',
			whereWords,
			hostRoom,
			agent ? `starts ${agentName(agent)}` : 'no agent',
			life === 0
				? 'kept until you destroy it'
				: `destroyed after ${LIVES.find((l) => l.value === life)?.label}`,
			life === 0 && repo.trim() ? normalizeRemoteDisplay(repo) : ''
		]
			.filter(Boolean)
			.join(' · ')
	);

	function onRepo(v: string) {
		repo = v;
		if (nameIsOurs) name = repoName(v) || offered;
	}

	async function onsubmit(event: SubmitEvent) {
		event.preventDefault();
		await create();
	}

	/** The offer taken (I-1740): the same machine on repose's servers.
	 * A create that waited for its host is taken back first, and its name
	 * is free once that destroy has gone through. */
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

	async function create(conflictRetries = 0) {
		// The host would refuse it (I-1654): Create waits until there is
		// room, or until Runs on is repose's servers (pass2-dash N2).
		if (saving || hostFull || noHost) return;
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
		try {
			const p = await createProject({
				name: n,
				class: cls,
				// The lookup form of the remote, as the CLI sends it.
				...(life === 0 && repo.trim() !== ''
					? { remote_url: normalizeRemoteDisplay(repo) }
					: undefined),
				...(life === 0 ? undefined : { expires_in_s: life }),
				...(zone ? { tz: zone } : undefined),
				...(hosts.length === 0 ? undefined : placementBody(runsOn)),
				...(agent
					? {
							agent_default: agent,
							start_agent: true,
							...(agent === 'claude' && remoteControl ? { remote_control: true } : undefined)
						}
					: undefined)
			});
			if (p.waiting_for_host?.hosted_allowed && runsOn === 'own') {
				// Still installing (I-1700): the wait, or repose's servers
				// now (I-1740).
				waiting = p;
				return;
			}
			onsaved(p);
		} catch (err) {
			if (err instanceof ApiError && err.code === 'conflict' && conflictRetries > 0) {
				// The name is still the waiting machine's while its destroy
				// runs: a second at most.
				saving = false;
				await new Promise((r) => setTimeout(r, 1000));
				return create(conflictRetries - 1);
			}
			if (err instanceof ApiError && err.code !== 'internal') {
				billingRefusal = err.code === 'payment_required';
				agentRefused = err.detail?.reason === 'agent_not_on_base';
				const text =
					err.code === 'capacity' && err.detail?.reason === 'no_runtime_host'
						? capacityRefusalText(err)
						: errorText(err, 'Could not create the machine.');
				// The api's sentence as a sentence, as the CLI prints it
				// (I-1742): it sends "your Mac mac-mini has not answered
				// for 14m", lower case and with no full stop.
				error = sentence(billingRefusal ? withoutBillingURL(text) : text);
				if (err.code === 'capacity' && err.detail?.reason === 'no_runtime_host') {
					// Repose's servers are offered only when a host of the
					// account's own is what refused and the plan runs machines
					// there; otherwise the one thing left is to tell us.
					offerHosted =
						err.detail?.hosted_allowed === true && hosts.length > 0 && runsOn !== 'hosted';
					feedbackRefusal = !offerHosted;
				}
				if (err.detail?.reason === 'no_own_host' && hosts.length === 0) {
					// No host yet: the note above says so with the way to add
					// one, so the api's sentence, which names a command, is
					// not shown as well.
					hostsRead = true;
					error = undefined;
				} else if (err.detail?.reason === 'no_own_host') {
					// Its own host refused it (I-1740): repose's servers
					// instead, where the plan runs machines there and Runs on
					// did not name the host; else the host's one action.
					offerHosted = err.detail?.hosted_allowed === true && runsOn === 'own';
					// One host, and it is offline: its one action. host_count
					// says host_state is the whole story; an older api sends
					// none, and nothing is added.
					if (
						!offerHosted &&
						err.detail?.host_count === 1 &&
						err.detail?.host_state === 'unreachable'
					)
						error = `${error} Switch it on, or wake it from sleep.`;
				}
				// Size, place and lifetime are what most refusals are about,
				// so the choices are in view next to the sentence.
				options = true;
			} else {
				toastApiError(err, 'Could not create the machine.');
				error = 'Could not create it. Try again.';
			}
		} finally {
			saving = false;
		}
	}

	function onkeydown(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			oncancel();
		}
	}
</script>

{#snippet agentSelect()}
	<select id="nm-agent" class="hk-select" bind:value={() => agent, (v) => (agentChosen = v)}>
		{#each agents as a (a.id)}
			<option value={a.id}>{a.name}</option>
		{/each}
		<option value="">No agent</option>
	</select>
{/snippet}

<section class="hk-section" aria-labelledby="nm-title">
	<h2 id="nm-title" class="hk-sr">New project</h2>
	<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
	<form class="nmform" {onsubmit} {onkeydown} data-testid="new-machine-form">
		<div class="nmrow">
			<label for="nm-name" class="hk-field-label nmlabel">Name</label>
			<input
				id="nm-name"
				class="hk-input nmname"
				autocomplete="off"
				spellcheck="false"
				aria-invalid={error && !agentRefused ? 'true' : undefined}
				aria-describedby={error ? 'nm-error' : 'nm-summary'}
				bind:this={nameField}
				bind:value={name}
				oninput={() => (nameIsOurs = false)}
			/>
			<div class="nmacts">
				<!-- Not the primary action while the plan would refuse it (ENG-233). -->
				<button
					type="submit"
					class={tooBig ? 'hk-btn-secondary' : 'hk-btn'}
					aria-disabled={saving || hostFull || noHost ? 'true' : undefined}
					>{saving ? 'Creating…' : 'Create'}</button
				>
				<button type="button" class="hk-btn-ghost" onclick={oncancel}>Cancel</button>
			</div>
		</div>

		{#if !knownAgent}
			<!-- No machine to go by, so the form asks which agent (I-1702). -->
			<div class="nmrow nmagent">
				<label for="nm-agent" class="hk-field-label nmlabel">Agent</label>
				{@render agentSelect()}
			</div>
		{/if}

		<div class="nmsummary">
			<button
				type="button"
				class="nmtoggle"
				aria-expanded={options}
				aria-controls="nm-options"
				onclick={() => (options = !options)}
			>
				<span id="nm-summary" data-testid="nm-summary">{summary}</span>
				<span class="nmmore">{options ? 'Hide options' : 'Options'}</span>
			</button>
		</div>

		{#if room && !error && !onOwnHost && !fits(room, cls)}
			<!-- The api would refuse this size by the plan (I-1612): said
			     before Enter, with the way out beside it. -->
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
			<!-- The host would refuse it (I-1654): said before Create, with
			     both ways out beside it. -->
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
			<!-- Nothing can be made until a host joins: said before Create,
			     with the dashboard's one way to add one. -->
			<div class="nmroom" data-testid="nm-no-host">
				<p>You have no host of your own yet.</p>
				<div class="nmstops">
					<a href={resolve('/settings/hosts')} class="hk-btn-secondary hk-btn-sm"
						>Add a Linux box or Mac mini</a
					>
				</div>
			</div>
		{/if}

		{#if error}
			<p id="nm-error" class="hk-field-error" data-testid="new-machine-error">
				{error}
				{#if billingRefusal}<a href={resolve('/billing')}>See your plan</a>{/if}
				{#if feedbackRefusal}
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- the feedback board is off-site -->
					<a href={FEEDBACK_URL}>Tell us on the feedback board</a>
				{/if}
			</p>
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

		{#if options}
			<div id="nm-options" class="nmoptions">
				{#if !onOwnHost}
					<div class="nmfield">
						<label for="nm-size" class="hk-field-label">Size</label>
						<select id="nm-size" class="hk-select" bind:value={() => cls, (v) => (chosen = v)}>
							{#each CLASSES as c (c)}
								<option value={c}>{sizeLabel(c)}</option>
							{/each}
						</select>
					</div>
				{/if}
				{#if knownAgent}
					<div class="nmfield">
						<label for="nm-agent" class="hk-field-label">Agent</label>
						{@render agentSelect()}
					</div>
				{/if}
				{#if agent === 'claude'}
					<div class="nmfield nmcheck">
						<label class="hk-check">
							<input type="checkbox" bind:checked={remoteControl} data-testid="nm-remote-control" />
							Remote Control, for the Claude app
						</label>
					</div>
				{/if}
				<div class="nmfield">
					<label for="nm-life" class="hk-field-label">Keep it</label>
					<select id="nm-life" class="hk-select" bind:value={life}>
						<option value={0}>Until I destroy it</option>
						{#each LIVES as l (l.value)}
							<option value={l.value}>{l.label}</option>
						{/each}
					</select>
				</div>
				{#if hosts.length > 1 || (hosts.length === 1 && hostedAllowed)}
					<div class="nmfield">
						<label for="nm-host" class="hk-field-label">Runs on</label>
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
					</div>
				{/if}
				{#if life === 0}
					<div class="nmfield nmwide">
						<label for="nm-repo" class="hk-field-label">Repository</label>
						<input
							id="nm-repo"
							class="hk-input"
							autocomplete="off"
							spellcheck="false"
							placeholder="github.com/you/todo-app"
							aria-describedby="nm-repo-help"
							value={repo}
							oninput={(e) => onRepo(e.currentTarget.value)}
						/>
						<p id="nm-repo-help" class="nmhelp">
							<code class="hk-mono">repose run</code> in your clone of this repository uses this
							machine instead of making a new one, and copies your code onto it the first time;
							after that,
							<code class="hk-mono">repose sync</code> sends changes. Nothing is cloned here.
						</p>
					</div>
				{:else}
					<p class="nmhelp nmwide" data-testid="nm-temp-note">
						A temporary machine is destroyed with no snapshot, and takes no repository.
					</p>
				{/if}
			</div>
		{/if}
	</form>
</section>

<style>
	.nmform {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
	}
	.nmrow {
		display: grid;
		grid-template-columns: 1fr;
		gap: 0.5rem;
		align-items: end;
	}
	.nmlabel {
		grid-column: 1 / -1;
		margin-bottom: -0.25rem;
	}
	.nmname {
		font-family: var(--hk-font-mono);
	}
	.nmacts {
		display: flex;
		gap: 0.5rem;
	}
	@media (min-width: 640px) {
		.nmrow {
			grid-template-columns: minmax(0, 24rem) auto;
		}
	}
	.nmsummary {
		display: flex;
	}
	/* The defaults as one line, which is also the way to change them. */
	.nmtoggle {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.25rem 0.75rem;
		padding: 0.25rem 0;
		border: 0;
		background: none;
		color: var(--hk-text-3);
		font: inherit;
		font-size: 0.8125rem;
		text-align: left;
		cursor: pointer;
	}
	.nmtoggle:hover .nmmore {
		text-decoration: underline;
		text-underline-offset: 3px;
	}
	.nmmore {
		color: var(--hk-accent);
	}
	.nmoptions {
		display: grid;
		gap: 0.75rem;
		grid-template-columns: 1fr;
		margin-top: 0.25rem;
	}
	@media (min-width: 640px) {
		.nmoptions {
			grid-template-columns: repeat(auto-fill, minmax(12rem, 1fr));
			max-width: 48rem;
		}
	}
	.nmfield {
		display: flex;
		flex-direction: column;
		gap: 0.25rem;
		min-width: 0;
	}
	.nmwide {
		grid-column: 1 / -1;
		max-width: 28rem;
	}
	/* The checkbox has no field label above it: on a row of its own it
	   neither sits in the labels' line nor wraps in a 12rem column
	   (review-dash-2 P3 10). */
	.nmcheck {
		grid-column: 1 / -1;
	}
	.nmroom {
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.nmroom p {
		margin: 0;
	}
	.nmstops {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}
	.nmhelp {
		margin: 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	@media (pointer: coarse), (max-width: 639.98px) {
		.nmtoggle {
			min-height: 2.75rem;
		}
	}
</style>
