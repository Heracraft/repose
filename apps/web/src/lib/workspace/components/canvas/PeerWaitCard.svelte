<script lang="ts">
	import { renderMarkdown } from '$lib/workspace/markdown';
	import { parsePeerWaitStep } from '$lib/workspace/relayUi';
	import { workspaceStore } from '$lib/workspace/store.svelte';
	import type { ToolStep } from '$lib/workspace/types';
	import PeerDisclosure from './PeerDisclosure.svelte';

	let {
		step,
		machine
	}: {
		step: ToolStep;
		machine?: string;
	} = $props();

	let parsed = $derived(
		parsePeerWaitStep(
			step,
			workspaceStore.relayData?.messages,
			workspaceStore.relayData?.peers
		)
	);

	let renderedBody = $derived.by(() => {
		const body = parsed?.body?.trim() ?? '';
		if (!body) return '';
		return renderMarkdown(body);
	});
</script>

{#if parsed}
	{#if parsed.kind === 'turn_ended'}
		<PeerDisclosure
			icon="check"
			peerName={parsed.fromName}
			peerThreadId={parsed.fromThreadId}
			{machine}
			suffixVerb="finished turn"
			expandable={Boolean(renderedBody)}
			testId="peer-wait-card"
			dataId={parsed.msgId || step.id}
			ariaLabel={`${parsed.fromName} finished turn`}
		>
			{#if renderedBody}
				<div class="peer-wait-prose ws-md">
					<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML -->
					{@html renderedBody}
				</div>
			{/if}
		</PeerDisclosure>
	{:else}
		{@const verb = parsed.isBroadcast
			? 'Broadcast from'
			: parsed.replyTo
				? 'Reply from'
				: 'Message from'}
		<PeerDisclosure
			icon="message"
			{verb}
			peerName={parsed.fromName}
			peerThreadId={parsed.fromThreadId}
			{machine}
			meta={parsed.fromBranch || ''}
			expandable={Boolean(renderedBody)}
			testId="peer-wait-card"
			dataId={parsed.msgId || step.id}
			ariaLabel={`${verb} ${parsed.fromName}`}
		>
			{#if renderedBody}
				<div class="peer-wait-prose ws-md">
					<!-- eslint-disable-next-line svelte/no-at-html-tags -- renderMarkdown escapes raw HTML -->
					{@html renderedBody}
				</div>
			{/if}
		</PeerDisclosure>
	{/if}
{/if}

<style>
	.peer-wait-prose {
		font-size: var(--ws-text-sm);
		line-height: 18px;
		color: var(--ws-ink-2);
	}

	.peer-wait-prose :global(p) {
		margin: 0 0 6px;
		font-size: inherit;
		line-height: inherit;
		color: inherit;
	}

	.peer-wait-prose :global(p:last-child) {
		margin-bottom: 0;
	}

	.peer-wait-prose :global(code) {
		font-size: var(--ws-text-xs);
	}
</style>
