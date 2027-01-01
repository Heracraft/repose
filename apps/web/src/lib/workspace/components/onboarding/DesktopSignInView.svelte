<!--
  Repose Desktop before sign-in: the mark, one heading, one sentence and one
  button. The button opens the browser to approve the sign-in; while that is
  open the screen says so and offers Cancel, so a closed tab never leaves the
  app waiting. A sign-in that fails says so in one line under the button,
  which stays ready.
-->
<script lang="ts">
	import { onDestroy } from 'svelte';
	import { billingStore } from '$lib/billing.svelte';
	import Logo from '$lib/components/Logo.svelte';
	import { workspaceStore } from '$lib/workspace/store.svelte';

	const FAILED = 'We could not sign you in. Try again.';
	const TIMED_OUT = 'We timed out waiting for your browser. Try again.';

	let waiting = $state(false);
	let error = $state<string | null>(null);
	let controller: AbortController | null = null;

	function timedOut(err: unknown): boolean {
		if (!err || typeof err !== 'object') return false;
		const e = err as { code?: unknown; status?: unknown };
		return e.code === 'timeout' || e.status === 504 || e.status === 408;
	}

	async function signIn(): Promise<void> {
		if (controller) return;
		const mine = new AbortController();
		controller = mine;
		waiting = true;
		error = null;
		try {
			const signedIn = await workspaceStore.signInWithHost({ signal: mine.signal });
			if (mine.signal.aborted) return;
			if (signedIn) void billingStore.refresh({ maxAge: 0 }).catch(() => {});
			else error = FAILED;
		} catch (err) {
			if (!mine.signal.aborted) error = timedOut(err) ? TIMED_OUT : FAILED;
		} finally {
			if (controller === mine) {
				controller = null;
				waiting = false;
			}
		}
	}

	function cancel(): void {
		controller?.abort();
		controller = null;
		waiting = false;
	}

	onDestroy(() => controller?.abort());
</script>

<div class="ws-onb" data-testid="ws-desktop-signin" data-state={waiting ? 'waiting' : 'idle'}>
	<div class="ws-onb-col">
		<span class="dsi-mark"><Logo mark word={false} /></span>
		<h2 class="ws-onb-title">Sign in to Repose</h2>
		<p class="ws-onb-say" aria-live="polite">
			{#if waiting}
				<span class="ws-text-shimmer">Finish signing in through your browser.</span>
			{:else}
				Continue in your browser to sign in or create an account.
			{/if}
		</p>
		<div class="ws-onb-actions">
			{#if waiting}
				<button
					type="button"
					class="hk-btn-secondary"
					data-testid="ws-desktop-signin-cancel"
					onclick={cancel}>Cancel</button
				>
			{:else}
				<button
					type="button"
					class="hk-btn"
					data-testid="ws-desktop-signin-btn"
					onclick={() => void signIn()}>Sign in with browser</button
				>
			{/if}
		</div>
		<!-- Always in the layout, so an error never moves the button under the pointer. -->
		<p class="dsi-error" role="alert" data-testid="ws-desktop-signin-error">
			{#if error && !waiting}{error}{/if}
		</p>
	</div>
</div>

<style>
	.dsi-mark {
		display: inline-flex;
		margin-bottom: 20px;
	}
	.dsi-mark :global(.mark) {
		height: 40px;
	}
	.dsi-error {
		min-height: 1.25rem;
		margin: 12px 0 0;
		font-size: var(--ws-text-md);
		line-height: 1.25rem;
		color: var(--hk-err);
	}
</style>
