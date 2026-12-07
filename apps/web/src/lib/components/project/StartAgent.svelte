<!--
  Start agent (DECISIONS I-1702): an agent on the running machine, in a
  window of its own in its tmux session and its checkout, as `repose run`
  starts one from a laptop. The button sits in the Agents head and opens
  a dialog: the project's default agent is chosen; Remote Control, Claude
  Code's own, turns on the machine's switch first so the session shows in
  the Claude app. A window of that agent already open is left alone, and
  the dialog says so.
-->
<script lang="ts">
	import { getOp, startAgent } from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { pollUntilDone } from '$lib/poll';
	import { agentsFor, agentName } from '$lib/agents';
	import Dialog from '$lib/components/Dialog.svelte';
	import { focusAfterRender } from '$lib/focus';

	let {
		projectId,
		defaultAgent,
		runtime,
		onstarted
	}: {
		projectId: string;
		defaultAgent: string;
		/** The machine's guest_runtime: agy is offered on erofs only. */
		runtime?: string;
		onstarted: () => void;
	} = $props();

	const agents = $derived(agentsFor(runtime));
	// svelte-ignore state_referenced_locally
	let agent = $state(
		agentsFor(runtime).some((a) => a.id === defaultAgent) ? defaultAgent : 'claude'
	);
	let remoteControl = $state(false);
	let open = $state(false);
	let busy = $state(false);
	let line = $state('');
	let failed = $state(false);

	function show() {
		line = '';
		failed = false;
		open = true;
	}
	function close() {
		open = false;
		void focusAfterRender('start-agent-open');
	}

	async function onsubmit(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		line = '';
		failed = false;
		try {
			const { op_id } = await startAgent(projectId, {
				agent,
				...(agent === 'claude' && remoteControl ? { remote_control: true } : undefined)
			});
			await new Promise<void>((settle) =>
				pollUntilDone(async () => {
					const op = await getOp(projectId, op_id);
					if (op.state === 'done') {
						if (op.result?.existed) line = `${agentName(agent)} is already running here.`;
						settle();
						return true;
					}
					if (op.state === 'error') {
						line = op.error ?? `${agentName(agent)} did not start.`;
						failed = true;
						settle();
						return true;
					}
					return false;
				})
			);
			onstarted();
			// Started: the dialog goes. Already running, or failed: it stays and says so.
			if (!line) close();
		} catch (err) {
			failed = true;
			line = errorText(err, `${agentName(agent)} did not start.`);
			if (!(err instanceof ApiError)) line = `${agentName(agent)} did not start. Try again.`;
		} finally {
			busy = false;
		}
	}
</script>

<button
	type="button"
	id="start-agent-open"
	class="hk-btn-secondary hk-btn-sm"
	aria-haspopup="dialog"
	onclick={show}>Start agent</button
>

<Dialog
	bind:open
	title="Start an agent"
	size="sm"
	{onsubmit}
	submitLabel="Start agent"
	busyLabel="Starting…"
	{busy}
	testid="start-agent"
	onclose={close}
>
	<div class="hk-fields">
		<div class="sa-field">
			<label class="hk-field-label" for="sa-agent">Agent</label>
			<select id="sa-agent" class="hk-select" bind:value={agent} disabled={busy} data-autofocus>
				{#each agents as a (a.id)}
					<option value={a.id}>{a.name}</option>
				{/each}
			</select>
			{#if line}
				<p
					class={failed ? 'hk-field-error' : 'hk-field-help'}
					data-testid="start-agent-line"
					role="status"
				>
					{line}
				</p>
			{/if}
		</div>
		{#if agent === 'claude'}
			<label class="hk-check">
				<input type="checkbox" bind:checked={remoteControl} disabled={busy} />
				Remote Control for the Claude app
			</label>
		{/if}
	</div>
</Dialog>

<style>
	.sa-field {
		display: flex;
		flex-direction: column;
		gap: 0.375rem;
	}
	.sa-field :global(.hk-field-help),
	.sa-field :global(.hk-field-error) {
		margin: 0;
	}
</style>
