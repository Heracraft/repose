import { describe, expect, it } from 'vitest';
import {
	accountHealthFor,
	buildWorkerPoolCatalog,
	countGoalContextItems,
	formatGoalModelSummary,
	formatThreadModelBadge,
	pickHealthyDefaultLead,
	poolEntriesToWorkers,
	poolEntryBrandKind,
	sameGoalContext,
	sameGoalWorkers,
	workersToPoolEntries
} from './workerPool';
import type { AccountUsage, AgentOption, Goal, ThreadSummary } from './types';

const NOW = Date.parse('2026-12-25T12:00:00Z');

const AGENTS: AgentOption[] = [
	{
		kind: 'claude',
		label: 'Claude Code',
		installed: true,
		default_model: 'claude-opus-4-7',
		models: [
			{ id: 'claude-opus-4-7', label: 'Claude Opus 4.7', effort_levels: ['low', 'medium', 'high', 'max'], default_effort: 'high' },
			{ id: 'claude-haiku-4-5', label: 'Claude Haiku 4.5' }
		]
	},
	{
		kind: 'agy',
		label: 'Antigravity',
		installed: true,
		default_model: 'gemini-4-neon-high',
		models: [
			{ id: 'gemini-helium-low', label: 'Gemini Helium (Low)' },
			{ id: 'gemini-helium-high', label: 'Gemini Helium (High)' },
			{ id: 'gemini-4-neon-low', label: 'Gemini Neon (Low)' },
			{ id: 'gemini-4-neon-high', label: 'Gemini Neon (High)' },
			{ id: 'claude-opus-5-5', label: 'Claude Opus 5.5' }
		]
	},
	{
		kind: 'pi',
		label: 'Pi',
		installed: true,
		default_model: 'deepseek/deepseek-flash',
		models: [
			{ id: 'deepseek/deepseek-flash', label: 'DeepSeek Flash' }
		]
	}
];

const ACCOUNTS: AccountUsage[] = [
	{
		agent: 'claude',
		windows: [{ window: 'weekly', used_percent: 100, resets_at: '2026-12-27T07:00:00Z' }]
	},
	{
		agent: 'agy',
		provider: 'gemini',
		windows: [{ window: 'five_hour', used_percent: 20, resets_at: '2026-12-25T17:00:00Z' }]
	},
	{
		agent: 'agy',
		provider: 'claude_gpt',
		windows: [{ window: 'five_hour', used_percent: 0, resets_at: '2026-12-25T17:00:00Z' }]
	}
];

