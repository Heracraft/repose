<!--
  The onboarding overlay for a new machine (onboarding.ts holds its rules).
  It teaches by picture: each scene is a crop of the real surface with one
  thing in focus, a title and one sentence.

  - `walkthrough`: three scenes, CLI, Connect, Workspace. Next and Back, a
    pip per scene to jump, the arrow keys, and Done on the last: no CLI
    has reached the machine yet, so Workspace has nothing to open.
  - `workspace-nudge`: the Workspace scene alone, for a machine a CLI has
    already reached. A card in the window's corner, not a dialog: it has no
    scrim, takes no focus and leaves the page in use. Its close button and
    Esc dismiss it.

  One thing beside the CLI start (DECISIONS I-2611): a short mention that
  you can also start quickly from Workspace, with one action. In the
  walkthrough's first step it opens Workspace on the machine, whose start
  screen offers the agent logins; in `workspace-first` it opens the new
  machine form. It is a mention, not a second path: no control to pick
  between two starts, and the CLI's steps and the dialog's size are as they
  were. It is a quiet link in the footer, beside the primary button.

  The walkthrough is a Dialog (system.md "Dialog"), so Esc, the close
  button and a press on the backdrop dismiss it, and there is no second
  dismiss button. Sentence and picture share one height across the scenes,
  so the footer never moves under the pointer and a short sentence leaves
  no gap: the picture takes the room.
-->
<script lang="ts">
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import Dialog from '$lib/components/Dialog.svelte';
	import {
		canRefineDesktopOs,
		detectDesktopOs,
		readClientUaSource,
		refineDesktopOs,
		type DesktopOs
	} from '$lib/desktopDownload';
	import CommandList from '$lib/hk/CommandList.svelte';
	import { INSTALL_COMMAND } from '$lib/links';
	import OnboardingTerminal from './OnboardingTerminal.svelte';
	import OnboardingConnect from './OnboardingConnect.svelte';
	import OnboardingWorkspace from './OnboardingWorkspace.svelte';
	import {
		LAST_STEP,
		NUDGE_TITLE,
		ONBOARDING_STEPS,
		WEB_LAST_STEP_TITLE,
		WEB_NUDGE_TITLE,
		WORKSPACE_FIRST_TITLE,
		stepBy,
		type OnboardingMode,
		type OnboardingStep
	} from './onboarding';

	let {
		open = $bindable(false),
		mode,
		step = $bindable(0),
		slug = '',
		desktopOs,
		primaryLabel,
		secondaryLabel,
		secondaryHref,
		onquickstart,
		onclose
	}: {
		open: boolean;
		mode: OnboardingMode;
		/** The walkthrough's scene; the nudge and workspace-first modes ignore it. */
		step?: OnboardingStep;
		/** The machine's slug, as the commands name it (unused in workspace-first). */
		slug?: string;
		/** Optional OS override for previews and tests; auto-detected in the browser. */
		desktopOs?: DesktopOs;
		/** Override for the primary button label in workspace-first mode. */
		primaryLabel?: string;
		/** Optional secondary link in workspace-first mode (e.g. GitHub free trial). */
		secondaryLabel?: string;
		secondaryHref?: string;
		/** workspace-first, the quick start's action: open the new machine form. */
		onquickstart?: () => void;
		/** Dismissed, or left for Workspace: the caller stores it. */
		onclose: () => void;
	} = $props();

	let detectedOs = $state<DesktopOs | undefined>(undefined);
	onMount(() => {
		if (typeof navigator === 'undefined') return;
		const src = readClientUaSource();
		const syncOs = detectDesktopOs(src);
		if (syncOs === 'other' || !canRefineDesktopOs(src)) {
			detectedOs = syncOs;
			return;
		}
		let cancelled = false;
		void refineDesktopOs(src).then((refined) => {
			if (!cancelled) detectedOs = refined;
		});
		return () => {
			cancelled = true;
		};
	});

	let effectiveOs = $derived<DesktopOs | undefined>(desktopOs ?? detectedOs);
	// Only nudge toward Repose Desktop on platforms with a native build (macOS and Linux x64).
	// Fail closed until detection resolves so mobile, tablet, Windows, ChromeOS, and ARM Linux
	// visitors stay in the browser with no dead-end download button or flash.
	let desktopSupported = $derived(effectiveOs !== undefined && effectiveOs !== 'other');
	let desktopCtaLabel = $derived(
		effectiveOs === 'linux-x64'
			? 'Install for Linux'
			: effectiveOs === 'macos-arm64' || effectiveOs === 'macos-x64'
				? 'Download for Mac'
				: 'Download Desktop'
	);

	const uid = $props.id();
	const sayId = `${uid}-say`;
	const nudgeTitleId = `${uid}-nudge`;

	let nudge = $derived(mode === 'workspace-nudge');
	let workspaceFirst = $derived(mode === 'workspace-first');
	let scene = $derived<OnboardingStep>(nudge ? LAST_STEP : workspaceFirst ? 0 : step);
	let workspace = $derived(
		slug ? resolve('/(workspace)/workspace/[machine]', { machine: slug }) : resolve('/(workspace)/workspace')
	);
	let downloadHref = $derived(
		slug ? `${resolve('/download')}?machine=${encodeURIComponent(slug)}` : resolve('/download')
	);
	let nudgeTitle = $derived(desktopSupported ? NUDGE_TITLE : WEB_NUDGE_TITLE);
	let dialogTitle = $derived(
		workspaceFirst
			? WORKSPACE_FIRST_TITLE
			: step === LAST_STEP && !desktopSupported
				? WEB_LAST_STEP_TITLE
				: ONBOARDING_STEPS[step].title
	);

	/** What a scene's picture cannot say: why this step, in a line or two. */
	let say = $derived(
		nudge
			? desktopSupported
				? 'Pick up threads, switch agents mid-thread, and get native alerts on your desktop.'
				: 'Start threads you can pick up from anywhere, and switch agents mid-thread.'
			: workspaceFirst
				? 'Start a machine from your project folder to bring your code, MCP servers, CLIs and skills. Then run claude inside and sign in once.'
				: [
						'Run one command in your project folder to bring your code, MCP servers, CLIs and skills. Then open Claude Code and sign in once.',
						"Run repose attach to return to your agents' terminal. Use ssh for a plain shell.",
						desktopSupported
							? 'After you sign in from the CLI, pick up threads, switch agents mid-thread, and forward localhost ports in the app.'
							: 'After you sign in from the CLI, open Workspace in a browser or on your phone. You can switch agents mid-thread.'
					][scene]
	);

	function close() {
		open = false;
		onclose();
	}

	// The quick start is offered where a person meets the CLI commands: the
	// walkthrough's first step, and workspace-first when it has an action.
	let quick = $derived(workspaceFirst ? !!onquickstart : !nudge && step === 0);

	function startQuick() {
		onquickstart?.();
		close();
	}

	function onkey(e: KeyboardEvent) {
		if (!open || e.altKey || e.ctrlKey || e.metaKey) return;
		if (nudge) {
			// Esc belongs to a dialog first, when one is open over the card.
			if (e.key === 'Escape' && !document.querySelector('dialog[open]')) close();
			return;
		}
		if (workspaceFirst) return;
		if (e.key === 'ArrowRight') step = stepBy(step, 1);
		else if (e.key === 'ArrowLeft') step = stepBy(step, -1);
	}
