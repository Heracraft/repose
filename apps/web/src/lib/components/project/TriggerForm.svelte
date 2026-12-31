<!--
  Make a trigger, or change one (DECISIONS I-1266, amending I-1258;
  I-1360). Everything `repose triggers add` takes, with its defaults and
  its refusals: the door, the prompt, the agent, the working directory,
  the timeout, the concurrency, the gate, the dedupe key, what a stopped
  machine does, the missed-run switch and the failure notice. And what
  `repose webhooks add` takes, because the two are one door with two
  receivers (I-1360): "Starts on" picks the door, and on a webhook
  "Then" picks who answers it, an agent with a prompt or
  the app listening on a port in the machine. A trigger's route is named
  after the trigger, so there is no Route field; `--route NAME` on the
  CLI is the one place a route is named by hand.

  The prompt is the field a browser could not fill before. It is a file
  in the machine and the api holds a path, so the text goes to the api
  only to be written into the machine, and the machine is the only place
  it is kept, which is why this form can write a prompt and cannot show
  the one that is there. The other half of the field is a path to a file
  the machine already has, which is `--prompt-file`.

  Each choice is a radio list with one line of meaning, as the GitHub
  access choice on Settings is (I-1906). Duplicates, what a run is
  (I-2771) and what a stopped machine does are on the form, because a
  user testing a webhook meets them first; the rest have right defaults
  and open under "More options", because a form of eighteen fields is a
  form nobody reads.
