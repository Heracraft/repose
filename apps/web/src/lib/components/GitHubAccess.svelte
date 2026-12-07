<script lang="ts">
	// How machines reach GitHub (DECISIONS I-1340, I-1344, I-1872), on the
	// Connectors page beside the GitHub connector it can name. One mode per
	// account: the laptop's gh login, repose's GitHub App acting as the
	// user, or neither. Beside it, whether the account holds a GH_TOKEN and
	// when it expires.
	import { onMount } from 'svelte';
	import { toast } from 'svelte-sonner';
	import { getMe, patchMe, listAccountSecrets } from '$lib/api/client';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { toastApiError } from '$lib/api/toast';
	import { billingStore } from '$lib/billing.svelte';
	import { dateOnly, relativeTime } from '$lib/format';
	import { stateWord } from '$lib/connectorState';
	import type { Connector, GitHubMode, Me } from '$lib/api/types';

	/** The account's connectors, as the page read them; undefined while unread. */
	let { connectors }: { connectors: Connector[] | undefined } = $props();

	let me = $state<Me | undefined>(billingStore.me);
	let ghToken = $state<'yes' | 'no' | 'unknown'>('unknown');
	let ghMode = $state<GitHubMode>('login');
	let savingMode = $state(false);
	// App mode gives each machine its own repository without asking
	// unless this is off (I-1908).
	let ghAutomatic = $state(true);
	let savingAutomatic = $state(false);
	let ghConnectors = $derived(connectors?.filter((c) => c.kind === 'github'));

	const GH_MODES: { value: GitHubMode; label: string; means: string }[] = [
		{
			value: 'login',
			label: 'Your gh login',
			means: "You give your machines every repository your laptop's gh login reaches."
		},
		{
			value: 'app',
			label: 'Repose GitHub app',
			means: 'You give each machine its own repository and approve anything wider.'
		},
		{ value: 'none', label: 'Neither', means: 'You give your machines public repositories only.' }
	];

	// A week before the expiry, and after it, the line names what to do
	// (I-1342); the CLI's `repose github status` says the same.
	const GH_WARN_MS = 7 * 24 * 3600 * 1000;
	let ghExpiresSoon = $derived(
		me?.github?.token_expires_at
			? new Date(me.github.token_expires_at).getTime() - Date.now() <= GH_WARN_MS
			: false
	);
	/** The expiry as ApiTokens writes one: a date ahead, what ended it behind. */
	function ghEnds(iso: string): string {
		return new Date(iso).getTime() <= Date.now()
			? `It expired ${relativeTime(iso)}`
			: `It expires ${dateOnly(iso)}`;
	}

	const modeOf = (m: Me) => m.github?.mode ?? (m.github?.login_copy === false ? 'none' : 'login');
	const automaticOf = (m: Me) => m.github?.automatic !== false;

	onMount(async () => {
		if (me) {
			ghMode = modeOf(me);
			ghAutomatic = automaticOf(me);
		}
		// The account's secrets say whether a token is there; its value
		// never leaves the api, and the name is all this needs.
		const [fresh, secrets] = await Promise.allSettled([getMe(), listAccountSecrets()]);
		if (fresh.status === 'fulfilled') {
			me = fresh.value;
			billingStore.setMe(me);
			ghMode = modeOf(me);
			ghAutomatic = automaticOf(me);
		}
		ghToken =
			secrets.status === 'fulfilled'
				? secrets.value.some((s) => s.name === 'GH_TOKEN')
					? 'yes'
					: 'no'
				: 'unknown';
	});

	// The app with no GitHub connector is connected first; finishing the
	// connect there makes it the mode (I-1872).
	async function pickMode(next: GitHubMode) {
		const was = ghMode;
		if (next === was) return;
		if (next === 'app' && ghConnectors?.length === 0) {
			await goto(resolve('/connectors/connect/[kind]', { kind: 'github' }));
			return;
		}
		ghMode = next;
		savingMode = true;
		try {
			me = await patchMe({ github: { mode: next } });
			billingStore.setMe(me);
			toast.success(
				next === 'login'
					? 'You give your machines your gh login at your next repose run.'
					: next === 'app'
						? 'You switched to the GitHub app.'
						: was === 'login'
							? 'You take your gh login off your machines within an hour.'
							: 'You turned off the GitHub app.'
			);
		} catch (err) {
			ghMode = was;
			toastApiError(err, 'Could not save the GitHub setting.');
		} finally {
			savingMode = false;
		}
	}

	async function setAutomatic(next: boolean) {
		const was = ghAutomatic;
		ghAutomatic = next;
		savingAutomatic = true;
		try {
			me = await patchMe({ github: { automatic: next } });
			billingStore.setMe(me);
		} catch (err) {
			ghAutomatic = was;
			toastApiError(err, 'Could not save the GitHub setting.');
		} finally {
			savingAutomatic = false;
		}
	}