describe('workerPool', () => {
	it('detects rate-limited accounts and shifts default lead to a healthy agent', () => {
		expect(accountHealthFor(ACCOUNTS, 'claude', undefined, NOW).limited).toBe(true);
		expect(accountHealthFor(ACCOUNTS, 'agy', 'gemini', NOW)).toMatchObject({
			limited: false,
			badge: '20% 5h'
		});
		expect(accountHealthFor(ACCOUNTS, 'agy', 'claude', NOW)).toMatchObject({
			limited: false,
			badge: '0% 5h'
		});

		const picked = pickHealthyDefaultLead(AGENTS, ACCOUNTS, 'claude', 'claude-opus-4-7', 'high', NOW);
		expect(picked?.agent).toBe('agy');
		expect(picked?.model).toBe('gemini-4-neon-high');
	});

	it('splits Antigravity into Gemini and Claude families in the pool catalog with healthy-first ordering', () => {
		const catalog = buildWorkerPoolCatalog(AGENTS, ACCOUNTS, NOW);
		const families = catalog.filter((o) => o.kind === 'family');
		expect(families.map((f) => f.label)).toContain('Gemini (Antigravity)');
		expect(families.map((f) => f.label)).toContain('Claude (Antigravity)');
		expect(families.map((f) => f.label)).toContain('Pi');
		// Exhausted Claude Code sorts after healthy families.
		const claudeIdx = families.findIndex((f) => f.label === 'Claude Code');
		const geminiIdx = families.findIndex((f) => f.label === 'Gemini (Antigravity)');
		expect(geminiIdx).toBeLessThan(claudeIdx);
		expect(families[claudeIdx]?.health.limited).toBe(true);
	});

	it('round-trips multi-select pool entries, pinned single lock, and legacy workers', () => {
		expect(poolEntriesToWorkers([])).toBeNull();

		const pool = poolEntriesToWorkers(
			[
				{ agent: 'agy', family: 'gemini', label: 'Gemini (Antigravity)' },
				{ agent: 'pi', label: 'Pi' }
			],
			{ allowFallback: true }
		);
		expect(pool).toEqual({
			mode: 'pool',
			pool: [
				{ agent: 'agy', family: 'gemini', model: undefined, effort: undefined, label: 'Gemini (Antigravity)' },
				{ agent: 'pi', family: undefined, model: undefined, effort: undefined, label: 'Pi' }
			],
			allow_fallback: true
		});
		expect(workersToPoolEntries(pool, AGENTS)).toHaveLength(2);
		expect(sameGoalWorkers(pool, { ...pool! })).toBe(true);

		const locked = poolEntriesToWorkers(
			[{ agent: 'agy', model: 'gemini-helium-low', label: 'Gemini Helium' }],
			{ lockSingle: true }
		);
		expect(locked).toMatchObject({ mode: 'pinned', agent: 'agy', model: 'gemini-helium-low', strict: true });

		// Legacy single-agent GoalWorkers converts to one chip when editing.
		const legacyEntries = workersToPoolEntries({ agent: 'pi', model: 'deepseek/deepseek-flash' }, AGENTS);
		expect(legacyEntries).toHaveLength(1);
		expect(legacyEntries[0]?.label).toBe('DeepSeek Flash');
	});

	it('formats crisp thread model+effort badges and multi-model goal summaries', () => {
		expect(
			formatThreadModelBadge({ agent: 'agy', model: 'gemini-helium-low', effort: 'low' }, AGENTS)
		).toBe('Helium · Low');
		expect(
			formatThreadModelBadge({ agent: 'agy', model: 'claude-opus-5-5', effort: 'high' }, AGENTS)
		).toBe('Opus 5.5 · High');
		expect(
			formatThreadModelBadge({ agent: 'pi', model: 'deepseek/deepseek-flash' }, AGENTS)
		).toBe('DeepSeek Flash');
		expect(
			formatThreadModelBadge({ agent: 'pi', model: 'deepseek/deepseek-v4-pro', effort: 'medium' }, AGENTS)
		).toBe('DeepSeek V4 Pro · Med');

		const goal = { lead_thread_id: 'lead-1' } as Pick<Goal, 'lead_thread_id' | 'workers'>;
		const threads = [
			{ id: 'lead-1', agent: 'agy', model: 'gemini-4-neon-high', effort: 'high' },
			{ id: 'w-1', agent: 'agy', model: 'gemini-helium-low', effort: 'low' },
			{ id: 'w-2', agent: 'pi', model: 'deepseek/deepseek-flash' }
		] as Pick<ThreadSummary, 'id' | 'agent' | 'model' | 'effort'>[];
		expect(formatGoalModelSummary(goal, threads, AGENTS)).toBe('Neon + Helium + DeepSeek Flash');
	});

	it('counts and compares GoalContext cleanly', () => {
		expect(countGoalContextItems(undefined)).toBe(0);
		const ctx = {
			instructions: 'Use strict TypeScript',
			skills: ['stop-slop', 'user-facing-craft'],
			files: ['src/app.ts']
		};
		expect(countGoalContextItems(ctx)).toBe(4);
		expect(sameGoalContext(ctx, { ...ctx, instructions: '  Use strict TypeScript  ' })).toBe(true);
		expect(sameGoalContext(ctx, { ...ctx, files: [] })).toBe(false);
	});

	it('resolves real AgentBrandIcon kinds for worker pool entries', () => {
		expect(poolEntryBrandKind({ agent: 'agy', family: 'gemini', label: 'Gemini (Antigravity)' })).toBe('gemini');
		expect(poolEntryBrandKind({ agent: 'agy', family: 'claude', label: 'Claude (Antigravity)' })).toBe('claude');
		expect(poolEntryBrandKind({ agent: 'agy', label: 'Antigravity' })).toBe('antigravity');
		expect(poolEntryBrandKind({ agent: 'claude', model: 'claude-opus-4-7' })).toBe('claude');
		expect(poolEntryBrandKind({ agent: 'codex', model: 'gpt-5.4' })).toBe('openai');
		expect(poolEntryBrandKind({ agent: 'pi', model: 'o3-mini' })).toBe('openai');
		expect(poolEntryBrandKind({ agent: 'pi', model: 'deepseek/deepseek-flash', label: 'DeepSeek Flash' })).toBe('deepseek');
		expect(poolEntryBrandKind({ agent: 'opencode', model: 'ollama/qwen3-coder' })).toBe('ollama');
		expect(poolEntryBrandKind({ agent: 'opencode', label: 'opencode' })).toBe('opencode');
		expect(poolEntryBrandKind({ agent: 'pi', label: 'Pi' })).toBe('pi');
		expect(poolEntryBrandKind({ agent: 'gemini', label: 'Gemini CLI' })).toBe('gemini');
	});
});
