<!--
  Workspace settings > Composer (DECISIONS I-2815): what Enter does to a
  message sent while an agent works, which key sends, and the three keys
  those two settings leave you with.
-->
<script lang="ts">
	import KeyCaps from '$lib/components/shortcuts/KeyCaps.svelte';
	import { composerKeys } from '$lib/components/shortcuts/shortcutView.svelte';
	import { isApplePlatform } from '$lib/workspace/shortcutCatalog';
	import { shortcutPrefs } from '$lib/workspace/shortcutPrefs.svelte';
	import type { ComposerSendKey, FollowUpDefault } from '$lib/workspace/workspaceStateSync';
	import SegmentedControl, { type SegmentedOption } from '../shell/SegmentedControl.svelte';
	import SettingsHead from './SettingsHead.svelte';

	const apple = isApplePlatform();
	const FOLLOW_UPS: SegmentedOption<FollowUpDefault>[] = [
		{ value: 'steer', label: 'Steer' },
		{ value: 'queue', label: 'Send next' }
	];
	const SEND_KEYS: SegmentedOption<ComposerSendKey>[] = [
		{ value: 'enter', label: 'Enter' },
		{ value: 'mod-enter', label: apple ? '⌘ Enter' : 'Ctrl+Enter' }
	];
</script>

<div class="cs" data-testid="composer-settings">
	<SettingsHead title="Composer" />

	<div class="cs-opts">
		<div class="cs-opt">
			<span class="cs-name">While an agent works</span>
			<SegmentedControl
				options={FOLLOW_UPS}
				value={shortcutPrefs.defaultFollowUp}
				ariaLabel="While an agent works"
				role="radiogroup"
				onchange={(next) => shortcutPrefs.setDefaultFollowUp(next)}
			/>
		</div>
		<div class="cs-opt">
			<span class="cs-name">Send with</span>
			<SegmentedControl
				options={SEND_KEYS}
				value={shortcutPrefs.sendKey}
				ariaLabel="Send with"
				role="radiogroup"
				onchange={(next) => shortcutPrefs.setSendKey(next)}
			/>
		</div>
		<dl class="cs-keys" aria-label="Composer keys while an agent works" data-testid="composer-keys">
			{#each composerKeys() as key (key.label)}
				<div>
					<dt>
						{#if key.combo}
							<KeyCaps combos={[key.combo]} {apple} />
						{:else}
							<span class="cs-none">Unbound</span>
						{/if}
					</dt>
					<dd>{key.label}</dd>
				</div>
			{/each}
		</dl>
	</div>
</div>

<style>
	.cs {
		display: flex;
		flex-direction: column;
		gap: 12px;
		min-width: 0;
		max-width: 560px;
	}

	/* A setting: its name, its control on the right, a rule between rows. */
	.cs-opts {
		border-bottom: 1px solid var(--ws-hairline);
	}
	.cs-opt {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: 8px 16px;
		min-height: 44px;
		padding: 6px 0;
		border-top: 1px solid var(--ws-hairline);
	}
	.cs-name {
		color: var(--ws-ink);
		font-size: var(--ws-text-md);
	}

	/* The keys as the two settings leave them: key, then what it does. */
	.cs-keys {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px 24px;
		min-height: 44px;
		margin: 0;
		padding: 8px 0;
		border-top: 1px solid var(--ws-hairline);
	}
	.cs-keys > div {
		display: inline-flex;
		align-items: center;
		gap: 8px;
	}
	.cs-keys dt,
	.cs-keys dd {
		margin: 0;
	}
	.cs-keys dd {
		color: var(--ws-ink-2);
		font-size: var(--ws-text-md);
	}
	.cs-none {
		color: var(--ws-ink-3);
		font-size: var(--ws-text-sm);
	}
</style>
