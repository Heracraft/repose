<script lang="ts">
	// The canonical, share and structured-data tags for prerendered public pages
	// (DECISIONS I-2076, I-2601, I-2760): crawlers read canonical + JSON-LD, and X, Slack,
	// LinkedIn and the rest unfurl links from og:/twitter: with static/og.png
	// (scripts/og-image.mjs). URLs are built on ORIGIN because a prerendered
	// page's own URL is the prerenderer's.
	import { page } from '$app/state';
	import { ORIGIN } from '$lib/links';
	import { canonicalUrl, jsonLdScript } from '$lib/seo';

	let {
		title,
		description,
		ogType = 'website',
		jsonLd
	}: {
		title: string;
		description: string;
		ogType?: 'website' | 'article';
		jsonLd?: Record<string, unknown>;
	} = $props();

	let url = $derived(canonicalUrl(page.url.pathname));
	const image = `${ORIGIN}/og.png`;
</script>

<svelte:head>
	<link rel="canonical" href={url} />
	<meta property="og:type" content={ogType} />
	<meta property="og:site_name" content="repose" />
	<meta property="og:title" content={title} />
	<meta property="og:description" content={description} />
	<meta property="og:url" content={url} />
	<meta property="og:image" content={image} />
	<meta property="og:image:width" content="1200" />
	<meta property="og:image:height" content="630" />
	<meta
		property="og:image:alt"
		content="repose: Isolate agents. Automate runs. Scope cloud access. One full-stack ADE, on our cloud or your hardware."
	/>
	<meta name="twitter:card" content="summary_large_image" />
	<meta name="twitter:title" content={title} />
	<meta name="twitter:description" content={description} />
	<meta name="twitter:image" content={image} />
	{#if jsonLd}
		<!-- eslint-disable-next-line svelte/no-at-html-tags -- jsonLdScript serializes repo-owned schema metadata and escapes '<' -->
		{@html jsonLdScript(jsonLd)}
	{/if}
</svelte:head>
