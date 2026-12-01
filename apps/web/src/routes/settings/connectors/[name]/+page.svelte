<script lang="ts">
	// One connector (DECISIONS I-1834..I-1862): its status and the fix when it
	// is broken, the setup at the provider for a federated one, its MCP
	// tools, the projects that may use it, standing grants, its grants live
	// and past with revoke, rename, replace the token, the env default, and
	// disconnect behind a confirm. Everything `repose connectors` does, here.
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { toast } from 'svelte-sonner';
	import {
		checkConnector,
		deleteConnector,
		getConnector,
		getConnectorSetup,
		listConnectorGrants,
		listConnectorKinds,
		patchConnector,
		putConnectorProjects,
		putConnectorStanding,
		revokeProjectGrant
	} from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { dateTime } from '$lib/format';
	import { title } from '$lib/title';
	import { projectsStore } from '$lib/projects.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import CodeBlock from '$lib/hk/CodeBlock.svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import { HOW } from '$lib/connectorCopy';
	import { stateWord } from '$lib/connectorState';
	import type { Connector, ConnectorGrant, ConnectorKind, ConnectorSetup } from '$lib/api/types';

	let c = $state<Connector | undefined>(undefined);
	let grants = $state<ConnectorGrant[]>([]);
	let setup = $state<ConnectorSetup | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let checking = $state(false);
	let checkNote = $state<string | undefined>(undefined);

	let renaming = $state(false);
	let newName = $state('');
	let renameError = $state<string | undefined>(undefined);
	let replacing = $state(false);
	let newToken = $state('');
	let replaceError = $state<string | undefined>(undefined);
	let disconnecting = $state(false);
	let editing = $state(false);
	let draft = $state<Record<string, string>>({});
	let editError = $state<string | undefined>(undefined);
	let confirmDisconnect = $state(false);

	let narrow = $state(false);
	let chosen = $state<string[]>([]);
	let projectsError = $state<string | undefined>(undefined);
	let standingProject = $state('');
	let standingScope = $state('');
	let standingHours = $state(8);
	let standingError = $state<string | undefined>(undefined);

	const name = $derived(page.params.name ?? '');
	/** The kind's input labels, so a key is shown by its name, not its key. */
	let kind = $state<ConnectorKind | undefined>(undefined);
	const labelOf = (k: string) =>
		kind?.inputs.find((i) => i.name === k)?.label ?? k.replaceAll('_', ' ');
	/** The connector is gone (a link to a disconnected one) or connectors are off. */
	let gone = $state<string | undefined>(undefined);

	async function load() {
		try {
			c = await getConnector(name);
			kind = (await listConnectorKinds()).kinds.find((k) => k.kind === c?.kind);
			grants = await listConnectorGrants(name);
			if (c.method === 'federate') setup = await getConnectorSetup(name);
			narrow = c.projects.length > 0;
			chosen = [...c.projects];
			standingScope = c.scopes.find((s) => s.ready)?.name ?? '';
			loadError = undefined;
		} catch (err) {
			if (
				err instanceof ApiError &&
				(err.code === 'not_found' || err.code === 'connectors_not_enabled')
			) {
				gone =
					err.code === 'not_found'
						? `You have no connector named ${name}.`
						: 'Connectors are not on for this account yet.';
				return;
			}
			loadError = loadErrorText(err, 'Could not load the connector.');
		}
	}
	onMount(() => {
		void projectsStore.refresh(30_000);
		void load();
	});

	const projectName = (id: string) => projectsStore.list?.find((p) => p.id === id)?.name ?? id;
	let live = $derived(grants.filter((g) => g.state !== 'ended'));
	let past = $derived(grants.filter((g) => g.state === 'ended'));

	async function runCheck() {
		if (!c || checking) return;
		checking = true;
		checkNote = undefined;
		try {
			c = await checkConnector(c.name);
			toast.success(`${c.name} works.`);
		} catch (err) {
			checkNote = errorText(err, 'The check failed.');
			c = await getConnector(name).catch(() => c);
		} finally {
			checking = false;
		}
	}

	async function rename(e: SubmitEvent) {
		e.preventDefault();
		if (!c) return;
		renameError = undefined;
		try {
			const r = await patchConnector(c.name, { name: newName.trim() });
			renaming = false;
			await goto(resolve('/settings/connectors/[name]', { name: r.name }), { replaceState: true });
			c = r;
		} catch (err) {
			renameError = errorText(err, 'Could not rename it.');
		}
	}

	async function replace(e: SubmitEvent) {
		e.preventDefault();
		if (!c) return;
		replaceError = undefined;
		try {
			c = await patchConnector(c.name, { token: newToken });
			newToken = '';
			replacing = false;
			checkNote = undefined;
			toast.success('Token replaced.');
		} catch (err) {
			replaceError = errorText(err, 'Could not replace the token.');
		}
	}

	async function saveDetails(e: SubmitEvent) {
		e.preventDefault();
		if (!c) return;
		editError = undefined;
		try {
			c = await patchConnector(c.name, { inputs: draft });
			editing = false;
			if (c.method === 'federate') setup = await getConnectorSetup(c.name);
			toast.success('Saved and checked.');
		} catch (err) {
			editError = errorText(err, 'Could not save the details.');
			c = await getConnector(name).catch(() => c);
		}
	}

	async function setEnvDefault(on: boolean) {
		if (!c) return;
		try {
			c = await patchConnector(c.name, { env_default: on });
		} catch (err) {
			toastApiError(err, 'Could not change it.');
		}
	}

	/** What narrowing ends, shown before it is saved (customer review rv-web P2-1). */
	let narrowing = $state<{ grants: string[]; standing: string[] } | undefined>(undefined);

	function saveProjects() {
		if (!c) return;
		projectsError = undefined;
		if (narrow && chosen.length === 0) {
			projectsError =
				"Tick at least one project, or untick 'Only some projects may use it' to let every project use it.";
			return;
		}
		const keep = (id: string) => !narrow || chosen.includes(id);
		const ending = live.filter((g) => !keep(g.project_id)).map((g) => projectName(g.project_id));
		const pausing = c.standing
			.filter((s) => !s.paused && !keep(s.project_id))
			.map((s) => projectName(s.project_id));
		if (ending.length > 0 || pausing.length > 0) {
			narrowing = { grants: ending, standing: pausing };
			return;
		}
		void commitProjects();
	}

	async function commitProjects() {
		if (!c) return;
		narrowing = undefined;
		try {
			c = await putConnectorProjects(c.name, narrow ? chosen : []);
			grants = await listConnectorGrants(c.name);
			toast.success('Saved.');
		} catch (err) {
			projectsError = errorText(err, 'Could not save the list.');
		}
	}

	async function addStanding(e: SubmitEvent) {
		e.preventDefault();
		if (!c || !standingProject) return;
		standingError = undefined;
		const rest = c.standing.filter((s) => s.project_id !== standingProject);
		try {
			c = await putConnectorStanding(c.name, [
				...rest,
				{ project_id: standingProject, scope: standingScope, max_duration_s: standingHours * 3600 }
			]);
			standingProject = '';
		} catch (err) {
			standingError = errorText(err, 'Could not save the standing grant.');
		}
	}

	async function removeStanding(projectId: string) {
		if (!c) return;
		try {
			c = await putConnectorStanding(
				c.name,
				c.standing.filter((s) => s.project_id !== projectId)
			);
		} catch (err) {
			toastApiError(err, 'Could not remove it.');
		}
	}

	async function revoke(g: ConnectorGrant) {
		try {
			await revokeProjectGrant(g.project_id, g.id);
			grants = await listConnectorGrants(name);
		} catch (err) {
			toastApiError(err, 'Could not revoke the grant.');
		}
	}

	/** Minted tokens the provider would not revoke: the disconnect anyway confirm lists them. */
	let tokensLeft = $state<{ message: string; tokens: string[] } | undefined>(undefined);

	async function disconnect(anyway = false) {
		if (!c || disconnecting) return;
		disconnecting = true;
		try {
			await deleteConnector(c.name, anyway);
			toast.success(`Disconnected ${c.name}.`);
			await goto(resolve('/settings/connectors'));
		} catch (err) {
			if (err instanceof ApiError && err.code === 'connector_tokens_live') {
				tokensLeft = {
					message: err.message,
					tokens: (err.detail?.tokens as string[] | undefined) ?? []
				};
				grants = await listConnectorGrants(c.name).catch(() => grants);
			} else {
				toastApiError(err, 'Could not disconnect it.');
			}
		} finally {
			disconnecting = false;
		}
	}

	function hours(s: number): string {
		const h = Math.round(s / 360) / 10;
		return h === 1 ? '1 hour' : `${h} hours`;
	}

	const VIA: Record<string, string> = {
		dashboard: 'the dashboard',
		link: 'a one-tap link',
		cli: 'the CLI',
		standing: 'a standing grant'
	};
	const ENDED: Record<string, string> = {
		expired: 'expired',
		revoked: 'revoked',
		stopped: 'machine stopped',
		destroyed: 'machine destroyed',
		restored: 'machine restored',
		disconnected: 'disconnected',
		replaced: 'replaced'
	};
	// The input each kind needs per scope, for a scope not set up yet.
	const scopeInput: Record<string, string> = {
		aws: 'role_arn',
		azure: 'client_id',
		gcp: 'service_account',
		grafana: 'service_account_id'
	};