-->
<script lang="ts">
	import { agentName } from '$lib/agents';
	import { untrack } from 'svelte';
	import { putTrigger, putWebhook } from '$lib/api/client';
	import { toastApiError } from '$lib/api/toast';
	import { ApiError } from '$lib/api/errors';
	import { focusAfterRender } from '$lib/focus';
	import { checkSlugName, savedAsPreview } from '$lib/names';
	import {
		buildSpec,
		parseSpec,
		EMPTY_FIELDS,
		SHAPE_LABELS,
		WEEKDAYS,
		type SpecFields,
		type SpecShape
	} from '$lib/triggerspec';
	import type { Project, Trigger, WebhookRoute } from '$lib/api/types';

	/** What the form saved: a trigger, or a route that forwards to the app. */
	export type Saved =
		| { kind: 'trigger'; trigger: Trigger }
		| { kind: 'forward'; route: WebhookRoute };

	let {
		project,
		trigger,
		route: forward,
		onsaved,
		oncancel
	}: {
		project: Project;
		/** The trigger being changed; absent makes a new one. */
		trigger?: Trigger;
		/** The forwarding route being changed; absent makes a new one. */
		route?: WebhookRoute;
		onsaved: (saved: Saved, created: boolean) => void;
		oncancel: () => void;
	} = $props();

	const TARGET_RE = /^:?([0-9]{1,5})(\/[^\s?#]*)?$/;
	// agy is on the Ubuntu base only (I-1762).
	const AGENTS = $derived(
		['claude', 'codex', 'opencode', 'gemini', 'agy', 'pi'].filter(
			(a) => a !== 'agy' || project.guest_runtime === 'erofs'
		)
	);
	// The form opens on what the trigger is now and is its own state
	// after that: the list behind it polls every ten seconds, and a
	// field that re-read the row would throw away what is being typed.
	// The parent gives this component a fresh instance per open.
	const was = untrack(() => trigger);
	const wasRoute = untrack(() => forward);
	const editing = was !== undefined || wasRoute !== undefined;

	let name = $state(was?.name ?? wasRoute?.name ?? '');
	let kind = $state<'route' | 'schedule'>(was?.kind ?? 'route');
	/** Who answers a webhook: an agent with a prompt, or the app on a port. */
	let then = $state<'agent' | 'forward'>(wasRoute ? 'forward' : 'agent');
	let target = $state(
		wasRoute ? `${wasRoute.port}${wasRoute.path === '/' ? '' : wasRoute.path}` : ''
	);
	let forwardStart = $state(wasRoute?.allow_start ?? false);
	let spec = $state<SpecFields>(
		(was?.spec ? parseSpec(was.spec) : undefined) ?? { ...EMPTY_FIELDS }
	);
	// The zone the schedule's times are read in: the trigger's own, else
	// this browser's, which is what the CLI sends from the laptop
	// (I-1252's order).
	let zone = $state(was?.zone || Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC');
	let promptKind = $state<'text' | 'file'>(editing ? 'file' : 'text');
	let promptText = $state('');
	let promptPath = $state(was?.prompt_path ?? '');
	let agent = $state(was?.agent ?? '');
	let workdir = $state(was?.workdir ?? 'checkout');
	let timeoutMin = $state(Math.round((was?.timeout_s ?? 3600) / 60));
	let concurrency = $state(was?.concurrency ?? 1);
	let gate = $state(was?.gate ?? '');
	let catchUp = $state(was?.catch_up ?? false);
	// A new trigger runs in the background (I-2771). One from an api that
	// sends no field was interactive.
	let wantsHeadless = $state(was ? (was.headless ?? false) : true);
	// agy has no one-shot form (I-1941), whether the trigger names it or
	// the project does. The pick is kept, for when the agent changes back.
	const threadOnly = $derived((agent || project.agent_default) === 'agy');
	const headless = $derived(wantsHeadless && !threadOnly);

	/** What a fire does on a stopped machine: one choice, not two boxes. */
	let stopped = $state<'skip' | 'start' | 'start-stop'>(
		was?.allow_start ? (was.stop_after ? 'start-stop' : 'start') : 'skip'
	);
	/** Duplicates: every delivery runs, or a repeat of a key is skipped. */
	const dedupeWas = (was?.dedupe ?? '').split(':');
	let dedupeKind = $state<'off' | 'header' | 'json'>(
		dedupeWas[0] === 'header' || dedupeWas[0] === 'json' ? dedupeWas[0] : 'off'
	);
	let dedupeField = $state(dedupeWas.slice(1).join(':'));
	let notifyFailed = $state(was?.notify !== 'never');

	let more = $state(false);
	let saving = $state(false);
	let error = $state<string | undefined>(undefined);
	let nameField = $state<HTMLInputElement | undefined>(undefined);
	const forwarding = $derived(kind === 'route' && then === 'forward');
	const nameCheck = $derived(checkSlugName(name));
	const nameSavedAs = $derived(savedAsPreview(name, nameCheck));

	/** The machine has to be running for a prompt to be written into it. */
	const canWritePrompt = $derived(project.state === 'running');

	const specText = $derived(buildSpec(spec));
	const specLine = $derived('spec' in specText ? `${specText.spec} ${zone}` : '');

	function body(): Record<string, unknown> | { error: string } {
		const checked = checkSlugName(name);
		if (checked.error) {
			nameField?.focus();
			return { error: checked.error };
		}
		const n = checked.value;
		const out: Record<string, unknown> = { name: n };
		if (kind === 'route') {
			// The route is the trigger's own name (I-1360): the URL is the
			// trigger's, and a second name for it was the thing nobody
			// could explain. Edit keeps the route the trigger has.
			out.kind = 'route';
			out.route = was?.route?.name ?? n;
		} else {
			if ('error' in specText) return { error: specText.error };
			out.kind = 'schedule';
			out.spec = specText.spec;
			out.zone = zone.trim();
		}
		if (promptKind === 'text') {
			const text = promptText.trim();
			if (!editing && text === '')
				return { error: 'Write the prompt, or name a file in the machine.' };
			if (text !== '') {
				if (!canWritePrompt) {
					return {
						error: `${project.slug} is ${project.state}, and a prompt is written into the machine. Start it, or name a file that is already there.`
					};
				}
				out.prompt = text;
			}
		} else {
			const p = promptPath.trim();
			if (p === '') return { error: 'Name the prompt file, relative to the working directory.' };
			out.prompt_path = p;
		}
		out.workdir = workdir.trim() || 'checkout';
		out.agent = agent;
		out.timeout_s = Math.round(timeoutMin) * 60;
		out.concurrency = concurrency;
		out.gate = gate.trim();
		if (kind === 'route' && dedupeKind !== 'off' && dedupeField.trim() === '') {
			return {
				error:
					dedupeKind === 'header'
						? 'Name the header that identifies an event, such as X-GitHub-Delivery.'
						: 'Name the body field that identifies an event, such as id.'
			};
		}
		out.dedupe =
			kind === 'route' && dedupeKind !== 'off' ? `${dedupeKind}:${dedupeField.trim()}` : '';
		out.notify = notifyFailed ? 'failed' : 'never';
		out.allow_start = stopped !== 'skip';
		out.stop_after = stopped === 'start-stop';
		out.catch_up = catchUp;
		out.headless = headless;
		return out;
	}

	async function onsubmit(event: SubmitEvent) {
		event.preventDefault();
		if (forwarding) return submitForward();
		const b = body();
		if ('error' in b && typeof b.error === 'string') {
			error = b.error;
			return;
		}
		saving = true;
		try {
			const t = await putTrigger(project.id, b);
			onsaved({ kind: 'trigger', trigger: t }, !editing);
		} catch (err) {
			// The api's own words for a refusal it owns: a temporary
			// machine, a herdr machine, a 21st trigger, a bad spec.
			if (err instanceof ApiError && (err.code === 'invalid' || err.code === 'conflict')) {
				error = err.message;
			} else {
				toastApiError(err, editing ? `Could not change ${name}.` : 'Could not add the trigger.');
				error = 'Could not save it. Try again.';
			}
		} finally {
			saving = false;
		}
	}

	/** `repose webhooks add NAME PORT[/PATH] [--start]`, with its refusals. */
	async function submitForward() {
		const checked = checkSlugName(name);
		if (checked.error) {
			error = checked.error;
			nameField?.focus();
			return;
		}
		const n = checked.value;
		const t = target.trim();
		const m = TARGET_RE.exec(t);
		const port = m ? Number(m[1]) : 0;
		if (!m || port < 1 || port > 65535) {
			error = 'A target is a port, or a port and a path: 3000/api/webhooks/stripe.';
			return;
		}
		saving = true;
		try {
			const r = await putWebhook(project.id, n, t, forwardStart);
			onsaved({ kind: 'forward', route: r }, !editing);
		} catch (err) {
			if (err instanceof ApiError && (err.code === 'invalid' || err.code === 'conflict')) {
				error = err.message;
			} else {
				toastApiError(err, editing ? `Could not change ${n}.` : 'Could not add the trigger.');
				error = 'Could not save it. Try again.';
			}
		} finally {
			saving = false;
		}
	}

	function pickDay(day: string, on: boolean) {
		spec = { ...spec, days: on ? [...spec.days, day] : spec.days.filter((d) => d !== day) };
	}
</script>

<form class="tform" {onsubmit} data-testid="trigger-form">
	{#if !editing}
		<div class="tfield">
			<label for="trigger-name" class="hk-field-label">Name</label>
			<!-- svelte-ignore a11y_autofocus -->
			<input
				id="trigger-name"
				class="hk-input tnarrow"
				autofocus
				autocomplete="off"
				spellcheck="false"
				aria-describedby={nameSavedAs || kind === 'route' ? 'trigger-name-note' : undefined}
				bind:this={nameField}
				bind:value={name}
				oninput={() => (error = undefined)}
			/>
			{#if nameSavedAs}
				<p class="thelp" id="trigger-name-note">
					Saved as <span class="hk-mono">{nameSavedAs}</span>{#if kind === 'route'}
						· Part of its URL.{/if}
				</p>
			{:else if kind === 'route'}
				<p class="thelp" id="trigger-name-note">Part of its URL.</p>
			{/if}
		</div>

		<fieldset class="tgroup">
			<legend class="hk-field-label">Starts on</legend>
			<label class="hk-check tchoice">
				<input type="radio" name="trigger-kind" value="route" bind:group={kind} />
				<span
					><span class="tchoice-name">A webhook</span><span class="thelp"
						>A provider sends an event to its URL.</span
					></span
				>
			</label>
			<label class="hk-check tchoice">
				<input type="radio" name="trigger-kind" value="schedule" bind:group={kind} />
				<span
					><span class="tchoice-name">A schedule</span><span class="thelp"
						>At the times you set.</span
					></span
				>
			</label>
		</fieldset>

		{#if kind === 'route'}
			<fieldset class="tgroup">
				<legend class="hk-field-label">Then</legend>
				<label class="hk-check tchoice">
					<input type="radio" name="trigger-then" value="agent" bind:group={then} />
					<span
						><span class="tchoice-name">Start an agent</span><span class="thelp"
							>With your prompt and the event.</span
						></span
					>
				</label>
				<label class="hk-check tchoice">
					<input type="radio" name="trigger-then" value="forward" bind:group={then} />
					<span
						><span class="tchoice-name">Forward to your app</span><span class="thelp"
							>On a port in the machine.</span
						></span
					>
				</label>
			</fieldset>
		{/if}
	{/if}

	{#if kind === 'schedule'}
		<div class="hk-fields tfields tfields--when">
			<div class="tfield">
				<label for="trigger-shape" class="hk-field-label">When</label>
				<select
					id="trigger-shape"
					class="hk-select"
					value={spec.shape}
					onchange={(e) => (spec = { ...spec, shape: e.currentTarget.value as SpecShape })}
				>
					{#each Object.entries(SHAPE_LABELS) as [value, label] (value)}
						<option {value}>{label}</option>
					{/each}
				</select>
			</div>
			{#if spec.shape === 'every'}
				<div class="tfield">
					<label for="trigger-every" class="hk-field-label">Minutes apart</label>
					<input
						id="trigger-every"
						class="hk-input"
						type="number"
						min="15"
						max="1440"
						step="1"
						value={spec.minutes}
						oninput={(e) => (spec = { ...spec, minutes: e.currentTarget.valueAsNumber })}
					/>
				</div>
			{:else}
				{#if spec.shape === 'monthly'}
					<div class="tfield">
						<label for="trigger-day" class="hk-field-label">Day of the month</label>
						<input
							id="trigger-day"
							class="hk-input"
							type="number"
							min="1"
							max="28"
							step="1"
							value={spec.day}
							oninput={(e) => (spec = { ...spec, day: e.currentTarget.valueAsNumber })}
						/>
					</div>
				{/if}
				<div class="tfield">
					<label for="trigger-at" class="hk-field-label">At</label>
					<input
						id="trigger-at"
						class="hk-input"
						type="time"
						value={spec.at}
						oninput={(e) => (spec = { ...spec, at: e.currentTarget.value })}
					/>
				</div>
			{/if}
			<div class="tfield tfield--zone">
				<label for="trigger-zone" class="hk-field-label">Time zone</label>
				<input
					id="trigger-zone"
					class="hk-input"
					autocomplete="off"
					spellcheck="false"
					bind:value={zone}
				/>
			</div>
		</div>
		{#if spec.shape === 'days'}
			<fieldset class="tdays">
				<legend class="hk-field-label">Days</legend>
				{#each WEEKDAYS as d (d)}
					<label class="hk-check">
						<input
							type="checkbox"
							checked={spec.days.includes(d)}
							onchange={(e) => pickDay(d, e.currentTarget.checked)}
						/>
						<span>{d}</span>
					</label>
				{/each}
			</fieldset>
		{/if}
		{#if specLine}<p class="thelp" data-testid="trigger-spec">Runs {specLine}.</p>{/if}
	{/if}

	{#if forwarding}
		<div class="tfield">
			<label for="trigger-target" class="hk-field-label">Port and path in the machine</label>
			<input
				id="trigger-target"
				class="hk-input tnarrow"
				autocomplete="off"
				spellcheck="false"
				aria-describedby="trigger-target-note"
				bind:value={target}
			/>
			<p class="thelp" id="trigger-target-note">
				Such as <code class="hk-mono">3000/api/webhooks/stripe</code>.
			</p>
		</div>
		<label class="hk-check">
			<input type="checkbox" bind:checked={forwardStart} />
			<span>Start the machine for a delivery while it is stopped</span>
		</label>
	{:else}
		<div class="tfield">
			<div class="tlabel-row">
				<label
					for={promptKind === 'text' ? 'trigger-prompt' : 'trigger-prompt-path'}
					class="hk-field-label">{promptKind === 'text' ? 'Prompt' : 'Prompt file'}</label
				>
				<button
					type="button"
					class="hk-btn-ghost hk-btn-sm tswap"
					onclick={() => (promptKind = promptKind === 'text' ? 'file' : 'text')}
					>{promptKind === 'text' ? 'Use a file in the machine' : 'Write it here'}</button
				>
			</div>
			{#if promptKind === 'text'}
				<textarea
					id="trigger-prompt"
					class="hk-textarea tprompt"
					rows="6"
					aria-describedby="trigger-prompt-note"
					bind:value={promptText}
				></textarea>
				<p class="thelp" id="trigger-prompt-note">
					{#if !canWritePrompt}
						Start {project.slug} to save a prompt, or use a file in the machine.
					{:else if editing}
						Leave it empty to keep the prompt it has.
					{:else if kind === 'route'}
						repose adds a line after it that points to the payload.
					{/if}
				</p>
			{:else}
				<input
					id="trigger-prompt-path"
					class="hk-input tnarrow"
					autocomplete="off"
					spellcheck="false"
					aria-describedby="trigger-prompt-path-note"
					bind:value={promptPath}
				/>
				<p class="thelp" id="trigger-prompt-path-note">
					A path in the machine, from the working directory.
				</p>
			{/if}
		</div>

		{#if kind === 'route'}
			<fieldset class="tgroup">
				<legend class="hk-field-label">Duplicates</legend>
				<label class="hk-check tchoice">
					<input type="radio" name="trigger-dedupe" value="off" bind:group={dedupeKind} />
					<span><span class="tchoice-name">Run every delivery</span></span>
				</label>
				<label class="hk-check tchoice">
					<input type="radio" name="trigger-dedupe" value="header" bind:group={dedupeKind} />
					<span
						><span class="tchoice-name">Skip a repeat of the same header</span><span class="thelp"
							>Within 24 hours. Providers retry, and you pay for every repeat.</span
						></span
					>
				</label>
				<label class="hk-check tchoice">
					<input type="radio" name="trigger-dedupe" value="json" bind:group={dedupeKind} />
					<span><span class="tchoice-name">Skip a repeat of the same body field</span></span>
				</label>
				{#if dedupeKind !== 'off'}
					<div class="tfield tindent">
						<label for="trigger-dedupe-field" class="hk-sr"
							>{dedupeKind === 'header' ? 'Header' : 'Body field'}</label
						>
						<input
							id="trigger-dedupe-field"
							class="hk-input tnarrow"
							autocomplete="off"
							spellcheck="false"
							placeholder={dedupeKind === 'header' ? 'X-GitHub-Delivery' : 'id'}
							bind:value={dedupeField}
						/>
					</div>
				{/if}
			</fieldset>
		{/if}

		<fieldset class="tgroup" data-testid="trigger-mode">
			<legend class="hk-field-label">Runs as</legend>
			<label class="hk-check tchoice" class:tchoice--off={threadOnly}>
				<input
					type="radio"
					name="trigger-mode"
					value="background"
					checked={headless}
					disabled={threadOnly}
					onchange={() => (wantsHeadless = true)}
				/>
				<span
					><span class="tchoice-name">Background</span><span class="thelp"
						>{threadOnly
							? 'Antigravity CLI runs in a thread.'
							: 'The agent runs once and exits.'}</span
					></span
				>
			</label>
			<label class="hk-check tchoice">
				<input
					type="radio"
					name="trigger-mode"
					value="thread"
					checked={!headless}
					onchange={() => (wantsHeadless = false)}
				/>
				<span
					><span class="tchoice-name">Workspace thread</span><span class="thelp"
						>You get a thread you can follow and reply to.</span
					></span
				>
			</label>
		</fieldset>

		<fieldset class="tgroup">
			<legend class="hk-field-label">If the machine is stopped</legend>
			<label class="hk-check tchoice">
				<input type="radio" name="trigger-stopped" value="skip" bind:group={stopped} />
				<span><span class="tchoice-name">Skip the run</span></span>
			</label>
			<label class="hk-check tchoice">
				<input type="radio" name="trigger-stopped" value="start" bind:group={stopped} />
				<span><span class="tchoice-name">Start the machine</span></span>
			</label>
			<label class="hk-check tchoice">
				<input type="radio" name="trigger-stopped" value="start-stop" bind:group={stopped} />
				<span><span class="tchoice-name">Start it, and stop it again after the run</span></span>
			</label>
		</fieldset>

		<button
			type="button"
			class="hk-btn-ghost hk-btn-sm tmore"
			aria-expanded={more}
			onclick={() => (more = !more)}>{more ? 'Fewer options' : 'More options'}</button
		>
		{#if more}
			<div class="hk-fields tfields" data-testid="trigger-more">
				<div class="tfield">
					<label for="trigger-agent" class="hk-field-label">Agent</label>
					<select id="trigger-agent" class="hk-select" bind:value={agent}>
						<option value="">{agentName(project.agent_default)} (the project's)</option>
						{#each AGENTS as a (a)}<option value={a}>{agentName(a)}</option>{/each}
					</select>
				</div>
				<div class="tfield">
					<label for="trigger-workdir" class="hk-field-label">Working directory</label>
					<input
						id="trigger-workdir"
						class="hk-input"
						autocomplete="off"
						spellcheck="false"
						bind:value={workdir}
					/>
				</div>
				<div class="tfield">
					<label for="trigger-timeout" class="hk-field-label">Working time, minutes</label>
					<input
						id="trigger-timeout"
						class="hk-input"
						type="number"
						min="0"
						max="1440"
						step="1"
						aria-describedby="trigger-timeout-note"
						bind:value={timeoutMin}
					/>
					<p class="thelp" id="trigger-timeout-note">
						Waiting for your answer does not count. A run stops 24 hours after it starts.
					</p>
				</div>
				<div class="tfield">
					<label for="trigger-concurrency" class="hk-field-label">Runs at once</label>
					<input
						id="trigger-concurrency"
						class="hk-input"
						type="number"
						min="1"
						max="3"
						step="1"
						bind:value={concurrency}
					/>
				</div>
			</div>
			{#if kind === 'route'}
				<div class="tfield">
					<label for="trigger-gate" class="hk-field-label">Gate</label>
					<input
						id="trigger-gate"
						class="hk-input tnarrow"
						autocomplete="off"
						spellcheck="false"
						aria-describedby="trigger-gate-note"
						bind:value={gate}
					/>
					<p class="thelp" id="trigger-gate-note">
						A command that reads the event on stdin. If it exits non-zero, you get a skipped run.
						Use it to check a provider's signature.
					</p>
				</div>
			{/if}
			<div class="tswitches">
				{#if kind === 'schedule'}
					<label class="hk-check">
						<input type="checkbox" bind:checked={catchUp} />
						<span>Run one missed run when the machine comes back</span>
					</label>
				{/if}
				<label class="hk-check">
					<input type="checkbox" bind:checked={notifyFailed} />
					<span>Tell me when a run fails</span>
				</label>
			</div>
		{/if}
	{/if}

	{#if error}<p class="hk-field-error" data-testid="trigger-form-error">{error}</p>{/if}
	<div class="tactions">
		<button type="submit" class="hk-btn" disabled={saving}
			>{saving ? 'Saving…' : editing ? 'Save' : 'Add trigger'}</button
		>
		<button
			type="button"
			class="hk-btn-ghost"
			onclick={() => {
				oncancel();
				void focusAfterRender('trigger-add-open');
			}}>Cancel</button
		>
	</div>
</form>

<style>
	/* On the page, in the form column (hk-col-form, 640): fields 20px
	   apart, a label 6px over its control, help 6px under it (system.md). */
	.tform {
		display: flex;
		flex-direction: column;
		gap: var(--hk-field-gap);
	}
	.tfields {
		display: grid;
		gap: var(--hk-field-gap) var(--hk-s4);
		grid-template-columns: 1fr;
	}
	@media (min-width: 640px) {
		.tfields {
			grid-template-columns: repeat(2, minmax(0, 1fr));
		}
		/* The schedule's row: the zone always in the last track, so a
		   shape that adds a field fills the middle. */
		.tfields--when {
			grid-template-columns: repeat(4, minmax(0, 1fr));
		}
		.tfield--zone {
			grid-column: 4;
		}
	}
	.tfield {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
		min-width: 0;
	}
	.tgroup {
		display: grid;
		gap: var(--hk-s2);
		margin: 0;
		padding: 0;
		border: 0;
		min-width: 0;
	}
	.tgroup legend {
		padding: 0;
		margin-bottom: var(--hk-s2);
	}
	/* A choice and its one line, the box on the name's line, as the
	   GitHub access choice on Settings reads. */
	.tchoice {
		align-items: flex-start;
	}
	.tchoice > input {
		margin-top: calc((1.6 * 0.875rem - 1rem) / 2);
	}
	.tchoice > span {
		display: grid;
	}
	/* A thumb: each choice pads to 44px, so a choice with a second line
	   and one without keep one rhythm. */
	@media (pointer: coarse), (max-width: 639.98px) {
		.tgroup {
			gap: 0;
		}
		.tgroup legend {
			margin-bottom: 0;
		}
		.tform .tchoice {
			min-height: 0;
			padding-block: 0.6875rem;
		}
	}
	.tchoice--off {
		cursor: default;
	}
	.tchoice--off .tchoice-name {
		color: var(--hk-text-3);
	}
	.tchoice-name {
		color: var(--hk-text);
		line-height: 1.6;
	}
	.tindent {
		padding-left: 1.5rem;
	}
	.tlabel-row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s4);
	}
	.tswap {
		margin-right: -0.625rem;
	}
	.tnarrow {
		max-width: 24rem;
	}
	.tprompt {
		min-height: 8rem;
		font-family: var(--hk-font-mono);
	}
	.thelp {
		max-width: var(--hk-w-prose);
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.25rem;
		color: var(--hk-text-3);
	}
	.thelp:empty {
		display: none;
	}
	.tdays {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s1) var(--hk-s4);
		margin: 0;
		padding: 0;
		border: 0;
	}
	.tdays legend {
		float: left;
		width: 100%;
		padding: 0;
	}
	.tswitches {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s2);
	}
	/* The form's end: the primary and Cancel at a field's height, on a
	   hairline, as a dialog's footer is. */
	.tactions {
		display: flex;
		align-items: center;
		gap: var(--hk-s2);
		padding-top: var(--hk-s4);
		border-top: 1px solid var(--hk-hairline);
	}
	.tmore {
		align-self: flex-start;
		margin-left: -0.625rem;
	}
</style>