</script>

{#if me}
	<section class="hk-section" id="github" aria-labelledby="github-h">
		<div class="hk-section-head">
			<h2 id="github-h" class="hk-h2-app">GitHub access</h2>
		</div>
		<div class="gh hk-col-form">
			<div class="gh-modes" role="radiogroup" aria-labelledby="github-h" data-mode={ghMode}>
				{#each GH_MODES as m (m.value)}
					<div>
						<label class="hk-check gh-mode">
							<input
								type="radio"
								name="gh-mode"
								value={m.value}
								checked={ghMode === m.value}
								disabled={savingMode}
								onchange={() => pickMode(m.value)}
							/>
							<span>
								<span class="gh-mode-name">{m.label}</span>
								<span class="gh-note"
									>{m.value === 'app' && ghConnectors?.length === 0
										? `${m.means} Connect GitHub first.`
										: m.means}</span
								>
							</span>
						</label>
						<!-- What belongs to the app sits under it, on the text's line. -->
						{#if m.value === 'app' && (ghMode === 'app' || (ghConnectors && ghConnectors.length > 0))}
							<div class="gh-under">
								{#if ghConnectors && ghConnectors.length > 0}
									<p class="gh-note" data-testid="gh-connectors">
										{ghConnectors.length === 1 ? 'Connector' : 'Connectors'}:
										{#each ghConnectors as c, i (c.name)}{i > 0 ? ', ' : ''}<a
												class="hk-link hk-mono"
												href={resolve('/connectors/[name]', { name: c.name })}>{c.name}</a
											>{#if c.status === 'broken'}<span class="gh-broken" data-status={c.status}>
													({stateWord(c.status, c.status_reason, c.method).toLowerCase()})</span
												>{/if}{/each}
									</p>
								{/if}
								{#if ghMode === 'app'}
									<label class="hk-check gh-mode" data-testid="gh-automatic">
										<input
											type="checkbox"
											checked={ghAutomatic}
											disabled={savingAutomatic}
											onchange={(e) => setAutomatic(e.currentTarget.checked)}
										/>
										<span class="gh-mode-name"
											>You let each machine push to its own repository without asking</span
										>
									</label>
								{/if}
							</div>
						{/if}
					</div>
				{/each}
			</div>
			{#if ghToken === 'yes'}
				<div data-testid="gh-token">
					<p class="gh-fact">
						<code>GH_TOKEN</code> secret: set{#if me.github?.token_expires_at}, {ghEnds(
								me.github.token_expires_at
							).toLowerCase()}{/if}.
					</p>
					<p class="hk-field-help">
						{#if ghExpiresSoon}
							You store a new one with <code>repose github setup</code> on your laptop.
						{:else}
							While you keep it set, <code>gh</code> on your machines uses it in place of your login.
						{/if}
					</p>
				</div>
			{/if}
		</div>
	</section>
{/if}

<style>
	.gh {
		display: grid;
		gap: var(--hk-s4);
	}
	.gh-modes {
		display: grid;
		gap: var(--hk-s2);
	}
	/* A choice of two lines: the box sits on the name's line. */
	.gh-mode {
		display: flex;
		align-items: flex-start;
	}
	.gh-mode > input {
		margin-top: 0.25rem;
	}
	.gh-mode > span {
		display: grid;
		min-width: 0;
	}
	.gh-mode-name {
		line-height: 1.5rem;
		color: var(--hk-text);
	}
	.gh-note {
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	/* Under the app's name, past its radio. */
	.gh-under {
		display: grid;
		gap: var(--hk-s1);
		padding-left: 1.5rem;
	}
	.gh-broken {
		color: var(--hk-err);
	}
	.gh-fact {
		margin: 0;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
</style>