</script>

<svelte:head><title>{title(`${name} · Connectors · Settings`)}</title></svelte:head>

{#if gone}
	<section class="hk-section" data-testid="connector-gone">
		<div class="hk-empty-row">
			<h3 class="hk-empty-title">{gone}</h3>
			<a class="hk-link" href={resolve('/settings/connectors')}>All connectors</a>
		</div>
	</section>
{/if}
<LoadState
	status={c ? 'ready' : loadError ? 'failed' : gone ? 'ready' : 'loading'}
	error={loadError}
	onretry={load}
>
	{#if c}
		<section class="hk-section" aria-labelledby="cn-h">
			<div class="hk-section-head">
				<div class="title">
					<span class="icon"><ProviderIcon kind={c.kind} size={28} /></span>
					<h2 id="cn-h" class="hk-h2-app mono">{c.name}</h2>
				</div>
				<a class="hk-btn-ghost hk-btn-sm" href={resolve('/settings/connectors')}>All connectors</a>
			</div>
			{#if HOW[c.kind]}<p class="how">{HOW[c.kind]}</p>{/if}

			{#if c.status === 'broken'}
				<div
					class="hk-banner"
					class:hk-banner--err={c.status_reason !== 'setup'}
					class:hk-banner--info={c.status_reason === 'setup'}
					role="status"
					data-testid="connector-broken"
				>
					<p>
						{#if c.status_reason === 'setup' && c.kind === 'azure'}
							Not set up yet. Add the federated credentials below to each identity, wait a few
							minutes, and check again.
						{:else if c.status_reason === 'setup' && c.kind === 'gcp'}
							Not set up yet. Make the pool's provider with the commands below, and check again.
						{:else if c.status_reason === 'setup'}
							Not set up yet. Make the roles with the template below, paste their ARNs under Manage,
							Change details, and check again.
						{:else if c.status_reason === 'owner_left'}
							The GitHub account that connected this is no longer an owner of {c.inputs.account}.
							Another owner can connect it again.
						{:else if c.status_reason === 'needs_members'}
							GitHub does not let repose's app read {c.inputs.account}'s owners yet. An owner
							approves its new permissions on GitHub, then check again.
						{:else if c.method === 'federate'}
							{c.title} refused this connector's roles. Check them below, then check again.
						{:else if c.status_reason === 'check_failed'}
							The last check failed. Replace the token or check again.
						{:else}
							{c.title} refused the token. Machines cannot use this connector until you replace it.
						{/if}
					</p>
					<div class="banner-actions">
						{#if c.has_token}
							<button
								type="button"
								class="hk-btn-secondary hk-btn-sm"
								onclick={() => (replacing = true)}>Replace token</button
							>
						{/if}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							aria-disabled={checking ? 'true' : undefined}
							onclick={runCheck}>{checking ? 'Checking…' : 'Check again'}</button
						>
					</div>
				</div>
			{/if}
			{#if checkNote}<p class="hk-field-error" role="alert" data-testid="check-note">
					{checkNote}
				</p>{/if}

			<dl class="hk-facts">
				<div>
					<dt>Provider</dt>
					<dd>{c.title}</dd>
				</div>
				<div>
					<dt>Projects</dt>
					<dd data-testid="connector-reach">
						{#if c.projects.length === 0}
							Every project
						{:else}
							{c.projects.map(projectName).join(', ')}
						{/if}
					</dd>
				</div>
				<div>
					<dt>Status</dt>
					<dd>
						<span
							class="hk-badge"
							class:hk-badge--ok={c.status === 'ok'}
							class:hk-badge--err={c.status === 'broken' && c.status_reason !== 'setup'}
							class:hk-badge--info={c.status_reason === 'setup'}
							>{stateWord(c.status, c.status_reason, c.method)}</span
						>
						{#if c.checked_at}<span class="muted">checked {dateTime(c.checked_at)}</span>{/if}
						{#if c.status !== 'broken'}
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm"
								aria-disabled={checking ? 'true' : undefined}
								onclick={runCheck}>{checking ? 'Checking…' : 'Check now'}</button
							>
						{/if}
					</dd>
				</div>
				{#each Object.entries(c.inputs) as [k, v] (k)}
					<div>
						<dt>{labelOf(k)}</dt>
						<dd class="mono">{v}</dd>
					</div>
				{/each}
				{#if c.upstream_mcp}
					<div>
						<dt>MCP server</dt>
						<dd class="mono">{c.upstream_mcp}</dd>
					</div>
				{/if}
				<div>
					<dt>Tools</dt>
					<dd data-testid="connector-tools">
						{#if c.mcp_off}
							Turn on MCP in {c.title} for tools. Agents reach its API at <code>$COOLIFY_URL</code>
							until then.
						{:else}
							{c.tools.length > 0 ? c.tools.join(', ') : 'Listed once a machine has used it'}
						{/if}
					</dd>
				</div>
				{#if c.repositories && c.repositories.length > 0}
					<div>
						<dt>Repositories</dt>
						<dd data-testid="connector-repos">
							{#each c.repositories as rp (rp.name)}
								<span class="scope"
									><span class="mono">{rp.name}</span>{rp.push ? '' : ' (read only)'}</span
								>
							{/each}
						</dd>
					</div>
				{/if}
				<div>
					<dt>Scopes</dt>
					<dd>
						{#each c.scopes as s (s.name)}
							<span class="scope"
								><span class="mono">{s.name}</span>: {s.description}{s.ready
									? ''
									: ' (not set up)'}</span
							>
						{/each}
					</dd>
				</div>
			</dl>
		</section>

		{#if setup}
			<section class="hk-section" aria-labelledby="setup-h" data-testid="connector-setup">
				<div class="hk-section-head">
					<h2 id="setup-h" class="hk-h2-app">Setup in {c.title}</h2>
				</div>
				<p class="lede">
					{#if c.kind === 'azure'}
						Each scope's identity trusts only its own subject, so a viewer grant cannot act as the
						editor identity.
					{:else if c.kind === 'gcp'}
						Each scope's principal is its own subject, so a viewer grant gets only the viewer's
						roles.
					{:else}
						Each scope's role trusts only its own subject, so a viewer grant cannot take the editor
						role.
					{/if}
				</p>
				<dl class="hk-facts">
					<div>
						<dt>Identity provider</dt>
						<dd class="mono">{setup.issuer}</dd>
					</div>
					<div>
						<dt>Audience</dt>
						<dd class="mono">{setup.audience}</dd>
					</div>
					{#each setup.scopes as s (s.name)}
						<div>
							<dt>{s.name}</dt>
							<dd>
								<span class="mono sub">{s.sub}</span>
								{#if s.role_name}<span class="muted">role {s.role_name}</span>{/if}
								{#if s.client_id}<span class="muted"
										>identity <span class="mono">{s.client_id}</span></span
									>{/if}
								{#if s.principal}<span class="mono sub">{s.principal}</span>{/if}
							</dd>
						</div>
					{/each}
				</dl>
				{#if setup.template}
					<h3 class="hk-h4 tpl-h">CloudFormation template</h3>
					<p class="lede">
						Save it as a file and create a stack from it in the
						<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- an AWS console URL -->
						<a class="hk-link" href={setup.console_url} target="_blank" rel="noopener noreferrer"
							>CloudFormation console</a
						>. Then paste the role ARNs it prints under Manage, Change details, and check again.
					</p>
					<p class="dl">
						<a
							class="hk-btn-secondary hk-btn-sm"
							data-testid="template-download"
							download={`repose-${c.name}.yaml`}
							href={`data:application/x-yaml;charset=utf-8,${encodeURIComponent(setup.template)}`}
							>Download the template</a
						>
					</p>
					<CodeBlock
						code={setup.template}
						lang="text"
						title="repose-connector.yaml"
						copyLabel="Copy the template"
						maxHeight="24rem"
					/>
				{/if}
				{#if setup.commands}
					<h3 class="hk-h4 tpl-h">{setup.commands_title}</h3>
					<p class="lede">
						{#if c.kind === 'azure'}
							Run these where you are signed in to your tenant with <code>az login</code>, or add
							the same values in the
						{:else}
							Run these where you are signed in with <code>gcloud auth login</code>, or make the
							same in the
						{/if}
						<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- a cloud console URL -->
						<a class="hk-link" href={setup.console_url} target="_blank" rel="noopener noreferrer"
							>{c.kind === 'azure' ? 'Azure portal' : 'Google Cloud console'}</a
						>. Then check again.
					</p>
					<CodeBlock
						code={setup.commands}
						lang="text"
						title={c.kind === 'azure' ? 'azure-setup.sh' : 'gcp-setup.sh'}
						copyLabel="Copy the commands"
						maxHeight="24rem"
					/>
				{/if}
			</section>
		{/if}

		<section class="hk-section" aria-labelledby="grants-h">
			<div class="hk-section-head">
				<h2 id="grants-h" class="hk-h2-app">Grants</h2>
			</div>
			{#if live.length === 0}
				<div class="hk-empty-row"><h3 class="hk-empty-title">No live grants.</h3></div>
			{:else}
				<table class="hk-table list" data-testid="live-grants" aria-label="Live grants">
					<thead>
						<tr>
							<th scope="col">Project</th>
							<th scope="col">Scope</th>
							<th scope="col">Ends</th>
							<th scope="col" class="c-act"><span class="hk-sr">Revoke</span></th>
						</tr>
					</thead>
					<tbody>
						{#each live as g (g.id)}
							<tr>
								<td>{projectName(g.project_id)}{g.state === 'pending' ? ' (setting up)' : ''}</td>
								<td class="mono">{g.scope}</td>
								<td>{dateTime(g.expires_at)}</td>
								<td class="c-act"
									><button type="button" class="hk-btn-ghost hk-btn-sm" onclick={() => revoke(g)}
										>Revoke</button
									></td
								>
							</tr>
						{/each}
					</tbody>
				</table>
			{/if}
			{#if past.length > 0}
				<h3 class="hk-h4 hist-h">History</h3>
				<ul class="history" data-testid="grant-history">
					{#each past as g (g.id)}
						<li>
							<span>{projectName(g.project_id)}</span>
							<span class="mono">{g.scope}</span>
							<span class="muted"
								>{dateTime(g.starts_at)} by {VIA[g.granted_via] ?? g.granted_via}, {ENDED[
									g.end_reason ?? ''
								] ?? 'ended'}{g.ended_at ? ` ${dateTime(g.ended_at)}` : ''}</span
							>
						</li>
					{/each}
				</ul>
			{/if}
		</section>

		<section class="hk-section" aria-labelledby="projects-h">
			<div class="hk-section-head">
				<h2 id="projects-h" class="hk-h2-app">Projects</h2>
			</div>
			<label class="hk-check">
				<input type="checkbox" bind:checked={narrow} />
				<span>Only some projects may use it</span>
			</label>
			{#if narrow}
				<ul class="pick" data-testid="project-list">
					{#each projectsStore.list ?? [] as p (p.id)}
						<li>
							<label class="hk-check">
								<input
									type="checkbox"
									checked={chosen.includes(p.id)}
									onchange={(e) =>
										(chosen = e.currentTarget.checked
											? [...chosen, p.id]
											: chosen.filter((x) => x !== p.id))}
								/>
								<span>{p.name}</span>
							</label>
						</li>
					{/each}
				</ul>
			{/if}
			{#if projectsError}<p class="hk-field-error" role="alert">{projectsError}</p>{/if}
			{#if narrowing}
				<div class="hk-confirm" data-testid="confirm-narrow">
					<p>
						{#if narrowing.grants.length > 0}Live grants end now on {narrowing.grants.join(
								', '
							)}.{/if}
						{#if narrowing.standing.length > 0}Standing grants pause for {narrowing.standing.join(
								', '
							)} until you tick the project back.{/if}
					</p>
					<div class="hk-confirm-actions">
						<button type="button" class="hk-btn-danger hk-btn-sm" onclick={() => commitProjects()}
							>Save projects</button
						>
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm"
							onclick={() => (narrowing = undefined)}>Keep them</button
						>
					</div>
				</div>
			{:else}
				<div class="row-actions">
					<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={saveProjects}
						>Save projects</button
					>
				</div>
			{/if}

			<h3 class="hk-h4 sub-h">Standing grants</h3>
			<p class="lede">
				Given to the project's machine at every start, without asking, and renewed while it runs.
			</p>
			{#if c.standing.length > 0}
				<ul class="standing" data-testid="standing">
					{#each c.standing as s (s.project_id)}
						<li>
							<span class="st-what">
								<span class="st-project">{projectName(s.project_id)}</span>
								<span class="muted"
									><span class="mono">{s.scope}</span>, renewed every {hours(
										s.max_duration_s
									)}</span
								>
								{#if s.paused}<span class="muted" data-testid="standing-paused"
										>Paused: the project is off the list above</span
									>{/if}
							</span>
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm"
								onclick={() => removeStanding(s.project_id)}>Remove</button
							>
						</li>
					{/each}
				</ul>
			{/if}
			<form class="standing-form" onsubmit={addStanding}>
				<div class="sf-field">
					<label class="hk-field-label" for="st-project">Project</label>
					<select id="st-project" class="hk-select" bind:value={standingProject}>
						<option value="">Choose…</option>
						{#each (projectsStore.list ?? []).filter((p) => !narrow || chosen.includes(p.id)) as p (p.id)}
							<option value={p.id}>{p.name}</option>
						{/each}
					</select>
				</div>
				<div class="sf-field">
					<label class="hk-field-label" for="st-scope">Scope</label>
					<select
						id="st-scope"
						class="hk-select"
						bind:value={standingScope}
						disabled={c.scopes.every((s) => !s.ready)}
					>
						{#each c.scopes.filter((s) => s.ready) as s (s.name)}
							<option value={s.name}>{s.name}</option>
						{:else}
							<option value="">None set up</option>
						{/each}
					</select>
				</div>
				<div class="sf-field">
					<label class="hk-field-label" for="st-hours">Renewed every</label>
					<select id="st-hours" class="hk-select" bind:value={standingHours}>
						{#each [1, 4, 8, 12, 24] as h (h)}
							<option value={h}>{h === 1 ? '1 hour' : `${h} hours`}</option>
						{/each}
					</select>
				</div>
				<button type="submit" class="hk-btn-secondary sf-add">Add</button>
			</form>
			{#if standingError}<p class="hk-field-error" role="alert">{standingError}</p>{/if}
		</section>

		<section class="hk-section" aria-labelledby="manage-h">
			<div class="hk-section-head">
				<h2 id="manage-h" class="hk-h2-app">Manage</h2>
			</div>
			{#if c.has_env}
				<label class="hk-check">
					<input
						type="checkbox"
						checked={c.env_default}
						onchange={(e) => setEnvDefault(e.currentTarget.checked)}
						data-testid="env-default"
					/>
					<span>Default {c.title} connector for command-line tools</span>
				</label>
				<p class="hint">
					Its settings go in every shell on the machine. Unticked, another {c.title} connector of yours
					takes over, if there is one.
				</p>
			{/if}
			<div class="row-actions">
				<button
					type="button"
					class="hk-btn-secondary hk-btn-sm"
					onclick={() => {
						renaming = !renaming;
						newName = c?.name ?? '';
					}}>Rename</button
				>
				{#if c.kind === 'github'}
					<a
						class="hk-btn-secondary hk-btn-sm"
						href={resolve('/settings/connectors/connect/github')}>Change repositories</a
					>
				{:else}
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						onclick={() => {
							editing = !editing;
							draft = { ...(c?.inputs ?? {}) };
						}}>Change details</button
					>
				{/if}
				{#if c.has_token}
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						onclick={() => (replacing = !replacing)}>Replace token</button
					>
				{/if}
				<button
					type="button"
					class="hk-btn-ghost hk-btn-sm danger"
					onclick={() => (confirmDisconnect = true)}>Disconnect…</button
				>
			</div>
			{#if renaming}
				<form class="inline-form" onsubmit={rename}>
					<label class="hk-sr" for="cn-rename">New name</label>
					<input id="cn-rename" class="hk-input mono" bind:value={newName} autocomplete="off" />
					<button type="submit" class="hk-btn-secondary hk-btn-sm">Save</button>
				</form>
				{#if renameError}<p class="hk-field-error" role="alert">{renameError}</p>{/if}
			{/if}
			{#if editing}
				<form class="details" onsubmit={saveDetails} data-testid="details-form">
					{#each Object.keys(draft).concat(c.scopes
							// GCP's scopes are always ready; its optional service
							// account per scope can still be added
							.filter((s) => !s.ready || c?.kind === 'gcp')
							.map((s) => `${s.name}_${scopeInput[c?.kind ?? ''] ?? 'service_account_id'}`)
							.filter((k) => !(k in draft))) as k (k)}
						<label class="hk-field-label" for={`d-${k}`}>{labelOf(k)}</label>
						<input
							id={`d-${k}`}
							class="hk-input mono"
							bind:value={draft[k]}
							autocomplete="off"
							spellcheck="false"
							disabled={k === 'url' && c.has_token}
						/>
					{/each}
					<div>
						<button type="submit" class="hk-btn-secondary hk-btn-sm">Save and check</button>
					</div>
				</form>
				{#if editError}<p class="hk-field-error" role="alert">{editError}</p>{/if}
			{/if}
			{#if replacing}
				<form class="inline-form" onsubmit={replace} data-testid="replace-form">
					<label class="hk-sr" for="cn-token">New token</label>
					<input
						id="cn-token"
						class="hk-input mono"
						type="password"
						placeholder="New token"
						bind:value={newToken}
						autocomplete="off"
					/>
					<button type="submit" class="hk-btn-secondary hk-btn-sm">Replace</button>
				</form>
				{#if replaceError}<p class="hk-field-error" role="alert">{replaceError}</p>{/if}
			{/if}
			{#if confirmDisconnect}
				<div class="hk-confirm" data-testid="confirm-disconnect">
					<p>
						Disconnect <code>{c.name}</code>? Every grant ends now and agents lose its MCP server at
						their next start.
					</p>
					{#if tokensLeft}
						<p class="hk-field-error" role="alert" data-testid="tokens-left">
							{tokensLeft.message}
						</p>
					{/if}
					<div class="hk-confirm-actions">
						{#if tokensLeft}
							<button
								type="button"
								class="hk-btn-danger hk-btn-sm"
								aria-disabled={disconnecting ? 'true' : undefined}
								onclick={() => disconnect(true)}
								>{disconnecting ? 'Disconnecting…' : 'Disconnect anyway'}</button
							>
						{:else}
							<button
								type="button"
								class="hk-btn-danger hk-btn-sm"
								aria-disabled={disconnecting ? 'true' : undefined}
								onclick={() => disconnect()}
								>{disconnecting ? 'Disconnecting…' : 'Disconnect'}</button
							>
						{/if}
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm"
							onclick={() => (confirmDisconnect = false)}>Keep it</button
						>
					</div>
				</div>
			{/if}
		</section>
	{/if}
</LoadState>

<style>
	.hk-section-head:has(.title) {
		align-items: center;
	}
	.title {
		display: flex;
		align-items: center;
		gap: 0.75rem;
		min-width: 0;
	}
	.title h2 {
		overflow-wrap: anywhere;
	}
	.icon {
		display: grid;
		place-items: center;
		width: 2.75rem;
		height: 2.75rem;
		flex: none;
		border: 1px solid var(--hk-hairline);
		border-radius: var(--hk-radius-xs);
		background: var(--hk-surface);
		color: var(--hk-text);
	}
	.how {
		margin: -0.25rem 0 1.25rem;
		max-width: 40rem;
		font-size: 0.9375rem;
		line-height: 1.5rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.standing {
		margin: 0 0 1rem;
		padding: 0;
		list-style: none;
	}
	.standing li {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.75rem;
		padding: 0.625rem 0;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
	}
	.standing li:last-child {
		border-bottom: 1px solid var(--hk-hairline);
	}
	.st-what {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.125rem 0.75rem;
		min-width: 0;
	}
	.st-what .muted {
		margin-left: 0;
	}
	.st-project {
		font-weight: 500;
	}
	.standing-form {
		display: grid;
		grid-template-columns: repeat(3, minmax(0, 11rem)) auto;
		align-items: end;
		gap: 0.75rem;
		margin-top: 0.75rem;
	}
	.sf-field {
		display: grid;
		gap: 0.375rem;
		min-width: 0;
	}
	@media (max-width: 639.98px) {
		.standing-form {
			grid-template-columns: 1fr 1fr;
		}
		.sf-field:first-child {
			grid-column: 1 / -1;
		}
		.sf-add {
			grid-column: 1 / -1;
			justify-self: start;
		}
	}
	.mono {
		font-family: var(--hk-font-mono);
	}
	.muted {
		margin-left: 0.5rem;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.lede {
		margin: -0.25rem 0 1rem;
		font-size: 0.875rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
		max-width: 40rem;
	}
	.scope {
		display: block;
	}
	.sub {
		overflow-wrap: anywhere;
		font-size: 0.8125rem;
	}
	.banner-actions,
	.row-actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: 0.75rem;
	}
	.hk-banner {
		margin-bottom: 1.25rem;
	}
	.hk-banner p {
		margin: 0;
	}
	.list {
		border-bottom: 1px solid var(--hk-hairline);
	}
	.c-act {
		width: 1%;
		text-align: right;
		white-space: nowrap;
	}
	.history,
	.pick {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.history li {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.25rem 0.75rem;
		padding: 0.5rem 0;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
	}
	.history .muted {
		margin-left: 0;
	}
	.pick {
		margin-top: 0.75rem;
		display: grid;
		gap: 0.25rem;
	}
	.hist-h,
	.sub-h,
	.tpl-h {
		margin: 1.5rem 0 0.5rem;
	}
	.inline-form {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		margin-top: 0.75rem;
		align-items: center;
	}
	.inline-form .hk-select {
		width: auto;
		max-width: 16rem;
	}
	.inline-form .hk-input {
		max-width: 20rem;
	}
	.details {
		display: grid;
		gap: 0.375rem;
		max-width: 32rem;
		margin-top: 0.75rem;
	}
	.hint {
		margin: 0.25rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	.dl {
		margin: 0 0 0.75rem;
	}
	.danger {
		color: var(--hk-err, inherit);
	}
	.hk-confirm {
		margin-top: 1rem;
	}
</style>