</script>

<svelte:window onkeydown={onkey} />

{#if nudge}
	{#if open}
		<aside
			class="nudge"
			aria-labelledby={nudgeTitleId}
			data-testid="onboarding"
			data-scene="workspace"
		>
			<div class="nudge-head">
				<h2 id={nudgeTitleId} class="nudge-title">{nudgeTitle}</h2>
				<button type="button" class="nudge-close" aria-label="Dismiss" onclick={close}>
					<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" /></svg>
				</button>
			</div>
			<p class="say">{say}</p>
			<div class="nudge-stage"><OnboardingWorkspace {slug} compact /></div>
			<div class="nudge-actions">
				<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
				{#if desktopSupported}
					<a
						class="hk-btn-ghost hk-btn-sm"
						href={workspace}
						data-testid="onboarding-open-workspace"
						onclick={close}>Open in browser</a
					>
					<a
						class="hk-btn hk-btn-sm"
						href={downloadHref}
						data-testid="onboarding-download-desktop"
						onclick={close}>{desktopCtaLabel}</a
					>
				{:else}
					<a
						class="hk-btn hk-btn-sm"
						href={workspace}
						data-testid="onboarding-open-workspace"
						onclick={close}>Open Workspace</a
					>
				{/if}
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			</div>
		</aside>
	{/if}
{:else}
	<Dialog
		bind:open
		title={dialogTitle}
		size="lg"
		phone="card"
		describedBy={sayId}
		testid="onboarding"
		onclose={close}
	>
		<!-- Focus lands on the view, not on the close button: opening by itself
		     should not ring a control the reader did not reach for. -->
		<div
			class="ob"
			data-scene={workspaceFirst ? 'workspace-first' : ONBOARDING_STEPS[step].key}
			tabindex="-1"
			data-autofocus
		>
			<p id={sayId} class="say">{say}</p>
			<div class="view">
				{#key scene}
					<div class="stage">
						{#if scene === 0}
							<OnboardingTerminal />
						{:else if scene === 1}
							<OnboardingConnect {slug} />
						{:else}
							<OnboardingWorkspace {slug} desktop={desktopSupported} />
						{/if}
					</div>
				{/key}
				{#if scene === 0}
					<!-- `repose run` with no name: it names the machine after the
					     folder it runs in, so the middle row is theirs to type. -->
					<CommandList
						label="Set up the CLI"
						compact
						commands={[
							{ command: INSTALL_COMMAND, what: 'the install command' },
							{ command: 'cd <your-project>', what: 'your project folder', copy: false },
							{ command: 'repose login && repose run', what: 'the login and run commands' }
						]}
					/>
				{/if}
			</div>
		</div>

		{#snippet footerStart()}
			{#if !workspaceFirst}
				<div class="pips">
					{#each ONBOARDING_STEPS as s, i (s.key)}
						<button
							type="button"
							class="pip"
							aria-label="{s.label}, step {i + 1} of {ONBOARDING_STEPS.length}"
							aria-current={i === step ? 'step' : undefined}
							onclick={() => (step = i as OnboardingStep)}
						></button>
					{/each}
				</div>
			{/if}
		{/snippet}

		{#snippet footer()}
			{#if workspaceFirst}
				{#if secondaryLabel && secondaryHref}
					<!-- eslint-disable svelte/no-navigation-without-resolve -- caller resolves the path -->
					<a class="hk-btn-ghost" href={secondaryHref} onclick={close}>{secondaryLabel}</a>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				{/if}
				{#if quick}
					<button
						type="button"
						class="hk-btn-ghost"
						data-testid="onboarding-quick-start"
						onclick={startQuick}>Or create a machine here</button
					>
				{/if}
				<button type="button" class="hk-btn" data-testid="onboarding-done" onclick={close}
					>{primaryLabel ?? 'Done'}</button
				>
			{:else}
				<div class="ob-foot-actions" class:ob-foot-actions--final={step === LAST_STEP}>
					{#if step > 0}
						<button type="button" class="hk-btn-ghost" onclick={() => (step = stepBy(step, -1))}
							>Back</button
						>
					{/if}
					{#if step === LAST_STEP}
						{#if desktopSupported}
							<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
							<a
								class="hk-btn-ghost"
								href={workspace}
								data-testid="onboarding-open-workspace"
								onclick={close}
								><span class="lbl-wide">Open in browser</span><span class="lbl-narrow">Use web</span
								></a
							>
							<a
								class="hk-btn"
								href={downloadHref}
								data-testid="onboarding-download-desktop"
								onclick={close}>{desktopCtaLabel}</a
							>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						{:else}
							<button type="button" class="hk-btn" data-testid="onboarding-done" onclick={close}
								>Done</button
							>
						{/if}
					{:else}
						{#if quick}
							<!-- eslint-disable svelte/no-navigation-without-resolve -- resolved above -->
							<a
								class="hk-btn-ghost"
								href={workspace}
								data-testid="onboarding-quick-start"
								onclick={close}>Or start in Workspace</a
							>
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						{/if}
						<button type="button" class="hk-btn" onclick={() => (step = stepBy(step, 1))}
							>Next</button
						>
					{/if}
				</div>
			{/if}
		{/snippet}
	</Dialog>
{/if}

<style>
	/* The sentence sits 8px under the title, as a dialog's description
	   does; the body's own 20px is for fields. Sentence and picture share
	   one height: the picture takes what the sentence leaves. */
	.ob {
		display: flex;
		flex-direction: column;
		height: 24.5rem;
		margin-top: calc(var(--hk-s2) - var(--hk-s5));
		outline: none;
	}
	.say {
		flex: none;
		margin: 0 0 var(--hk-s4);
		font-size: 0.875rem;
		line-height: 1.375rem;
		color: var(--hk-text-2);
		/* Balanced, so no scene's sentence ends on a word or two alone. */
		text-wrap: balance;
	}
	.view {
		display: flex;
		flex: 1;
		flex-direction: column;
		gap: var(--hk-s3);
		min-height: 0;
	}
	.stage {
		flex: 1;
		min-height: 0;
		animation: ob-in var(--hk-dur) var(--hk-ease);
	}
	@keyframes ob-in {
		from {
			opacity: 0;
		}
	}

	/* A pip a scene: a 6px dot, the current one a short bar. Each box is
	   its mark and 4px a side, 24px tall, so the first mark, dot or bar,
	   starts on the body's left edge. */
	.pips {
		display: flex;
		margin-left: -0.25rem;
	}
	.pip {
		display: grid;
		place-items: center;
		height: 1.5rem;
		padding: 0 0.25rem;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: none;
		cursor: pointer;
	}
	.pip::before {
		content: '';
		width: 0.375rem;
		height: 0.375rem;
		border-radius: var(--hk-radius-pill);
		background: var(--hk-text-3);
		opacity: 0.55;
		transition:
			width var(--hk-dur) var(--hk-ease),
			opacity var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.pip:hover::before {
		opacity: 1;
	}
	.pip[aria-current='step']::before {
		width: 1rem;
		background: var(--hk-text);
		opacity: 1;
	}
	.pip:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
	}

	/* ---- The nudge: a card in the corner, over a page still in use ---- */
	.nudge {
		position: fixed;
		right: var(--hk-s5);
		bottom: calc(var(--hk-s5) + env(safe-area-inset-bottom, 0px));
		z-index: 20;
		display: flex;
		flex-direction: column;
		width: 20rem;
		padding: var(--hk-s4);
		border: 1px solid var(--hk-border);
		border-radius: var(--hk-radius-lg);
		background: var(--hk-surface);
		box-shadow: var(--hk-shadow-dialog);
		animation: nudge-in var(--hk-dur-enter) var(--hk-ease);
	}
	.nudge-head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s3);
		margin-bottom: var(--hk-s1);
	}
	.nudge-title {
		margin: 0;
		font-family: var(--hk-font-display);
		font-size: 1.0625rem;
		font-weight: 400;
		line-height: 1.5rem;
		color: var(--hk-text);
	}
	.nudge-close {
		display: grid;
		flex: none;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		margin: -0.125rem -0.375rem -0.125rem 0;
		padding: 0;
		border: 0;
		border-radius: var(--hk-radius-6);
		background: none;
		color: var(--hk-text-3);
		cursor: pointer;
	}
	.nudge-close:hover {
		background: var(--hk-hover);
		color: var(--hk-text);
	}
	.nudge-close:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: -2px;
	}
	.nudge-close svg {
		width: 0.875rem;
		height: 0.875rem;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.5;
		stroke-linecap: round;
	}
	.nudge .say {
		margin-bottom: var(--hk-s3);
		font-size: 0.8125rem;
		line-height: 1.25rem;
	}
	.nudge-stage {
		height: 7rem;
		margin-bottom: var(--hk-s3);
	}
	.nudge-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: var(--hk-s2);
	}
	.ob-foot-actions {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		gap: var(--hk-s2);
	}
	.lbl-narrow {
		display: none;
	}
	@keyframes nudge-in {
		from {
			opacity: 0;
			transform: translateY(6px);
		}
	}

	/* A phone's pane is narrower than the install command: there a command
	   wraps at its spaces, a size down, where the list would cut it and
	   scroll. */
	@media (max-width: 639.98px) {
		.ob {
			height: 27.25rem;
		}
		.lbl-wide {
			display: none;
		}
		.lbl-narrow {
			display: inline;
		}
		.ob-foot-actions--final {
			gap: var(--hk-s1);
		}
		.view :global(.cl .line) {
			overflow-x: visible;
			font-size: 0.6875rem;
			white-space: pre-wrap;
			overflow-wrap: anywhere;
			mask-image: none;
		}
		/* A wrapped command hangs under its first word, clear of the prompt. */
		.view :global(.cl .line code) {
			padding-left: 2ch;
			text-indent: -2ch;
		}
		.nudge {
			right: var(--hk-s3);
			left: var(--hk-s3);
			bottom: calc(var(--hk-s3) + env(safe-area-inset-bottom, 0px));
			width: auto;
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.stage,
		.nudge {
			animation: none;
		}
		.pip::before {
			transition: none;
		}
	}
</style>
