import { describe, expect, it } from 'vitest';
import {
	findModelVariantGroup,
	groupModelVariants,
	resolveAgentModelChoice,
	resolveVariantForEffort
} from './modelVariants';
import type { AgentModelOption, AgentOption } from './types';

const AGY_MODELS: AgentModelOption[] = [
	{
		id: 'gemini-4-neon-high',
		label: 'Gemini 4 Neon (High)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'xhigh'],
		default_effort: 'high'
	},
	{
		id: 'gemini-4-neon-xhigh',
		label: 'Gemini 4 Neon (XHigh)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'xhigh'],
		default_effort: 'xhigh'
	},
	{
		id: 'gemini-4-neon-medium',
		label: 'Gemini 4 Neon (Medium)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'xhigh'],
		default_effort: 'medium'
	},
	{
		id: 'gemini-4-neon-low',
		label: 'Gemini 4 Neon (Low)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high', 'xhigh'],
		default_effort: 'low'
	},
	{
		id: 'gemini-4-carbon-medium',
		label: 'Gemini 4 Carbon (Medium)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high'],
		default_effort: 'medium'
	},
	{
		id: 'gemini-4-carbon-high',
		label: 'Gemini 4 Carbon (High)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high'],
		default_effort: 'high'
	},
	{
		id: 'gemini-4-carbon-low',
		label: 'Gemini 4 Carbon (Low)',
		provider: 'google',
		effort_levels: ['low', 'medium', 'high'],
		default_effort: 'low'
	},
	{
		id: 'gemini-pro-orchestrator-neon',
		label: 'Orchestrator (Neon)',
		provider: 'google'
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
		expect(neon.effortLevels).toEqual(['low', 'medium', 'high', 'xhigh']);
		expect(neon.effortLabels.xhigh).toBe('XHigh');

		const carbon = groups[1];
		expect(carbon.isDefault).toBe(false);
		expect(carbon.effortLevels).toEqual(['low', 'medium', 'high']);
		expect(carbon.variants?.xhigh).toBeUndefined();
		expect(carbon.variants?.max).toBeUndefined();

		const orch = groups[2];
		expect(orch.variants).toBeUndefined();
		expect(orch.effortLevels).toEqual([]);
		expect(orch.defaultModel.id).toBe('gemini-pro-orchestrator-neon');
	});

	it('leaves non-suffixed harnesses like Claude Code untouched with 5 effort levels', () => {
		const claude: AgentModelOption[] = [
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
		];
		const groups = groupModelVariants(claude, 'claude-opus-5-6');
		expect(groups).toHaveLength(2);
		expect(groups[0].variants).toBeUndefined();
		expect(groups[0].effortLevels).toEqual(['low', 'medium', 'high', 'xhigh', 'max']);
		expect(groups[1].effortLevels).toEqual([]);
	});

	it('keeps both -xhigh and -max variants distinct when a family exposes both', () => {
		const mixed: AgentModelOption[] = [
			{ id: 'foo-high', label: 'Foo (High)' },
			{ id: 'foo-xhigh', label: 'Foo (XHigh)' },
			{ id: 'foo-max', label: 'Foo (Max)' }
		];
		const groups = groupModelVariants(mixed, 'foo-high');
		expect(groups).toHaveLength(1);
		expect(groups[0].effortLevels).toEqual(['high', 'xhigh', 'max']);
		expect(groups[0].variants?.xhigh?.id).toBe('foo-xhigh');
		expect(groups[0].variants?.max?.id).toBe('foo-max');
	});

	it('resolves exact variant model IDs when switching effort and heals legacy max', () => {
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

		const xhigh = resolveVariantForEffort(hit!.group, 'xhigh');
		expect(xhigh.model.id).toBe('gemini-4-neon-xhigh');
		expect(xhigh.effort).toBe('xhigh');

		// Legacy saved 'max' maps cleanly to 'xhigh' when only -xhigh exists.
		const legacyMax = resolveVariantForEffort(hit!.group, 'max');
		expect(legacyMax.model.id).toBe('gemini-4-neon-xhigh');
		expect(legacyMax.effort).toBe('xhigh');

		const reconciled = resolveAgentModelChoice(agent, 'gemini-4-neon-xhigh', 'max');
		expect(reconciled.model).toBe('gemini-4-neon-xhigh');
		expect(reconciled.effort).toBe('xhigh');
	});
});
