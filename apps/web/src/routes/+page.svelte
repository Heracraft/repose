<script lang="ts">
	import './landing.css';
	import '$lib/components/landing/pictures.css';
	import { onMount } from 'svelte';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { SIGN_IN_FAILED, authState, onSignInLinkClick } from '$lib/auth.svelte';
	import { signinHref, type ReturnPath } from '$lib/signin';
	import { INSTALL_COMMAND, SOURCE_URL } from '$lib/links';
	import { publicSeats } from '$lib/api/client';
	import { price } from '$lib/format';
	import type { PublicSeats } from '$lib/api/types';
	import { OWN_HARDWARE, PLANS } from '$lib/plans';
	import PlanCells from '$lib/components/PlanCells.svelte';
	import CodeCopy from '$lib/components/CodeCopy.svelte';
	// import HeroVisual from '$lib/components/landing/HeroVisual.svelte';
	import UseCasesStack from '$lib/components/landing/UseCasesStack.svelte';
	import MacFigures from '$lib/components/landing/MacFigures.svelte';
	import YourHardware from '$lib/components/landing/YourHardware.svelte';
	import { MAC_DESIGN2_LIVE } from '$lib/data/mac-figures';
	import IdleTiers from '$lib/components/landing/IdleTiers.svelte';
	import AttachHub from '$lib/components/landing/AttachHub.svelte';
	import VideoDemoDialog from '$lib/components/landing/VideoDemoDialog.svelte';
	import ShareMeta from '$lib/components/ShareMeta.svelte';
	import { homeJsonLd } from '$lib/seo';
	// import { loadHero } from '$lib/components/landing/heroes';

	// /** Optional `?hero=` gallery candidate override; defaults to HeroVisual. */
	// let HeroAlt = $state<Component | null>(null);
	// onMount(async () => {
	// 	const name = new URLSearchParams(window.location.search).get('hero');
	// 	if (!name) return;
	// 	const alt = await loadHero(name);
	// 	if (alt) HeroAlt = alt;
	// });

	/** GET /public/seats (I-290); undefined until it answers, and if it never does. */
	let seats = $state<PublicSeats | undefined>(undefined);
	let demoOpen = $state(false);

	onMount(() => {
		publicSeats()
			.then((s) => (seats = s))
			.catch(() => {
				// The plans stand on their own without the count.
			});
		const params = new URLSearchParams(location.search);
		if (params.get('error')) {
			toast.error(SIGN_IN_FAILED);
			history.replaceState(null, '', location.pathname);
		}
	});

	// The tab's title and the search and share description, one string each.
	const TITLE = 'repose: dev environments for coding agents';
	const DESCRIPTION =
		'Run Claude, Codex, Gemini, and OpenCode inside isolated Linux microVMs with zero-trust cloud grants, schedules, and webhooks. On our cloud or your x86 server or Mac mini.';

	let startMode = $state<'cloud' | 'own'>('cloud');

	const install = { title: 'Install', command: INSTALL_COMMAND, what: 'the install command' };
	const login = { title: 'Sign in', command: 'repose login', what: 'the sign-in command' };
	const run = { title: 'Run in a repo', command: 'repose run', what: 'repose run' };
	const hostAdd = {
		title: 'Add your machine',
		command: 'repose host add',
		what: 'the host add command'
	};
	const steps = $derived(
		startMode === 'cloud' ? [install, login, run] : [install, login, hostAdd, run]
	);

	const SMALL_GB = 4;
	const COUNT = ['', 'One', 'Two', 'Three', 'Four', 'Five', 'Six', 'Seven', 'Eight'];
	const fits = (gb: number) => Math.floor(gb / SMALL_GB);
	const maxFit = Math.max(...PLANS.map((p) => fits(p.memoryGB)));

	const introEligible = $derived(seats?.founding_left !== 0);
	const solo = PLANS[0];
</script>

<svelte:head>
	<title>{TITLE}</title>
	<meta name="description" content={DESCRIPTION} />
</svelte:head>
<ShareMeta title={TITLE} description={DESCRIPTION} jsonLd={homeJsonLd(DESCRIPTION)} />

