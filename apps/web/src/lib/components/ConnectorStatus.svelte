<!--
  A connector's state as a word (connectorState.stateWord), with a dot only
  when it needs the reader: red when the provider refused it, amber when
  its token is about to end, a hollow ring while it is not set up. A
  working connector is the word alone, in ink (direction A4.1, council r1).
-->
<script lang="ts">
	import { dateTime } from '$lib/format';
	import { stateWord } from '$lib/connectorState';
	import type { Connector } from '$lib/api/types';

	let { c }: { c: Connector } = $props();

	let tone = $derived(
		c.status === 'ok'
			? 'ok'
			: c.status === 'expiring'
				? 'warn'
				: c.status_reason === 'setup'
					? 'setup'
					: 'err'
	);
</script>

<span
	class="cstate"
	data-tone={tone}
	title={c.checked_at ? `Checked ${dateTime(c.checked_at)}` : undefined}
	>{#if tone !== 'ok'}<span
			class="hk-dot"
			class:hk-dot--err={tone === 'err'}
			class:hk-dot--warn={tone === 'warn'}
			class:hk-dot--idle={tone === 'setup'}
			aria-hidden="true"
		></span>{/if}{stateWord(c.status, c.status_reason, c.method)}</span
>

<style>
	.cstate {
		display: inline-flex;
		align-items: center;
		gap: 0.5rem;
		color: var(--hk-text);
	}
	.cstate[data-tone='setup'] {
		color: var(--hk-text-2);
	}
</style>
