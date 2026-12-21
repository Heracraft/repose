<script module lang="ts">
	import { NON_HTTP_PREVIEW_PORTS, cleanPortName } from '$lib/workspace/ports';
	import type { ListeningPort } from '$lib/workspace/types';

	export interface TunnelForwardLike {
		machine?: string;
		remotePort: number;
		localPort: number;
		label?: string;
		process?: string;
		url?: string;
	}

	export interface TunnelReverseLike {
		machine?: string;
		localPort: number;
		remotePort: number;
	}

	export interface TunnelSnapshotLike {
		autoForwardEnabled: boolean;
		forwards: readonly TunnelForwardLike[];
		reverses: readonly TunnelReverseLike[];
	}

	export interface ForwardExceptionRow {
		remotePort: number;
		localPort: number;
		label: string;
	}

	const PLATFORM_EXCLUDED_PORT = 9227;
	const INTERNAL_FORWARD_LABEL_RE =
		/^(?:repose[-_]|herdr|sshd|systemd|dbus|cloudflared|chrome[-_]?bridge|mcp[-_]?proxy|internal$)/i;

	/**
	 * The forwards Preview cannot show: a port that landed on another laptop
	 * port, and a port that carries no web page (a database, a broker). Web
	 * ports forwarded to their own number are in Preview and stay out of here.
	 */
	export function buildForwardExceptions(
		listeningPorts: readonly Pick<ListeningPort, 'port' | 'title' | 'framework' | 'process'>[],
		forwards: readonly TunnelForwardLike[] = [],
		selfPort = 0
	): ForwardExceptionRow[] {
		const rows: ForwardExceptionRow[] = [];
		for (const fwd of forwards) {
			const port = fwd.remotePort;
			if (port <= 0 || port === PLATFORM_EXCLUDED_PORT || port === selfPort) continue;
			if (rows.some((r) => r.remotePort === port)) continue;
			const remapped = fwd.localPort !== port;
			if (!remapped && !NON_HTTP_PREVIEW_PORTS.has(port)) continue;
			const listening = listeningPorts.find((p) => p.port === port);
			const label = cleanPortName(
				port,
				listening?.title,
				listening?.framework,
				listening?.process,
				fwd.label,
				fwd.process
			);
			if (label && INTERNAL_FORWARD_LABEL_RE.test(label)) continue;
			if (!listening && !label) continue;
			rows.push({ remotePort: port, localPort: fwd.localPort, label });
		}
		return rows.sort((a, b) => a.remotePort - b.remotePort);
	}
</script>

<script lang="ts">
	import type { Snippet } from 'svelte';
	import { toast } from 'svelte-sonner';
	import Icons from '../shell/Icons.svelte';

	let {
		listeningPorts = [],
		tunnels,
		isAwake = true,
		selfPort = 0,
		busyAutoForward = false,
		busyRemoveReversePort = null,
		onToggleAutoForward,
		onRemoveReverse,
		lendPort
	}: {
		listeningPorts?: readonly Pick<ListeningPort, 'port' | 'title' | 'framework' | 'process'>[];
		tunnels?: TunnelSnapshotLike;
		isAwake?: boolean;
		selfPort?: number;
		busyAutoForward?: boolean;
		busyRemoveReversePort?: number | null;
		onToggleAutoForward?: () => void;
		onRemoveReverse?: (remotePort: number) => void;
		lendPort?: Snippet;
	} = $props();

	const activeReverses = $derived(tunnels?.reverses ?? []);
	const exceptions = $derived(
		isAwake ? buildForwardExceptions(listeningPorts, tunnels?.forwards ?? [], selfPort) : []
	);

	function copyAddress(localPort: number): void {
		if (typeof navigator === 'undefined' || !navigator.clipboard) return;
		const address = `localhost:${localPort}`;
		void navigator.clipboard.writeText(address).then(() => {
			toast(`${address} copied`);
		});
	}
</script>

