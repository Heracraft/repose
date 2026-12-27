<!--
  An agent, its model and its effort as plain selects in one row: who leads a
  goal, and who does its work (DECISIONS I-2653). `inherit` adds a first
  choice that picks nothing. Effort-suffixed model families (such as
  Antigravity's `-low`/`-medium`/`-high`/`-xhigh` variants) collapse into one
  model option and resolve to the exact variant ID when effort changes
  (DECISIONS I-2692).
-->
<script lang="ts">
	import {
		findModelVariantGroup,
		formatEffortLabel,
		groupModelVariants,
		resolveAgentModelChoice,
		resolveVariantForEffort
	} from '$lib/workspace/modelVariants';
	import { accountHealthFor } from '$lib/workspace/workerPool';
	import type { AccountUsage, AgentOption, EffortLevel, GoalWorkers } from '$lib/workspace/types';

	let {
		id,
		label,
		agents,
		accounts = [],
		nowMs = Date.now(),
		inherit,
		value = $bindable()
	}: {
		id: string;
		label: string;
		agents: readonly AgentOption[];
		accounts?: readonly AccountUsage[];
		nowMs?: number;
		inherit?: string;
		value: GoalWorkers | null;
	} = $props();

	const selectedHealth = $derived(
		value?.agent ? accountHealthFor(accounts, value.agent, undefined, nowMs) : { limited: false }
	);

	const agent = $derived(value ? agents.find((a) => a.kind === value?.agent) : undefined);
	const groups = $derived(agent ? groupModelVariants(agent.models, agent.default_model) : []);
	const selectedHit = $derived(
		agent && value?.model ? findModelVariantGroup(agent, value.model) : undefined
	);
	const selectedGroup = $derived(selectedHit?.group);
	const efforts = $derived(selectedGroup?.effortLevels ?? []);
	const selectedEffort = $derived.by<EffortLevel | undefined>(() => {
		if (!selectedGroup || efforts.length === 0) return undefined;
		if (selectedGroup.variants) {
			return selectedHit?.effort ?? selectedGroup.defaultEffort ?? efforts[0];
		}
		if (value?.effort && efforts.includes(value.effort)) return value.effort;
		if (value?.effort === 'max' && !efforts.includes('max') && efforts.includes('xhigh')) {
			return 'xhigh';
		}
		return selectedGroup.defaultEffort ?? efforts[0];
	});

	function pickAgent(kind: string): void {
		const next = agents.find((a) => a.kind === kind);
		if (!next) {
			value = null;
			return;
		}
		const resolved = resolveAgentModelChoice(next, next.default_model);
		value = { agent: next.kind, model: resolved.model, effort: resolved.effort };
	}

	function pickModelGroup(groupKey: string): void {
		if (!value) return;
		const group = groups.find((g) => g.key === groupKey);
		if (!group) {
			value = { agent: value.agent, model: groupKey || undefined, effort: undefined };
			return;
		}
		const resolved = resolveVariantForEffort(group, selectedEffort ?? value.effort);
		value = { agent: value.agent, model: resolved.model.id, effort: resolved.effort };
	}

	function pickEffort(level: EffortLevel): void {
		if (!value) return;
		if (selectedGroup) {
			const resolved = resolveVariantForEffort(selectedGroup, level);
			value = { agent: value.agent, model: resolved.model.id, effort: resolved.effort ?? level };
			return;
		}
		value = { ...value, effort: level };
	}
</script>

<div class="ap" role="group" aria-label={label}>
	<div class="ap-field ap-agent">
		<label for={`${id}-agent`} class="hk-field-label">{label}</label>
		<select id={`${id}-agent`} class="hk-select" value={value?.agent ?? ''} onchange={(e) => pickAgent(e.currentTarget.value)}>
			{#if inherit}<option value="">{inherit}</option>{/if}
			{#each agents as a (a.kind)}
				{@const h = accountHealthFor(accounts, a.kind, undefined, nowMs)}
				<option value={a.kind}>{h.limited && h.badge ? `${a.label} (${h.badge})` : a.label}</option>
			{/each}
		</select>
	</div>
	{#if value && groups.length > 0}
		<div class="ap-field ap-model">
			<label for={`${id}-model`} class="hk-field-label">Model</label>
			<select id={`${id}-model`} class="hk-select" value={selectedGroup?.key ?? value.model ?? ''} onchange={(e) => pickModelGroup(e.currentTarget.value)}>
				{#if value.model && !selectedGroup}<option value={value.model}>{value.model}</option>{/if}
				{#each groups as g (g.key)}
					<option value={g.key}>{g.label}</option>
				{/each}
			</select>
		</div>
	{/if}
	{#if value && efforts.length > 0}
		<div class="ap-field ap-effort">
			<label for={`${id}-effort`} class="hk-field-label">Effort</label>
			<select id={`${id}-effort`} class="hk-select" value={selectedEffort ?? ''} onchange={(e) => pickEffort(e.currentTarget.value as EffortLevel)}>
				{#each efforts as level (level)}
					<option value={level}>{formatEffortLabel(level, { full: true })}</option>
				{/each}
			</select>
		</div>
	{/if}
</div>
{#if selectedHealth.limited}
	<p class="ap-warn" data-testid={`${id}-limit-warn`}>
		{agent?.label ?? value?.agent} reached its usage limit ({selectedHealth.detail || selectedHealth.badge}). Pick another lead to start immediately.
	</p>
{/if}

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
	.ap-model {
		flex: 1.35 1 0;
	}
	.ap-effort {
		flex: 0 0 7.75rem;
	}
	.ap-warn {
		margin: 0.3rem 0 0;
		font-size: 0.75rem;
		color: var(--ws-status-approval);
	}
	@media (max-width: 639.98px) {
		.ap {
			flex-wrap: wrap;
		}
		.ap-field,
		.ap-model {
			flex: 1 1 40%;
		}
		.ap-effort {
			flex: 1 1 40%;
		}
	}
</style>
