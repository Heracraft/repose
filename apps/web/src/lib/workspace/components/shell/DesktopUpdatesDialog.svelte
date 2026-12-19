<!--
  Updates & version: the installed app's version, its update, the channel,
  and (portable Linux) the builds on disk. Drawn only when the host has an
  updates extension, so the web build never mounts it. Every word comes from
  desktopUpdates.ts.
-->
<script lang="ts">
	import Dialog from '$lib/components/Dialog.svelte';
	import { subscribeWorkspaceHost, workspaceHost } from '$lib/workspace/host';
	import type { HostUpdateChannel } from '$lib/workspace/host';
	import {
		railSeenKey,
		showsChannel,
		skippedIsInstalled,
		otherVersions,
		updateView,
		type UpdateActionKind
	} from '$lib/workspace/desktopUpdates';
	import { RAIL_SEEN_STORAGE_KEY } from './desktopUpdateSeen';
	import Icons from './Icons.svelte';
	import SegmentedControl from './SegmentedControl.svelte';

	const CHANNELS = [
		{ value: 'stable', label: 'Stable' },
		{ value: 'nightly', label: 'Nightly' }
	] as const;

	let hostTick = $state(0);
	let copied = $state<'command' | 'diagnostics' | null>(null);
	let copiedTimer: ReturnType<typeof setTimeout> | undefined;

	$effect(() => {
		return subscribeWorkspaceHost(() => {
			hostTick += 1;
		});
	});

	const updates = $derived.by(() => {
		void hostTick;
		return workspaceHost.getDesktopUpdates?.() ?? null;
	});
	const status = $derived.by(() => {
		void hostTick;
		return updates?.status ?? null;
	});
	const open = $derived.by(() => {
		void hostTick;
		return Boolean(updates?.dialogOpen);
	});

	const view = $derived(status && open ? updateView(status, Date.now()) : null);
	const others = $derived(status ? otherVersions(status) : []);

	// Once the dialog has shown a notice, the rail stops repeating it.
	$effect(() => {
		if (!open) return;
		const key = railSeenKey(status);
		if (!key) return;
		try {
			localStorage.setItem(RAIL_SEEN_STORAGE_KEY, key);
		} catch {
			// Storage is unavailable: the rail row stays, which is the safe side.
		}
	});

	$effect(() => {
		return () => clearTimeout(copiedTimer);
	});

	function flashCopied(what: 'command' | 'diagnostics'): void {
		copied = what;
		clearTimeout(copiedTimer);
		copiedTimer = setTimeout(() => {
			copied = null;
		}, 2000);
	}

	function run(action: UpdateActionKind | undefined): void {
		if (!updates || !status || !action) return;
		if (action === 'check') void updates.check();
		else if (action === 'apply') void updates.apply();
		else if (action === 'open-release') updates.openReleaseNotes();
		else if (status.skippedVersion && skippedIsInstalled(status)) {
			void updates.switchVersion(status.skippedVersion);
		} else void updates.check();
	}

	async function copyCommand(command: string): Promise<void> {
		try {
			await navigator.clipboard.writeText(command);
			flashCopied('command');
		} catch {
			// The command stays on screen to select by hand.
		}
	}

	async function copyDiagnostics(): Promise<void> {
		if (await updates?.copyDiagnostics()) flashCopied('diagnostics');
	}
</script>

