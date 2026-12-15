<script lang="ts">
	import { tick } from 'svelte';
	import { MediaQuery } from 'svelte/reactivity';
	import { toast } from 'svelte-sonner';
	import { renderMarkdown } from '$lib/workspace/markdown';
	import {
		buildCommsConversations,
		canSteerPeer,
		formatPeerAgentKind,
		formatRelaySendError,
		peerReachLabel,
		peerStateLabel,
		RELAY_TEXT_MAX_BYTES,
		relayStatusLabel,
		utf8ByteLength,
		validateRelaySendDraft
	} from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { RelayMessage, RelayPeerAgent } from '$lib/workspace/types';
	import AgentBrandIcon from '../shell/AgentBrandIcon.svelte';
	import Icons from '../shell/Icons.svelte';

	const narrowQuery = new MediaQuery('max-width: 959.98px');
	let isNarrow = $derived(narrowQuery.current);

	let draftText = $state('');
	let replyToId = $state('');
	let sending = $state(false);
	let sendError = $state<string | null>(null);
	let mobileSection = $state<'feed' | 'channels'>('feed');
	let expandedMessages = $state<Record<string, boolean>>({});
	let timelineEl = $state<HTMLDivElement | null>(null);
	let composerEl = $state<HTMLTextAreaElement | null>(null);

	let machine = $derived(workspaceStore.activeMachine);
	let machineSlug = $derived(workspaceStore.activeMachineSlug);
	let isMachineAwake = $derived(
		Boolean(machine && machine.state === 'running' && !machine.resting)
	);
	let data = $derived(workspaceStore.relayData);
	let loading = $derived(workspaceStore.relayLoading);
	let loadError = $derived(workspaceStore.relayError);

	let peers = $derived(data?.peers ?? []);
	let steerablePeers = $derived(peers.filter(canSteerPeer));
	let allMessages = $derived(data?.messages ?? []);
	let broadcastMessages = $derived(allMessages.filter((m) => Boolean(m.is_broadcast)));
	let conversations = $derived(buildCommsConversations(allMessages, peers, workspaceStore.nowMs));

	let activeChannel = $derived(workspaceStore.commsChannel || 'all');
	let activeConversation = $derived(
		conversations.find((c) => c.key === activeChannel) ?? null
	);

	let visibleMessages = $derived.by<RelayMessage[]>(() => {
		if (activeChannel === 'broadcast') {
			return broadcastMessages;
		}
		if (activeConversation) {
			return activeConversation.messages;
		}
		return allMessages;
	});

	let activeWorkingPeers = $derived.by<RelayPeerAgent[]>(() => {
		if (activeConversation) {
			const ids = new Set(activeConversation.participants.map((p) => p.id));
			return peers.filter((p) => p.state === 'working' && ids.has(p.id));
		}
		return peers.filter((p) => p.state === 'working');
	});

	let channelTitle = $derived.by(() => {
		if (activeChannel === 'broadcast') return 'Broadcasts';
		if (activeConversation) {
			return activeConversation.label;
		}
		return 'All activity';
	});

	let channelSubtitle = $derived.by(() => {
		if (activeChannel === 'broadcast') {
			return `${broadcastMessages.length} ${broadcastMessages.length === 1 ? 'broadcast' : 'broadcasts'}`;
		}
		if (activeConversation) {
			return `${activeConversation.messageCount} ${activeConversation.messageCount === 1 ? 'message' : 'messages'}`;
		}
		const liveCount = peers.length;
		return `${liveCount} ${liveCount === 1 ? 'peer' : 'peers'} · ${allMessages.length} ${allMessages.length === 1 ? 'message' : 'messages'}`;
	});

	let relayOff = $derived(Boolean(data && data.relay_available && !data.relay_enabled));
	let selectedTarget = $derived.by(() => {
		const stored = workspaceStore.commsComposerTarget;
		if (stored === '@all' && steerablePeers.length > 0 && !relayOff) return '@all';
		if (stored && steerablePeers.some((p) => p.id === stored)) return stored;
		return steerablePeers[0]?.id ?? '';
	});

	let draftBytes = $derived(utf8ByteLength(draftText));
	let nearByteCap = $derived(draftBytes > RELAY_TEXT_MAX_BYTES * 0.75);
	let overByteCap = $derived(draftBytes > RELAY_TEXT_MAX_BYTES);
	let canSend = $derived(
		Boolean(
			machineSlug &&
				isMachineAwake &&
				selectedTarget &&
				draftText.trim() &&
				!overByteCap &&
				!sending &&
				!relayOff
		)
	);

	// Reset local composer and UI state when switching machines.
	$effect(() => {
		void machineSlug;
		draftText = '';
		replyToId = '';
		sendError = null;
		expandedMessages = {};
		mobileSection = 'feed';
	});

	$effect(() => {
		if (machineSlug && isMachineAwake && !data && !loading) {
			void workspaceStore.refreshRelay({ silent: false, machine: machineSlug });
		}
	});

	$effect(() => {
		void visibleMessages.length;
		void activeChannel;
		const el = timelineEl;
		if (!el) return;
		const raf = requestAnimationFrame(() => {
			el.scrollTop = el.scrollHeight;
		});
		return () => cancelAnimationFrame(raf);
	});

	function selectChannel(channelKey: string): void {
		workspaceStore.commsChannel = channelKey;
		mobileSection = 'feed';
		if (channelKey === 'broadcast' && steerablePeers.length > 0) {
			workspaceStore.commsComposerTarget = '@all';
		} else {
			const conv = conversations.find((c) => c.key === channelKey);
			if (conv) {
				const reachable = conv.participants
					.map((p) => steerablePeers.find((sp) => sp.id === p.id))
					.find(Boolean);
				if (reachable) {
					workspaceStore.commsComposerTarget = reachable.id;
				}
			}
		}
	}

	function messagePeer(peer: RelayPeerAgent, replyId?: string): void {
		if (canSteerPeer(peer)) {
			workspaceStore.commsComposerTarget = peer.id;
		}
		if (replyId) {
			replyToId = replyId;
		}
		sendError = null;
		mobileSection = 'feed';
		void tick().then(() => composerEl?.focus());
	}

	function replyToMessage(msg: RelayMessage): void {
		replyToId = msg.id;
		const senderPeer = peers.find(
			(p) =>
				p.id === msg.from ||
				(msg.from_thread_id && p.thread_id === msg.from_thread_id) ||
				p.name === msg.from_name
		);
		if (senderPeer && canSteerPeer(senderPeer)) {
			workspaceStore.commsComposerTarget = senderPeer.id;
		}
		sendError = null;
		void tick().then(() => composerEl?.focus());
	}

	function openThread(threadId?: string): void {
		if (!threadId || !machineSlug) return;
		void workspaceStore.selectThread(machineSlug, threadId);
	}

	function peerForSender(msg: RelayMessage): RelayPeerAgent | undefined {
		return peers.find(
			(p) =>
				(msg.from && p.id === msg.from) ||
				(msg.from_thread_id && p.thread_id === msg.from_thread_id) ||
				(msg.from_name && p.name === msg.from_name)
		);
	}

	function peerForTarget(msg: RelayMessage): RelayPeerAgent | undefined {
		if (msg.is_broadcast) return undefined;
		return peers.find(
			(p) =>
				(msg.to && p.id === msg.to) ||
				(msg.to_thread_id && p.thread_id === msg.to_thread_id) ||
				(msg.to_name && p.name === msg.to_name)
		);
	}

	function messageBody(msg: RelayMessage): string {
		return (msg.body || msg.preview || '').trim();
	}

	function formatTime(iso?: string): string {
		if (!iso) return '';
		const d = new Date(iso);
		if (Number.isNaN(d.getTime())) return '';
		return d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
	}

	function isLongBody(body: string): boolean {
		return body.length > 480 || body.split('\n').length > 8;
	}

	function toggleExpanded(id: string): void {
		expandedMessages = { ...expandedMessages, [id]: !expandedMessages[id] };
	}

	function statusTone(status?: string): 'ok' | 'pending' | 'error' {
		if (status === 'failed') return 'error';
		if (status === 'queued' || status === 'waiting') return 'pending';
		return 'ok';
	}

	async function handleSend(): Promise<void> {
		if (!machineSlug || !isMachineAwake || sending || relayOff) return;
		const validation = validateRelaySendDraft(selectedTarget, draftText);
		if (validation) {
			sendError = validation;
			return;
		}
		sending = true;
		sendError = null;
		const text = draftText.trim();
		const target = selectedTarget;
		const replyTo = replyToId.trim() || undefined;
		try {
			const res = await workspaceStore.sendRelayMessage(
				{
					to: target,
					text,
					reply_to: replyTo
				},
				machineSlug
			);
			draftText = '';
			replyToId = '';
			if (res.broadcast && activeChannel !== 'all' && activeChannel !== 'broadcast') {
				workspaceStore.commsChannel = 'broadcast';
			}
		} catch (err) {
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

<section class="comms-root" data-testid="agent-comms-view" aria-label="Agent Comms">
	<aside
		class="comms-sidebar"
		class:is-mobile-open={mobileSection === 'channels'}
		aria-label="Conversations and peers"
	>
		<div class="comms-sidebar-mob-head">
			<span class="comms-sidebar-title">Channels and peers</span>
			<button
				type="button"
				class="comms-head-btn ws-interactive"
				aria-label="Back to messages"
				onclick={() => {
					mobileSection = 'feed';
				}}
			>
				<Icons name="x" size={14} />
				<span>Close</span>
			</button>
		</div>

		<div class="comms-sidebar-scroll ws-scroll">
			<div class="comms-group">
				<div class="comms-group-label">Channels</div>
				<button
					type="button"
					class="comms-nav-item ws-interactive"
					class:is-active={activeChannel === 'all'}
					onclick={() => selectChannel('all')}
				>
					<span class="comms-nav-icon" aria-hidden="true">
						<Icons name="message" size={13} />
					</span>
					<span class="comms-nav-name">All activity</span>
					<span class="comms-nav-count ws-tabular">{allMessages.length}</span>
				</button>
				<button
					type="button"
					class="comms-nav-item ws-interactive"
					class:is-active={activeChannel === 'broadcast'}
					onclick={() => selectChannel('broadcast')}
				>
					<span class="comms-nav-icon" aria-hidden="true">
						<Icons name="layers" size={13} />
					</span>
					<span class="comms-nav-name">Broadcasts</span>
					<span class="comms-nav-count ws-tabular">{broadcastMessages.length}</span>
				</button>
			</div>

			{#if conversations.length > 0}
				<div class="comms-group">
					<div class="comms-group-label">Direct conversations</div>
					{#each conversations as conv (conv.key)}
						{@const isActive = activeChannel === conv.key}
						<button
							type="button"
							class="comms-conv-item ws-interactive"
							class:is-active={isActive}
							onclick={() => selectChannel(conv.key)}
						>
							<div class="comms-conv-top">
								<span class="comms-conv-pair">
									{#if conv.hasWorkingPeer}
										<span class="comms-dot is-working" aria-hidden="true"></span>
									{/if}
									<span class="comms-conv-names">{conv.label}</span>
								</span>
								<span class="comms-nav-count ws-tabular">{conv.messageCount}</span>
							</div>
							{#if conv.lastPreview}
								<span class="comms-conv-preview">{conv.lastPreview}</span>
							{/if}
						</button>
					{/each}
				</div>
			{/if}

			<div class="comms-group">
				<div class="comms-group-label">Live peers</div>
				{#if peers.length === 0}
					<div class="comms-sidebar-empty">
						{loading ? 'Loading peers…' : 'No active peers on this machine.'}
					</div>
				{:else}
					<ul class="comms-peer-list">
						{#each peers as peer (peer.id)}
							{@const steerable = canSteerPeer(peer)}
							{@const isTarget = selectedTarget === peer.id}
							<li class="comms-peer-row" class:is-selected={isTarget}>
								<div class="comms-peer-head">
									<span
										class="comms-dot"
										class:is-working={peer.state === 'working'}
										class:is-needs-input={peer.state === 'needs_input'}
										aria-hidden="true"
									></span>
									<span class="comms-peer-icon" aria-hidden="true">
										<AgentBrandIcon kind={peer.agent} size={13} />
									</span>
									<span class="comms-peer-name">{peer.name}</span>
									<span class="comms-reach-tag">
										{peerReachLabel(peer.reach, peer.terminal)}
									</span>
								</div>
								<div class="comms-peer-meta">
									<span class="comms-peer-state">{peerStateLabel(peer.state)}</span>
									{#if peer.branch}
										<span class="comms-branch-chip ws-mono">
											<Icons name="git-branch" size={10} />
											<span>{peer.branch}</span>
										</span>
									{/if}
								</div>
								<div class="comms-peer-actions">
									{#if steerable && !relayOff}
										<button
											type="button"
											class="comms-mini-btn ws-interactive"
											onclick={() => messagePeer(peer)}
										>
											Message
										</button>
									{/if}
									{#if peer.thread_id}
										<button
											type="button"
											class="comms-mini-btn ws-interactive"
											onclick={() => openThread(peer.thread_id)}
										>
											Open thread
										</button>
									{/if}
								</div>
							</li>
						{/each}
					</ul>
				{/if}
			</div>
		</div>
	</aside>

	<div class="comms-main" class:is-mobile-hidden={mobileSection === 'channels'}>
		<header class="comms-main-head">
			<div class="comms-head-left">
				<button
					type="button"
					class="comms-mob-toggle ws-interactive"
					onclick={() => {
						mobileSection = mobileSection === 'channels' ? 'feed' : 'channels';
					}}
				>
					<Icons name="sidebar" size={14} />
					<span>Peers ({peers.length})</span>
				</button>
				<div class="comms-head-titles">
					<h2 class="comms-channel-title">{channelTitle}</h2>
					<span class="comms-channel-sub ws-tabular">{channelSubtitle}</span>
					{#if relayOff}
						<span class="comms-relay-off-pill">Relay off</span>
					{/if}
				</div>
			</div>

			<div class="comms-head-actions">
				<button
					type="button"
					class="comms-head-btn ws-interactive"
					aria-label="Refresh peer messages"
					title="Refresh peer messages"
					disabled={!isMachineAwake || loading}
					onclick={() => void workspaceStore.refreshRelay({ silent: false, machine: machineSlug })}
				>
					<Icons name="refresh" size={13} />
					<span>Refresh</span>
				</button>
				<button
					type="button"
					class="comms-head-btn comms-head-btn--back ws-interactive"
					aria-label="Back to thread"
					title="Back to thread"
					onclick={() => workspaceStore.closeComms()}
				>
					<Icons name="arrow-left" size={13} />
					<span>Back to thread</span>
				</button>
			</div>
		</header>

		<div class="comms-mob-strip" role="tablist" aria-label="Comms channels">
			<button
				type="button"
				role="tab"
				aria-selected={activeChannel === 'all'}
				class="comms-mob-pill ws-interactive"
				class:is-active={activeChannel === 'all'}
				onclick={() => selectChannel('all')}
			>
				All ({allMessages.length})
			</button>
			<button
				type="button"
				role="tab"
				aria-selected={activeChannel === 'broadcast'}
				class="comms-mob-pill ws-interactive"
				class:is-active={activeChannel === 'broadcast'}
				onclick={() => selectChannel('broadcast')}
			>
				Broadcasts ({broadcastMessages.length})
			</button>
			{#each conversations as conv (conv.key)}
				<button
					type="button"
					role="tab"
					aria-selected={activeChannel === conv.key}
					class="comms-mob-pill ws-interactive"
					class:is-active={activeChannel === conv.key}
					onclick={() => selectChannel(conv.key)}
				>
					{conv.label}
				</button>
			{/each}
		</div>

		{#if loadError}
			<div class="comms-alert" role="alert">{loadError}</div>
		{/if}

		<div
			class="comms-timeline ws-scroll"
			bind:this={timelineEl}
			role="log"
			aria-live="polite"
			aria-label="Agent messages"
		>
			{#if !isMachineAwake}
				<div class="comms-empty">
					<p class="comms-empty-title">Machine is not awake</p>
					<p class="comms-empty-sub">Wake or start this machine to view live peer messages.</p>
				</div>
			{:else if loading && !data}
				<div class="comms-empty">
					<p class="comms-empty-sub">Loading peer messages…</p>
				</div>
			{:else if visibleMessages.length === 0}
				<div class="comms-empty">
					<p class="comms-empty-title">
						{activeChannel === 'broadcast' ? 'No broadcasts yet' : 'No peer messages yet'}
					</p>
					<p class="comms-empty-sub">
						Messages agents send through repose-agents and messages you send below appear here live.
					</p>
				</div>
			{:else}
				<div class="comms-feed-inner">
					{#each visibleMessages as msg (msg.id)}
						{@const senderPeer = peerForSender(msg)}
						{@const targetPeer = peerForTarget(msg)}
						{@const senderThread = msg.from_thread_id || senderPeer?.thread_id}
						{@const targetThread = msg.to_thread_id || targetPeer?.thread_id}
						{@const senderAgent = msg.from_agent || senderPeer?.agent || ''}
						{@const body = messageBody(msg)}
						{@const isLong = isLongBody(body)}
						{@const isExpanded = Boolean(expandedMessages[msg.id])}
						{@const tone = statusTone(msg.status)}
						<article class="comms-msg" data-comms-msg-id={msg.id}>
							<div class="comms-msg-head">
								<div class="comms-msg-ident">
									<span class="comms-msg-avatar" aria-hidden="true">
										{#if senderAgent}
											<AgentBrandIcon kind={senderAgent} size={14} />
										{:else}
											<Icons name="message" size={13} />
										{/if}
									</span>
									{#if senderThread}
										<button
											type="button"
											class="comms-entity-link ws-interactive"
											onclick={() => openThread(senderThread)}
										>
											{msg.from_name || msg.from || 'peer'}
										</button>
									{:else}
										<span class="comms-entity-name">{msg.from_name || msg.from || 'peer'}</span>
									{/if}
									{#if msg.from_branch || senderPeer?.branch}
										<span class="comms-branch-chip ws-mono">
											<Icons name="git-branch" size={10} />
											<span>{msg.from_branch || senderPeer?.branch}</span>
										</span>
									{/if}
									<span class="comms-arrow" aria-hidden="true">→</span>
									{#if msg.is_broadcast}
										<span class="comms-broadcast-pill">
											{msg.to_all ? '@all' : msg.to_name || 'Broadcast'}
										</span>
									{:else if targetThread}
										<button
											type="button"
											class="comms-entity-link ws-interactive"
											onclick={() => openThread(targetThread)}
										>
											{msg.to_name || msg.to || 'peer'}
										</button>
									{:else}
										<span class="comms-entity-name">{msg.to_name || msg.to || 'peer'}</span>
									{/if}
									{#if msg.reply_to}
										<span class="comms-reply-tag">Reply</span>
									{/if}
								</div>

								<div class="comms-msg-meta">
									{#if msg.status}
										<span
											class="comms-status"
											class:is-ok={tone === 'ok'}
											class:is-pending={tone === 'pending'}
											class:is-error={tone === 'error'}
										>
											<span class="comms-status-dot" aria-hidden="true"></span>
											<span>{relayStatusLabel(msg.status)}</span>
										</span>
									{/if}
									{#if formatTime(msg.timestamp)}
										<span class="comms-time ws-tabular">{formatTime(msg.timestamp)}</span>
									{/if}
									{#if senderPeer && canSteerPeer(senderPeer) && !relayOff}
										<button
											type="button"
											class="comms-reply-btn ws-interactive"
											onclick={() => replyToMessage(msg)}
										>
											Reply
										</button>
									{/if}
								</div>
							</div>

							{#if body}
								<div class="comms-msg-body ws-md" class:is-clamped={isLong && !isExpanded}>
									<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML -->
									{@html renderMarkdown(body)}
								</div>
								{#if isLong}
									<button
										type="button"
										class="comms-expand-btn ws-interactive"
										onclick={() => toggleExpanded(msg.id)}
									>
										{isExpanded ? 'Show less' : 'Show full message'}
									</button>
								{/if}
							{/if}

							{#if msg.is_broadcast && msg.recipients && msg.recipients.length > 0}
								<div class="comms-recipients" aria-label="Broadcast recipients">
									{#each msg.recipients as rec (rec.id)}
										<span class="comms-rec-chip">
											<span class="comms-rec-name">{rec.name || rec.id}</span>
											<span class="comms-rec-state">{relayStatusLabel(rec.status)}</span>
										</span>
									{/each}
								</div>
							{/if}
						</article>
					{/each}

					{#if activeWorkingPeers.length > 0}
						<div class="comms-working-bar" aria-live="polite">
							<span class="ws-work-bars" aria-hidden="true">
								<span></span><span></span><span></span>
							</span>
							<span class="comms-working-text">
								{activeWorkingPeers.map((p) => p.name).join(', ')}
								{activeWorkingPeers.length === 1 ? ' is working' : ' are working'}
							</span>
						</div>
					{/if}
				</div>
			{/if}
		</div>

		<footer class="comms-composer">
			{#if replyToId}
				<div class="comms-reply-banner">
					<span class="comms-reply-label ws-mono">Replying to {replyToId}</span>
					<button
						type="button"
						class="comms-reply-clear ws-interactive"
						aria-label="Clear reply reference"
						onclick={() => {
							replyToId = '';
						}}
					>
						<Icons name="x" size={12} />
					</button>
				</div>
			{/if}

			<div class="comms-composer-row">
				<label class="comms-target-wrap">
					<span class="comms-target-prefix">To</span>
					<select
						class="comms-target-select"
						aria-label="Message recipient"
						disabled={!isMachineAwake || steerablePeers.length === 0 || sending || relayOff}
						value={selectedTarget}
						onchange={(e) => {
							workspaceStore.commsComposerTarget = (e.currentTarget as HTMLSelectElement).value;
							sendError = null;
						}}
					>
						{#if steerablePeers.length === 0}
							<option value="">No reachable peers</option>
						{:else}
							{#each steerablePeers as peer (peer.id)}
								<option value={peer.id} disabled={relayOff}>
									{peer.name} ({formatPeerAgentKind(peer.agent)} · {peerReachLabel(peer.reach, peer.terminal)})
								</option>
							{/each}
							{#if steerablePeers.length > 1 && !relayOff}
								<option value="@all">@all ({steerablePeers.length} reachable peers)</option>
							{/if}
						{/if}
					</select>
				</label>

				{#if nearByteCap}
					<span class="comms-bytes ws-tabular" class:is-over={overByteCap}>
						{draftBytes}/{RELAY_TEXT_MAX_BYTES} B
					</span>
				{/if}
			</div>

			<div class="comms-input-wrap">
				<textarea
					bind:this={composerEl}
					class="comms-textarea"
					rows="2"
					placeholder={relayOff
						? 'Agent relay is turned off on this machine'
						: selectedTarget === '@all'
							? isNarrow
								? 'Broadcast to all reachable peers'
								: 'Broadcast to all reachable peers (⌘↵ to send)'
							: isNarrow
								? 'Message a peer agent'
								: 'Message a peer agent (⌘↵ to send)'}
					disabled={!isMachineAwake || steerablePeers.length === 0 || sending || relayOff}
					bind:value={draftText}
					onkeydown={handleComposerKeydown}
				></textarea>
				<button
					type="button"
					class="comms-send-btn ws-interactive"
					disabled={!canSend}
					onclick={() => void handleSend()}
				>
					<Icons name="send" size={13} />
					<span>{sending ? 'Sending…' : 'Send'}</span>
				</button>
			</div>

			{#if sendError}
				<p class="comms-send-error" role="alert">{sendError}</p>
			{/if}
		</footer>
	</div>
</section>

<style>
	.comms-root {
		display: flex;
		flex: 1;
		min-height: 0;
		width: 100%;
		background: var(--ws-canvas-bg);
		color: var(--hk-text);
	}

	.comms-sidebar {
		width: 264px;
		flex: none;
		display: flex;
		flex-direction: column;
		min-height: 0;
		border-right: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
	}

	.comms-sidebar-mob-head {
		display: none;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		padding: 10px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
	}

	.comms-sidebar-title {
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--hk-text);
	}

	.comms-relay-off-pill {
		display: inline-flex;
		align-items: center;
		height: 20px;
		padding: 0 7px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-surface-2);
		color: var(--hk-warn);
		font-size: 11px;
		font-weight: 500;
	}

	.comms-sidebar-scroll {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		padding: 10px 8px 16px;
		display: flex;
		flex-direction: column;
		gap: 14px;
	}

	.comms-group {
		display: flex;
		flex-direction: column;
		gap: 3px;
	}

	.comms-group-label {
		padding: 0 8px 4px;
		font-size: 11px;
		font-weight: 500;
		color: var(--hk-text-3);
		letter-spacing: 0.02em;
	}

	.comms-nav-item,
	.comms-conv-item {
		display: flex;
		align-items: center;
		gap: 8px;
		width: 100%;
		padding: 6px 8px;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		text-align: left;
		cursor: pointer;
	}

	.comms-conv-item {
		flex-direction: column;
		align-items: stretch;
		gap: 3px;
		padding: 7px 8px;
	}

	.comms-nav-item.is-active,
	.comms-conv-item.is-active {
		background: var(--hk-surface-2);
		color: var(--hk-text);
		font-weight: 500;
	}

	@media (hover: hover) and (pointer: fine) {
		.comms-nav-item:hover,
		.comms-conv-item:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}

	.comms-nav-icon {
		display: inline-flex;
		align-items: center;
		color: var(--hk-text-3);
		flex: none;
	}

	.comms-nav-name {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.comms-nav-count {
		font-size: 11px;
		color: var(--hk-text-3);
		flex: none;
	}

	.comms-conv-top {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 6px;
	}

	.comms-conv-pair {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.comms-conv-names {
		font-size: var(--ws-text-sm);
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.comms-conv-preview {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.comms-sidebar-empty {
		padding: 8px;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.comms-peer-list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.comms-peer-row {
		display: flex;
		flex-direction: column;
		gap: 5px;
		padding: 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.comms-peer-row.is-selected {
		border-color: var(--ws-border-hover);
		background: var(--ws-selected-row-bg);
	}

	.comms-peer-head {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.comms-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--ws-ink-muted);
		flex: none;
	}

	.comms-dot.is-working {
		background: var(--ws-accent);
		box-shadow: 0 0 0 2px var(--ws-status-working-wash);
	}

	.comms-dot.is-needs-input {
		background: var(--hk-warn-dot, var(--hk-warn));
	}

	.comms-peer-icon {
		display: inline-flex;
		align-items: center;
		color: var(--hk-text-2);
		flex: none;
	}

	.comms-peer-name {
		flex: 1;
		min-width: 0;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--hk-text);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.comms-reach-tag {
		font-size: 10px;
		padding: 1px 5px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
		flex: none;
	}

	.comms-peer-meta {
		display: flex;
		align-items: center;
		gap: 6px;
		flex-wrap: wrap;
	}

	.comms-peer-state {
		font-size: 11px;
		color: var(--hk-text-3);
	}

	.comms-branch-chip {
		display: inline-flex;
		align-items: center;
		gap: 3px;
		height: 18px;
		padding: 0 5px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
		color: var(--hk-text-2);
		font-size: 11px;
		max-width: 140px;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.comms-peer-actions {
		display: flex;
		align-items: center;
		gap: 6px;
		margin-top: 2px;
	}

	.comms-mini-btn {
		height: 22px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-panel-bg);
		color: var(--hk-text-2);
		font: inherit;
		font-size: 11px;
		font-weight: 500;
		cursor: pointer;
	}

	@media (hover: hover) and (pointer: fine) {
		.comms-mini-btn:hover {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}

	/* Main pane */
	.comms-main {
		flex: 1;
		min-width: 0;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}

	.comms-main-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 10px 16px;
		border-bottom: 1px solid var(--ws-border-soft);
		background: var(--ws-canvas-bg);
	}

	.comms-head-left {
		display: flex;
		align-items: center;
		gap: 10px;
		min-width: 0;
	}

	.comms-mob-toggle {
		display: none;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.comms-head-titles {
		display: flex;
		align-items: baseline;
		gap: 8px;
		min-width: 0;
		flex-wrap: wrap;
	}

	.comms-channel-title {
		margin: 0;
		font-size: 14px;
		font-weight: 600;
		color: var(--hk-text);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.comms-channel-sub {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.comms-head-actions {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		flex: none;
	}

	.comms-head-btn {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		height: 28px;
		padding: 0 9px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.comms-head-btn:disabled {
		opacity: 0.5;
		cursor: default;
	}

	@media (hover: hover) and (pointer: fine) {
		.comms-head-btn:hover:not(:disabled) {
			background: var(--hk-hover);
			color: var(--hk-text);
		}
	}

	.comms-mob-strip {
		display: none;
		gap: 6px;
		padding: 8px 12px;
		border-bottom: 1px solid var(--ws-border-soft);
		overflow-x: auto;
	}

	.comms-mob-pill {
		flex: none;
		height: 26px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: 999px;
		background: var(--ws-elevated-bg);
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		white-space: nowrap;
	}

	.comms-mob-pill.is-active {
		background: var(--hk-surface-2);
		border-color: var(--ws-border-hover);
		color: var(--hk-text);
	}

	.comms-alert {
		margin: 10px 16px 0;
		padding: 8px 12px;
		border: 1px solid var(--hk-err);
		border-radius: var(--ws-radius-sm);
		color: var(--hk-err);
		font-size: var(--ws-text-xs);
	}

	.comms-timeline {
		flex: 1;
		min-height: 0;
		overflow-y: auto;
		padding: 16px;
	}

	.comms-feed-inner {
		max-width: 820px;
		margin: 0 auto;
		display: flex;
		flex-direction: column;
		gap: 10px;
	}

	.comms-empty {
		max-width: 420px;
		margin: 64px auto;
		text-align: center;
		display: flex;
		flex-direction: column;
		gap: 6px;
	}

	.comms-empty-title {
		margin: 0;
		font-size: 14px;
		font-weight: 500;
		color: var(--hk-text);
	}

	.comms-empty-sub {
		margin: 0;
		font-size: var(--ws-text-sm);
		color: var(--hk-text-3);
		line-height: 1.5;
	}

	.comms-msg {
		display: flex;
		flex-direction: column;
		gap: 6px;
		padding: 10px 14px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
	}

	.comms-msg-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		flex-wrap: wrap;
	}

	.comms-msg-ident {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		flex-wrap: wrap;
	}

	.comms-msg-avatar {
		display: inline-flex;
		align-items: center;
		color: var(--hk-text-2);
		flex: none;
	}

	.comms-entity-name,
	.comms-entity-link {
		font-size: var(--ws-text-sm);
		font-weight: 500;
		color: var(--hk-text);
	}

	.comms-entity-link {
		border: 0;
		background: transparent;
		padding: 0;
		font-family: inherit;
		cursor: pointer;
		text-decoration: underline;
		text-decoration-color: var(--ws-border-strong);
		text-underline-offset: 2px;
	}

	.comms-entity-link:hover {
		text-decoration-color: var(--hk-text);
	}

	.comms-arrow {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.comms-broadcast-pill,
	.comms-reply-tag {
		display: inline-flex;
		align-items: center;
		height: 19px;
		padding: 0 6px;
		border-radius: var(--ws-radius-sm);
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
		font-size: 11px;
		font-weight: 500;
	}

	.comms-msg-meta {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		margin-left: auto;
	}

	.comms-status {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		font-size: 11px;
		color: var(--hk-text-2);
	}

	.comms-status-dot {
		width: 6px;
		height: 6px;
		border-radius: 999px;
		background: var(--hk-text-3);
	}

	.comms-status.is-ok .comms-status-dot {
		background: var(--hk-ok-dot, var(--hk-ok));
	}

	.comms-status.is-pending .comms-status-dot {
		background: var(--hk-warn-dot, var(--hk-warn));
	}

	.comms-status.is-error {
		color: var(--hk-err);
	}

	.comms-status.is-error .comms-status-dot {
		background: var(--hk-err);
	}

	.comms-time {
		font-size: 11px;
		color: var(--hk-text-3);
	}

	.comms-reply-btn {
		height: 22px;
		padding: 0 7px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--hk-text-2);
		font: inherit;
		font-size: 11px;
		font-weight: 500;
		cursor: pointer;
	}

	.comms-reply-btn:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}

	.comms-msg-body {
		font-size: var(--ws-text-sm);
		line-height: 1.55;
		color: var(--hk-text);
	}

	.comms-msg-body :global(p:first-child) {
		margin-top: 0;
	}

	.comms-msg-body :global(p:last-child) {
		margin-bottom: 0;
	}

	.comms-msg-body.is-clamped {
		max-height: 160px;
		overflow: hidden;
		mask-image: linear-gradient(to bottom, var(--hk-text) 72%, transparent 100%);
	}

	.comms-expand-btn {
		align-self: flex-start;
		border: 0;
		background: transparent;
		padding: 0;
		color: var(--hk-text-2);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
	}

	.comms-recipients {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		padding-top: 4px;
		border-top: 1px solid var(--ws-border-soft);
	}

	.comms-rec-chip {
		display: inline-flex;
		align-items: center;
		gap: 5px;
		padding: 2px 7px;
		border-radius: var(--ws-radius-sm);
		border: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
		font-size: 11px;
	}

	.comms-rec-name {
		color: var(--hk-text);
		font-weight: 500;
	}

	.comms-rec-state {
		color: var(--hk-text-3);
	}

	.comms-working-bar {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		padding: 6px 10px;
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
	}

	.comms-composer {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding: 12px 16px 14px;
		border-top: 1px solid var(--ws-border-soft);
		background: var(--ws-panel-bg);
	}

	.comms-reply-banner {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		align-self: flex-start;
		padding: 3px 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		font-size: 11px;
		color: var(--hk-text-2);
	}

	.comms-reply-clear {
		display: inline-flex;
		align-items: center;
		border: 0;
		background: transparent;
		color: var(--hk-text-3);
		padding: 0;
		cursor: pointer;
	}

	.comms-composer-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
	}

	.comms-target-wrap {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		flex: 1;
	}

	.comms-target-prefix {
		font-size: var(--ws-text-xs);
		color: var(--hk-text-3);
		font-weight: 500;
	}

	.comms-target-select {
		height: 28px;
		max-width: 320px;
		padding: 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-xs);
	}

	.comms-bytes {
		font-size: 11px;
		color: var(--hk-text-3);
	}

	.comms-bytes.is-over {
		color: var(--hk-err);
	}

	.comms-input-wrap {
		display: flex;
		align-items: flex-end;
		gap: 8px;
	}

	.comms-textarea {
		flex: 1;
		min-height: 44px;
		max-height: 140px;
		padding: 8px 10px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-md);
		background: var(--ws-elevated-bg);
		color: var(--hk-text);
		font: inherit;
		font-size: var(--ws-text-sm);
		line-height: 1.45;
		resize: vertical;
	}

	.comms-textarea:focus {
		outline: none;
		border-color: var(--hk-accent);
	}

	.comms-send-btn {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 36px;
		padding: 0 12px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-md);
		background: var(--ws-invert-bg);
		color: var(--ws-invert-ink);
		font: inherit;
		font-size: var(--ws-text-xs);
		font-weight: 500;
		cursor: pointer;
		flex: none;
	}

	.comms-send-btn:disabled {
		background: var(--ws-primary-disabled-bg, var(--ws-btn-disabled-bg));
		color: var(--ws-primary-disabled-ink, var(--ws-btn-disabled-ink));
		border-color: var(--ws-primary-disabled-border, transparent);
		cursor: not-allowed;
	}

	.comms-send-error {
		margin: 0;
		font-size: var(--ws-text-xs);
		color: var(--hk-err);
	}

	@media (max-width: 959.98px) {
		.comms-sidebar {
			display: none;
			width: 100%;
			border-right: 0;
		}

		.comms-sidebar.is-mobile-open {
			display: flex;
		}

		.comms-sidebar-mob-head {
			display: flex;
		}

		.comms-main.is-mobile-hidden {
			display: none;
		}

		.comms-mob-toggle {
			display: inline-flex;
			min-height: 44px;
			height: 44px;
		}

		.comms-mob-strip {
			display: flex;
		}

		.comms-mob-pill {
			min-height: 44px;
			height: 44px;
		}

		.comms-head-btn {
			min-height: 44px;
			min-width: 44px;
			height: 44px;
			justify-content: center;
		}

		.comms-head-btn--back {
			display: none;
		}

		.comms-mini-btn,
		.comms-reply-btn,
		.comms-send-btn,
		.comms-target-select {
			min-height: 44px;
			height: 44px;
		}

		.comms-expand-btn {
			min-height: 44px;
			display: inline-flex;
			align-items: center;
		}

		.comms-textarea {
			resize: none;
			font-size: 16px;
		}

		.comms-main-head {
			padding: 8px 12px;
		}

		.comms-timeline {
			padding: 12px;
		}

		.comms-composer {
			padding: 10px 12px 12px;
		}

		.comms-main-head .comms-head-btn span {
			display: none;
		}
	}
</style>
