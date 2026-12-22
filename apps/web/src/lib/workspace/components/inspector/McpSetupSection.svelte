<script lang="ts">
	import { untrack } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { SvelteSet } from 'svelte/reactivity';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { deleteMachineMCP, getMachineMCPs, upsertMachineMCP } from '$lib/workspace/api';
	import { removeMcpServerDescription } from '$lib/workspace/confirmCopy';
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
	import { transientOverlayRegistry } from '$lib/workspace/transientOverlay.svelte';
	import type { MCPServerItem } from '$lib/workspace/types';
	import Icons from '../shell/Icons.svelte';
	import SegmentedControl from '../shell/SegmentedControl.svelte';

	let {
		machineSlug,
		isAwake = true,
		wakeVerb = 'Start',
		refreshKey = 0
	}: {
		machineSlug: string;
		isAwake?: boolean;
		wakeVerb?: string;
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
	let pendingRemove = $state<MCPServerItem | null>(null);
	let showManaged = $state<boolean>(false);

	const busyRemove = $derived(pendingRemove !== null && busyName === pendingRemove.name);

	$effect(() => {
		if (!pendingRemove) return;
		return transientOverlayRegistry.register(() => {
			if (!busyRemove) pendingRemove = null;
		});
	});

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
		if (!untrack(() => busyRemove)) {
			pendingRemove = null;
		}
		if (!slug || !awake) {
			servers = [];
			availableSecrets = [];
			loadError = null;
			loading = false;
		}
	});

	$effect(() => {
		const target = pendingRemove;
		if (!target || busyRemove) return;
		const stillExists = servers.some(
			(s) => s.editable && s.name === target.name && s.source === target.source
		);
		if (!stillExists) {
			pendingRemove = null;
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

	async function executeRemoveServer(): Promise<void> {
		const target = pendingRemove;
		if (!target || busyRemove) return;
		try {
			await removeServer(target);
		} finally {
			pendingRemove = null;
		}
	}

	function formatAgentSummary(srv: MCPServerItem): string {
		const total = ALL_MCP_AGENTS.length;
		const synced = ALL_MCP_AGENTS.filter((ag) => srv.agents.includes(ag)).length;
		if (synced === total) return `${total} agents`;
		return `${synced}/${total} agents`;
	}

	function formatAgentTooltip(srv: MCPServerItem): string {
		const syncedNames = ALL_MCP_AGENTS.filter((ag) => srv.agents.includes(ag)).map(
			mcpAgentShortLabel
		);
		const skippedNames = ALL_MCP_AGENTS.filter((ag) => !srv.agents.includes(ag)).map((ag) => {
			const reason = srv.skipped?.[ag];
			return reason ? `${mcpAgentShortLabel(ag)} (${reason})` : mcpAgentShortLabel(ag);
		});
		const parts: string[] = [];
		if (syncedNames.length > 0) parts.push(`Synced: ${syncedNames.join(', ')}`);
		if (skippedNames.length > 0) parts.push(`Skipped: ${skippedNames.join(', ')}`);
		return parts.join(' · ') || 'No agents synced';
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

<section class="mcp-sec" aria-label="MCP servers">
	<datalist id="mcp-available-secrets">
		{#each availableSecrets as secretName (secretName)}
			<option value={secretName}></option>
		{/each}
	</datalist>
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
		<p class="mcp-muted-line">{wakeVerb} this machine to configure MCP servers.</p>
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
					<SegmentedControl
						options={[
							{ value: 'remote', label: 'Remote URL' },
							{ value: 'stdio', label: 'Stdio command' }
						]}
						value={draft.mode}
						ariaLabel="MCP transport type"
						role="group"
						size="sm"
						onchange={(v) => {
							draft.mode = v;
							formError = null;
						}}
					/>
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
							<SegmentedControl
								options={[
									{ value: 'http', label: 'HTTP' },
									{ value: 'sse', label: 'SSE' }
								]}
								value={draft.remoteTransport}
								ariaLabel="Remote protocol"
								role="group"
								size="sm"
								onchange={(v) => (draft.remoteTransport = v)}
							/>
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
								<span class="mcp-disc-chev" class:is-open={extraHeadersOpen} aria-hidden="true">
									<Icons name="chevron-right" size={12} />
								</span>
								<span>Extra headers</span>
								{#if draft.headers.length > 0}
									<span class="mcp-disc-meta ws-tabular">{draft.headers.length}</span>
								{/if}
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
									<span class="mcp-name ws-mono">{srv.name}</span>
									<div class="mcp-meta-line">
										<span>{mcpSourceLabel(srv.source)} · {mcpTransportLabel(srv.transport)}</span>
										<span aria-hidden="true">·</span>
										<span
											class="mcp-agent-summary ws-tabular"
											title={formatAgentTooltip(srv)}
										>
											{formatAgentSummary(srv)}
										</span>
										{#if srv.editable && srv.status !== 'ready'}
											<span aria-hidden="true">·</span>
											<span
												class="mcp-status"
												class:is-warn={srv.status === 'needs_secret' || srv.status === 'needs_grant'}
												class:is-err={srv.status === 'error'}
											>
												{mcpStatusLabel(srv.status)}
											</span>
										{/if}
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
											class="mcp-switch-btn ws-interactive"
											disabled={isBusy}
											onclick={() => void toggleServer(srv)}
										>
											<span class="mcp-switch" class:is-on={srv.enabled} aria-hidden="true">
												<span class="mcp-switch-thumb"></span>
											</span>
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
											onclick={() => (pendingRemove = srv)}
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
						<span class="mcp-disc-chev" class:is-open={showManaged} aria-hidden="true">
							<Icons name="chevron-right" size={13} />
						</span>
						<span>Repose connectors &amp; built-in</span>
						<span class="mcp-disc-meta ws-tabular">{managedServers.length}</span>
					</button>

					{#if showManaged}
						<div class="mcp-list mcp-list--managed">
							{#each managedServers as srv (mcpItemKey(srv))}
								<div class="mcp-row mcp-row--compact">
									<div class="mcp-row-top">
										<div class="mcp-row-title-col">
											<span class="mcp-name ws-mono">{srv.name}</span>
											<div class="mcp-meta-line">
												<span>{mcpSourceLabel(srv.source)}</span>
												<span aria-hidden="true">·</span>
												<span
													class="mcp-agent-summary ws-tabular"
													title={formatAgentTooltip(srv)}
												>
													{formatAgentSummary(srv)}
												</span>
											</div>
										</div>
										<span
											class="mcp-status"
											class:is-warn={srv.status === 'needs_secret' || srv.status === 'needs_grant'}
											class:is-err={srv.status === 'error'}
										>
											{mcpStatusLabel(srv.status)}
										</span>
									</div>
								</div>
							{/each}
						</div>
					{/if}
				</div>
			{/if}
		{/if}
	{/if}

	<ConfirmDialog
		open={pendingRemove !== null}
		title={pendingRemove ? `Remove ${pendingRemove.name}?` : 'Remove MCP server?'}
		description={pendingRemove ? removeMcpServerDescription(pendingRemove.name) : undefined}
		confirmLabel="Remove"
		busyLabel="Removing…"
		tone="danger"
		busy={busyRemove}
		testid="ws-confirm-remove-mcp"
		onconfirm={() => void executeRemoveServer()}
		onclose={() => {
			if (!busyRemove) pendingRemove = null;
		}}
	/>
</section>

<style>
	.mcp-sec {
		display: flex;
		flex-direction: column;
		gap: 8px;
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

	.mcp-name {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mcp-meta-line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 5px;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		min-width: 0;
	}

	.mcp-agent-summary {
		color: var(--ws-ink-3);
		white-space: nowrap;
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
		position: relative;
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

	.mcp-switch-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		padding: 0;
		border: 0;
		background: transparent;
		cursor: pointer;
		flex: none;
	}
	.mcp-switch-btn:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}

	/* Compact switch using workspace.css switch tokens */
	.mcp-switch {
		position: relative;
		display: inline-flex;
		align-items: center;
		width: 30px;
		height: 18px;
		padding: 2px;
		box-sizing: border-box;
		border: 0;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-switch-off-bg);
		box-shadow: inset 0 0 0 1px var(--ws-switch-off-border);
		flex: none;
		transition:
			background-color 140ms var(--ws-ease),
			box-shadow 140ms var(--ws-ease);
	}
	.mcp-switch.is-on {
		background: var(--ws-switch-on-bg);
		box-shadow: none;
	}

	.mcp-switch-thumb {
		width: 14px;
		height: 14px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-switch-thumb-off);
		box-shadow: var(--ws-switch-thumb-shadow);
		transform: translateX(0);
		transition:
			transform 140ms var(--ws-ease),
			background-color 140ms var(--ws-ease);
	}
	.mcp-switch.is-on .mcp-switch-thumb {
		background: var(--ws-switch-thumb-on);
		transform: translateX(12px);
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
		position: relative;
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

	.mcp-status {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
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
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 2px 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.mcp-disc-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease);
	}
	.mcp-disc-chev.is-open {
		transform: rotate(90deg);
	}

	.mcp-disc-meta {
		font-weight: 400;
		color: var(--ws-ink-3);
		margin-left: 2px;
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

	/* 44px touch targets on mobile without inflating compact controls */
	@media (max-width: 767.98px) {
		.mcp-input,
		.mcp-primary-btn,
		.mcp-subtle-btn {
			min-height: 40px;
		}
		.mcp-add-btn,
		.mcp-kind-btn {
			position: relative;
			min-height: 32px;
		}
		.mcp-add-btn::after,
		.mcp-kind-btn::after {
			content: '';
			position: absolute;
			inset: -6px 0;
		}
		.mcp-ghost-btn::after {
			content: '';
			position: absolute;
			inset: -9px -4px;
		}
		.mcp-copy-btn::after {
			content: '';
			position: absolute;
			inset: -11px -4px;
		}
		.mcp-disclosure::after {
			content: '';
			position: absolute;
			inset: -10px -8px;
		}
		.mcp-switch-btn::after {
			content: '';
			position: absolute;
			inset: -13px -7px;
		}
		.mcp-icon-btn {
			position: relative;
		}
		.mcp-icon-btn::after {
			content: '';
			position: absolute;
			inset: -8px;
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
