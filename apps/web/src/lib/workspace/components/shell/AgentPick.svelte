<!--
  An agent, its model and its effort as plain selects in one row: who leads a
  goal, and who does its work (DECISIONS I-2653). `inherit` adds a first
  choice that picks nothing.
-->
<script lang="ts">
	import type { AgentKind, AgentOption, EffortLevel, GoalWorkers } from '$lib/workspace/types';

	let {
		id,
		label,
		agents,
		inherit,
		value = $bindable()
	}: {
		id: string;
		label: string;
		agents: readonly AgentOption[];
		inherit?: string;
		value: GoalWorkers | null;
	} = $props();

	const EFFORT: Record<EffortLevel, string> = { low: 'Low', medium: 'Medium', high: 'High', max: 'Max' };

	const agent = $derived(value ? agents.find((a) => a.kind === value?.agent) : undefined);
	const models = $derived(agent?.models ?? []);
	const option = $derived(models.find((m) => m.id === value?.model));
	const efforts = $derived(option?.effort_levels ?? []);

	function pickAgent(kind: string): void {
		const next = agents.find((a) => a.kind === kind);
		value = next ? pick(next.kind, next.default_model || next.models[0]?.id) : null;
	}
	function pick(kind: AgentKind, model: string | undefined): GoalWorkers {
		const m = agents.find((a) => a.kind === kind)?.models.find((x) => x.id === model);
		return { agent: kind, model, effort: m?.effort_levels?.length ? (m.default_effort ?? m.effort_levels[0]) : undefined };
	}
</script>

<div class="ap" role="group" aria-label={label}>
	<div class="ap-field">
		<label for={`${id}-agent`} class="hk-field-label">{label}</label>
		<select id={`${id}-agent`} class="hk-select" value={value?.agent ?? ''} onchange={(e) => pickAgent(e.currentTarget.value)}>
			{#if inherit}<option value="">{inherit}</option>{/if}
			{#each agents as a (a.kind)}
				<option value={a.kind}>{a.label}</option>
			{/each}
		</select>
	</div>
	{#if value && models.length > 0}
		<div class="ap-field">
			<label for={`${id}-model`} class="hk-field-label">Model</label>
			<select id={`${id}-model`} class="hk-select" value={value.model ?? ''} onchange={(e) => value && (value = pick(value.agent, e.currentTarget.value))}>
				{#if value.model && !option}<option value={value.model}>{value.model}</option>{/if}
				{#each models as m (m.id)}
					<option value={m.id}>{m.label}</option>
				{/each}
			</select>
		</div>
	{/if}
	{#if value && efforts.length > 0}
		<div class="ap-field ap-effort">
			<label for={`${id}-effort`} class="hk-field-label">Effort</label>
			<select id={`${id}-effort`} class="hk-select" value={value.effort ?? ''} onchange={(e) => value && (value = { ...value, effort: e.currentTarget.value as EffortLevel })}>
				{#each efforts as level (level)}
					<option value={level}>{EFFORT[level] ?? level}</option>
				{/each}
			</select>
		</div>
	{/if}
</div>

<style>
	.ap {
		display: flex;
		gap: 0.75rem;
	}
	.ap-field {
		display: flex;
		flex: 1 1 0;
		flex-direction: column;
		min-width: 0;
	}
	.ap-effort {
		flex: 0 0 7rem;
	}
	@media (max-width: 639.98px) {
		.ap {
			flex-wrap: wrap;
		}
		.ap-field {
			flex: 1 1 40%;
		}
	}
</style>
