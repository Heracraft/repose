<script module lang="ts">
	import { NON_HTTP_PREVIEW_PORTS } from '$lib/workspace/ports';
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

	export interface UnifiedPortRow {
		remotePort: number;
		localPort?: number;
		label: string;
		isTcpOnly: boolean;
	}

	const PLATFORM_EXCLUDED_PORT = 9227;
	const INTERNAL_FORWARD_LABEL_RE =
		/^(?:repose[-_]|herdr|sshd|systemd|dbus|cloudflared|chrome[-_]?bridge|mcp[-_]?proxy|internal$)/i;

	export function cleanPortLabel(
		port: number,
		...candidates: (string | undefined | null)[]
	): string {
		const genericRe = new RegExp(`^port\\s+${port}$`, 'i');
		for (const raw of candidates) {
			const trimmed = (raw ?? '').trim();
			if (!trimmed || genericRe.test(trimmed)) continue;
			return trimmed;
		}
		return '';
	}

	function isInternalForwardLabel(label: string): boolean {
		return Boolean(label) && INTERNAL_FORWARD_LABEL_RE.test(label);
	}

	/**
	 * Merges guest listening ports and desktop tunnel forwards into a single
	 * deduplicated list keyed by guest remotePort. Filters platform/self ports
	 * and hides unlabelled/internal ephemeral tunnel forwards when listeningPorts
	 * is already populated.
	 */
	export function buildUnifiedPorts(
		listeningPorts: readonly Pick<
			ListeningPort,
			'port' | 'title' | 'framework' | 'process'
		>[],
		forwards: readonly TunnelForwardLike[] = [],
		selfPort = 0
	): UnifiedPortRow[] {
		const isExcluded = (port: number) =>
			port <= 0 || port === PLATFORM_EXCLUDED_PORT || (selfPort > 0 && port === selfPort);

		const forwardByRemote = new Map<number, TunnelForwardLike>();
		for (const fwd of forwards) {
			if (isExcluded(fwd.remotePort)) continue;
			if (!forwardByRemote.has(fwd.remotePort)) {
				forwardByRemote.set(fwd.remotePort, fwd);
			}
		}

		const rows: UnifiedPortRow[] = [];
		const seen = new Set<number>();

		for (const p of listeningPorts) {
			if (isExcluded(p.port) || seen.has(p.port)) continue;
			seen.add(p.port);
			const fwd = forwardByRemote.get(p.port);
			const label = cleanPortLabel(
				p.port,
				p.title,
				p.framework,
				p.process,
				fwd?.label,
				fwd?.process
			);
			rows.push({
				remotePort: p.port,
				localPort: fwd?.localPort,
				label,
				isTcpOnly: NON_HTTP_PREVIEW_PORTS.has(p.port)
			});
		}

		const hasListeningPorts = rows.length > 0;

		for (const fwd of forwardByRemote.values()) {
			if (seen.has(fwd.remotePort)) continue;
			const label = cleanPortLabel(fwd.remotePort, fwd.label, fwd.process);
			if (isInternalForwardLabel(label)) continue;
			if (hasListeningPorts && !label) continue;
			seen.add(fwd.remotePort);
			rows.push({
				remotePort: fwd.remotePort,
				localPort: fwd.localPort,
				label,
				isTcpOnly: NON_HTTP_PREVIEW_PORTS.has(fwd.remotePort)
			});
		}

		return rows;
	}
</script>

<script lang="ts">
	let {
		listeningPorts = [],
		tunnels,
		isAwake = true,
		selfPort = 0,
		busyAutoForward = false,
		busyRemoveReversePort = null,
		onOpenPort,
		onToggleAutoForward,
		onRemoveReverse
	}: {
		listeningPorts?: readonly Pick<ListeningPort, 'port' | 'title' | 'framework' | 'process'>[];
		tunnels?: TunnelSnapshotLike;
		isAwake?: boolean;
		selfPort?: number;
		busyAutoForward?: boolean;
		busyRemoveReversePort?: number | null;
		onOpenPort: (port: number) => void;
		onToggleAutoForward?: () => void;
		onRemoveReverse?: (remotePort: number) => void;
	} = $props();

	const activeForwards = $derived(isAwake ? (tunnels?.forwards ?? []) : []);
	const activeReverses = $derived(tunnels?.reverses ?? []);
	const unifiedPorts = $derived(
		isAwake ? buildUnifiedPorts(listeningPorts, activeForwards, selfPort) : []
	);

	const showSection = $derived(
		Boolean(tunnels) || (isAwake && unifiedPorts.length > 0)
	);
</script>

{#if showSection}
	<section class="mp-sec" aria-label="Ports">
		<div class="mp-head">
			<div class="mp-head-lead">
				<h3 class="mp-title">Ports</h3>
				{#if unifiedPorts.length > 0}
					<span class="mp-count ws-tabular">{unifiedPorts.length}</span>
				{/if}
			</div>

			{#if tunnels && onToggleAutoForward}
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

		{#if unifiedPorts.length > 0}
			<div class="mp-list">
				{#each unifiedPorts as row (row.remotePort)}
					{@const forwardTitle =
						row.localPort !== undefined
							? row.localPort !== row.remotePort
								? `Forwarded to localhost:${row.localPort}`
								: `Forwarded on localhost:${row.localPort}`
							: undefined}
					<div class="mp-row" title={forwardTitle}>
						<div class="mp-row-meta">
							<span class="mp-port-num ws-mono ws-tabular" title={forwardTitle}>
								:{row.remotePort}
							</span>
							{#if row.label}
								<span class="mp-port-label" title={row.label}>{row.label}</span>
							{/if}
							{#if row.localPort !== undefined && row.localPort !== row.remotePort}
								<span class="mp-port-fwd" title={forwardTitle}
									><span class="mp-port-arrow" aria-hidden="true">→</span
									><span class="ws-mono ws-tabular">:{row.localPort}</span></span
								>
							{/if}
						</div>

						{#if row.isTcpOnly}
							<span class="mp-port-kind ws-mono">TCP</span>
						{:else}
							<button
								type="button"
								class="mp-preview-btn ws-interactive"
								aria-label={`Open preview on port ${row.remotePort}`}
								onclick={() => onOpenPort(row.remotePort)}
							>
								Preview
							</button>
						{/if}
					</div>
				{/each}
			</div>
		{:else if tunnels?.autoForwardEnabled && activeReverses.length === 0}
			<p class="mp-empty">No ports listening.</p>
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
										><span class="mp-port-arrow" aria-hidden="true">→</span
										><span class="ws-mono ws-tabular">:{rev.remotePort}</span></span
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

	.mp-head-lead {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
	}

	.mp-title {
		margin: 0;
		font-size: var(--ws-text-sm);
		font-weight: 600;
		color: var(--ws-ink-2);
	}

	.mp-count {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		color: var(--ws-ink-3);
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

	.mp-port-kind {
		font-size: var(--ws-text-xs);
		font-weight: 500;
		letter-spacing: 0.03em;
		color: var(--ws-ink-3);
		flex: none;
		user-select: none;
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

	.mp-empty {
		margin: 2px 0 0;
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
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
		.mp-preview-btn:hover:not(:disabled) {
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
		.mp-preview-btn::after {
			content: '';
			position: absolute;
			inset: -9px -4px;
		}
	}
</style>
