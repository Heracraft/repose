<script lang="ts">
	// The tags a link preview reads (DECISIONS I-2076): X, Slack, LinkedIn
	// and the rest unfurl a link to a prerendered page from these, with
	// static/og.png (scripts/og-image.mjs) as the picture. The page's
	// <title> and description stay the page's own; this repeats them for
	// the unfurlers and adds the URL and the picture. og:url is built on
	// ORIGIN, because a prerendered page's own URL is the prerenderer's.
	import { page } from '$app/state';
	import { ORIGIN } from '$lib/links';

	let { title, description }: { title: string; description: string } = $props();

	let url = $derived(ORIGIN + page.url.pathname);
	const image = `${ORIGIN}/og.png`;
</script>

<svelte:head>
	<meta property="og:type" content="website" />
	<meta property="og:site_name" content="repose" />
	<meta property="og:title" content={title} />
	<meta property="og:description" content={description} />
	<meta property="og:url" content={url} />
	<meta property="og:image" content={image} />
	<meta property="og:image:width" content="1200" />
	<meta property="og:image:height" content="630" />
	<meta property="og:image:alt" content="The repose logo" />
	<meta name="twitter:card" content="summary_large_image" />
	<meta name="twitter:title" content={title} />
	<meta name="twitter:description" content={description} />
	<meta name="twitter:image" content={image} />
</svelte:head>
