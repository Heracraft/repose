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
			means: "Machines reach every repository your laptop's login reaches, as you."
		},
		{
			value: 'app',
			label: 'Repose GitHub app',
			means: 'Machines act as you on their own repository. More on request.'
		},
		{ value: 'none', label: 'Neither', means: 'Machines reach only public repositories.' }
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
			await goto(resolve('/connectors/connect/github'));
			return;
		}
		ghMode = next;
		savingMode = true;
		try {
			me = await patchMe({ github: { mode: next } });
			billingStore.setMe(me);
			toast.success(
				next === 'login'
					? 'Machines get your gh login at the next repose run.'
					: next === 'app'
						? 'Machines use the GitHub app.'
						: was === 'login'
							? 'Machines lose your gh login within an hour.'
							: 'Machines no longer use the GitHub app.'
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
		<p class="lede" id="github-note">How machines reach GitHub.</p>
		<div class="gh">
			<div class="gh-modes" role="radiogroup" aria-labelledby="github-note" data-mode={ghMode}>
				{#each GH_MODES as m (m.value)}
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
							<span class="field-note"
								>{m.value === 'app' && ghConnectors?.length === 0
									? `${m.means} Connect GitHub first.`
									: m.means}</span
							>
						</span>
					</label>
				{/each}
			</div>
			{#if ghMode === 'app'}
				<label class="hk-check gh-mode" data-testid="gh-automatic">
					<input
						type="checkbox"
						checked={ghAutomatic}
						disabled={savingAutomatic}
						onchange={(e) => setAutomatic(e.currentTarget.checked)}
					/>
					<span class="gh-mode-name"
						>Each machine can push to its own repository without asking</span
					>
				</label>
			{/if}
			{#if ghConnectors && ghConnectors.length > 0}
				<p class="consequence" data-testid="gh-connectors">
					GitHub connector:
					{#each ghConnectors as c, i (c.name)}{i > 0 ? ', ' : ''}<a
							class="hk-link mono"
							href={resolve('/connectors/[name]', { name: c.name })}>{c.name}</a
						>{#if c.status === 'broken'}<span class="gh-broken" data-status={c.status}>
								({stateWord(c.status, c.status_reason, c.method).toLowerCase()})</span
							>{/if}{/each}
				</p>
			{/if}
			{#if ghToken === 'yes'}
				<div data-testid="gh-token">
					<p class="consequence">
						<code>GH_TOKEN</code> secret: set{#if me.github?.token_expires_at}, {ghEnds(
								me.github.token_expires_at
							).toLowerCase()}{/if}.
					</p>
					<p class="field-note">
						{#if ghExpiresSoon}
							<code>repose github setup</code> on a laptop stores a new one.
						{:else}
							While set, <code>gh</code> on machines uses it instead of your login.
						{/if}
					</p>
				</div>
			{/if}
		</div>
	</section>
{/if}

<style>
	.lede {
		margin: -0.25rem 0 1.25rem;
		font-size: 0.875rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	.gh {
		display: grid;
		gap: 1.25rem;
		max-width: 42rem;
	}
	.mono {
		font-family: var(--hk-font-mono);
	}
	.gh-modes {
		display: grid;
		gap: 0.75rem;
	}
	/* The box sits on the name's line, as ApiTokens' scopes do. */
	.gh-mode {
		align-items: flex-start;
	}
	.gh-mode > input {
		margin-top: calc((1.6 * 0.875rem - 1rem) / 2);
	}
	.gh-mode > span {
		display: grid;
	}
	.gh-mode-name {
		color: var(--hk-text);
		line-height: 1.6;
	}
	.gh-mode .field-note {
		margin-top: 0.125rem;
	}
	.gh-broken {
		color: var(--hk-err);
	}
	.consequence {
		margin: 0;
		font-size: 0.9375rem;
		color: var(--hk-text-2);
		text-wrap: pretty;
	}
	.field-note {
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
</style>
