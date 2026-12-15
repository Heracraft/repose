<script lang="ts">
	import { toast } from 'svelte-sonner';
	import { SvelteSet } from 'svelte/reactivity';
	import { deleteMachineMCP, getMachineMCPs, upsertMachineMCP } from '$lib/workspace/api';
	import {
		ALL_MCP_AGENTS,
		buildMcpUpsertRequest,
		createEmptyMcpDraft,
		mcpAgentShortLabel,
		mcpItemKey,
		mcpItemToDraft,
		mcpSourceLabel,
		mcpStatusLabel,
		mcpTransportLabel,
		normalizeSecretNameInput,
		validateSecretName,
		type McpFormDraft
	} from '$lib/workspace/mcpForm';
	import type { MCPServerItem } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';

	let {
		machineSlug,
		isAwake = true,
		refreshKey = 0
	}: {
		machineSlug: string;
		isAwake?: boolean;
		refreshKey?: number;
	} = $props();

	let loading = $state<boolean>(false);
	let loadError = $state<string | null>(null);
	let servers = $state<MCPServerItem[]>([]);
	let availableSecrets = $state<string[]>([]);

	let formOpen = $state<boolean>(false);
	let editingName = $state<string | null>(null);
	let draft = $state<McpFormDraft>(createEmptyMcpDraft('remote'));
	let extraHeadersOpen = $state<boolean>(false);
	let formError = $state<string | null>(null);
	let submitting = $state<boolean>(false);
	let busyName = $state<string | null>(null);
	let showManaged = $state<boolean>(false);

	let rowCounter = 0;

	const managedNames = $derived.by(() => {
		const set = new SvelteSet<string>();
		for (const srv of servers) {
			if (srv.managed) set.add(srv.name);
		}
		return set;
	});

	const userAndCustomServers = $derived(servers.filter((s) => !s.managed));
	const managedServers = $derived(servers.filter((s) => s.managed));

	const bearerPreview = $derived.by(() => {
		const cleaned = normalizeSecretNameInput(draft.bearerSecret);
		if (!cleaned || validateSecretName(cleaned) !== null) return '';
		return `Authorization: Bearer \${${cleaned}}`;
	});

	const bearerHintError = $derived.by(() => {
		if (!draft.bearerSecret.trim()) return null;
		return validateSecretName(draft.bearerSecret);
	});

	async function loadMcps(slug: string, signal?: AbortSignal): Promise<void> {
		loading = true;
		loadError = null;
		try {
			const res = await getMachineMCPs(slug, signal);
			if (signal?.aborted) return;
			servers = res.servers;
			availableSecrets = res.available_secrets;
		} catch (err) {
			if (signal?.aborted) return;
			loadError = err instanceof Error ? err.message : 'Could not load MCP servers';
		} finally {
			if (!signal?.aborted) {
				loading = false;
			}
		}
	}

	// Reset form only when switching machines or when the machine goes offline —
	// never wipe unsaved edits during background refreshKey reloads.
	$effect(() => {
		const slug = machineSlug;
		const awake = isAwake;
		void slug;
		formOpen = false;
		editingName = null;
		formError = null;
		if (!slug || !awake) {
			servers = [];
			availableSecrets = [];
			loadError = null;
			loading = false;
		}
	});

	$effect(() => {
		const slug = machineSlug;
		const awake = isAwake;
		void refreshKey;
		if (!slug || !awake) return;
		const ac = new AbortController();
		void loadMcps(slug, ac.signal);
		return () => ac.abort();
	});

	function openAddForm(): void {
		editingName = null;
		draft = createEmptyMcpDraft('remote');
		extraHeadersOpen = false;
		formError = null;
		formOpen = true;
	}

	function openEditForm(item: MCPServerItem): void {
		editingName = item.name;
		draft = mcpItemToDraft(item);
		extraHeadersOpen = draft.headers.length > 0;
		formError = null;
		formOpen = true;
	}

	function closeForm(): void {
		formOpen = false;
		editingName = null;
		formError = null;
	}

	function addHeaderRow(): void {
		extraHeadersOpen = true;
		draft.headers = [...draft.headers, { id: `h-${++rowCounter}`, key: '', value: '' }];
	}

	function removeHeaderRow(id: string): void {
		draft.headers = draft.headers.filter((r) => r.id !== id);
	}

	function addEnvRow(): void {
		draft.envRows = [
			...draft.envRows,
			{ id: `e-${++rowCounter}`, key: '', kind: 'secret', value: '' }
		];
	}

	function removeEnvRow(id: string): void {
		draft.envRows = draft.envRows.filter((r) => r.id !== id);
	}

	async function submitForm(): Promise<void> {
		if (!machineSlug || submitting) return;
		const built = buildMcpUpsertRequest(draft, managedNames);
		if (!built.ok) {
			formError = built.error;
			return;
		}
		submitting = true;
		formError = null;
		try {
			const res = await upsertMachineMCP(machineSlug, built.request);
			servers = res.servers;
			availableSecrets = res.available_secrets;
			const syncedCount = res.server?.agents.length ?? 0;
			const missing = res.server?.missing_secrets ?? [];
			if (missing.length > 0) {
				toast.message(`Saved ${built.request.name} (set ${missing.join(', ')} to activate)`);
			} else {
				toast.success(
					editingName
						? `Updated ${built.request.name} across ${syncedCount} agents`
						: `Added ${built.request.name} across ${syncedCount} agents`
				);
			}
			closeForm();
		} catch (err) {
			formError = err instanceof Error ? err.message : 'Could not save MCP server';
		} finally {
			submitting = false;
		}
	}

	async function toggleServer(item: MCPServerItem): Promise<void> {
		if (!machineSlug || !item.editable || busyName) return;
		busyName = item.name;
		loadError = null;
		try {
			const nextEnabled = !item.enabled;
			const payload =
				item.transport === 'stdio'
					? {
							name: item.name,
							transport: 'stdio' as const,
							command: item.command ?? '',
							args: item.args,
							env: item.env,
							enabled: nextEnabled
						}
					: {
							name: item.name,
							transport: (item.transport === 'sse' ? 'sse' : 'http') as 'http' | 'sse',
							url: item.url ?? '',
							headers: item.headers,
							enabled: nextEnabled
						};
			const res = await upsertMachineMCP(machineSlug, payload);
			servers = res.servers;
			availableSecrets = res.available_secrets;
			toast.success(nextEnabled ? `Enabled ${item.name}` : `Disabled ${item.name}`);
		} catch (err) {
			loadError = err instanceof Error ? err.message : 'Could not update MCP server';
		} finally {
			busyName = null;
		}
	}

	async function removeServer(item: MCPServerItem): Promise<void> {
		if (!machineSlug || !item.editable || busyName) return;
		busyName = item.name;
		loadError = null;
		try {
			const res = await deleteMachineMCP(machineSlug, item.name);
			servers = res.servers;
			availableSecrets = res.available_secrets;
			if (editingName === item.name) closeForm();
			toast.success(`Removed ${item.name} from all agents`);
		} catch (err) {
			loadError = err instanceof Error ? err.message : 'Could not remove MCP server';
		} finally {
			busyName = null;
		}
	}

	async function copySecretCommand(secretName: string): Promise<void> {
		const cmd = `repose secrets set ${secretName}`;
		try {
			await navigator.clipboard.writeText(cmd);
			toast.success(`Copied: ${cmd}`);
		} catch {
			toast.message(cmd);
		}
	}