{#snippet authLabel(shown: string, other: string)}
	<span class="swap"><span>{shown}</span><span aria-hidden="true">{other}</span></span>
{/snippet}

{#snippet authAction(
	signedOut: string,
	signedIn: string,
	returnTo?: ReturnPath,
	variant: 'primary' | 'secondary' = 'primary'
)}
	{@const cls =
		variant === 'primary'
			? 'hk-btn hk-btn-lg hk-btn--touch'
			: 'hk-btn-secondary hk-btn-lg hk-btn--touch'}
	{#if authState.authenticated}
		<a href={resolve('/projects')} class={cls}>{@render authLabel(signedIn, signedOut)}</a>
	{:else}
		<!-- eslint-disable svelte/no-navigation-without-resolve -- signinHref() calls resolve('/signin') and adds the return path (lib/signin) -->
		<a href={signinHref(returnTo)} class={cls} onclick={(e) => onSignInLinkClick(e, returnTo)}
			>{@render authLabel(signedOut, signedIn)}</a
		>
		<!-- eslint-enable svelte/no-navigation-without-resolve -->
	{/if}
{/snippet}

{#snippet label(n: string, name: string)}
	<p class="label num"><span class="n">{n + ' '}</span>{name}</p>
{/snippet}

<main id="main" tabindex="-1" class="frame landing">
	<section class="band hero hero--linear" aria-labelledby="hero-h">
		<!-- Linear's hero composition: a left headline, the lead with the ways in
		     beside it, and the real Workspace product stage running edge-to-edge
		     under them in matched light and dark zinc themes. -->
		<div class="lh-head">
			<h1 class="hk-h1 lh-title" id="hero-h">
				Zero-trust dev environments <span class="muted">for any agent</span>
			</h1>
			<div class="lh-row">
				<p class="hk-lead lh-lead">
					Run Claude Code, Codex, and your own CLIs in isolated Linux microVMs with snapshot undo,
					scoped cloud grants, schedules, and webhooks, on our cloud or your x86 server or Mac mini.
				</p>
				<div class="lh-act">
					<div class="hero-btns">
						{@render authAction('Get started', 'Open the dashboard')}
						<a
							class="hk-btn-secondary hk-btn-lg hk-btn--touch lh-dl"
							href={resolve('/download')}>Download desktop</a
						>
						<button
							type="button"
							class="lh-demo"
							onclick={() => (demoOpen = true)}
							aria-haspopup="dialog"
						>
							<span class="lh-demo-play" aria-hidden="true"></span>
							<span>51s demo</span>
						</button>
					</div>

					<p class="hero-meta">
						<a class="meta-link nw" href="#pricing"
							>{solo.trialDays} days free on Solo (no card with GitHub)</a
						>
					</p>
				</div>
			</div>
		</div>
		<div class="lh-shot">
			<img
				class="lh-img lh-wide lh-light"
				src="/landing/workspace-hero-light.webp"
				width="2048"
				height="1180"
				alt="Repose Workspace in light mode: multi-project sidebar with a frozen microVM, an active agent running Go tests and requesting a 1-hour scoped AWS S3 grant, and a live localhost:3000 app preview."
				fetchpriority="high"
			/>
			<img
				class="lh-img lh-wide lh-dark"
				src="/landing/workspace-hero-dark.webp"
				width="2048"
				height="1180"
				alt=""
			/>
			<img
				class="lh-img lh-phone lh-light"
				src="/landing/workspace-mobile-light-clean.webp"
				width="840"
				height="940"
				alt=""
			/>
			<img
				class="lh-img lh-phone lh-dark"
				src="/landing/workspace-mobile-dark-clean.webp"
				width="840"
				height="940"
				alt=""
			/>
		</div>
	</section>

	<section class="band" id="agents" aria-labelledby="agents-h">
		<UseCasesStack>
			{#snippet head()}
				<div class="head">
					{@render label('01', 'Zero trust')}
					<h2 class="hk-h2" id="agents-h">
						Give agents access, <span class="muted">zero trust</span>
					</h2>
				</div>
			{/snippet}
		</UseCasesStack>
	</section>

	<section class="band" id="attach" aria-labelledby="attach-h">
		<div class="head">
			{@render label('02', 'No lock-in')}
			<h2 class="hk-h2" id="attach-h">
				Mix any agent. <span class="muted">Keep your tools.</span>
			</h2>
			<p class="copy side">
				Run Claude Code, Codex, Gemini, OpenCode, and local models in one machine from the desktop
				app, your terminal, Cursor, or phone.
			</p>
		</div>
		<AttachHub />
	</section>

	<section class="band" id="hardware" aria-labelledby="hardware-h">
		<div class="head">
			{@render label('03', 'Your hardware')}
			<h2 class="hk-h2" id="hardware-h">
				Run it on hardware <span class="muted">you already own</span>
			</h2>
			<div class="links side">
				<a class="hk-more" href={resolve('/docs/[slug]', { slug: 'own-hardware' })}>What it needs</a
				>
			</div>
		</div>
		<YourHardware />
		{#if MAC_DESIGN2_LIVE}<MacFigures />{/if}
	</section>

	<section class="band" id="idle" aria-labelledby="idle-h">
		<IdleTiers />
	</section>

	<section class="band" id="pricing" aria-labelledby="pricing-h">
		<div class="head head--pricing">
			{@render label('05', 'Pricing')}
			<div class="pricing-title">
				<h2 class="hk-h2" id="pricing-h">Pay for what runs at once</h2>
				<p class="copy pricing-lead">
					Frozen and stopped machines don't count against your memory.
				</p>
			</div>
			<div class="cta-row side">
				{@render authAction('Start a free week', 'Open the dashboard', '/billing')}
			</div>
		</div>
		<PlanCells plans={PLANS} {introEligible} variant="public" level={3} />
		<ul class="mem" aria-label="Machines each plan runs at once">
			{#each PLANS as p (p.id)}
				{@const n = fits(p.memoryGB)}
				<li data-testid="mem-{p.id}">
					<span class="mem-p">{p.name}</span>
					<span class="mem-bar" aria-hidden="true">
						{#each Array.from({ length: maxFit }, (_v, i) => i) as i (i)}<i class:on={i < n}
							></i>{/each}
					</span>
					<span class="mem-n"
						>{COUNT[n] ?? n} {SMALL_GB} GB {n === 1 ? 'machine' : 'machines'}</span
					>
				</li>
			{/each}
		</ul>
		<div class="hw" id="parts" data-testid="plan-own">
			<h3 class="hw-name">Your machine</h3>
			<p class="hw-price">
				<span class="n">{price(OWN_HARDWARE.priceCents)}</span>
				<span class="per">a month, any number of hosts</span>
			</p>
			<p class="hw-what">
				Bring your own x86 server or Mac mini: run as many machines as its memory and disk hold.
				14&nbsp;days free, no card. Included with any cloud plan.
			</p>
		</div>
		<div class="hw hw--oss" data-testid="self-host">
			<h3 class="hw-name">Self-host</h3>
			<p class="hw-price">
				<span class="n">$0</span>
				<span class="per">Apache 2.0</span>
			</p>
			<p class="hw-what">
				Run the full stack on your own infrastructure.
				<!-- eslint-disable svelte/no-navigation-without-resolve -- external GitHub URL (lib/links) -->
				<a class="meta-link" href={SOURCE_URL} target="_blank" rel="noreferrer">View source</a>
				<!-- eslint-enable svelte/no-navigation-without-resolve -->
			</p>
		</div>
	</section>

	<section class="band install-band" id="install" aria-labelledby="install-h">
		<div class="head">
			{@render label('06', 'Start')}
			<h2 class="hk-h2" id="install-h">Run it in your repo</h2>
		</div>
		<div class="start-tabs">
			<div class="hk-tablist" role="tablist" aria-label="Setup path">
				<button
					type="button"
					role="tab"
					aria-selected={startMode === 'cloud'}
					onclick={() => (startMode = 'cloud')}>Cloud</button
				>
				<button
					type="button"
					role="tab"
					aria-selected={startMode === 'own'}
					onclick={() => (startMode = 'own')}>Your machine</button
				>
			</div>
		</div>
		<ol class="ruled steps">
			{#each steps as step (step.title)}
				<li>
					<h3 class="step-title">{step.title}</h3>
					<CodeCopy command={step.command} what={step.what} prompt labelFrom={1200} />
				</li>
			{/each}
		</ol>
		<div class="start-cta">
			{@render authAction('Get started', 'Open the dashboard')}
		</div>
	</section>
</main>

<VideoDemoDialog bind:open={demoOpen} />
