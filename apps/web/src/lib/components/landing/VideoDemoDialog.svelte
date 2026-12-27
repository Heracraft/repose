<script lang="ts">
	import { resolve } from '$app/paths';
	import Dialog from '$lib/components/Dialog.svelte';
	import { authState, onSignInLinkClick } from '$lib/auth.svelte';
	import { signinHref } from '$lib/signin';

	let {
		open = $bindable(false),
		onclose = () => {
			open = false;
		}
	}: {
		open: boolean;
		onclose?: () => void;
	} = $props();

	let videoEl = $state<HTMLVideoElement | undefined>(undefined);
	let activeChapter = $state(0);

	const CHAPTERS = [
		{ id: 'stack', label: 'Full stack', time: 0 },
		{ id: 'mcp_triage', label: 'MCP triage', time: 4 },
		{ id: 'five_clis', label: 'Five CLIs', time: 19 },
		{ id: 'scoped_grant', label: 'Scoped grant', time: 29 },
		{ id: 'mac_freeze', label: 'Mac mini freeze', time: 37 },
		{ id: 'grafana_webhook', label: 'Grafana webhook', time: 44 }
	] as const;

	$effect(() => {
		if (!open && videoEl) {
			videoEl.pause();
		}
	});

	function jumpTo(idx: number) {
		const ch = CHAPTERS[idx];
		if (!ch || !videoEl) return;
		activeChapter = idx;
		videoEl.currentTime = ch.time;
		void videoEl.play().catch(() => {});
	}

	function handleTimeUpdate() {
		if (!videoEl) return;
		const t = videoEl.currentTime;
		for (let i = CHAPTERS.length - 1; i >= 0; i--) {
			if (t >= CHAPTERS[i].time) {
				activeChapter = i;
				break;
			}
		}
	}
</script>

<div class="demo-dialog-wrap">
	<Dialog
		bind:open
		title="repose in 51 seconds"
		size="lg"
		phone="card"
		testid="demo-video-dialog"
		{onclose}
	>
		<div class="demo-player">
			<!-- Visual product walkthrough with on-screen typography. -->
			<!-- svelte-ignore a11y_media_has_caption -->
			<video
				bind:this={videoEl}
				class="demo-video"
				controls
				playsinline
				preload="none"
				poster="/landing/demo-poster-a2.webp"
				src="/landing/repose-demo-51s.mp4"
				ontimeupdate={handleTimeUpdate}
			></video>
		</div>

		<nav class="demo-chapters" aria-label="Video chapters">
			{#each CHAPTERS as ch, i (ch.id)}
				<button
					type="button"
					class="demo-ch"
					class:active={activeChapter === i}
					aria-current={activeChapter === i ? 'true' : undefined}
					onclick={() => jumpTo(i)}
				>
					{ch.label}
				</button>
			{/each}
		</nav>

		{#snippet footerStart()}
			<a
				class="demo-docs-link"
				href={resolve('/docs/[slug]', { slug: 'own-hardware' })}
				onclick={onclose}>Own hardware docs</a
			>
		{/snippet}

		{#snippet footer()}
			<div class="demo-footer-btns">
				<a
					class="hk-btn-secondary hk-btn-sm demo-cta"
					href={resolve('/download')}
					onclick={onclose}>Download</a
				>
				{#if authState.authenticated}
					<a class="hk-btn hk-btn-sm demo-cta" href={resolve('/projects')} onclick={onclose}
						>Open dashboard</a
					>
				{:else}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- signinHref() uses resolve('/signin') -->
					<a
						class="hk-btn hk-btn-sm demo-cta"
						href={signinHref()}
						onclick={(e) => onSignInLinkClick(e)}>Get started</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
			</div>
		{/snippet}
	</Dialog>
</div>

<style>
	.demo-dialog-wrap :global(.hk-dialog--lg) {
		width: min(56rem, calc(100vw - 2rem));
		max-height: min(calc(100dvh - 2.5rem), 52rem);
	}
	.demo-dialog-wrap :global(.hk-dialog-title) {
		font-family: var(--hk-font-sans);
		font-weight: 600;
		letter-spacing: -0.02em;
	}
	.demo-player {
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-6);
		background: #09090b;
		overflow: hidden;
		aspect-ratio: 16 / 9;
	}
	.demo-video {
		display: block;
		width: 100%;
		height: 100%;
		object-fit: contain;
	}

	/* YouTube-style monochrome clickable chapter titles (zero blue, zero timestamps) */
	.demo-chapters {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem;
		margin-top: 0.875rem;
		padding-top: 0.75rem;
		border-top: 1px solid var(--hk-hairline);
	}
	.demo-ch {
		position: relative;
		padding: 0.425rem 0.7rem;
		border: 1px solid transparent;
		border-radius: var(--hk-radius-6);
		background: transparent;
		font-family: var(--hk-font-sans);
		font-size: 0.8125rem;
		font-weight: 450;
		line-height: 1.2;
		color: var(--hk-text-3);
		cursor: pointer;
		transition:
			color var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease),
			border-color var(--hk-dur-fast) var(--hk-ease);
	}
	.demo-ch:hover {
		color: var(--hk-text);
		background: var(--hk-hover);
	}
	.demo-ch.active {
		color: var(--hk-text);
		font-weight: 550;
		background: var(--hk-field-on, var(--hk-surface-2));
		border-color: var(--hk-border);
	}
	.demo-ch:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 1px;
	}

	.demo-docs-link {
		font-size: 0.8125rem;
		color: var(--hk-text-2);
		text-decoration: none;
		transition: color var(--hk-dur-fast) var(--hk-ease);
	}
	.demo-docs-link:hover {
		color: var(--hk-text);
		text-decoration: underline;
		text-underline-offset: 3px;
	}

	.demo-footer-btns {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
	}
	.demo-cta {
		min-width: 7.25rem;
		height: 2.25rem;
		min-height: 2.25rem;
		padding-inline: 0.95rem;
		justify-content: center;
		box-sizing: border-box;
	}
</style>
