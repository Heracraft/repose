<script lang="ts">
	// Settings → Notifications (DECISIONS I-332, I-691, I-692, I-841,
	// I-1282, ENG-291, I-1926, round 2): one unified Channels list at full
	// Settings width (Browser, Email, ntfy, Google Chat, Slack) with Send test
	// in the header, setup forms in the shared Dialog, Slack removal in
	// ConfirmDialog, and Timing cleanly below all channels.
	import { onMount } from 'svelte';
	import { replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import {
		getMe,
		patchMe,
		notifyTest,
		slackInstall,
		slackChannels,
		addPushSubscription,
		deletePushSubscription
	} from '$lib/api/client';
	import {
		pushSupported,
		needsHomeScreen,
		currentSubscription,
		endpointHash,
		subscribe as pushSubscribe,
		unsubscribe as pushUnsubscribe,
		PushRefused
	} from '$lib/webpush';
	import { ApiError } from '$lib/api/errors';
	import { toastApiError } from '$lib/api/toast';
	import { billingStore } from '$lib/billing.svelte';
	import { dateOnly } from '$lib/format';
	import { title } from '$lib/title';
	import { testReport, type TestReport } from '$lib/notifyTest';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { focusAfterRender } from '$lib/focus';
	import type { Me, SlackChannel } from '$lib/api/types';

	let me = $state<Me | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let emailOn = $state(false);
	let savingEmail = $state(false);
	let holdSeconds = $state(120);
	let savingHold = $state(false);

	// ntfy sheet state
	let ntfyOpen = $state(false);
	let ntfyUrl = $state('');
	let savedNtfyUrl = $state('');
	let savingNtfy = $state(false);

	// Google Chat sheet state
	let gchatOpen = $state(false);
	let gchatUrl = $state('');
	let savingGChat = $state(false);

	// Slack state
	let slackChannelList = $state<SlackChannel[] | undefined>(undefined);
	let loadingChannels = $state(false);
	let savingSlack = $state(false);
	let confirmingSlackRemove = $state(false);
	let slackReturn = $state<{ text: string; tone: 'err' | 'plain' } | undefined>(undefined);

	// Test notification state
	let testAvailable = $state(true);
	let testing = $state(false);
	let report = $state<TestReport | undefined>(undefined);

	// Browser notifications state
	let push = $derived(me?.notify?.push ?? null);
	let thisHash = $state<string | undefined>(undefined);
	let pushBusy = $state(false);
	let pushBlocked = $state(false);
	let pushHere = $derived(push?.devices.find((d) => d.endpoint_hash === thisHash));
	let otherBrowsers = $derived(push?.devices.filter((d) => d.id !== pushHere?.id) ?? []);

	let gchat = $derived(me?.notify?.gchat ?? null);
	let slack = $derived(me?.notify?.slack ?? null);
	let slackOptions = $derived.by(() => {
		const list = slackChannelList ?? [];
		const current = slack?.channel;
		if (current && !list.some((c) => c.id === current.id)) {
			return [{ id: current.id, name: current.name, private: false }, ...list];
		}
		return list;
	});

	const MONTHS = [
		'Jan',
		'Feb',
		'Mar',
		'Apr',
		'May',
		'Jun',
		'Jul',
		'Aug',
		'Sep',
		'Oct',
		'Nov',
		'Dec'
	];
	function shortDate(iso: string): string {
		const d = new Date(iso);
		return `${MONTHS[d.getMonth()]} ${d.getDate()}`;
	}

	async function readThisBrowser() {
		const sub = await currentSubscription().catch(() => null);
		thisHash = sub ? await endpointHash(sub.endpoint) : undefined;
		pushBlocked = pushSupported() && Notification.permission === 'denied';
	}

	async function turnPushOn() {
		if (!push || pushBusy) return;
		pushBusy = true;
		try {
			const sub = await pushSubscribe(push.public_key);
			await addPushSubscription(sub);
			thisHash = await endpointHash(sub.endpoint);
			me = await getMe();
			toast.success('Browser notifications on.');
		} catch (err) {
			if (err instanceof PushRefused) {
				pushBlocked = err.reason === 'denied';
			} else if (err instanceof ApiError) {
				toastApiError(err, 'Could not turn browser notifications on.');
			} else {
				toast.error('This browser refused to subscribe. Try again.');
			}
		} finally {
			pushBusy = false;
		}
	}

	async function turnPushOff(id: string) {
		if (pushBusy) return;
		pushBusy = true;
		try {
			const here = id === pushHere?.id;
			await deletePushSubscription(id);
			if (here) {
				await pushUnsubscribe().catch(() => {});
				thisHash = undefined;
			}
			me = await getMe();
			toast.success('Browser notifications off.');
		} catch (err) {
			toastApiError(err, 'Could not turn browser notifications off.');
		} finally {
			pushBusy = false;
		}
	}

	$effect(() => {
		if (slack && !slack.broken_at && slackChannelList === undefined && !loadingChannels) {
			void loadSlackChannels();
		}
	});

	async function loadSlackChannels() {
		loadingChannels = true;
		try {
			slackChannelList = await slackChannels();
		} catch (err) {
			slackChannelList = [];
			toastApiError(err, 'Could not list the Slack channels.');
		} finally {
			loadingChannels = false;
		}
	}

	const SLACK_RETURNS: Record<string, { text: string; tone: 'err' | 'plain' }> = {
		cancelled: { text: 'Slack was not added.', tone: 'plain' },
		expired: { text: 'The Add to Slack link expired. Try again.', tone: 'err' },
		failed: { text: 'Slack refused the install. Try again.', tone: 'err' },
		unavailable: { text: 'Slack is not set up on this server.', tone: 'err' }
	};

	function returnedFromSlack() {
		const result = new URL(location.href).searchParams.get('slack');
		if (result === null) return;
		replaceState(resolve('/settings/notifications'), page.state);
		if (result === 'connected') toast.success('Slack connected.');
		else slackReturn = SLACK_RETURNS[result] ?? SLACK_RETURNS.failed;
	}

	async function load() {
		try {
			me = await getMe();
			billingStore.setMe(me);
			loadError = undefined;
			emailOn = me.notify?.email ?? false;
			holdSeconds = me.notify?.hold_seconds ?? 120;
			savedNtfyUrl = me.notify?.ntfy_url ?? '';
			ntfyUrl = savedNtfyUrl;
			gchatUrl = '';
		} catch (err) {
			loadError = loadErrorText(err, 'Could not load notifications.');
		}
	}

	onMount(() => {
		returnedFromSlack();
		void load();
		void readThisBrowser();
	});

	async function toggleEmail() {
		if (savingEmail) return;
		const next = !emailOn;
		emailOn = next;
		savingEmail = true;
		try {
			me = await patchMe({ notify: { email: next } });
			toast.success(next ? 'Email notifications on.' : 'Email notifications off.');
		} catch (err) {
			emailOn = !next;
			toastApiError(err, 'Could not change email notifications.');
		} finally {
			savingEmail = false;
		}
	}

	const HOLDS = [
		{ value: 0, label: 'No hold' },
		{ value: 60, label: '1 minute' },
		{ value: 120, label: '2 minutes' },
		{ value: 300, label: '5 minutes' },
		{ value: 600, label: '10 minutes' }
	];

	async function saveHold(e: Event) {
		const previous = holdSeconds;
		const next = Number((e.currentTarget as HTMLSelectElement).value);
		holdSeconds = next;
		savingHold = true;
		try {
			me = await patchMe({ notify: { hold_seconds: next } });
			toast.success(next === 0 ? 'Reports are sent at once.' : 'Hold saved.');
		} catch (err) {
			holdSeconds = previous;
			toastApiError(err, 'Could not change the hold.');
		} finally {
			savingHold = false;
		}
	}

	function openNtfy() {
		ntfyUrl = savedNtfyUrl;
		ntfyOpen = true;
	}

	async function saveNtfy() {
		const next = ntfyUrl.trim();
		savingNtfy = true;
		try {
			me = await patchMe({ notify: { ntfy_url: next || null } });
			ntfyUrl = next;
			savedNtfyUrl = next;
			ntfyOpen = false;
			toast.success(next ? 'ntfy URL saved.' : 'ntfy turned off.');
		} catch (err) {
			toastApiError(err, 'Could not save the ntfy URL.');
		} finally {
			savingNtfy = false;
		}
	}

	async function removeNtfy() {
		savingNtfy = true;
		try {
			me = await patchMe({ notify: { ntfy_url: null } });
			ntfyUrl = '';
			savedNtfyUrl = '';
			ntfyOpen = false;
			toast.success('ntfy turned off.');
		} catch (err) {
			toastApiError(err, 'Could not turn ntfy off.');
		} finally {
			savingNtfy = false;
		}
	}

	function openGChat() {
		gchatUrl = '';
		gchatOpen = true;
	}

	async function saveGChat() {
		const next = gchatUrl.trim();
		if (!next) return;
		savingGChat = true;
		try {
			me = await patchMe({ notify: { gchat_url: next } });
			gchatUrl = '';
			gchatOpen = false;
			toast.success('Google Chat webhook saved.');
		} catch (err) {
			toastApiError(err, 'Could not save the Google Chat webhook.');
		} finally {
			savingGChat = false;
		}
	}

	async function removeGChat() {
		savingGChat = true;
		try {
			me = await patchMe({ notify: { gchat_url: null } });
			gchatUrl = '';
			gchatOpen = false;
			toast.success('Google Chat turned off.');
		} catch (err) {
			toastApiError(err, 'Could not turn Google Chat off.');
		} finally {
			savingGChat = false;
		}
	}

	async function addSlack() {
		savingSlack = true;
		slackReturn = undefined;
		try {
			const { url } = await slackInstall();
			window.location.href = url;
		} catch (err) {
			savingSlack = false;
			toastApiError(err, 'Could not open Add to Slack.');
		}
	}

	async function saveSlackChannel(e: Event) {
		const select = e.currentTarget as HTMLSelectElement;
		const next = select.value;
		const previous = slack?.channel?.id ?? '';
		savingSlack = true;
		try {
			me = await patchMe({ notify: { slack_channel: next } });
			const name = me.notify?.slack?.channel?.name;
			toast.success(
				name ? `Slack messages go to #${name}.` : 'Slack messages go to a direct message.'
			);
		} catch (err) {
			select.value = previous;
			toastApiError(err, 'Could not change the Slack channel.');
		} finally {
			savingSlack = false;
		}
	}

	function keepSlack() {
		confirmingSlackRemove = false;
		void focusAfterRender('slack-remove');
	}

	async function removeSlack() {
		if (savingSlack) return;
		savingSlack = true;
		try {
			me = await patchMe({ notify: { slack: null } });
			confirmingSlackRemove = false;
			slackChannelList = undefined;
			toast.success('Slack removed.');
			void focusAfterRender('slack-add');
		} catch (err) {
			toastApiError(err, 'Could not remove Slack.');
		} finally {
			savingSlack = false;
		}
	}

	async function sendTest() {
		testing = true;
		report = undefined;
		try {
			const result = await notifyTest();
			report = testReport(result);
			if (result.gchat || result.slack || result.webpush) me = await getMe();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'not_found') testAvailable = false;
			else toastApiError(err, 'Could not send a test notification.');
		} finally {
			testing = false;
		}
	}
