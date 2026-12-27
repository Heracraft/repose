import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import type { AgentOption, GoalWorkers } from '$lib/workspace/types';
import AgentPick from './AgentPick.svelte';

const AGENTS: AgentOption[] = [
	{
		kind: 'claude',
		label: 'Claude Code',
		installed: true,
		default_model: 'claude-opus-5-6',
		models: [
			{
				id: 'claude-opus-5-6',
				label: 'Opus 5.6',
				effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'],
				default_effort: 'high'
			},
			{
				id: 'claude-haiku-4-5-20251001',
				label: 'Haiku 4.5'
			}
		]
	},
	{
		kind: 'codex',
		label: 'Codex',
		installed: true,
		default_model: 'gpt-6.2-sol',
		models: [
			{
				id: 'gpt-6.2-sol',
				label: 'GPT-6.2-Sol',
				effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'],
				default_effort: 'medium'
			}
		]
	},
	{
		kind: 'agy',
		label: 'Antigravity',
		installed: true,
		default_model: 'gemini-4-neon-high',
		models: [
			{
				id: 'gemini-pro-orchestrator-neon',
				label: 'Orchestrator (Neon)'
			},
			{
				id: 'gemini-4-neon-high',
				label: 'Gemini Neon (High)',
				effort_levels: ['low', 'medium', 'high', 'xhigh'],
				default_effort: 'high'
			},
			{
				id: 'gemini-4-neon-xhigh',
				label: 'Gemini Neon (XHigh)',
				effort_levels: ['low', 'medium', 'high', 'xhigh'],
				default_effort: 'xhigh'
			},
			{
				id: 'gemini-4-neon-medium',
				label: 'Gemini Neon (Medium)',
				effort_levels: ['low', 'medium', 'high', 'xhigh'],
				default_effort: 'medium'
			},
			{
				id: 'gemini-4-neon-low',
				label: 'Gemini Neon (Low)',
				effort_levels: ['low', 'medium', 'high', 'xhigh'],
				default_effort: 'low'
			},
			{
				id: 'gemini-4-carbon-high',
				label: 'Gemini Carbon (High)',
				effort_levels: ['low', 'medium', 'high'],
				default_effort: 'high'
			},
			{
				id: 'gemini-4-carbon-low',
				label: 'Gemini Carbon (Low)',
				effort_levels: ['low', 'medium', 'high'],
				default_effort: 'low'
			}
		]
	}
];

describe('AgentPick', () => {
	let target: HTMLDivElement;

	beforeEach(() => {
		target = document.createElement('div');
		document.body.appendChild(target);
	});

	afterEach(() => {
		target.remove();
	});

	function selectOption(sel: HTMLSelectElement, val: string): void {
		sel.value = val;
		sel.dispatchEvent(new Event('change', { bubbles: true }));
		flushSync();
	}

	it('collapses Antigravity effort variants into one model option and resolves exact variant IDs on effort change', () => {
		const state = $state<{ pick: GoalWorkers | null }>({
			pick: { agent: 'agy', model: 'gemini-4-neon-high', effort: 'high' }
		});
		const view = mount(AgentPick, {
			target,
			props: {
				id: 'lead',
				label: 'Lead',
				agents: AGENTS,
				get value() {
					return state.pick;
				},
				set value(v) {
					state.pick = v;
				}
			}
		});
		try {
			const modelSel = target.querySelector<HTMLSelectElement>('#lead-model')!;
			const effortSel = target.querySelector<HTMLSelectElement>('#lead-effort')!;

			// Effort-suffixed siblings collapse into one model per family.
			const modelLabels = Array.from(modelSel.options).map((o) => o.textContent);
			expect(modelLabels).toEqual(['Orchestrator (Neon)', 'Gemini Neon', 'Gemini Carbon']);
			expect(modelSel.value).toBe('gemini-4-neon');

			// Extra high is present in the Effort dropdown with human label.
			const effortLabels = Array.from(effortSel.options).map((o) => o.textContent);
			expect(effortLabels).toEqual(['Low', 'Medium', 'High', 'Extra high']);
			expect(effortSel.value).toBe('high');

			// Choosing Extra high updates BOTH model ID (-xhigh) and effort ('xhigh').
			selectOption(effortSel, 'xhigh');
			expect(state.pick).toEqual({
				agent: 'agy',
				model: 'gemini-4-neon-xhigh',
				effort: 'xhigh'
			});

			// Switching to Gemini Carbon (no xhigh variant) falls back cleanly to Carbon High.
			selectOption(modelSel, 'gemini-4-carbon');
			expect(state.pick).toEqual({
				agent: 'agy',
				model: 'gemini-4-carbon-high',
				effort: 'high'
			});

			// Switching to Orchestrator hides the Effort dropdown and clears effort.
			selectOption(modelSel, 'gemini-pro-orchestrator-neon');
			expect(state.pick).toEqual({
				agent: 'agy',
				model: 'gemini-pro-orchestrator-neon',
				effort: undefined
			});
			expect(target.querySelector('#lead-effort')).toBeNull();
		} finally {
			unmount(view);
		}
	});

	it('supports 5 effort levels including Extra high on Claude and Codex, and hides effort on non-thinking models', () => {
		const state = $state<{ pick: GoalWorkers | null }>({
			pick: { agent: 'claude', model: 'claude-opus-5-6', effort: 'high' }
		});
		const view = mount(AgentPick, {
			target,
			props: {
				id: 'workers',
				label: 'Workers',
				inherit: 'Same as the lead',
				agents: AGENTS,
				get value() {
					return state.pick;
				},
				set value(v) {
					state.pick = v;
				}
			}
		});
		try {
			const agentSel = target.querySelector<HTMLSelectElement>('#workers-agent')!;
			const modelSel = target.querySelector<HTMLSelectElement>('#workers-model')!;
			const effortSel = target.querySelector<HTMLSelectElement>('#workers-effort')!;

			expect(Array.from(effortSel.options).map((o) => o.textContent)).toEqual([
				'Low',
				'Medium',
				'High',
				'Extra high',
				'Max'
			]);

			selectOption(effortSel, 'xhigh');
			expect(state.pick).toEqual({
				agent: 'claude',
				model: 'claude-opus-5-6',
				effort: 'xhigh'
			});

			// Haiku 4.5 has no effort levels.
			selectOption(modelSel, 'claude-haiku-4-5-20251001');
			expect(state.pick).toEqual({
				agent: 'claude',
				model: 'claude-haiku-4-5-20251001',
				effort: undefined
			});
			expect(target.querySelector('#workers-effort')).toBeNull();

			// Switching to Codex shows all 5 effort levels.
			selectOption(agentSel, 'codex');
			const codexEffort = target.querySelector<HTMLSelectElement>('#workers-effort')!;
			expect(Array.from(codexEffort.options).map((o) => o.textContent)).toEqual([
				'Low',
				'Medium',
				'High',
				'Extra high',
				'Max'
			]);
		} finally {
			unmount(view);
		}
	});
});