{#if tunnels}
	<section class="mp-sec" aria-label="Ports">
		<div class="mp-head">
			<h3 class="mp-title">Ports</h3>

			{#if onToggleAutoForward}
				<div class="mp-autofwd">
					<span class="mp-autofwd-label" aria-hidden="true">Auto-forward</span>
					<button
						type="button"
						role="switch"
						class="mp-switch-btn ws-interactive"
						aria-checked={tunnels.autoForwardEnabled}
						aria-label="Auto-forward ports"
						disabled={busyAutoForward}
						onclick={onToggleAutoForward}
					>
						<span class="ws-switch" class:is-on={tunnels.autoForwardEnabled} aria-hidden="true">
							<span class="ws-switch-thumb"></span>
						</span>
					</button>
				</div>
			{/if}
		</div>

		{#if exceptions.length > 0}
			<div class="mp-list">
				{#each exceptions as row (row.remotePort)}
					<div class="mp-row">
						<div class="mp-row-meta">
							<span class="mp-port-num ws-mono ws-tabular">:{row.remotePort}</span>
							{#if row.label}
								<span class="mp-port-label" title={row.label}>{row.label}</span>
							{/if}
						</div>
						<button
							type="button"
							class="mp-addr-btn ws-mono ws-tabular ws-interactive"
							aria-label={`Copy localhost:${row.localPort}`}
							title="Copy"
							onclick={() => copyAddress(row.localPort)}
						>
							<span>localhost:{row.localPort}</span>
							<Icons name="copy" size={13} />
						</button>
					</div>
				{/each}
			</div>
		{/if}

		{#if activeReverses.length > 0}
			<div class="mp-reverses">
				<div class="mp-sub-head">Lent from laptop</div>
				<div class="mp-list">
					{#each activeReverses as rev (`${rev.localPort}:${rev.remotePort}`)}
						<div class="mp-row">
							<div class="mp-row-meta">
								<span class="mp-port-num ws-mono ws-tabular">:{rev.localPort}</span>
								{#if rev.localPort !== rev.remotePort}
									<span class="mp-port-fwd"
										><span class="mp-port-arrow" aria-hidden="true">→</span><span
											class="ws-mono ws-tabular">:{rev.remotePort}</span
										></span
									>
								{/if}
							</div>
							{#if onRemoveReverse}
								<button
									type="button"
									class="mp-preview-btn mp-stop-btn ws-interactive"
									disabled={busyRemoveReversePort === rev.remotePort}
									aria-label={`Stop lending port ${rev.localPort}`}
									onclick={() => onRemoveReverse(rev.remotePort)}
								>
									{busyRemoveReversePort === rev.remotePort ? 'Stopping…' : 'Stop'}
								</button>
							{/if}
						</div>
					{/each}
				</div>
			</div>
		{/if}

		{#if lendPort}
			{@render lendPort()}
		{/if}
	</section>
{/if}

<style>
	.mp-sec {
		display: flex;
		flex-direction: column;
		gap: 6px;
		min-width: 0;
	}

	.mp-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 8px;
		min-height: 22px;
		min-width: 0;
	}

	.mp-title {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.mp-autofwd {
		display: inline-flex;
		align-items: center;
		gap: 8px;
		flex: none;
	}

	.mp-autofwd-label {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
		white-space: nowrap;
		user-select: none;
	}

	.mp-switch-btn {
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
	.mp-switch-btn:disabled {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.mp-list {
		display: flex;
		flex-direction: column;
		min-width: 0;
	}

	.mp-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		padding: 7px 0;
		border-bottom: 1px solid var(--ws-hairline);
		min-width: 0;
	}
	.mp-row:last-child {
		border-bottom: 0;
		padding-bottom: 0;
	}

	.mp-row-meta {
		display: flex;
		align-items: baseline;
		gap: 6px;
		min-width: 0;
		flex: 1 1 auto;
		overflow: hidden;
	}

	.mp-port-num {
		font-size: var(--ws-text-md);
		font-weight: 600;
		color: var(--ws-ink);
		flex: none;
		white-space: nowrap;
	}

	.mp-port-label {
		font-size: var(--ws-text-md);
		font-weight: 400;
		color: var(--ws-ink-2);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mp-port-fwd {
		display: inline-flex;
		align-items: center;
		gap: 2px;
		font-size: var(--ws-text-xs);
		font-weight: 400;
		color: var(--ws-ink-3);
		flex: none;
		white-space: nowrap;
	}

	.mp-port-arrow {
		font-family: var(--hk-font-sans);
		font-size: 1.05em;
		line-height: 1;
	}

	.mp-addr-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 6px;
		height: 26px;
		padding: 0 8px;
		margin-right: -8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font-size: var(--ws-text-sm);
		white-space: nowrap;
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease),
			color var(--ws-dur-hover, 120ms) var(--ws-ease);
	}

	.mp-preview-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		height: 26px;
		padding: 0 8px;
		margin-right: -8px;
		border: 1px solid transparent;
		border-radius: var(--ws-radius-btn-sm, 6px);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
		transition:
			background-color var(--ws-dur-hover, 120ms) var(--ws-ease),
			color var(--ws-dur-hover, 120ms) var(--ws-ease);
	}
	.mp-preview-btn:disabled {
		opacity: 0.45;
		cursor: not-allowed;
	}

	.mp-reverses {
		display: flex;
		flex-direction: column;
		gap: 2px;
		margin-top: 8px;
		padding-top: 8px;
		border-top: 1px solid var(--ws-hairline);
		min-width: 0;
	}

	.mp-sub-head {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
	}

	@media (hover: hover) and (pointer: fine) {
		.mp-preview-btn:hover:not(:disabled),
		.mp-addr-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
		.mp-stop-btn:hover:not(:disabled) {
			background: var(--hk-err-wash);
			color: var(--hk-err);
		}
	}

	@media (pointer: coarse), (max-width: 767.98px) {
		.mp-switch-btn::after {
			content: '';
			position: absolute;
			inset: -13px -7px;
		}
		.mp-preview-btn::after,
		.mp-addr-btn::after {
			content: '';
			position: absolute;
			inset: -9px -4px;
		}
	}
</style>
