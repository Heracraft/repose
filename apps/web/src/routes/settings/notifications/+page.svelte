<script lang="ts">
	// Settings → Notifications (DECISIONS I-332, I-691, I-692, I-841,
	// I-1282, ENG-291, I-1926): the channels, the hold, and Send test.
	// Browser notifications are per browser: this one subscribes with the
	// api's VAPID key, and the list turns any of the account's off. The email
	// toggle, the hold and the Slack channel save the moment they change;
	// the ntfy URL and the Google Chat webhook are typed, so each has its
	// own Save, and a link followed while one is unsaved asks first. Slack
	// is added on Slack's own page, which sends the browser back here with
	// ?slack=<result>.
	import { onMount, tick } from 'svelte';
	import { beforeNavigate, replaceState } from '$app/navigation';
	import { page } from '$app/state';
	import { resolve } from '$app/paths';
	import { toast } from 'svelte-sonner';
	import { leaveAnyway, leavingAnyway } from '$lib/leave';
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
	import { focusAfterRender, focusOnMount } from '$lib/focus';
	import type { Me, SlackChannel } from '$lib/api/types';

	let me = $state<Me | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let emailOn = $state(false);
	// The hold (I-1282), in seconds; 0 is off. The api's default is 120.
	let holdSeconds = $state(120);
	let savingHold = $state(false);
	let ntfyUrl = $state('');
	let savedNtfyUrl = $state('');
	let savingNtfy = $state(false);
	// The Google Chat webhook is a credential (I-692): the api never sends
	// it back, so the field starts empty and holds only a new URL.
	let gchatUrl = $state('');
	let savingGChat = $state(false);
	// Slack (ENG-291): the channels the app can post to, read once the
	// section shows a working install; the bot token never reaches here.
	let slackChannelList = $state<SlackChannel[] | undefined>(undefined);
	let loadingChannels = $state(false);
	let savingSlack = $state(false);
	let confirmingSlackRemove = $state(false);
	/** What Slack's page answered when it sent the browser back, other than connected. */
	let slackReturn = $state<{ text: string; tone: 'err' | 'plain' } | undefined>(undefined);
	let testAvailable = $state(true);
	let testing = $state(false);
	/** The last test's outcome, under Send test until the next one. */
	let report = $state<TestReport | undefined>(undefined);
	// A link followed while a field was unsaved: held here, and the page
	// asks about it in place instead of in a native confirm() box.
	let heldNavigation = $state<URL | undefined>(undefined);
	let stayButton = $state<HTMLButtonElement | undefined>(undefined);
	// What had focus when the navigation was held (the link followed), so
	// Stay can give it back instead of dropping it to <body> (I-393).
	let heldFrom: HTMLElement | undefined;

	// Browser notifications (I-1926): this browser's endpoint_hash once
	// read, and why it cannot turn them on, if it cannot.
	let push = $derived(me?.notify?.push ?? null);
	let thisHash = $state<string | undefined>(undefined);
	let pushBusy = $state(false);
	let pushBlocked = $state(false);
	let pushHere = $derived(push?.devices.find((d) => d.endpoint_hash === thisHash));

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

	let ntfyDirty = $derived(ntfyUrl.trim() !== savedNtfyUrl);
	let gchatDirty = $derived(gchatUrl.trim() !== '');
	let gchat = $derived(me?.notify?.gchat ?? null);
	let slack = $derived(me?.notify?.slack ?? null);
	/** The select's choices: the list once it is read, and the current channel before then. */
	let slackOptions = $derived.by(() => {
		const list = slackChannelList ?? [];
		const current = slack?.channel;
		if (current && !list.some((c) => c.id === current.id)) {
			return [{ id: current.id, name: current.name, private: false }, ...list];
		}
		return list;
	});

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

	/** Reads ?slack= once and drops it, so a reload does not say it again. */
	function returnedFromSlack() {
		const result = new URL(location.href).searchParams.get('slack');
		if (result === null) return;
		// The page takes no other query.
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
			ntfyUrl = me.notify?.ntfy_url ?? '';
			savedNtfyUrl = ntfyUrl;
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

	beforeNavigate(({ cancel, type, to }) => {
		if ((!ntfyDirty && !gchatDirty) || leavingAnyway()) return;
		// A tab close or reload gets the browser's own prompt from cancel().
		// A link inside the dashboard is held, and the page asks beside the
		// field that is unsaved.
		cancel();
		if (type === 'leave' || !to) return;
		const active = document.activeElement;
		heldFrom = active instanceof HTMLElement && active !== document.body ? active : undefined;
		heldNavigation = to.url;
		void tick().then(() => stayButton?.focus());
	});

	/**
	 * Stay closes the question and puts focus back on the control that
	 * asked to leave; a navigation with no such control (the browser's Back)
	 * returns it to the unsaved field.
	 */
	async function stay() {
		heldNavigation = undefined;
		const back = heldFrom?.isConnected
			? heldFrom
			: document.getElementById(ntfyDirty ? 'ntfy-url' : 'gchat-url');
		heldFrom = undefined;
		await tick();
		back?.focus();
	}

	async function leave() {
		const url = heldNavigation;
		heldNavigation = undefined;
		if (!url) return;
		await leaveAnyway(url);
	}

	async function saveEmail() {
		const next = emailOn;
		try {
			me = await patchMe({ notify: { email: next } });
			toast.success(next ? 'Email notifications on.' : 'Email notifications off.');
		} catch (err) {
			emailOn = !next;
			toastApiError(err, 'Could not change email notifications.');
		}
	}

	/** The hold's choices, in seconds. */
	const HOLDS = [
		{ value: 0, label: 'Send at once' },
		{ value: 60, label: 'Wait 1 minute' },
		{ value: 120, label: 'Wait 2 minutes' },
		{ value: 300, label: 'Wait 5 minutes' },
		{ value: 600, label: 'Wait 10 minutes' }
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

	async function saveNtfy(e: SubmitEvent) {
		e.preventDefault();
		const next = ntfyUrl.trim();
		savingNtfy = true;
		try {
			me = await patchMe({ notify: { ntfy_url: next || null } });
			ntfyUrl = next;
			savedNtfyUrl = next;
			heldNavigation = undefined;
			toast.success(next ? 'ntfy URL saved.' : 'ntfy turned off.');
		} catch (err) {
			toastApiError(err, 'Could not save the ntfy URL.');
		} finally {
			savingNtfy = false;
		}
	}

	async function saveGChat(e: SubmitEvent) {
		e.preventDefault();
		const next = gchatUrl.trim();
		if (!next) return;
		savingGChat = true;
		try {
			me = await patchMe({ notify: { gchat_url: next } });
			gchatUrl = '';
			heldNavigation = undefined;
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
			// A test that got through to Google Chat or Slack clears its
			// broken mark, and one they refused sets it; a browser the push
			// service forgot is removed by the test.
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

{#snippet addButton(label: string)}
	<!-- Slack's own page opens in this tab and sends the browser back here. -->
	<button
		type="button"
		id="slack-add"
		class="hk-btn-secondary hk-btn-sm add-slack"
		aria-disabled={savingSlack ? 'true' : undefined}
		onclick={() => !savingSlack && addSlack()}
	>
		{savingSlack ? 'Opening Slack…' : label}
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
{/snippet}

{#snippet ask(what: string)}
	<div class="hk-banner ask" role="alert">
		<p>{what} is not saved. Leave this page anyway?</p>
		<div class="ask-actions">
			<button type="button" class="hk-btn-secondary hk-btn-sm" bind:this={stayButton} onclick={stay}
				>Stay</button
			>
			<button type="button" class="hk-btn-ghost hk-btn-sm" onclick={leave}>Leave</button>
		</div>
	</div>
{/snippet}

<LoadState
	status={me ? 'ready' : loadError ? 'failed' : 'loading'}
	error={loadError}
	onretry={load}
	shape="rows"
>
	{#if me}
		{#if push}
			<section class="set-row" id="browser">
				<div class="set-head">
					<h2 id="browser-h" class="hk-h2-app">Browser</h2>
					<p class="set-note">Notifications on this computer or phone</p>
				</div>
				<div class="set-body">
					{#if pushHere}
						<div class="label-row">
							<span class="hk-field-label">On in this browser</span>
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm remove"
								data-testid="push-off-here"
								aria-disabled={pushBusy ? 'true' : undefined}
								onclick={() => turnPushOff(pushHere.id)}>Turn off</button
							>
						</div>
					{:else if needsHomeScreen()}
						<p class="field-note" data-testid="push-home-screen">
							On iPhone and iPad, add repose to your Home Screen first (Share → Add to Home Screen),
							then open it from there.
						</p>
					{:else if !pushSupported()}
						<p class="field-note" data-testid="push-unsupported">
							This browser cannot show notifications.
						</p>
					{:else if pushBlocked}
						<p class="field-note" data-testid="push-blocked">
							Your browser blocks notifications from repose. Allow them in its site settings, then
							reload this page.
						</p>
					{:else}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							data-testid="push-on"
							aria-disabled={pushBusy ? 'true' : undefined}
							onclick={turnPushOn}
						>
							{pushBusy ? 'Turning on…' : 'Turn on browser notifications'}
						</button>
					{/if}
					{#if push.devices.some((d) => d.id !== pushHere?.id)}
						<ul class="devices" aria-label="Other browsers with notifications on">
							{#each push.devices.filter((d) => d.id !== pushHere?.id) as d (d.id)}
								<li data-testid="push-device">
									<span>{d.label || 'Browser'}</span>
									<span class="since">since {dateOnly(d.created_at)}</span>
									<button
										type="button"
										class="hk-btn-ghost hk-btn-sm remove"
										aria-disabled={pushBusy ? 'true' : undefined}
										onclick={() => turnPushOff(d.id)}>Turn off</button
									>
								</li>
							{/each}
						</ul>
					{/if}
				</div>
			</section>
		{/if}

		<section class="set-row" id="email">
			<div class="set-head">
				<h2 id="email-h" class="hk-h2-app">Email</h2>
				<p class="set-note">To {me.email}</p>
			</div>
			<div class="set-body">
				<label class="hk-check">
					<input type="checkbox" bind:checked={emailOn} onchange={saveEmail} />
					Email notifications
				</label>
			</div>
		</section>

		<section class="set-row" id="hold">
			<div class="set-head">
				<h2 id="hold-h" class="hk-h2-app">Hold</h2>
				<p class="set-note">While you are typing in the machine</p>
			</div>
			<div class="set-body">
				<label for="hold-seconds" class="hk-field-label"
					>A report waits before it reaches your phone</label
				>
				<select
					id="hold-seconds"
					class="hk-input hold-select"
					value={String(holdSeconds)}
					aria-disabled={savingHold ? 'true' : undefined}
					onchange={saveHold}
				>
					{#each HOLDS as h (h.value)}
						<option value={String(h.value)}>{h.label}</option>
					{/each}
				</select>
				<p class="field-note">A question is never held.</p>
			</div>
		</section>

		<section class="set-row" id="ntfy">
			<div class="set-head">
				<h2 id="ntfy-h" class="hk-h2-app">ntfy</h2>
				<p class="set-note">
					<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with a fragment appended -->
					<a
						class="hk-link hk-tap"
						href={resolve('/docs/[slug]', { slug: 'notifications' }) + '#your-phone-with-ntfy'}
						>Set up a topic</a
					>
					<!-- eslint-enable svelte/no-navigation-without-resolve -->
				</p>
			</div>
			<form class="set-body" onsubmit={saveNtfy}>
				<label for="ntfy-url" class="hk-field-label">ntfy URL</label>
				<div class="field-row">
					<input
						id="ntfy-url"
						class="hk-input mono"
						placeholder="https://ntfy.sh/your-topic"
						autocomplete="off"
						spellcheck="false"
						bind:value={ntfyUrl}
					/>
					<button
						type="submit"
						class="hk-btn-secondary hk-btn-sm"
						disabled={!ntfyDirty}
						aria-disabled={savingNtfy ? 'true' : undefined}
					>
						{savingNtfy ? 'Saving…' : 'Save'}
					</button>
				</div>
				{#if ntfyDirty && heldNavigation}
					{@render ask('The ntfy URL')}
				{:else if ntfyDirty}
					<p class="field-note">Not saved yet.</p>
				{/if}
			</form>
		</section>

		<section class="set-row" id="gchat">
			<div class="set-head">
				<h2 id="gchat-h" class="hk-h2-app">Google Chat</h2>
				{#if gchat}
					<p class="set-note">Space <span class="hk-mono">{gchat.space}</span></p>
				{:else}
					<p class="set-note">
						<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with a fragment appended -->
						<a
							class="hk-link hk-tap"
							href={resolve('/docs/[slug]', { slug: 'notifications' }) + '#google-chat'}
							>Make a webhook</a
						>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					</p>
				{/if}
			</div>
			<form class="set-body" onsubmit={saveGChat}>
				<div class="label-row">
					<label for="gchat-url" class="hk-field-label">Google Chat webhook</label>
					{#if gchat?.broken_at}
						<span class="hk-badge hk-badge--warn">broken since {dateOnly(gchat.broken_at)}</span>
					{/if}
					{#if gchat}
						<button
							type="button"
							class="hk-btn-ghost hk-btn-sm remove"
							aria-disabled={savingGChat ? 'true' : undefined}
							onclick={() => !savingGChat && removeGChat()}>Remove</button
						>
					{/if}
				</div>
				<div class="field-row">
					<input
						id="gchat-url"
						type="password"
						autocomplete="off"
						spellcheck="false"
						class="hk-input mono"
						placeholder={gchat ? 'New webhook URL' : 'https://chat.googleapis.com/v1/spaces/...'}
						bind:value={gchatUrl}
					/>
					<button
						type="submit"
						class="hk-btn-secondary hk-btn-sm"
						disabled={!gchatDirty}
						aria-disabled={savingGChat ? 'true' : undefined}
					>
						{savingGChat ? 'Saving…' : 'Save'}
					</button>
				</div>
				{#if gchatDirty && !ntfyDirty && heldNavigation}
					{@render ask('The Google Chat webhook')}
				{:else if gchatDirty}
					<p class="field-note">Not saved yet.</p>
				{/if}
			</form>
		</section>

		<section class="set-row" id="slack">
			<div class="set-head">
				<h2 id="slack-h" class="hk-h2-app">Slack</h2>
				{#if slack}
					<p class="set-note">Workspace <span class="workspace">{slack.workspace}</span></p>
				{:else}
					<p class="set-note">
						<!-- eslint-disable svelte/no-navigation-without-resolve -- resolve() with a fragment appended -->
						<a
							class="hk-link hk-tap"
							href={resolve('/docs/[slug]', { slug: 'notifications' }) + '#slack'}>How it works</a
						>
						<!-- eslint-enable svelte/no-navigation-without-resolve -->
					</p>
				{/if}
			</div>
			<div class="set-body">
				{#if slack}
					<div class="label-row">
						{#if slack.broken_at}
							<span class="hk-field-label">Connection</span>
						{:else}
							<label for="slack-channel" class="hk-field-label">Messages go to</label>
						{/if}
						{#if slack.broken_at}
							<span class="hk-badge hk-badge--warn">broken since {dateOnly(slack.broken_at)}</span>
						{/if}
						{#if !confirmingSlackRemove}
							<button
								type="button"
								id="slack-remove"
								class="hk-btn-ghost hk-btn-sm remove"
								onclick={() => (confirmingSlackRemove = true)}>Remove…</button
							>
						{/if}
					</div>
					{#if slack.broken_at}
						<p class="slack-what">
							Slack refused repose: the app was removed, or its channel is gone. Add it again to
							resume.
						</p>
						{@render addButton('Add to Slack again')}
					{:else}
						<select
							id="slack-channel"
							class="hk-input channel-select"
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
							<p class="field-note">Only you can answer the questions posted there.</p>
						{/if}
					{/if}
				{:else}
					{@render addButton('Add to Slack')}
				{/if}
				{#if slack && confirmingSlackRemove}
					<div class="hk-confirm slack-confirm" data-testid="confirm-remove-slack">
						<p>Remove Slack? The Repose app is uninstalled from {slack.workspace}.</p>
						<div class="hk-confirm-actions">
							<button
								type="button"
								class="hk-btn-danger hk-btn-sm"
								aria-disabled={savingSlack ? 'true' : undefined}
								onclick={removeSlack}>{savingSlack ? 'Removing…' : 'Remove'}</button
							>
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm"
								use:focusOnMount
								onclick={keepSlack}>Keep it</button
							>
						</div>
					</div>
				{/if}
				{#if slackReturn}
					<div
						class="hk-banner slack-return"
						class:hk-banner--err={slackReturn.tone === 'err'}
						class:plain={slackReturn.tone === 'plain'}
						role="status"
						data-testid="slack-return"
					>
						<p>{slackReturn.text}</p>
					</div>
				{/if}
			</div>
		</section>

		<section class="set-row" id="test">
			<div class="set-head">
				<h2 id="test-h" class="hk-h2-app">Test</h2>
				<p class="set-note">One notification to each channel that is on.</p>
			</div>
			<div class="set-body">
				{#if testAvailable}
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						aria-disabled={testing ? 'true' : undefined}
						onclick={() => !testing && sendTest()}
					>
						{testing ? 'Sending…' : 'Send test'}
					</button>
				{:else}
					<p class="field-note">Test not available yet</p>
				{/if}
				<!-- Mounted while the test is available, so the outcome is
				     announced when it arrives. -->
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
			</div>
		</section>
	{/if}
</LoadState>

<style>
	.mono {
		font-family: var(--hk-font-mono);
	}
	.field-row {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.field-row .hk-input {
		flex: 1 1 auto;
		min-width: 0;
	}
	.field-row button {
		flex: none;
	}
	/* Save stands as tall as the 36px field beside it; on touch both are
	   44px already (review r1 R1-A3). */
	@media (min-width: 640px) and (not (pointer: coarse)) {
		.field-row button {
			height: 2.25rem;
		}
	}
	.label-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.75rem;
		margin-bottom: 0.375rem;
		min-height: 1.5rem;
	}
	.label-row .hk-field-label {
		margin-bottom: 0;
	}
	.remove {
		margin-block: -0.5rem;
		margin-left: auto;
		margin-right: -0.625rem;
	}
	.field-note {
		margin: 0.375rem 0 0;
		font-size: 0.8125rem;
		color: var(--hk-text-3);
	}
	/* The hold is one choice, not a sentence: it stops at a readable
	   width instead of running the card's whole span. */
	.hold-select {
		max-width: 16rem;
	}
	/* The Slack channel is one choice too, a little wider for a long
	   channel name. */
	.channel-select {
		max-width: 20rem;
	}
	.slack-what {
		margin: 0 0 0.75rem;
		font-size: 0.875rem;
		color: var(--hk-text-2);
	}
	.workspace {
		color: var(--hk-text);
		font-weight: 500;
	}
	/* Add to Slack leaves the dashboard for Slack's page: the arrow says
	   so, at the rail icons' stroke. */
	.add-slack {
		display: inline-flex;
		align-items: center;
		gap: 0.375rem;
	}
	.add-slack .leave {
		width: 0.875rem;
		height: 0.875rem;
		flex: none;
	}
	.slack-confirm,
	.slack-return {
		margin: 0.75rem 0 0;
	}
	.slack-return.plain {
		background: var(--hk-surface-2);
		color: var(--hk-text-2);
	}
	.ask {
		margin: 0.75rem 0 0;
		justify-content: space-between;
	}
	.ask-actions {
		display: flex;
		align-items: center;
		gap: 0.5rem;
	}
	.report {
		margin: 0.75rem 0 0;
	}
	.devices {
		list-style: none;
		margin: 0.75rem 0 0;
		padding: 0;
	}
	.devices li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.75rem;
		min-height: 2.25rem;
		font-size: 0.875rem;
		color: var(--hk-text);
	}
	.devices .since {
		color: var(--hk-text-3);
	}
	.report p {
		overflow-wrap: anywhere;
	}
</style>