{#if updates && status}
	{#snippet notesLink()}
		<!-- eslint-disable svelte/no-navigation-without-resolve -- an external release page the host opens in the OS browser -->
		<a
			class="hk-link"
			href={status.releaseUrl}
			onclick={(e) => {
				e.preventDefault();
				updates.openReleaseNotes();
			}}>Release notes</a
		>
		<!-- eslint-enable svelte/no-navigation-without-resolve -->
	{/snippet}

	<Dialog
		{open}
		title="Updates & version"
		size="md"
		phone="card"
		testid="desktop-updates-dialog"
		onclose={() => updates.closeDialog()}
	>
		{#if view}
			<!-- Focus lands here on open, so no control wears a ring until a key moves it. -->
			<div class="du" tabindex="-1" data-autofocus>
				<section class="du-status" aria-label="This version">
					<div class="du-head">
						<p class="du-version">
							Repose <span class="ws-tabular" data-testid="du-current">{status.currentVersion}</span
							>
						</p>
						{#if view.button}
							<button
								type="button"
								class={view.button.primary ? 'hk-btn hk-btn-sm' : 'hk-btn-secondary hk-btn-sm'}
								disabled={view.button.busy}
								data-action={view.button.action}
								onclick={() => run(view.button?.action)}
							>
								{view.button.label}
							</button>
						{:else if view.progress}
							<span class="du-progress-detail ws-tabular">{view.progress.detail}</span>
						{/if}
					</div>

					<!-- Always one line tall, so a check does not move what is under it. -->
					<p
						class="du-line"
						class:is-err={view.tone === 'err'}
						role={view.tone === 'err' ? 'alert' : 'status'}
					>
						{#if view.tone === 'warn'}<span class="ws-dot-warn du-dot" aria-hidden="true"
							></span>{/if}{view.line ?? ''}
						{#if status.releaseUrl && !view.command}{@render notesLink()}{/if}
					</p>

					{#if view.progress}
						<div
							class="du-progress"
							role="progressbar"
							aria-label="Download"
							aria-valuemin={0}
							aria-valuemax={100}
							aria-valuenow={view.progress.pct}
						>
							<span class="du-progress-fill" style:width="{view.progress.pct}%"></span>
						</div>
					{/if}

					{#if view.command}
						<div class="du-command">
							<code class="du-command-text ws-mono">{view.command}</code>
							<button
								type="button"
								class="du-icon-btn ws-interactive"
								aria-label={copied === 'command' ? 'Copied' : 'Copy command'}
								title={copied === 'command' ? 'Copied' : 'Copy'}
								onclick={() => void copyCommand(view.command ?? '')}
							>
								<Icons name={copied === 'command' ? 'check' : 'copy'} size={13} />
							</button>
						</div>
						{#if status.releaseUrl}
							<p class="du-line">{@render notesLink()}</p>
						{/if}
					{/if}
				</section>

				{#if showsChannel(status)}
					<div class="du-row">
						<p class="du-label">Channel</p>
						<SegmentedControl
							options={CHANNELS}
							value={status.channel}
							ariaLabel="Update channel"
							role="radiogroup"
							onchange={(channel: HostUpdateChannel) => {
								if (channel !== status.channel) void updates.setChannel(channel);
							}}
						/>
					</div>
				{/if}

				{#if others.length > 0}
					<section class="du-installed" aria-labelledby="du-installed-label">
						<p class="du-label" id="du-installed-label">Also installed</p>
						<ul class="du-versions">
							{#each others as version (version)}
								<li class="du-ver" data-version={version}>
									<span class="du-ver-name ws-tabular">{version}</span>
									<button
										type="button"
										class="du-quiet-btn du-quiet-btn--end ws-interactive"
										aria-label={`Restart on ${version}`}
										onclick={() => void updates.switchVersion(version)}
									>
										Restart on this
									</button>
								</li>
							{/each}
						</ul>
					</section>
				{/if}

				<div class="du-foot">
					<button
						type="button"
						class="du-quiet-btn du-quiet-btn--start ws-interactive"
						data-testid="du-copy-diagnostics"
						onclick={() => void copyDiagnostics()}
					>
						{copied === 'diagnostics' ? 'Copied' : 'Copy diagnostics'}
					</button>
				</div>
			</div>
		{/if}
	</Dialog>
{/if}

<style>
	.du {
		display: flex;
		flex-direction: column;
		gap: 18px;
		min-width: 0;
		outline: none;
	}

	.du-status {
		display: flex;
		flex-direction: column;
		gap: 4px;
		min-width: 0;
	}

	.du-head,
	.du-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 12px;
		min-height: 30px;
		min-width: 0;
	}

	.du-version {
		margin: 0;
		font-size: var(--ws-text-base);
		font-weight: 600;
		color: var(--ws-ink);
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.du-line {
		margin: 0;
		min-height: 1.45em;
		font-size: var(--ws-text-md);
		line-height: 1.45;
		color: var(--ws-ink-2);
	}
	.du-line.is-err {
		color: var(--hk-err);
	}

	.du-dot {
		margin-right: 7px;
		vertical-align: 0.12em;
	}

	.du-progress-detail {
		font-size: var(--ws-text-sm);
		color: var(--ws-ink-3);
		white-space: nowrap;
	}

	.du-progress {
		height: 3px;
		margin-top: 4px;
		border-radius: 999px;
		background: var(--ws-meter-track);
		overflow: hidden;
	}
	.du-progress-fill {
		display: block;
		height: 100%;
		border-radius: inherit;
		background: var(--ws-meter-fill);
		transition: width 200ms var(--ws-ease);
	}

	.du-command {
		display: flex;
		align-items: center;
		gap: 6px;
		margin: 2px 0 4px;
		padding: 4px 4px 4px 10px;
		border-radius: var(--ws-radius-sm);
		background: var(--ws-code-bg);
		min-width: 0;
	}
	.du-command-text {
		flex: 1 1 auto;
		min-width: 0;
		padding: 4px 0;
		font-size: var(--ws-text-sm);
		line-height: 1.5;
		color: var(--ws-ink);
		overflow-wrap: anywhere;
		user-select: all;
	}

	.du-icon-btn {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 26px;
		height: 26px;
		padding: 0;
		border: 0;
		border-radius: var(--ws-radius-btn-sm);
		background: transparent;
		color: var(--ws-ink-3);
		cursor: pointer;
		flex: none;
	}

	.du-label {
		margin: 0;
		font-size: var(--ws-text-md);
		font-weight: 500;
		color: var(--ws-ink-2);
	}

	.du-installed {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
	}

	.du-versions {
		display: flex;
		flex-direction: column;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.du-ver {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 10px;
		min-height: 36px;
		border-bottom: 1px solid var(--ws-hairline);
		min-width: 0;
	}
	.du-ver:last-child {
		border-bottom: 0;
	}

	.du-ver-name {
		font-size: var(--ws-text-md);
		color: var(--ws-ink);
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.du-quiet-btn {
		position: relative;
		height: 26px;
		padding: 0 8px;
		border: 0;
		border-radius: var(--ws-radius-btn-sm);
		background: transparent;
		color: var(--ws-ink-2);
		font: inherit;
		font-size: var(--ws-text-sm);
		font-weight: 500;
		white-space: nowrap;
		cursor: pointer;
		flex: none;
	}
	/* The label, not the padding, lines up with the column edge. */
	.du-quiet-btn--end {
		margin-right: -8px;
	}
	.du-quiet-btn--start {
		margin-left: -8px;
	}

	.du-foot {
		display: flex;
		align-items: center;
		min-height: 26px;
	}

	@media (hover: hover) and (pointer: fine) {
		.du-icon-btn:hover,
		.du-quiet-btn:hover {
			background: var(--ws-hover-canvas);
			color: var(--ws-ink);
		}
	}

	@media (pointer: coarse), (max-width: 767.98px) {
		.du-icon-btn::after,
		.du-quiet-btn::after {
			content: '';
			position: absolute;
			inset: -9px -4px;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.du-progress-fill {
			transition: none;
		}
	}
</style>
