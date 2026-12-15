<script lang="ts">
	import { toast } from 'svelte-sonner';
	import * as api from '$lib/workspace/api';
	import {
		canSteerPeer,
		formatPeerAgentKind,
		formatRelaySendError,
		formatSubagentDuration,
		groupRelayMessages,
		peerReachLabel,
		peerStateLabel,
		RELAY_TEXT_MAX_BYTES,
		upsertRelayMessage,
		utf8ByteLength,
		validateRelaySendDraft
	} from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { AgentRelayResponse, RelayPeerAgent } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import Icons from '../shell/Icons.svelte';

	let {
		machine,
		onOpenThread
	}: {
		machine: string;
		onOpenThread?: (threadId: string) => void;
	} = $props();

	let data = $state<AgentRelayResponse | null>(null);
	let loading = $state(false);
	let refreshing = $state(false);
	let loadError = $state<string | null>(null);

	let selectedTarget = $state('');
	let draftText = $state('');
	let replyToId = $state('');
	let sending = $state(false);
	let sendError = $state<string | null>(null);
	let expandedMessages = $state<Record<string, boolean>>({});
	let composerInputEl = $state<HTMLTextAreaElement | null>(null);

	let fetchSeq = 0;
	let lastRelayNonce = 0;

	const machineObj = $derived(
		workspaceStore.machines.find((m) => m.slug === machine) ??
			(workspaceStore.activeMachine?.slug === machine ? workspaceStore.activeMachine : undefined)
	);
	const isMachineAwake = $derived(
		Boolean(machineObj && machineObj.state === 'running' && !machineObj.resting)
	);
	const restingLabel = $derived.by(() => {
		if (!machineObj) return '';
		if (machineObj.resting?.tier === 'frozen') return 'Machine is frozen.';
		if (machineObj.resting?.tier === 'paused') return 'Machine is paused.';
		if (machineObj.state === 'stopped' || machineObj.state === 'destroyed') {
			return 'Machine is stopped.';
		}
		if (machineObj.state !== 'running') return 'Machine is not running.';
		return '';
	});

	const isStoreMachine = $derived(machine === workspaceStore.activeMachineSlug);
	const effectiveData = $derived(isStoreMachine ? (workspaceStore.relayData ?? data) : data);
	const effectiveLoading = $derived(
		isStoreMachine ? workspaceStore.relayLoading || loading : loading
	);
	const effectiveError = $derived(isStoreMachine ? (workspaceStore.relayError ?? loadError) : loadError);

	const peers = $derived(effectiveData?.peers ?? []);
	const steerablePeers = $derived(peers.filter(canSteerPeer));
	const subagents = $derived(effectiveData?.subagents ?? []);
	const allMessages = $derived(effectiveData?.messages ?? []);
	const recentMessages = $derived(allMessages.slice(-5));
	const feedGroups = $derived(groupRelayMessages(recentMessages));
	const messageCount = $derived(allMessages.length);
	const draftBytes = $derived(utf8ByteLength(draftText));
	const nearByteCap = $derived(draftBytes > RELAY_TEXT_MAX_BYTES * 0.75);
	const overByteCap = $derived(draftBytes > RELAY_TEXT_MAX_BYTES);

	const relayOff = $derived(
		Boolean(effectiveData?.relay_available && !effectiveData.relay_enabled)
	);
	const canSend = $derived(
		Boolean(
			machine &&
				isMachineAwake &&
				selectedTarget.trim() &&
				draftText.trim() &&
				!overByteCap &&
				!sending &&
				!relayOff
		)
	);

	function resetPanelState(): void {
		fetchSeq += 1;
		data = null;
		loading = false;
		refreshing = false;
		loadError = null;
		selectedTarget = '';
		draftText = '';
		replyToId = '';
		sendError = null;
		expandedMessages = {};
	}

	async function fetchRelay(slug: string, opts?: { silent?: boolean; signal?: AbortSignal }): Promise<void> {
		if (!slug || !isMachineAwake) return;
		const seq = ++fetchSeq;
		if (opts?.silent) {
			refreshing = true;
		} else {
			loading = true;
		}
		try {
			const res = await api.getAgentRelay(slug, opts?.signal);
			if (seq !== fetchSeq || slug !== machine) return;
			data = res;
			loadError = null;
			// Keep target selection valid across refreshes.
			const currentExists = res.peers.some((p) => p.id === selectedTarget);
			if (!currentExists) {
				const firstSteerable = res.peers.find(canSteerPeer);
				selectedTarget = firstSteerable?.id ?? res.peers[0]?.id ?? '';
			}
		} catch (err) {
			if (opts?.signal?.aborted || seq !== fetchSeq || slug !== machine) return;
			if (!opts?.silent) {
				loadError = err instanceof Error ? err.message : 'Could not load peer agents';
			}
		} finally {
			if (seq === fetchSeq) {
				loading = false;
				refreshing = false;
			}
		}
	}

	// Reset all panel state whenever the active machine slug changes.
	$effect(() => {
		void machine;
		resetPanelState();
	});

	// Keep target selection valid as live SSE peers arrive.
	$effect(() => {
		if (selectedTarget === '@all' && steerablePeers.length > 1) return;
		const currentExists = peers.some((p) => p.id === selectedTarget);
		if (!currentExists) {
			const firstSteerable = peers.find(canSteerPeer);
			selectedTarget = firstSteerable?.id ?? peers[0]?.id ?? '';
		}
	});

	// Fetch once on mount/machine-switch while awake; live updates arrive via SSE relay.* events.
	$effect(() => {
		const slug = machine;
		const awake = isMachineAwake;
		if (!slug || !awake) {
			return;
		}
		if (slug === workspaceStore.activeMachineSlug) {
			if (!workspaceStore.relayData && !workspaceStore.relayLoading) {
				void workspaceStore.refreshRelay({ silent: false, machine: slug });
			}
			return;
		}
		const ac = new AbortController();
		void fetchRelay(slug, { signal: ac.signal });
		return () => {
			ac.abort();
		};
	});

	// React to SSE relay updates only when displaying a non-active machine fallback.
	$effect(() => {
		const nonce = workspaceStore.relayRefreshNonce;
		if (nonce === 0 || nonce === lastRelayNonce) return;
		lastRelayNonce = nonce;
		if (isStoreMachine) return;
		if (!machine || !isMachineAwake || sending || loading || refreshing) return;
		void fetchRelay(machine, { silent: true });
	});

	function openThread(threadId?: string): void {
		if (!threadId) return;
		if (onOpenThread) {
			onOpenThread(threadId);
			return;
		}
		void workspaceStore.selectThread(machine, threadId);
	}

	function focusPeerComposer(peer: RelayPeerAgent, replyId?: string): void {
		selectedTarget = peer.id;
		if (replyId) {
			replyToId = replyId;
		}
		sendError = null;
		requestAnimationFrame(() => composerInputEl?.focus());
	}

	function toggleMessage(id: string): void {
		expandedMessages = { ...expandedMessages, [id]: !expandedMessages[id] };
	}

	async function handleSend(): Promise<void> {
		if (!machine || !isMachineAwake || sending || relayOff) return;
		const validation = validateRelaySendDraft(selectedTarget, draftText);
		if (validation) {
			sendError = validation;
			return;
		}
		sending = true;
		sendError = null;
		const slug = machine;
		const payloadText = draftText.trim();
		const target = selectedTarget;
		const replyTo = replyToId.trim() || undefined;
		try {
			const res = isStoreMachine
				? await workspaceStore.sendRelayMessage(
						{
							to: target,
							text: payloadText,
							reply_to: replyTo
						},
						slug
					)
				: await api.sendAgentRelay(slug, {
						to: target,
						text: payloadText,
						reply_to: replyTo
					});
			if (slug !== machine) return;
			draftText = '';
			replyToId = '';
			if (!isStoreMachine && data) {
				data = {
					...data,
					messages: upsertRelayMessage(data.messages, res.message)
				};
			}
			if (res.broadcast) {
				const count = res.recipients?.length ?? 0;
				toast.success(`Broadcast sent to ${count} ${count === 1 ? 'peer' : 'peers'}`);
			} else {
				const verb = res.status === 'queued' || res.status === 'waiting' ? 'Queued for' : 'Sent to';
				toast.success(`${verb} ${res.to_name}`);
			}
			if (isStoreMachine) {
				void workspaceStore.refreshRelay({ silent: true, machine: slug });
			} else {
				void fetchRelay(slug, { silent: true });
			}
		} catch (err) {
			if (slug !== machine) return;
			const msg = formatRelaySendError(err);
			sendError = msg;
			toast.error(msg);
		} finally {
			sending = false;
		}
	}

	function handleComposerKeydown(e: KeyboardEvent): void {
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			void handleSend();
		}
	}