</script>

<datalist id="mcp-available-secrets">
	{#each availableSecrets as secretName (secretName)}
		<option value={secretName}></option>
	{/each}
</datalist>

<section class="mcp-sec" aria-label="MCP servers">
	<div class="mcp-head">
		<div class="mcp-head-lead">
			<h3 class="mcp-title">MCP servers</h3>
			{#if servers.length > 0}
				<span class="mcp-count ws-tabular">{servers.length}</span>
			{/if}
		</div>
		{#if isAwake && !formOpen}
			<button
				type="button"
				class="mcp-add-btn ws-interactive"
				onclick={openAddForm}
			>
				+ Add MCP server
			</button>
		{/if}
	</div>

	{#if !isAwake}
		<p class="mcp-muted-line">Wake this machine to configure MCP servers.</p>
	{:else}
		{#if loadError}
			<div class="mcp-alert" role="alert">
				<span>{loadError}</span>
				<button
					type="button"
					class="mcp-alert-dismiss"
					aria-label="Dismiss MCP error"
					onclick={() => (loadError = null)}
				>
					×
				</button>
			</div>
		{/if}

		{#if formOpen}
			<form
				class="mcp-form"
				onsubmit={(e) => {
					e.preventDefault();
					void submitForm();
				}}
			>
				<div class="mcp-form-top">
					<span class="mcp-form-heading">
						{editingName ? `Edit ${editingName}` : 'Add MCP server'}
					</span>
					<div class="mcp-seg" role="group" aria-label="MCP transport type">
						<button
							type="button"
							class="mcp-seg-btn ws-interactive"
							class:is-selected={draft.mode === 'remote'}
							aria-pressed={draft.mode === 'remote'}
							onclick={() => {
								draft.mode = 'remote';
								formError = null;
							}}
						>
							Remote URL
						</button>
						<button
							type="button"
							class="mcp-seg-btn ws-interactive"
							class:is-selected={draft.mode === 'stdio'}
							aria-pressed={draft.mode === 'stdio'}
							onclick={() => {
								draft.mode = 'stdio';
								formError = null;
							}}
						>
							Stdio command
						</button>
					</div>
				</div>

				<div class="mcp-field">
					<label class="mcp-label" for="mcp-name">Name</label>
					<input
						id="mcp-name"
						type="text"
						class="mcp-input ws-mono"
						bind:value={draft.name}
						disabled={editingName !== null}
						placeholder={draft.mode === 'remote' ? 'linear' : 'postgres'}
						autocomplete="off"
						spellcheck="false"
					/>
				</div>

				{#if draft.mode === 'remote'}
					<div class="mcp-field">
						<div class="mcp-label-row">
							<label class="mcp-label" for="mcp-url">Server URL</label>
							<div class="mcp-mini-seg" role="group" aria-label="Remote protocol">
								<button
									type="button"
									class="mcp-mini-seg-btn ws-interactive"
									class:is-selected={draft.remoteTransport === 'http'}
									aria-pressed={draft.remoteTransport === 'http'}
									onclick={() => (draft.remoteTransport = 'http')}
								>
									HTTP
								</button>
								<button
									type="button"
									class="mcp-mini-seg-btn ws-interactive"
									class:is-selected={draft.remoteTransport === 'sse'}
									aria-pressed={draft.remoteTransport === 'sse'}
									onclick={() => (draft.remoteTransport = 'sse')}
								>
									SSE
								</button>
							</div>
						</div>
						<input
							id="mcp-url"
							type="url"
							class="mcp-input ws-mono"
							bind:value={draft.url}
							placeholder="https://mcp.example.com/mcp"
							autocomplete="off"
							spellcheck="false"
						/>
					</div>

					<div class="mcp-field">
						<label class="mcp-label" for="mcp-bearer-secret">
							Bearer secret name <span class="mcp-opt">(optional)</span>
						</label>
						<input
							id="mcp-bearer-secret"
							type="text"
							list="mcp-available-secrets"
							class="mcp-input ws-mono"
							class:is-invalid={bearerHintError !== null}
							bind:value={draft.bearerSecret}
							placeholder="LINEAR_API_KEY"
							autocomplete="off"
							spellcheck="false"
						/>
						{#if bearerHintError}
							<span class="mcp-field-err">{bearerHintError}</span>
						{:else if bearerPreview}
							<span class="mcp-field-hint ws-mono">{bearerPreview}</span>
						{/if}
					</div>

					<div class="mcp-kv-block">
						<div class="mcp-label-row">
							<button
								type="button"
								class="mcp-disclosure ws-interactive"
								aria-expanded={extraHeadersOpen}
								onclick={() => (extraHeadersOpen = !extraHeadersOpen)}
							>
								<Icons name={extraHeadersOpen ? 'chevron-down' : 'chevron-right'} size={12} />
								<span>Extra headers ({draft.headers.length})</span>
							</button>
							{#if extraHeadersOpen}
								<button
									type="button"
									class="mcp-inline-add ws-interactive"
									onclick={addHeaderRow}
								>
									+ Add header
								</button>
							{/if}
						</div>
						{#if extraHeadersOpen}
							{#each draft.headers as row (row.id)}
								<div class="mcp-kv-inputs">
									<input
										type="text"
										class="mcp-input ws-mono"
										bind:value={row.key}
										placeholder="X-Workspace-Id"
										aria-label="Header name"
										spellcheck="false"
									/>
									<input
										type="text"
										class="mcp-input ws-mono"
										bind:value={row.value}
										placeholder="value or $&#123;SECRET&#125;"
										aria-label="Header value"
										spellcheck="false"
									/>
									<button
										type="button"
										class="mcp-icon-btn ws-interactive"
										aria-label="Remove header"
										onclick={() => removeHeaderRow(row.id)}
									>
										<Icons name="x" size={13} />
									</button>
								</div>
							{/each}
							{#if draft.headers.length === 0}
								<button
									type="button"
									class="mcp-ghost-add ws-interactive"
									onclick={addHeaderRow}
								>
									+ Add header
								</button>
							{/if}
						{/if}
					</div>
				{:else}
					<div class="mcp-field">
						<label class="mcp-label" for="mcp-command">Command</label>
						<input
							id="mcp-command"
							type="text"
							class="mcp-input ws-mono"
							bind:value={draft.command}
							placeholder="npx"
							autocomplete="off"
							spellcheck="false"
						/>
					</div>

					<div class="mcp-field">
						<label class="mcp-label" for="mcp-args">
							Arguments <span class="mcp-opt">(optional)</span>
						</label>
						<input
							id="mcp-args"
							type="text"
							class="mcp-input ws-mono"
							bind:value={draft.argsText}
							placeholder="-y @modelcontextprotocol/server-memory"
							autocomplete="off"
							spellcheck="false"
						/>
					</div>

					<div class="mcp-kv-block">
						<div class="mcp-label-row">
							<span class="mcp-label">Environment variables <span class="mcp-opt">(optional)</span></span>
							<button
								type="button"
								class="mcp-inline-add ws-interactive"
								onclick={addEnvRow}
							>
								+ Add env
							</button>
						</div>
						{#each draft.envRows as row (row.id)}
							<div class="mcp-env-row">
								<input
									type="text"
									class="mcp-input ws-mono"
									bind:value={row.key}
									placeholder={row.kind === 'secret' ? 'DATABASE_URL' : 'NODE_ENV'}
									aria-label="Environment variable name"
									spellcheck="false"
								/>
								<input
									type="text"
									list={row.kind === 'secret' ? 'mcp-available-secrets' : undefined}
									class="mcp-input ws-mono"
									bind:value={row.value}
									placeholder={row.kind === 'secret' ? 'SECRET_NAME' : 'production'}
									aria-label={row.kind === 'secret' ? 'Repose secret name' : 'Plain value'}
									spellcheck="false"
								/>
								<button
									type="button"
									class="mcp-kind-btn ws-interactive"
									title={row.kind === 'secret'
										? 'References a Repose secret (${NAME}); click for plain non-secret value'
										: 'Plain non-secret value; click to reference a Repose secret'}
									onclick={() => {
										row.kind = row.kind === 'secret' ? 'literal' : 'secret';
									}}
								>
									{row.kind === 'secret' ? 'Secret' : 'Plain'}
								</button>
								<button
									type="button"
									class="mcp-icon-btn ws-interactive"
									aria-label="Remove env variable"
									onclick={() => removeEnvRow(row.id)}
								>
									<Icons name="x" size={13} />
								</button>
							</div>
						{/each}
					</div>
				{/if}

				{#if formError}
					<p class="mcp-form-err" role="alert">{formError}</p>
				{/if}

				<div class="mcp-form-actions">
					<button
						type="button"
						class="mcp-subtle-btn ws-interactive"
						disabled={submitting}
						onclick={closeForm}
					>
						Cancel
					</button>
					<button
						type="submit"
						class="mcp-primary-btn ws-interactive"
						disabled={submitting}
					>
						{#if submitting}
							Syncing…
						{:else if editingName}
							Update &amp; sync
						{:else}
							Save &amp; sync
						{/if}
					</button>
				</div>
			</form>
		{/if}

		{#if loading && servers.length === 0}
			<p class="mcp-muted-line">Loading MCP servers…</p>
		{:else}
			{#if userAndCustomServers.length > 0}
				<div class="mcp-list">
					{#each userAndCustomServers as srv (mcpItemKey(srv))}
						{@const isBusy = busyName === srv.name}
						<div class="mcp-row" class:is-disabled={!srv.enabled}>
							<div class="mcp-row-top">
								<div class="mcp-row-title-col">
									<div class="mcp-row-name-line">
										<span class="mcp-name ws-mono">{srv.name}</span>
										<span class="mcp-tag mcp-tag--source">{mcpSourceLabel(srv.source)}</span>
										<span class="mcp-tag">{mcpTransportLabel(srv.transport)}</span>
									</div>
									{#if srv.checkout}
										<span class="mcp-target ws-mono" title={srv.checkout}>{srv.checkout}</span>
									{:else if srv.url}
										<span class="mcp-target ws-mono" title={srv.url}>{srv.url}</span>
									{:else if srv.command}
										<span
											class="mcp-target ws-mono"
											title={[srv.command, ...(srv.args ?? [])].join(' ')}
										>
											{srv.command}{srv.args && srv.args.length > 0 ? ' ' + srv.args.join(' ') : ''}
										</span>
									{/if}
								</div>

								<div class="mcp-row-controls">
									{#if srv.editable}
										<button
											type="button"
											role="switch"
											aria-checked={srv.enabled}
											aria-label={srv.enabled ? `Disable ${srv.name}` : `Enable ${srv.name}`}
											class="mcp-switch ws-interactive"
											class:is-on={srv.enabled}
											disabled={isBusy}
											onclick={() => void toggleServer(srv)}
										>
											<span class="mcp-switch-thumb"></span>
										</button>
										<button
											type="button"
											class="mcp-ghost-btn ws-interactive"
											disabled={isBusy}
											onclick={() => openEditForm(srv)}
										>
											Edit
										</button>
										<button
											type="button"
											class="mcp-ghost-btn mcp-ghost-btn--danger ws-interactive"
											disabled={isBusy}
											onclick={() => void removeServer(srv)}
										>
											{isBusy ? '…' : 'Remove'}
										</button>
									{:else}
										<span
											class="mcp-status"
											class:is-warn={srv.status === 'needs_secret' || srv.status === 'needs_grant'}
											class:is-err={srv.status === 'error'}
										>
											{mcpStatusLabel(srv.status)}
										</span>
									{/if}
								</div>
							</div>

							{#if srv.missing_secrets && srv.missing_secrets.length > 0}
								<div class="mcp-secret-bar">
									<span class="mcp-secret-msg">
										Missing secret:
										<span class="ws-mono">{srv.missing_secrets.join(', ')}</span>
									</span>
									<button
										type="button"
										class="mcp-copy-btn ws-interactive"
										onclick={() => void copySecretCommand(srv.missing_secrets![0])}
									>
										<Icons name="copy" size={11} />
										<span>Copy set cmd</span>
									</button>
								</div>
							{/if}

							<div class="mcp-agents-row" aria-label="Synced agents">
								{#each ALL_MCP_AGENTS as ag (ag)}
									{@const synced = srv.agents.includes(ag)}
									{@const skipReason = srv.skipped?.[ag]}
									<span
										class="mcp-agent-badge"
										class:is-synced={synced}
										title={synced
											? `Synced to ${mcpAgentShortLabel(ag)}`
											: skipReason || `Not synced to ${mcpAgentShortLabel(ag)}`}
									>
										{mcpAgentShortLabel(ag)}
									</span>
								{/each}
								{#if srv.editable}
									<span
										class="mcp-status mcp-status--inline"
										class:is-warn={srv.status === 'needs_secret' || srv.status === 'needs_grant'}
										class:is-err={srv.status === 'error'}
									>
										{mcpStatusLabel(srv.status)}
									</span>
								{/if}
							</div>
						</div>
					{/each}
				</div>
			{:else if !formOpen}
				<p class="mcp-muted-line">No custom MCP servers added.</p>
			{/if}

			{#if managedServers.length > 0}
				<div class="mcp-managed-wrap">
					<button
						type="button"
						class="mcp-disclosure ws-interactive"
						aria-expanded={showManaged}
						onclick={() => (showManaged = !showManaged)}
					>
						<Icons name={showManaged ? 'chevron-down' : 'chevron-right'} size={12} />
						<span>Repose connectors &amp; built-in ({managedServers.length})</span>
					</button>

					{#if showManaged}
						<div class="mcp-list mcp-list--managed">
							{#each managedServers as srv (mcpItemKey(srv))}
								<div class="mcp-row mcp-row--compact">
									<div class="mcp-row-top">
										<div class="mcp-row-name-line">
											<span class="mcp-name ws-mono">{srv.name}</span>
											<span class="mcp-tag mcp-tag--source">{mcpSourceLabel(srv.source)}</span>
										</div>
										<span
											class="mcp-status"
											class:is-warn={srv.status === 'needs_secret' || srv.status === 'needs_grant'}
											class:is-err={srv.status === 'error'}
										>
											{mcpStatusLabel(srv.status)}
										</span>
									</div>
									<div class="mcp-agents-row" aria-label="Synced agents">
										{#each ALL_MCP_AGENTS as ag (ag)}
											{@const synced = srv.agents.includes(ag)}
											{@const skipReason = srv.skipped?.[ag]}
											<span
												class="mcp-agent-badge"
												class:is-synced={synced}
												title={synced
													? `Synced to ${mcpAgentShortLabel(ag)}`
													: skipReason || `Not synced to ${mcpAgentShortLabel(ag)}`}
											>
												{mcpAgentShortLabel(ag)}
											</span>
										{/each}
									</div>
								</div>
							{/each}
						</div>
					{/if}
				</div>
			{/if}
		{/if}
	{/if}
</section>

<style>
	.mcp-sec {
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding-top: 12px;
		border-top: 1px solid var(--ws-border-soft);
		min-width: 0;
	}

	.mcp-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-width: 0;
	}

	.mcp-head-lead {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.mcp-title {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.mcp-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	.mcp-add-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 28px;
		padding: 0 10px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-strong);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.mcp-muted-line {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
	}

	.mcp-alert {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 8px 10px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-err-wash);
		color: var(--hk-err);
		font-size: var(--ws-text-sm);
	}

	.mcp-alert-dismiss {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 24px;
		height: 24px;
		border: 0;
		background: transparent;
		color: inherit;
		font-size: 15px;
		cursor: pointer;
	}

	/* Inline One-Surface hairline form */
	.mcp-form {
		display: flex;
		flex-direction: column;
		gap: 10px;
		padding: 12px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		min-width: 0;
	}

	.mcp-form-top {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.mcp-form-heading {
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.mcp-seg {
		display: inline-flex;
		padding: 2px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-seg-track-bg);
		border: 1px solid var(--ws-border-soft);
	}

	.mcp-seg-btn {
		height: 26px;
		padding: 0 9px;
		border: 0;
		border-radius: calc(var(--ws-radius-sm) - 2px);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.mcp-seg-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
		box-shadow: var(--ws-seg-shadow);
	}

	.mcp-mini-seg {
		display: inline-flex;
		padding: 1px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-seg-track-bg);
		border: 1px solid var(--ws-border-soft);
	}

	.mcp-mini-seg-btn {
		height: 20px;
		padding: 0 7px;
		border: 0;
		border-radius: calc(var(--ws-radius-sm) - 2px);
		background: transparent;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.mcp-mini-seg-btn.is-selected {
		background: var(--ws-seg-thumb-bg);
		color: var(--ws-ink);
	}

	.mcp-field {
		display: flex;
		flex-direction: column;
		gap: 4px;
		min-width: 0;
	}

	.mcp-label-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.mcp-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.mcp-opt {
		font-weight: 400;
		color: var(--ws-ink-3);
	}

	.mcp-input {
		width: 100%;
		min-width: 0;
		box-sizing: border-box;
		height: 32px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
	}
	.mcp-input:focus {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}
	.mcp-input:disabled {
		opacity: 0.65;
		cursor: not-allowed;
	}
	.mcp-input.is-invalid {
		border-color: var(--hk-err);
	}

	.mcp-field-hint {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mcp-field-err,
	.mcp-form-err {
		margin: 0;
		font-size: var(--ws-text-xs);
		color: var(--hk-err);
	}

	.mcp-kv-block {
		display: flex;
		flex-direction: column;
		gap: 6px;
		min-width: 0;
	}

	.mcp-kv-inputs {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
		gap: 6px;
		align-items: center;
		min-width: 0;
	}

	.mcp-env-row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto auto;
		gap: 6px;
		align-items: center;
		min-width: 0;
	}

	.mcp-kind-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 32px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.mcp-inline-add,
	.mcp-ghost-add {
		border: 0;
		background: transparent;
		color: var(--ws-accent);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		padding: 2px 4px;
		cursor: pointer;
		align-self: flex-start;
	}

	.mcp-icon-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 28px;
		height: 28px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
	}

	.mcp-form-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 8px;
		padding-top: 4px;
	}

	.mcp-primary-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 12px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.mcp-primary-btn:disabled {
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, transparent);
		cursor: not-allowed;
	}

	.mcp-subtle-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	/* Flat hairline server list */
	.mcp-list {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	.mcp-list--managed {
		margin-top: 6px;
	}

	.mcp-row {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 10px 0;
		border-bottom: 1px solid var(--ws-border-soft);
		min-width: 0;
	}
	.mcp-row:last-child {
		border-bottom: 0;
	}
	.mcp-row--compact {
		padding: 8px 0;
	}
	.mcp-row.is-disabled {
		opacity: 0.72;
	}

	.mcp-row-top {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 8px;
		min-width: 0;
	}

	.mcp-row-title-col {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.mcp-row-name-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 5px;
		min-width: 0;
	}

	.mcp-name {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mcp-tag {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		border: 1px solid var(--ws-border-soft);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		white-space: nowrap;
	}

	.mcp-tag--source {
		color: var(--ws-ink);
	}

	.mcp-target {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mcp-row-controls {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.mcp-ghost-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	/* Compact switch using workspace.css switch tokens */
	.mcp-switch {
		position: relative;
		display: inline-flex;
		align-items: center;
		width: 32px;
		height: 18px;
		padding: 2px;
		border: 1px solid var(--ws-switch-off-border);
		border-radius: var(--ws-radius-pill);
		background: var(--ws-switch-off-bg);
		cursor: pointer;
		flex: none;
	}
	.mcp-switch.is-on {
		background: var(--ws-switch-on-bg);
	}

	.mcp-switch-thumb {
		width: 14px;
		height: 14px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-switch-thumb-off);
		box-shadow: var(--ws-switch-thumb-shadow);
		transform: translateX(0);
		transition: transform var(--ws-dur-hover) var(--ws-ease);
	}
	.mcp-switch.is-on .mcp-switch-thumb {
		background: var(--ws-switch-thumb-on);
		transform: translateX(14px);
	}

	.mcp-secret-bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		padding: 6px 8px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-warn-bg);
		border: 1px solid var(--ws-warn-border);
		color: var(--hk-warn);
		font-size: var(--ws-text-xs);
	}

	.mcp-secret-msg {
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.mcp-copy-btn {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		height: 22px;
		padding: 0 7px;
		border: 1px solid var(--ws-warn-border);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--hk-warn);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.mcp-agents-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 4px;
		min-width: 0;
	}

	.mcp-agent-badge {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		border: 1px dashed var(--ws-border-soft);
		background: transparent;
		color: var(--ws-ink-muted);
		font-size: var(--ws-text-xs);
		font-weight: 400;
	}
	.mcp-agent-badge.is-synced {
		border-style: solid;
		border-color: var(--ws-border-soft);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-weight: 500;
	}

	.mcp-status {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
	}
	.mcp-status--inline {
		margin-left: auto;
	}
	.mcp-status.is-warn {
		color: var(--hk-warn);
	}
	.mcp-status.is-err {
		color: var(--hk-err);
	}

	.mcp-managed-wrap {
		padding-top: 4px;
	}

	.mcp-disclosure {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 2px 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink-3);
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.mcp-add-btn:hover {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
		}
		.mcp-kind-btn:hover {
			color: var(--ws-ink);
			border-color: var(--ws-border-hover);
		}
		.mcp-icon-btn:hover,
		.mcp-subtle-btn:hover,
		.mcp-ghost-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mcp-ghost-btn--danger:hover {
			background: var(--hk-err-wash);
			color: var(--hk-err);
		}
		.mcp-disclosure:hover {
			color: var(--ws-ink);
		}
	}

	@media (pointer: coarse) {
		.mcp-input {
			font-size: 16px;
		}
	}

	/* 44px touch targets on mobile */
	@media (max-width: 767.98px) {
		.mcp-add-btn,
		.mcp-seg-btn,
		.mcp-input,
		.mcp-primary-btn,
		.mcp-subtle-btn,
		.mcp-ghost-btn,
		.mcp-icon-btn,
		.mcp-kind-btn,
		.mcp-copy-btn,
		.mcp-disclosure {
			min-height: 44px;
		}
		.mcp-mini-seg-btn {
			min-height: 36px;
			padding: 0 10px;
		}
		.mcp-kv-inputs {
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 44px;
		}
		.mcp-env-row {
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto 44px;
		}
		.mcp-icon-btn {
			width: 44px;
		}
		.mcp-row-top {
			flex-direction: column;
			align-items: stretch;
		}
		.mcp-row-controls {
			justify-content: flex-end;
			padding-top: 4px;
		}
		.mcp-form-actions {
			display: grid;
			grid-template-columns: 1fr 1fr;
		}
	}
</style>
