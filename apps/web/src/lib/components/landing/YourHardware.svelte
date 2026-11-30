<!--
  02 Your hardware: three one-line facts, each said once, side by side
  from 960px. A build-speed bar chart (Mac mini, repose Cloud, "average
  cloud sandbox") stood on the right until 2026-11-30: no report in
  docs/reports or docs/research measured that comparison, so it came out
  (conductor, sweep 2026-11-29). A chart returns here only with measured
  numbers and the report they come from.
-->
<script lang="ts">
	import { price } from '$lib/format';
	import { OWN_HARDWARE } from '$lib/plans';
</script>

<div class="yh" data-testid="your-hardware">
	<ul class="yh-list">
		<li>
			<strong>Your hardware is already fast enough.</strong>
			<span
				>x86 server or Mac mini, {price(OWN_HARDWARE.priceCents)} a month for any number, no per-minute
				meter.</span
			>
		</li>
		<li>
			<strong>Reach it from anywhere.</strong>
			<span>No port forwarding, no static IP, no VPN to configure.</span>
		</li>
		<li>
			<strong>Your cores, not a slice.</strong>
			<span>Machines on your box run on its own cores, with no metered share.</span>
		</li>
	</ul>
</div>

<style>
	.yh {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		margin: 0 calc(-1 * var(--edge));
		border-top: 1px solid var(--rule-in);
	}
	.yh-list {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.yh-list li {
		display: flex;
		flex-direction: column;
		gap: 0.25rem;
		padding: 1.25rem var(--edge);
		border-bottom: 1px solid var(--hk-hairline);
		font-size: 0.875rem;
		line-height: 1.5;
		color: var(--hk-text-3);
	}
	.yh-list li:last-child {
		border-bottom: 0;
	}
	.yh-list strong {
		font-weight: 500;
		color: var(--hk-text);
	}
	@media (min-width: 960px) {
		.yh-list {
			display: grid;
			grid-template-columns: repeat(3, minmax(0, 1fr));
		}
		.yh-list li {
			padding: 1.5rem var(--edge);
			border-bottom: 0;
		}
		.yh-list li + li {
			border-left: 1px solid var(--rule-in);
		}
	}
</style>
