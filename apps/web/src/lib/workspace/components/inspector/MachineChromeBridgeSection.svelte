<script module lang="ts">
	export type ChromeBridgeStateLike =
		| 'inactive'
		| 'starting'
		| 'waiting_chrome_approval'
		| 'active'
		| 'error';

	export interface ChromeBridgeSnapshotLike {
		active: boolean;
		state?: ChromeBridgeStateLike;
		allow: readonly string[];
		error?: string;
	}

	export function normalizeAllowedHost(raw: string): string {
		let s = raw.trim().toLowerCase();
		if (!s) return '';
		s = s.replace(/^[a-z][a-z0-9+.-]*:\/\//, '');
		s = s.split(/[/?#]/)[0] ?? '';
		s = s.replace(/:\d+$/, '');
		s = s.replace(/\.$/, '');
		if (!s || /\s/.test(s)) return '';
		return s;
	}
</script>

<script lang="ts">
	import { toast } from 'svelte-sonner';
	import Icons from '../shell/Icons.svelte';

	let {
		slug,
		bridge,
		onStart,
		onStop
	}: {
		slug: string;
		bridge: ChromeBridgeSnapshotLike;
		onStart?: (slug: string, allow: string[]) => Promise<void>;
		onStop?: (slug: string) => Promise<void>;
	} = $props();

	let optimistic = $state<'on' | 'off' | null>(null);
	let optimisticAllow = $state<string[] | null>(null);
	let localError = $state<string | null>(null);
	let busyStop = $state<boolean>(false);
	let busyAllow = $state<boolean>(false);
	let allowOpen = $state<boolean>(false);
	let hostInput = $state<string>('');
	let opSeq = 0;

	const allowPanelId = $props.id();

	const serverState = $derived<ChromeBridgeStateLike>(
		bridge.state ?? (bridge.active ? 'active' : 'inactive')
	);

	const effectiveAllow = $derived<readonly string[]>(optimisticAllow ?? bridge.allow);

	// Reset local UI state when switching machines.
	$effect(() => {
		void slug;
		opSeq += 1;
		optimistic = null;
		optimisticAllow = null;
		localError = null;
		busyStop = false;
		busyAllow = false;
		allowOpen = false;
		hostInput = '';
	});

	// Reconcile optimistic allowlist once daemon state updates.
	$effect(() => {
		const srv = bridge.allow;
		if (
			optimisticAllow &&
			srv.length === optimisticAllow.length &&
			srv.every((h, i) => h === optimisticAllow![i])
		) {
			optimisticAllow = null;
		}
	});

	// Reconcile optimistic flip once daemon state catches up or errors.
	$effect(() => {
		const st = serverState;
		const err = bridge.error;
		void err;
		if (optimistic === 'on' && (st === 'active' || st === 'waiting_chrome_approval' || st === 'error')) {
			optimistic = null;
		} else if (optimistic === 'off' && (st === 'inactive' || st === 'error')) {
			optimistic = null;
		}
	});

	const effectiveState = $derived.by<ChromeBridgeStateLike>(() => {
		if (optimistic === 'off') return 'inactive';
		if (optimistic === 'on') {
			if (serverState === 'waiting_chrome_approval' || serverState === 'active') {
				return serverState;
			}
			return 'starting';
		}
		if (localError) return 'error';
		return serverState;
	});

	const isOn = $derived(
		effectiveState === 'starting' ||
			effectiveState === 'waiting_chrome_approval' ||
			effectiveState === 'active'
	);

	const isPending = $derived(
		effectiveState === 'starting' || effectiveState === 'waiting_chrome_approval'
	);

	const errorMessage = $derived(
		localError || (effectiveState === 'error' ? bridge.error || 'Could not connect to Chrome' : '')
	);

	const allowCount = $derived(effectiveAllow.length);

	const statusSubline = $derived.by(() => {
		if (effectiveState === 'starting') return 'Connecting…';
		if (effectiveState === 'waiting_chrome_approval') return 'Approve in Chrome…';
		if (effectiveState === 'active') return 'Connected';
		if (effectiveState === 'error') return errorMessage;
		return '';
	});

	const allowMeta = $derived(
		allowCount === 0 ? 'All sites' : `${allowCount} ${allowCount === 1 ? 'site' : 'sites'}`
	);

	const showAllowedSites = $derived(isOn || allowCount > 0);

	async function toggleBridge(): Promise<void> {
		if (!slug || busyStop) return;
		if (isOn) {
			if (!onStop) return;
			const seq = ++opSeq;
			localError = null;
			optimistic = 'off';
			busyStop = true;
			try {
				await onStop(slug);
				if (seq === opSeq && serverState === 'inactive') {
					optimistic = null;
				}
			} catch (err) {
				if (seq !== opSeq) return;
				optimistic = null;
				const msg = err instanceof Error ? err.message : 'Could not stop Chrome bridge';
				localError = msg;
				toast.error(msg);
			} finally {
				if (seq === opSeq) {
					busyStop = false;
				}
			}
			return;
		}

		if (!onStart) return;
		const seq = ++opSeq;
		localError = null;
		optimistic = 'on';
		try {
			await onStart(slug, [...effectiveAllow]);
			if (seq === opSeq && (serverState === 'active' || serverState === 'waiting_chrome_approval')) {
				optimistic = null;
			}
		} catch (err) {
			if (seq !== opSeq) return;
			optimistic = null;
			const msg = err instanceof Error ? err.message : 'Could not start Chrome bridge';
			localError = msg;
			toast.error(msg);
		}
	}

	async function updateAllowlist(nextAllow: string[]): Promise<boolean> {
		if (!slug || !onStart || busyAllow) return false;
		const seq = ++opSeq;
		busyAllow = true;
		localError = null;
		optimisticAllow = [...nextAllow];
		try {
			await onStart(slug, nextAllow);
			if (seq === opSeq) {
				optimisticAllow = null;
			}
			return true;
		} catch (err) {
			if (seq === opSeq) {
				optimisticAllow = null;
				const msg = err instanceof Error ? err.message : 'Could not update allowed sites';
				localError = msg;
				toast.error(msg);
			}
			return false;
		} finally {
			if (seq === opSeq) {
				busyAllow = false;
			}
		}
	}

	async function handleAddHost(): Promise<void> {
		const cleaned = normalizeAllowedHost(hostInput);
		if (!cleaned) return;
		if (effectiveAllow.some((h) => h.toLowerCase() === cleaned)) {
			hostInput = '';
			return;
		}
		hostInput = '';
		const ok = await updateAllowlist([...effectiveAllow, cleaned]);
		if (!ok) {
			hostInput = cleaned;
		}
	}

	async function handleRemoveHost(host: string): Promise<void> {
		const next = effectiveAllow.filter((h) => h !== host);
		await updateAllowlist(next);
	}
</script>

<section class="cb-sec" aria-label="Chrome bridge">
	<div class="cb-row">
		<div class="cb-copy">
			<span class="cb-title">Chrome bridge</span>
			{#if statusSubline}
				<span
					class="cb-sub"
					class:is-pending={isPending}
					class:is-err={effectiveState === 'error'}
				>
					{statusSubline}
				</span>
			{/if}
		</div>

		<button
			type="button"
			role="switch"
			class="cb-switch-btn ws-interactive"
			aria-checked={isOn}
			aria-label="Chrome bridge"
			disabled={busyStop || (!isOn && !onStart) || (isOn && !onStop)}
			onclick={() => void toggleBridge()}
		>
			<span
				class="ws-switch"
				class:is-on={isOn}
				class:cb-switch-pending={isPending}
				aria-hidden="true"
			>
				<span class="ws-switch-thumb"></span>
			</span>
		</button>
	</div>

	{#if showAllowedSites}
		<div class="cb-allow-wrap">
			<button
				type="button"
				class="cb-disc-btn ws-interactive"
				aria-expanded={allowOpen}
				aria-controls={allowPanelId}
				onclick={() => (allowOpen = !allowOpen)}
			>
				<span class="cb-disc-chev" class:is-open={allowOpen} aria-hidden="true">
					<Icons name="chevron-right" size={13} />
				</span>
				<span>Allowed sites</span>
				<span class="cb-disc-meta ws-tabular">{allowMeta}</span>
			</button>

			{#if allowOpen}
				<div id={allowPanelId} class="cb-allow-body">
					{#if effectiveAllow.length > 0}
						<div class="cb-host-list">
							{#each effectiveAllow as host (host)}
								<span class="cb-host-tag ws-mono">
									<span class="cb-host-name">{host}</span>
									<button
										type="button"
										class="cb-host-remove ws-interactive"
										disabled={busyAllow}
										aria-label={`Remove ${host}`}
										onclick={() => void handleRemoveHost(host)}
									>
										<Icons name="x" size={11} />
									</button>
								</span>
							{/each}
						</div>
					{/if}

					<form
						class="cb-add-form"
						onsubmit={(e) => {
							e.preventDefault();
							void handleAddHost();
						}}
					>
						<input
							type="text"
							class="cb-input ws-mono"
							bind:value={hostInput}
							disabled={busyAllow}
							placeholder="github.com or *.vercel.app"
							aria-label="Allowed site host"
							autocomplete="off"
							spellcheck="false"
						/>
						<button
							type="submit"
							class="cb-add-btn ws-interactive"
							disabled={busyAllow || !normalizeAllowedHost(hostInput)}
						>
							Add
						</button>
					</form>
				</div>
			{/if}
		</div>
	{/if}
</section>

<style>
	.cb-sec {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.cb-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-width: 0;
	}

	.cb-copy {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1 1 auto;
	}

	.cb-title {
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink);
		line-height: 18px;
	}

	.cb-sub {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		line-height: 16px;
		overflow-wrap: anywhere;
	}
	.cb-sub.is-pending {
		color: var(--ws-ink-2);
		animation: cb-pulse 1.6s ease-in-out infinite;
	}
	.cb-sub.is-err {
		color: var(--hk-err);
	}

	.cb-switch-btn {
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
	.cb-switch-btn:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.cb-switch-pending {
		opacity: 0.72;
	}

	.cb-allow-wrap {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.cb-disc-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		align-self: flex-start;
		gap: 5px;
		padding: 2px 0;
		border: 0;
		border-radius: var(--ws-radius-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		cursor: pointer;
	}

	.cb-disc-chev {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		color: var(--ws-ink-3);
		transition: transform var(--ws-dur-hover, 120ms) var(--ws-ease);
	}
	.cb-disc-chev.is-open {
		transform: rotate(90deg);
	}

	.cb-disc-meta {
		font-weight: 400;
		color: var(--ws-ink-3);
		margin-left: 2px;
	}

	.cb-allow-body {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.cb-host-list {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		min-width: 0;
	}

	.cb-host-tag {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		max-width: 100%;
		height: 24px;
		padding: 0 4px 0 8px;
		border: 1px solid var(--ws-border-soft);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-surface-subtle);
		color: var(--ws-ink-2);
		font-size: var(--ws-text-xs);
		font-weight: 500;
	}

	.cb-host-name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.cb-host-remove {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 18px;
		height: 18px;
		padding: 0;
		border: 0;
		border-radius: 4px;
		background: transparent;
		color: var(--ws-ink-2);
		cursor: pointer;
		flex: none;
	}
	.cb-host-remove:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.cb-add-form {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.cb-input {
		flex: 1 1 auto;
		min-width: 0;
		height: 30px;
		padding: 0 9px;
		box-sizing: border-box;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-canvas-bg);
		color: var(--ws-ink);
		font-size: var(--ws-text-sm);
		outline: none;
	}
	.cb-input:focus {
		border-color: var(--ws-accent);
		box-shadow: var(--ws-focus-ring);
	}
	.cb-input:disabled {
		opacity: 0.55;
		cursor: not-allowed;
	}

	.cb-add-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 30px;
		padding: 0 10px;
		border: 1px solid var(--ws-border-strong);
		border-radius: var(--ws-radius-sm);
		background: var(--ws-elevated-bg);
		color: var(--ws-ink);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
	}
	.cb-add-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	@keyframes cb-pulse {
		0%,
		100% {
			opacity: 1;
		}
		50% {
			opacity: 0.55;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.cb-sub.is-pending {
			animation: none;
		}
	}

	@media (hover: hover) and (pointer: fine) {
		.cb-disc-btn:hover {
			color: var(--ws-ink);
		}
		.cb-host-remove:hover:not(:disabled) {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.cb-add-btn:hover:not(:disabled) {
			border-color: var(--ws-border-hover);
			background: var(--ws-hover-canvas);
		}
	}

	@media (pointer: coarse) {
		.cb-input {
			font-size: 16px;
		}
	}

	@media (pointer: coarse), (max-width: 767.98px) {
		.cb-switch-btn::after {
			content: '';
			position: absolute;
			inset: -13px -7px;
		}
		.cb-disc-btn::after {
			content: '';
			position: absolute;
			inset: -10px -8px;
		}
		.cb-host-remove::after {
			content: '';
			position: absolute;
			inset: -13px;
		}
		.cb-add-btn::after {
			content: '';
			position: absolute;
			inset: -7px 0;
		}
	}
</style>