</script>

<svelte:head>
	<title>{title('Notifications · Settings')}</title>
</svelte:head>

{#snippet ntfyFooter()}
	{#if savedNtfyUrl}
		<button
			type="button"
			class="hk-btn-text-danger sheet-remove"
			aria-disabled={savingNtfy ? 'true' : undefined}
			onclick={removeNtfy}>Turn off</button
		>
	{/if}
	<button type="button" class="hk-btn-ghost" onclick={() => (ntfyOpen = false)}>Cancel</button>
	<button
		type="submit"
		class="hk-btn"
		disabled={ntfyUrl.trim() === savedNtfyUrl}
		aria-disabled={savingNtfy ? 'true' : undefined}>{savingNtfy ? 'Saving…' : 'Save'}</button
	>
{/snippet}

{#snippet gchatFooter()}
	{#if gchat}
		<button
			type="button"
			class="hk-btn-text-danger sheet-remove"
			aria-disabled={savingGChat ? 'true' : undefined}
			onclick={removeGChat}>Remove</button
		>
	{/if}
	<button type="button" class="hk-btn-ghost" onclick={() => (gchatOpen = false)}>Cancel</button>
	<button
		type="submit"
		class="hk-btn"
		disabled={!gchatUrl.trim()}
		aria-disabled={savingGChat ? 'true' : undefined}>{savingGChat ? 'Saving…' : 'Save'}</button
	>
{/snippet}

<LoadState
	status={me ? 'ready' : loadError ? 'failed' : 'loading'}
	error={loadError}
	onretry={load}
	shape="rows"
>
	{#if me}
		<section class="hk-section" aria-labelledby="channels-h">
			<div class="hk-section-head">
				<h2 id="channels-h" class="hk-h2-app">Channels</h2>
				{#if testAvailable}
					<button
						type="button"
						id="test"
						class="hk-btn-secondary hk-btn-sm"
						aria-disabled={testing ? 'true' : undefined}
						onclick={() => !testing && sendTest()}
					>
						{testing ? 'Sending…' : 'Send test'}
					</button>
				{/if}
			</div>

			<div role="status" class="report-slot">
				{#if report}
					<div
						class="hk-banner report"
						class:hk-banner--ok={report.tone === 'ok'}
						class:hk-banner--err={report.tone === 'failed'}
						data-testid="test-report"
					>
						<p>{report.text}</p>
					</div>
				{/if}
			</div>

			{#if slackReturn}
				<div
					class="hk-banner slack-return"
					class:hk-banner--err={slackReturn.tone === 'err'}
					role="status"
					data-testid="slack-return"
				>
					<p>{slackReturn.text}</p>
				</div>
			{/if}

			<ul class="channels" aria-label="Notification channels">
				{#if push}
					<li class="ch-row" class:ch-row--multi={otherBrowsers.length > 0} id="browser">
						<div class="ch-name">Browser</div>
						<div class="ch-where">
							<div class="ch-line">
								{#if pushHere}
									<span class="ch-active">On in this browser</span>
								{:else if needsHomeScreen()}
									<span class="ch-muted" data-testid="push-home-screen">
										On iPhone and iPad, add repose to your Home Screen first, then open it from
										there.
									</span>
								{:else if !pushSupported()}
									<span class="ch-muted" data-testid="push-unsupported">
										This browser cannot show notifications.
									</span>
								{:else if pushBlocked}
									<span class="ch-muted" data-testid="push-blocked">
										Your browser blocks notifications from repose. Allow them in site settings, then
										reload.
									</span>
								{:else}
									<span class="ch-muted">Off in this browser</span>
								{/if}
							</div>
						</div>
						<div class="ch-act">
							{#if pushHere}
								<button
									type="button"
									class="hk-btn-ghost hk-btn-sm"
									data-testid="push-off-here"
									aria-disabled={pushBusy ? 'true' : undefined}
									onclick={() => turnPushOff(pushHere.id)}>Turn off</button
								>
							{:else if !needsHomeScreen() && pushSupported() && !pushBlocked}
								<button
									type="button"
									class="hk-btn-secondary hk-btn-sm"
									data-testid="push-on"
									aria-disabled={pushBusy ? 'true' : undefined}
									onclick={turnPushOn}>{pushBusy ? 'Turning on…' : 'Turn on'}</button
								>
							{/if}
						</div>
						{#if otherBrowsers.length > 0}
							<ul class="devices" aria-label="Other browsers with notifications on">
								{#each otherBrowsers as d (d.id)}
									<li data-testid="push-device">
										<span class="dev-info">
											<span class="dev-name">{d.label || 'Browser'}</span>
											<span class="dev-since" title={dateOnly(d.created_at)}
												>since {shortDate(d.created_at)}</span
											>
										</span>
										<button
											type="button"
											class="hk-btn-ghost hk-btn-sm dev-off"
											aria-disabled={pushBusy ? 'true' : undefined}
											onclick={() => turnPushOff(d.id)}>Turn off</button
										>
									</li>
								{/each}
							</ul>
						{/if}
					</li>
				{/if}

				<li class="ch-row" id="email">
					<div class="ch-name">Email</div>
					<div class="ch-where">
						<span class="ch-addr">{me.email}</span>
					</div>
					<div class="ch-act">
						<button
							type="button"
							role="switch"
							aria-checked={emailOn}
							aria-label="Email notifications"
							class="switch"
							class:switch--on={emailOn}
							disabled={savingEmail}
							onclick={toggleEmail}
						>
							<span class="switch-thumb" aria-hidden="true"></span>
						</button>
					</div>
				</li>

				<li class="ch-row" id="ntfy">
					<div class="ch-name">ntfy</div>
					<div class="ch-where">
						{#if savedNtfyUrl}
							<span class="mono ch-url">{savedNtfyUrl}</span>
						{:else}
							<span class="ch-muted">Not set up</span>
						{/if}
					</div>
					<div class="ch-act">
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							aria-haspopup="dialog"
							onclick={openNtfy}>{savedNtfyUrl ? 'Edit' : 'Set up'}</button
						>
					</div>
				</li>

				<li class="ch-row" id="gchat">
					<div class="ch-name">Google Chat</div>
					<div class="ch-where">
						{#if gchat}
							<span class="ch-gchat">
								<span>Space <span class="mono">{gchat.space}</span></span>
								{#if gchat.broken_at}
									<span class="hk-badge hk-badge--warn"
										>broken since {shortDate(gchat.broken_at)}</span
									>
								{/if}
							</span>
						{:else}
							<span class="ch-muted">Not set up</span>
						{/if}
					</div>
					<div class="ch-act">
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							aria-haspopup="dialog"
							onclick={openGChat}>{gchat ? 'Edit' : 'Set up'}</button
						>
					</div>
				</li>

				<li class="ch-row" class:ch-row--multi={!!slack?.broken_at} id="slack">
					<div class="ch-name">Slack</div>
					<div class="ch-where">
						{#if slack}
							<div class="slack-where" class:slack-where--inline={!slack.broken_at}>
								<span class="slack-ws">
									<span>{slack.workspace}</span>
									{#if slack.broken_at}
										<span class="hk-badge hk-badge--warn"
											>broken since {shortDate(slack.broken_at)}</span
										>
									{/if}
								</span>
								{#if slack.broken_at}
									<p class="ch-muted">
										Slack refused repose: the app was removed, or its channel is gone. Add it again
										to resume.
									</p>
								{:else}
									<div class="slack-ch-row">
										<label for="slack-channel" class="hk-sr">Slack channel</label>
										<select
											id="slack-channel"
											class="hk-select channel-select"
											value={slack.channel?.id ?? ''}
											aria-disabled={savingSlack ? 'true' : undefined}
											aria-busy={loadingChannels ? 'true' : undefined}
											onchange={saveSlackChannel}
										>
											<option value="">Direct message</option>
											{#each slackOptions as c (c.id)}
												<option value={c.id}>#{c.name}</option>
											{/each}
										</select>
										{#if slack.channel}
											<span class="ch-muted">Only you can answer questions posted there.</span>
										{/if}
									</div>
								{/if}
							</div>
						{:else}
							<span class="ch-muted">Not set up</span>
						{/if}
					</div>
					<div class="ch-act">
						{#if slack}
							{#if slack.broken_at}
								<button
									type="button"
									id="slack-add"
									class="hk-btn-secondary hk-btn-sm"
									aria-disabled={savingSlack ? 'true' : undefined}
									onclick={() => !savingSlack && addSlack()}
									>{savingSlack ? 'Opening Slack…' : 'Reconnect'}</button
								>
							{/if}
							<button
								type="button"
								id="slack-remove"
								class="hk-btn-ghost hk-btn-sm"
								onclick={() => (confirmingSlackRemove = true)}>Remove…</button
							>
						{:else}
							<button
								type="button"
								id="slack-add"
								class="hk-btn-secondary hk-btn-sm add-slack"
								aria-disabled={savingSlack ? 'true' : undefined}
								onclick={() => !savingSlack && addSlack()}
							>
								{savingSlack ? 'Opening Slack…' : 'Add to Slack'}
								<svg
									class="leave"
									viewBox="0 0 16 16"
									fill="none"
									stroke="currentColor"
									stroke-width="1.4"
									stroke-linecap="round"
									stroke-linejoin="round"
									aria-hidden="true"
								>
									<path d="M6 3.5h6.5V10" />
									<path d="M12.5 3.5 4 12" />
								</svg>
							</button>
						{/if}
					</div>
				</li>
			</ul>
		</section>

		<section class="hk-section" id="hold" aria-labelledby="timing-h">
			<div class="hk-section-head">
				<h2 id="timing-h" class="hk-h2-app">Timing</h2>
			</div>
			<div class="timing-row">
				<div class="timing-text">
					<label for="hold-seconds" class="timing-label"
						>Hold finished-turn notices while you type in a session</label
					>
					<p class="timing-note">You still get questions at once.</p>
				</div>
				<select
					id="hold-seconds"
					class="hk-select hold-select"
					value={String(holdSeconds)}
					aria-disabled={savingHold ? 'true' : undefined}
					onchange={saveHold}
				>
					{#each HOLDS as h (h.value)}
						<option value={String(h.value)}>{h.label}</option>
					{/each}
				</select>
			</div>
		</section>

		<Dialog
			bind:open={ntfyOpen}
			title={savedNtfyUrl ? 'Edit ntfy' : 'Set up ntfy'}
			size="sm"
			onsubmit={saveNtfy}
			footer={ntfyFooter}
			onclose={() => (ntfyOpen = false)}
		>
			<div>
				<label for="ntfy-url" class="hk-field-label">Topic URL</label>
				<input
					id="ntfy-url"
					class="hk-input mono"
					placeholder="https://ntfy.sh/your-topic"
					autocomplete="off"
					data-bwignore
					data-1p-ignore
					data-lpignore="true"
					data-form-type="other"
					spellcheck="false"
					bind:value={ntfyUrl}
					data-autofocus
				/>
				<p class="hk-field-help">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with fragment -->
					<a
						class="hk-link"
						href={resolve('/docs/[slug]', { slug: 'notifications' }) + '#your-phone-with-ntfy'}
						>How to set up a topic</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</p>
			</div>
		</Dialog>

		<Dialog
			bind:open={gchatOpen}
			title={gchat ? 'Edit Google Chat' : 'Set up Google Chat'}
			description={gchat
				? `Connected to space ${gchat.space}. Paste a new webhook URL to replace it.`
				: undefined}
			size="sm"
			onsubmit={saveGChat}
			footer={gchatFooter}
			onclose={() => (gchatOpen = false)}
		>
			<div>
				<label for="gchat-url" class="hk-field-label">Webhook URL</label>
				<input
					id="gchat-url"
					type="password"
					autocomplete="off"
					data-bwignore
					data-1p-ignore
					data-lpignore="true"
					data-form-type="other"
					spellcheck="false"
					class="hk-input mono"
					placeholder={gchat ? 'New webhook URL' : 'https://chat.googleapis.com/v1/spaces/...'}
					bind:value={gchatUrl}
					data-autofocus
				/>
				<p class="hk-field-help">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with fragment -->
					<a
						class="hk-link"
						href={resolve('/docs/[slug]', { slug: 'notifications' }) + '#google-chat'}
						>How to make a webhook</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</p>
			</div>
		</Dialog>

		{#if slack}
			<ConfirmDialog
				bind:open={confirmingSlackRemove}
				title="Remove Slack?"
				description={`You uninstall the Repose app from ${slack.workspace}.`}
				confirmLabel="Remove"
				cancelLabel="Keep it"
				tone="danger"
				busy={savingSlack}
				busyLabel="Removing…"
				testid="confirm-remove-slack"
				onconfirm={removeSlack}
				onclose={keepSlack}
			/>
		{/if}
	{/if}
</LoadState>

<style>
	.mono {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	.report-slot:not(:empty) {
		margin-bottom: var(--hk-s4);
	}
	.report p,
	.slack-return p {
		margin: 0;
	}
	.slack-return {
		margin-bottom: 1rem;
	}

	/* Unified channels table: consistent full-width hairline rows across desktop and phone. */
	.channels {
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.ch-row {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto;
		grid-template-areas:
			'name act'
			'where where';
		gap: 0.125rem var(--hk-s3);
		align-items: center;
		min-height: 2.75rem;
		padding: 0.4375rem 0;
		border-bottom: 1px solid var(--hk-hairline);
	}
	@container dash (min-width: 640px) {
		/* The name column is the facts list's 9rem, so Settings' tabs share one left edge for values. */
		.ch-row {
			grid-template-columns: 9rem minmax(0, 1fr) auto;
			grid-template-areas: 'name where act';
			gap: var(--hk-s2) var(--hk-s4);
		}
		.ch-row--multi {
			align-items: start;
		}
		.ch-row--multi :is(.ch-name, .ch-line) {
			line-height: 1.875rem;
		}
	}
	.ch-name {
		grid-area: name;
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.ch-where {
		grid-area: where;
		min-width: 0;
		font-size: 0.8125rem;
		line-height: 1.35;
		color: var(--hk-text-2);
	}
	.ch-act {
		grid-area: act;
		display: inline-flex;
		align-items: center;
		justify-content: flex-end;
		gap: 0.375rem;
		flex: none;
	}
	.ch-active {
		color: var(--hk-text);
		font-weight: 500;
	}
	.ch-muted {
		margin: 0;
		color: var(--hk-text-3);
	}
	.ch-addr,
	.ch-url {
		overflow-wrap: anywhere;
		color: var(--hk-text-2);
	}
	.ch-gchat {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}
	/* Other browsers: rows of the same list, under Browser, out to the row's right edge. */
	.devices {
		grid-column: 1 / -1;
		margin: 0.4375rem 0 -0.4375rem;
		padding: 0;
		list-style: none;
	}
	@container dash (min-width: 640px) {
		.devices {
			grid-column: 2 / -1;
		}
	}
	.devices li {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s3);
		min-height: 2.75rem;
		border-top: 1px solid var(--hk-hairline);
		font-size: 0.8125rem;
	}
	.dev-info {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.25rem 0.5rem;
		min-width: 0;
	}
	.dev-name {
		color: var(--hk-text);
	}
	.dev-since {
		font-size: 0.75rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.dev-off {
		flex: none;
		margin-right: -0.625rem;
	}
	/* A row's ghost action ends on the rule, as a table row's does. */
	.ch-act > .hk-btn-ghost:last-child {
		margin-right: -0.625rem;
	}

	/* Clean zinc switch control (matches Linear / Vercel, no loud colour). */
	.switch {
		position: relative;
		display: inline-flex;
		align-items: center;
		width: 2.25rem;
		height: 1.25rem;
		padding: 0.125rem;
		border: 1px solid var(--hk-control-edge);
		border-radius: var(--hk-radius-pill);
		background: var(--hk-surface-2);
		cursor: pointer;
		transition:
			background-color var(--hk-dur-fast) var(--hk-ease),
			border-color var(--hk-dur-fast) var(--hk-ease);
	}
	.switch::after {
		content: '';
		position: absolute;
		inset: -0.625rem -0.375rem;
	}
	.switch--on {
		border-color: var(--hk-invert-bg);
		background: var(--hk-invert-bg);
	}
	.switch-thumb {
		width: 0.875rem;
		height: 0.875rem;
		border-radius: 50%;
		background: var(--hk-text-3);
		transition:
			transform var(--hk-dur-fast) var(--hk-ease),
			background-color var(--hk-dur-fast) var(--hk-ease);
	}
	.switch--on .switch-thumb {
		transform: translateX(1rem);
		background: var(--hk-invert-text);
	}
	.switch:focus-visible {
		outline: 2px solid var(--hk-accent);
		outline-offset: 2px;
	}
	.switch:disabled {
		opacity: 0.6;
		cursor: not-allowed;
	}

	.slack-where {
		display: grid;
		gap: 0.375rem;
	}
	@container dash (min-width: 640px) {
		.slack-where--inline {
			display: flex;
			flex-wrap: wrap;
			align-items: center;
			gap: 0.375rem 0.875rem;
		}
	}
	.slack-ws {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.slack-ch-row {
		display: flex;
		flex: 1;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.375rem var(--hk-s3);
		min-width: 0;
	}
	.channel-select {
		width: 100%;
	}
	@container dash (min-width: 640px) {
		.channel-select {
			width: 12rem;
		}
	}
	.add-slack {
		gap: 0.375rem;
	}
	.leave {
		width: 0.8125rem;
		height: 0.8125rem;
		flex: none;
	}

	/* Timing row */
	.timing-row {
		display: flex;
		flex-direction: column;
		align-items: flex-start;
		gap: var(--hk-s3);
		padding: 0 0 var(--hk-row-y);
		border-bottom: 1px solid var(--hk-hairline);
	}
	@container dash (min-width: 640px) {
		.timing-row {
			flex-direction: row;
			align-items: center;
			justify-content: space-between;
			gap: var(--hk-col-x);
		}
	}
	.timing-text {
		min-width: 0;
	}
	.timing-label {
		display: block;
		font-size: 0.875rem;
		font-weight: 500;
		color: var(--hk-text);
	}
	.timing-note {
		margin: 0.125rem 0 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	.hold-select {
		width: 100%;
		flex: none;
	}
	@container dash (min-width: 640px) {
		.hold-select {
			width: 11rem;
		}
	}

	.sheet-remove {
		margin-right: auto;
	}
</style>