</script>

<div class="ar-root" data-testid="agent-relay-panel">
	<div class="ar-head">
		<div class="ar-head-meta">
			<span class="ar-head-title">Live peers</span>
			<span class="ar-count ws-tabular">{peers.length}</span>
			{#if effectiveData && effectiveData.relay_available && !effectiveData.relay_enabled}
				<span class="ar-status-pill is-warn">Relay off</span>
			{:else if effectiveData && !effectiveData.relay_available}
				<span class="ar-status-pill">Unavailable</span>
			{/if}
		</div>
		<div class="ar-head-actions">
			<button
				type="button"
				class="ar-open-comms-btn ws-interactive"
				onclick={() => workspaceStore.openComms()}
			>
				<Icons name="message" size={12} />
				<span>Open Comms</span>
			</button>
			<button
				type="button"
				class="ar-refresh-btn ws-interactive"
				disabled={!isMachineAwake || effectiveLoading || refreshing}
				aria-label="Refresh peer agents"
				title="Refresh peer agents"
				onclick={() => {
					if (isStoreMachine) {
						void workspaceStore.refreshRelay({ silent: Boolean(effectiveData), machine });
					} else {
						void fetchRelay(machine, { silent: Boolean(data) });
					}
				}}
			>
				<Icons name="refresh" size={13} />
			</button>
		</div>
	</div>

	{#if !isMachineAwake}
		<div class="ar-empty">{restingLabel || 'Machine is not running.'}</div>
	{:else}
	{#if effectiveError}
		<div class="ar-banner is-err" role="alert">
			<span>{effectiveError}</span>
		</div>
	{/if}

	<section class="ar-section" aria-label="Peer agents on this machine">
		{#if effectiveLoading && !effectiveData}
			<div class="ar-empty">Loading peer agents…</div>
		{:else if peers.length === 0}
			<div class="ar-empty">
				{#if effectiveData?.relay_available && !effectiveData.relay_enabled}
					Agent relay is switched off on this machine.
				{:else}
					No active peer agents on this machine.
				{/if}
			</div>
		{:else}
			<ul class="ar-peer-list">
				{#each peers as peer (peer.id)}
					{@const steerable = canSteerPeer(peer)}
					{@const isSelected = selectedTarget === peer.id}
					<li class="ar-peer-row" class:is-selected={isSelected}>
						<div class="ar-peer-main">
							<span
								class="ar-dot"
								class:is-working={peer.state === 'working'}
								class:is-needs-input={peer.state === 'needs_input'}
								aria-hidden="true"
							></span>
							<span class="ar-agent-icon" title={formatPeerAgentKind(peer.agent)} aria-hidden="true">
								<AgentBrandIcon kind={peer.agent} size={13} />
							</span>
							<div class="ar-peer-copy">
								<div class="ar-peer-top">
									<span class="ar-peer-name">{peer.name}</span>
									<span class="ar-peer-state">{peerStateLabel(peer.state)}</span>
								</div>
								<div class="ar-peer-sub">
									<span class="ar-reach-pill">{peerReachLabel(peer.reach, peer.terminal)}</span>
									{#if peer.branch}
										<span class="ar-meta-chip ws-mono">
											<Icons name="git-branch" size={11} />
											<span>{peer.branch}</span>
										</span>
									{/if}
									{#if peer.dir && peer.dir !== '.'}
										<span class="ar-meta-dir ws-mono" title={peer.dir}>{peer.dir}</span>
									{/if}
									{#if peer.queued && peer.queued > 0}
										<span class="ar-badge ws-tabular">{peer.queued} queued</span>
									{/if}
									{#if peer.unread && peer.unread > 0}
										<span class="ar-badge is-warn ws-tabular">{peer.unread} unread</span>
									{/if}
								</div>
							</div>
						</div>
						<div class="ar-peer-actions">
							{#if peer.thread_id}
								<button
									type="button"
									class="ar-mini-btn ws-interactive"
									onclick={() => openThread(peer.thread_id)}
								>
									Thread
								</button>
							{/if}
							{#if steerable && !relayOff}
								<button
									type="button"
									class="ar-mini-btn ws-interactive"
									class:is-active={isSelected}
									onclick={() => focusPeerComposer(peer)}
								>
									Steer
								</button>
							{/if}
						</div>
					</li>
				{/each}
			</ul>
		{/if}
	</section>

	{#if subagents.length > 0}
		<section class="ar-section" aria-label="Observed subagents">
			<div class="ar-subhead">
				<span class="ar-head-title">Subagents</span>
				<span class="ar-count ws-tabular">{subagents.length}</span>
			</div>
			<ul class="ar-sub-list">
				{#each subagents as sub, subIdx (`${sub.thread_id}-${sub.turn_id}-${sub.step_id || sub.id}-${subIdx}`)}
					<li class="ar-sub-row">
						<span
							class="ar-sub-icon"
							class:is-running={sub.status === 'running'}
							class:is-err={sub.status === 'error'}
							aria-hidden="true"
						>
							{#if sub.status === 'running'}
								<span class="ar-spinner"></span>
							{:else if sub.status === 'error'}
								<Icons name="alert" size={12} />
							{:else}
								<Icons name="check" size={12} />
							{/if}
						</span>
						<div class="ar-sub-copy">
							<div class="ar-sub-top">
								<span class="ar-sub-role">{sub.role}</span>
								<span class="ar-sub-desc">{sub.description}</span>
							</div>
							<div class="ar-sub-meta">
								{#if sub.thread_title}
									<button
										type="button"
										class="ar-link-btn ws-interactive"
										onclick={() => openThread(sub.thread_id)}
									>
										{sub.thread_title}
									</button>
								{/if}
								{#if sub.step_count}
									<span class="ws-tabular">{sub.step_count} {sub.step_count === 1 ? 'step' : 'steps'}</span>
								{/if}
								{#if sub.duration_ms}
									<span class="ws-tabular">{formatSubagentDuration(sub.duration_ms)}</span>
								{/if}
							</div>
						</div>
					</li>
				{/each}
			</ul>
		</section>
	{/if}

	<section class="ar-section" aria-label="Cross-agent messages">
		<div class="ar-subhead">
			<span class="ar-head-title">Recent exchanges</span>
			<span class="ar-count ws-tabular">{messageCount}</span>
			{#if messageCount > 0}
				<button
					type="button"
					class="ar-view-all-btn ws-interactive"
					onclick={() => workspaceStore.openComms()}
				>
					Open Comms
				</button>
			{/if}
		</div>

		{#if feedGroups.length === 0}
			<div class="ar-empty">No cross-agent messages yet.</div>
		{:else}
			<div class="ar-feed">
				{#each feedGroups as group (group.key)}
					{#if feedGroups.length > 1}
						<div class="ar-day-label">{group.label}</div>
					{/if}
					{#each group.items as msg (msg.id)}
						{@const isOpen = Boolean(expandedMessages[msg.id])}
						<article class="ar-msg">
							<div class="ar-msg-head">
								<div class="ar-msg-route">
									<span class="ar-msg-from">{msg.fromName}</span>
									<span class="ar-msg-arrow" aria-hidden="true">→</span>
									<span class="ar-msg-to">{msg.toName}</span>
								</div>
								<div class="ar-msg-meta">
									<span
										class="ar-msg-status"
										class:is-err={msg.status === 'failed'}
										class:is-warn={msg.status === 'queued' || msg.status === 'waiting'}
									>
										{msg.statusLabel}
									</span>
									{#if msg.timeLabel}
										<span class="ar-msg-time ws-tabular">{msg.timeLabel}</span>
									{/if}
								</div>
							</div>

							{#if msg.hasFullBody}
								<button
									type="button"
									class="ar-msg-toggle ws-interactive"
									aria-expanded={isOpen}
									onclick={() => toggleMessage(msg.id)}
								>
									<span class="ar-msg-body" class:is-expanded={isOpen}>
										{isOpen ? msg.body : msg.preview}
									</span>
									<span class="ar-msg-chevron" aria-hidden="true">
										<Icons name={isOpen ? 'chevron-down' : 'chevron-right'} size={12} />
									</span>
								</button>
							{:else}
								<p class="ar-msg-body is-static">{msg.preview}</p>
							{/if}

							{#if msg.replyTo || msg.threadId}
								<div class="ar-msg-foot">
									{#if msg.replyTo}
										<span class="ar-reply-tag ws-mono">reply {msg.replyTo.slice(0, 10)}</span>
									{/if}
									{#if msg.threadId}
										<button
											type="button"
											class="ar-link-btn ws-interactive"
											onclick={() => openThread(msg.threadId)}
										>
											Open thread
										</button>
									{/if}
								</div>
							{/if}
						</article>
					{/each}
				{/each}
			</div>
		{/if}
	</section>

	<section class="ar-steer" aria-label="Steer peer agent">
		<div class="ar-subhead">
			<span class="ar-head-title">Steer peer</span>
			{#if nearByteCap}
				<span class="ar-byte-count ws-tabular" class:is-err={overByteCap}>
					{draftBytes} / {RELAY_TEXT_MAX_BYTES} B
				</span>
			{/if}
		</div>

		{#if sendError}
			<div class="ar-banner is-err" role="alert">
				<span>{sendError}</span>
			</div>
		{/if}

		<div class="ar-steer-row">
			<label class="ar-sr-only" for="ar-peer-select">Target peer agent</label>
			<select
				id="ar-peer-select"
				class="ar-select"
				bind:value={selectedTarget}
				disabled={sending || peers.length === 0 || relayOff}
			>
				{#if peers.length === 0}
					<option value="">No peers available</option>
				{:else}
					{#each peers as peer (peer.id)}
						<option value={peer.id} disabled={!canSteerPeer(peer) || relayOff}>
							{peer.name} ({peerStateLabel(peer.state)}{peer.branch ? ` · ${peer.branch}` : ''})
						</option>
					{/each}
					{#if steerablePeers.length > 1 && !relayOff}
						<option value="@all">@all ({steerablePeers.length} reachable peers)</option>
					{/if}
				{/if}
			</select>
		</div>

		{#if replyToId}
			<div class="ar-reply-bar">
				<span class="ws-mono">reply_to={replyToId}</span>
				<button
					type="button"
					class="ar-reply-clear ws-interactive"
					aria-label="Clear reply target"
					onclick={() => (replyToId = '')}
				>
					<Icons name="x" size={11} />
				</button>
			</div>
		{/if}

		<textarea
			bind:this={composerInputEl}
			class="ar-textarea ws-scroll"
			rows="2"
			placeholder={relayOff
				? 'Agent relay is turned off on this machine'
				: steerablePeers.length > 0
					? 'Send instructions or hand off a task…'
					: 'Start an agent in tmux or a thread to steer it'}
			bind:value={draftText}
			disabled={sending || steerablePeers.length === 0 || relayOff}
			onkeydown={handleComposerKeydown}
		></textarea>

		<div class="ar-steer-foot">
			<button
				type="button"
				class="ar-send-btn ws-interactive"
				disabled={!canSend}
				aria-busy={sending}
				onclick={() => void handleSend()}
			>
				<Icons name="send" size={12} />
				<span>{sending ? 'Sending…' : 'Send'}</span>
			</button>
		</div>
	</section>
	{/if}
</div>

<style>
	.ar-root {
		display: flex;
		flex-direction: column;
		gap: 16px;
		color: var(--ws-ink);
	}

	.ar-head,
	.ar-subhead {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.ar-head-meta {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.ar-head-title {
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ar-count {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: 18px;
		height: 18px;
		padding: 0 5px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	.ar-status-pill {
		display: inline-flex;
		align-items: center;
		height: 18px;
		padding: 0 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.ar-status-pill.is-warn {
		background: var(--ws-warn-bg);
		border: 1px solid var(--ws-warn-border);
		color: var(--hk-warn);
	}

	.ar-refresh-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.ar-refresh-btn:disabled {
		opacity: 0.55;
		cursor: default;
	}

	.ar-banner {
		padding: 8px 10px;
		border-radius: var(--ws-radius-sm);
		font-size: var(--ws-text-sm);
		line-height: 1.4;
	}
	.ar-banner.is-err {
		background: var(--hk-err-wash);
		color: var(--hk-err);
		border: 1px solid var(--ws-border-soft);
	}

	.ar-section {
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.ar-empty {
		padding: 12px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}

	.ar-peer-list,
	.ar-sub-list {
		display: flex;
		flex-direction: column;
		gap: 6px;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.ar-peer-row {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 8px;
		padding: 9px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-panel-card-bg);
	}
	.ar-peer-row.is-selected {
		border-color: var(--ws-border-hover);
		background: var(--ws-selected-row-bg);
	}

	.ar-peer-main {
		display: flex;
		align-items: flex-start;
		gap: 8px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ar-dot {
		width: 7px;
		height: 7px;
		margin-top: 6px;
		flex: none;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-ink-muted);
	}
	.ar-dot.is-working {
		background: var(--ws-accent);
		box-shadow: 0 0 0 2px var(--ws-status-working-wash);
	}
	.ar-dot.is-needs-input {
		background: var(--hk-warn-dot);
	}

	.ar-agent-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		flex: none;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
	}

	.ar-peer-copy {
		display: flex;
		flex-direction: column;
		gap: 3px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ar-peer-top {
		display: flex;
		align-items: center;
		flex-wrap: nowrap;
		gap: 6px;
		min-width: 0;
	}

	.ar-peer-name {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ar-peer-state {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		white-space: nowrap;
		flex-shrink: 0;
	}

	.ar-peer-sub {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: 6px;
		min-width: 0;
	}

	.ar-meta-chip {
		display: inline-flex;
		align-items: center;
		gap: 3px;
		max-width: 100%;
		padding: 1px 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ar-meta-dir {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		max-width: 150px;
	}

	.ar-badge {
		display: inline-flex;
		align-items: center;
		padding: 1px 6px;
		border-radius: var(--ws-radius-pill);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}
	.ar-badge.is-warn {
		background: var(--ws-warn-bg);
		border: 1px solid var(--ws-warn-border);
		color: var(--hk-warn);
	}

	.ar-peer-actions {
		display: flex;
		align-items: center;
		gap: 4px;
		flex: none;
	}

	.ar-mini-btn {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}
	.ar-mini-btn.is-active {
		background: var(--ws-invert-bg);
		border-color: transparent;
		color: var(--ws-invert-ink);
	}

	/* Observed subagents */
	.ar-sub-row {
		display: flex;
		align-items: flex-start;
		gap: 8px;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-panel-card-bg);
	}

	.ar-sub-icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 16px;
		height: 16px;
		margin-top: 2px;
		flex: none;
		color: var(--ws-ink-2);
	}
	.ar-sub-icon.is-err {
		color: var(--hk-err);
	}

	.ar-spinner {
		width: 11px;
		height: 11px;
		border: 1.5px solid var(--ws-border-strong);
		border-top-color: var(--ws-ink);
		border-radius: var(--ws-radius-pill);
		animation: ar-spin 0.8s linear infinite;
	}

	@keyframes ar-spin {
		to {
			transform: rotate(360deg);
		}
	}

	.ar-sub-copy {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.ar-sub-top {
		display: flex;
		align-items: baseline;
		gap: 6px;
		min-width: 0;
	}

	.ar-sub-role {
		flex: none;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 600;
	}

	.ar-sub-desc {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.ar-sub-meta {
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.ar-sub-meta > span {
		flex: none;
		white-space: nowrap;
	}

	/* Cross-agent message feed */
	.ar-feed {
		display: flex;
		flex-direction: column;
		gap: 6px;
		max-height: 280px;
		overflow-y: auto;
	}

	.ar-day-label {
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink-3);
		padding: 2px 2px 0;
	}

	.ar-msg {
		display: flex;
		flex-direction: column;
		gap: 4px;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-panel-card-bg);
	}

	.ar-msg-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		flex-wrap: wrap;
	}

	.ar-msg-route {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		min-width: 0;
		font-size: var(--ws-text-xs);
		font-weight: 600;
		color: var(--ws-ink);
	}

	.ar-msg-arrow {
		color: var(--ws-ink-muted);
	}

	.ar-msg-meta {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		font-size: var(--ws-text-xs);
	}

	.ar-msg-status {
		color: var(--ws-ink-3);
	}
	.ar-msg-status.is-warn {
		color: var(--hk-warn);
	}
	.ar-msg-status.is-err {
		color: var(--hk-err);
	}

	.ar-msg-time {
		color: var(--ws-ink-muted);
	}

	.ar-msg-toggle {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 6px;
		width: 100%;
		padding: 2px 0;
		border: 0;
		background: transparent;
		text-align: left;
		color: var(--ws-ink-2);
		font: inherit;
		cursor: pointer;
	}

	.ar-msg-body {
		margin: 0;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		color: var(--ws-ink-2);
		word-break: break-word;
	}
	.ar-msg-body.is-expanded {
		white-space: pre-wrap;
		color: var(--ws-ink);
	}

	.ar-msg-chevron {
		flex: none;
		margin-top: 2px;
		color: var(--ws-ink-3);
	}

	.ar-msg-foot {
		display: flex;
		align-items: center;
		gap: 8px;
		padding-top: 2px;
	}

	.ar-reply-tag {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}

	.ar-link-btn {
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		text-align: left;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		cursor: pointer;
	}

	/* Direct steer composer */
	.ar-steer {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding-top: 12px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.ar-byte-count {
		font-size: var(--ws-text-xs);
		color: var(--ws-ink-3);
	}
	.ar-byte-count.is-err {
		color: var(--hk-err);
		font-weight: 600;
	}

	.ar-select,
	.ar-textarea {
		width: 100%;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
	}

	.ar-select {
		height: 34px;
		padding: 0 10px;
	}

	.ar-textarea {
		padding: 8px 10px;
		min-height: 64px;
		resize: vertical;
		line-height: 1.45;
	}

	.ar-select:focus-visible,
	.ar-textarea:focus-visible {
		outline: none;
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}

	.ar-reply-bar {
		display: inline-flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
		padding: 4px 8px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
	}

	.ar-reply-clear {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 20px;
		height: 20px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
	}

	.ar-steer-foot {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: 8px;
	}

	.ar-send-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 32px;
		padding: 0 12px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}
	.ar-send-btn:disabled {
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, transparent);
		cursor: not-allowed;
	}

	.ar-sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		padding: 0;
		margin: -1px;
		overflow: hidden;
		clip: rect(0, 0, 0, 0);
		white-space: nowrap;
		border: 0;
	}

	.ar-head-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
	}

	.ar-open-comms-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 26px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.ar-reach-pill {
		font-size: 10px;
		padding: 1px 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-surface-2);
		color: var(--ws-ink-2);
	}

	.ar-view-all-btn {
		margin-left: auto;
		border: 0;
		background: transparent;
		padding: 0;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.ar-open-comms-btn:hover,
		.ar-refresh-btn:hover:not(:disabled),
		.ar-mini-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.ar-view-all-btn:hover,
		.ar-msg-toggle:hover {
			color: var(--ws-ink);
		}
		.ar-link-btn:hover {
			color: var(--ws-ink);
			text-decoration: underline;
		}
	}

	@media (pointer: coarse) {
		.ar-select,
		.ar-textarea {
			font-size: 16px;
		}
	}

	@media (max-width: 767.98px) {
		.ar-open-comms-btn,
		.ar-refresh-btn,
		.ar-mini-btn,
		.ar-select,
		.ar-send-btn {
			min-height: 44px;
		}
		.ar-msg-toggle {
			min-height: 44px;
			align-items: center;
		}
		.ar-peer-row {
			flex-direction: column;
		}
		.ar-peer-actions {
			width: 100%;
			justify-content: flex-end;
		}
	}
</style>
