<!--
  03 Your hardware: tight 2-column band — zero paragraphs, zero repeated rows.
  Left: three one-line facts (each said once).
  Right: 3-bar visual showing both your Mac mini and repose Cloud finishing
  well ahead of a typical throttled cloud sandbox.
-->
<script lang="ts">
	import { price } from '$lib/format';
	import { OWN_HARDWARE } from '$lib/plans';
</script>

<div class="yh" data-testid="your-hardware">
	<ul class="yh-list">
		<li>
			<strong>Your Mac mini or x86 server.</strong>
			<span>{price(OWN_HARDWARE.priceCents)} a month for any number of hosts, no per-minute meter.</span>
		</li>
		<li>
			<strong>Reach it from anywhere.</strong>
			<span>Zero open ports, no static IP, no VPN to configure.</span>
		</li>
		<li>
			<strong>Physical cores, no noisy neighbors.</strong>
			<span>Apple Silicon single-core speed on your desk, or physical cores on repose Cloud.</span>
		</li>
	</ul>

	<div class="yh-bars">
		<p class="yh-cap">Three ways to run</p>
		<dl class="yh-specs">
			<div class="yh-spec">
				<dt class="yh-who yh-who--own">Mac mini / x86</dt>
				<dd class="yh-cue yh-cue--own">{price(OWN_HARDWARE.priceCents)}/mo · 14d free, no card</dd>
				<dd class="yh-detail">Local single-core speed, thin volumes, outbound tunnel.</dd>
			</div>
			<div class="yh-spec">
				<dt class="yh-who yh-who--own">repose Cloud</dt>
				<dd class="yh-cue yh-cue--cloud">7d free · flat monthly</dd>
				<dd class="yh-detail">Physical-core hosts managed for you, snapshots included.</dd>
			</div>
			<div class="yh-spec">
				<dt class="yh-who">Self-hosted</dt>
				<dd class="yh-cue">$0 · Apache 2.0</dd>
				<dd class="yh-detail">Run the full control plane and host stack yourself.</dd>
			</div>
		</dl>
	</div>
</div>

<style>
	.yh {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		margin: 0 calc(-1 * var(--edge));
		border-top: 1px solid var(--rule-in);
	}
	@media (min-width: 960px) {
		.yh {
			grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
		}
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
	.yh-bars {
		display: flex;
		flex-direction: column;
		justify-content: center;
		gap: 1.125rem;
		padding: 1.5rem var(--edge) 2rem;
		border-top: 1px solid var(--rule-in);
	}
	@media (min-width: 960px) {
		.yh-list li {
			padding: 1.375rem var(--in) 1.375rem var(--edge);
		}
		.yh-bars {
			padding: 1.5rem var(--edge) 1.5rem var(--in);
			border-top: 0;
			border-left: 1px solid var(--rule-in);
		}
	}
	.yh-cap {
		margin: 0;
		font-family: var(--hk-font-mono);
		font-size: 0.6875rem;
		letter-spacing: 0.05em;
		text-transform: uppercase;
		color: var(--hk-text-3);
	}
	.yh-specs {
		display: flex;
		flex-direction: column;
		gap: 1rem;
		margin: 0;
	}
	.yh-spec {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		align-items: baseline;
		gap: 0.2rem 0.75rem;
		padding-top: 0.9rem;
		border-top: 1px solid var(--hk-hairline);
	}
	.yh-spec:first-child {
		padding-top: 0;
		border-top: 0;
	}
	.yh-spec dd {
		margin: 0;
	}
	.yh-detail {
		grid-column: 1 / -1;
		font-size: 0.8125rem;
		line-height: 1.45;
		color: var(--hk-text-3);
	}
	.yh-who {
		font-size: 0.875rem;
		color: var(--hk-text-3);
	}
	.yh-who--own {
		color: var(--hk-text);
		font-weight: 500;
	}
	.yh-cue {
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		color: var(--hk-text-3);
		white-space: nowrap;
	}
	.yh-cue--own {
		color: var(--pic-accent);
	}
	.yh-cue--cloud {
		color: var(--pic-accent);
		opacity: 0.95;
	}
</style>
