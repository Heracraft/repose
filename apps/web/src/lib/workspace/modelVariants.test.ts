import { describe, expect, it } from 'vitest';
import {
	findModelVariantGroup,
	groupModelVariants,
	resolveVariantForEffort
} from './modelVariants';
import type { AgentModelOption, AgentOption } from './types';

const AGY_MODELS: AgentModelOption[] = [
	{
		id: 'gemini-4-neon-high',
		label: 'Gemini 4 Neon (High)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'high'
	},
	{
		id: 'gemini-4-neon-xhigh',
		label: 'Gemini 4 Neon (XHigh)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'max'
	},
	{
		id: 'gemini-4-neon-medium',
		label: 'Gemini 4 Neon (Medium)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'medium'
	},
	{
		id: 'gemini-4-neon-low',
		label: 'Gemini 4 Neon (Low)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'low'
	},
	{
		id: 'gemini-4-carbon-medium',
		label: 'Gemini 4 Carbon (Medium)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'medium'
	},
	{
		id: 'gemini-4-carbon-high',
		label: 'Gemini 4 Carbon (High)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'high'
	},
	{
		id: 'gemini-4-carbon-low',
		label: 'Gemini 4 Carbon (Low)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'low'
	},
	{
		id: 'gemini-pro-orchestrator-neon',
		label: 'Orchestrator (Neon)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'max'],
		default_effort: 'medium'
	}
];

describe('groupModelVariants', () => {
	it('collapses effort-suffixed Antigravity siblings into single family rows', () => {
		const groups = groupModelVariants(AGY_MODELS, 'gemini-4-neon-high');
		expect(groups.map((g) => g.label)).toEqual([
			'Gemini 4 Neon',
			'Gemini 4 Carbon',
			'Orchestrator (Neon)'
		]);

		const neon = groups[0];
		expect(neon.isDefault).toBe(true);
		expect(neon.defaultModel.id).toBe('gemini-4-neon-high');
		expect(neon.defaultEffort).toBe('high');
		expect(neon.effortLevels).toEqual(['low', 'medium', 'high', 'max']);
		expect(neon.effortLabels.max).toBe('XHigh');

		const carbon = groups[1];
		expect(carbon.isDefault).toBe(false);
		expect(carbon.effortLevels).toEqual(['low', 'medium', 'high']);
		expect(carbon.variants?.max).toBeUndefined();

		const orch = groups[2];
		expect(orch.variants).toBeUndefined();
		expect(orch.defaultModel.id).toBe('gemini-pro-orchestrator-neon');
	});

	it('leaves non-suffixed harnesses like Claude Code untouched', () => {
		const claude: AgentModelOption[] = [
			{
				id: 'claude-opus-5-5',
				label: 'Opus 5.5',
				effort_levels: ['low', 'medium', 'high', 'max'],
				default_effort: 'high'
			},
			{
				id: 'claude-sonnet-5-5',
				label: 'Sonnet 5.5',
				effort_levels: ['low', 'medium', 'high', 'max'],
				default_effort: 'high'
			}
		];
		const groups = groupModelVariants(claude, 'claude-opus-5-5');
		expect(groups).toHaveLength(2);
		expect(groups[0].variants).toBeUndefined();
		expect(groups[0].effortLevels).toEqual(['low', 'medium', 'high', 'max']);
	});

	it('resolves exact variant model IDs when switching effort', () => {
		const agent: AgentOption = {
			kind: 'agy',
			label: 'Antigravity',
			installed: true,
			default_model: 'gemini-4-neon-high',
			models: AGY_MODELS
		};
		const hit = findModelVariantGroup(agent, 'gemini-4-neon-low');
		expect(hit?.group.label).toBe('Gemini 4 Neon');
		expect(hit?.effort).toBe('low');

		const xhigh = resolveVariantForEffort(hit!.group, 'max');
		expect(xhigh.model.id).toBe('gemini-4-neon-xhigh');
		expect(xhigh.effort).toBe('max');
	});
});
