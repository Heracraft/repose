import {
	findModelVariantGroup,
	formatEffortLabel,
	groupModelVariants,
	resolveAgentModelChoice,
	stripTrailingEffortLabel
} from './modelVariants';
import type {
	AccountUsage,
	AgentKind,
	AgentOption,
	EffortLevel,
	Goal,
	GoalContext,
	GoalWorkerPoolEntry,
	GoalWorkers,
	ThreadSummary
} from './types';
import { agentName, formatLimitReset } from './usageLimits';

export interface AccountHealth {
	limited: boolean;
	/** Short quiet badge for chips/selects, e.g. "Limit · Sun 2:00 AM" or "25% 5h". */
	badge?: string;
	detail?: string;
}

export interface WorkerPoolOption {
	key: string;
	kind: 'family' | 'model';
	entry: GoalWorkerPoolEntry;
	label: string;
	sublabel: string;
	searchText: string;
	health: AccountHealth;
}

/** Evaluates live quota/rate-limit health for an agent (and optional Antigravity family bucket). */
export function accountHealthFor(
	accounts: readonly AccountUsage[],
	agent: AgentKind,
	family?: string,
	nowMs = Date.now()
): AccountHealth {
	let bestPct = -1;
	let bestWin = '';
	const fam = (family ?? '').toLowerCase();

	for (const a of accounts) {
		if (a.agent !== agent) continue;
		if (agent === 'agy' && a.provider) {
			const prov = a.provider.toLowerCase();
			if (fam === 'gemini' && !prov.includes('gemini')) continue;
			if (fam === 'claude' && !prov.includes('claude')) continue;
		}
		if (a.limit) {
			const resetMs = a.limit.resets_at ? Date.parse(a.limit.resets_at) : NaN;
			if (!Number.isFinite(resetMs) || resetMs > nowMs) {
				const when = a.limit.resets_at ? formatLimitReset(a.limit.resets_at, nowMs) : '';
				return {
					limited: true,
					badge: when ? `Limit · ${when}` : 'Limit reached',
					detail: when ? `Limit resets ${when}` : 'Usage limit reached'
				};
			}
		}
		for (const w of a.windows ?? []) {
			const resetMs = w.resets_at ? Date.parse(w.resets_at) : NaN;
			if (Number.isFinite(resetMs) && resetMs <= nowMs) continue;
			if (w.used_percent >= 99.5 && !a.extra) {
				const when = w.resets_at ? formatLimitReset(w.resets_at, nowMs) : '';
				return {
					limited: true,
					badge: when ? `Limit · ${when}` : '100% used',
					detail: when ? `Limit resets ${when}` : 'Quota exhausted'
				};
			}
			if (w.used_percent > bestPct) {
				bestPct = w.used_percent;
				bestWin = w.window;
			}
		}
	}

	if (bestPct >= 0) {
		const win = bestWin === 'five_hour' ? '5h' : bestWin === 'weekly' ? 'wk' : '';
		return {
			limited: false,
			badge: win ? `${Math.round(bestPct)}% ${win}` : `${Math.round(bestPct)}%`
		};
	}
	return { limited: false };
}

/**
 * Picks the initial Lead agent/model/effort for Start Goal.
 * If the composer's draft agent is currently rate-limited and another installed
 * agent is healthy, shifts automatically to the first healthy agent so starting
 * a goal does not immediately fail on an exhausted quota.
 */
export function pickHealthyDefaultLead(
	agents: readonly AgentOption[],
	accounts: readonly AccountUsage[],
	draftAgent: AgentKind | undefined,
	draftModel: string | undefined,
	draftEffort: EffortLevel | undefined,
	nowMs = Date.now()
): { agent: AgentKind; model?: string; effort?: EffortLevel } | null {
	if (agents.length === 0) return null;
	const preferred = agents.find((a) => a.kind === draftAgent) ?? agents[0];
	const prefLimited = accountHealthFor(accounts, preferred.kind, undefined, nowMs).limited;

	let chosen = preferred;
	if (prefLimited) {
		// Prefer a healthy alternative (agy -> pi -> opencode -> gemini -> codex -> claude).
		const healthyOrder: AgentKind[] = ['agy', 'pi', 'opencode', 'gemini', 'codex', 'claude'];
		const alt =
			healthyOrder
				.map((k) => agents.find((a) => a.kind === k))
				.find((a) => a && !accountHealthFor(accounts, a.kind, undefined, nowMs).limited) ??
			agents.find((a) => !accountHealthFor(accounts, a.kind, undefined, nowMs).limited);
		if (alt) chosen = alt;
	}

	const own = chosen.kind === draftAgent && Boolean(draftModel);
	const model = own ? draftModel : chosen.default_model;
	const drafted = own ? draftEffort : undefined;
	const resolved = resolveAgentModelChoice(chosen, model, drafted);
	return { agent: chosen.kind, model: resolved.model, effort: resolved.effort };
}

export function poolEntryKey(e: GoalWorkerPoolEntry): string {
	return `${e.agent}::${(e.family ?? '').toLowerCase()}::${(e.model ?? '').toLowerCase()}::${e.effort ?? ''}`;
}

export function poolEntryLabel(e: GoalWorkerPoolEntry, agents: readonly AgentOption[] = []): string {
	if (e.label?.trim()) return e.label.trim();
	const ag = agents.find((a) => a.kind === e.agent);
	const agLabel = ag?.label || agentName(e.agent);
	if (e.model) {
		const hit = ag ? findModelVariantGroup(ag, e.model) : undefined;
		const modelLabel = hit?.group.label || stripTrailingEffortLabel(e.model);
		return e.effort ? `${modelLabel} · ${formatEffortLabel(e.effort)}` : modelLabel;
	}
	if (e.family) {
		const fam = e.family.charAt(0).toUpperCase() + e.family.slice(1);
		if (e.agent === 'agy') return `${fam} (${agLabel})`;
		return `${agLabel} · ${fam}`;
	}
	return agLabel;
}

/** Resolves an AgentBrandIcon kind from a worker pool entry's family, model, label, or agent harness. */
export function poolEntryBrandKind(entry: GoalWorkerPoolEntry): string {
	const hay = `${entry.family ?? ''} ${entry.model ?? ''} ${entry.label ?? ''}`.toLowerCase();
	if (hay.includes('claude') || hay.includes('anthropic')) return 'claude';
	if (hay.includes('gemini') || hay.includes('google')) return 'gemini';
	if (
		hay.includes('openai') ||
		hay.includes('gpt') ||
		hay.includes('codex') ||
		/(?:^|[\s/_-])o[134](?:[\s._-]|$)/.test(hay)
	) {
		return 'openai';
	}
	if (hay.includes('deepseek')) return 'deepseek';
	if (hay.includes('ollama')) return 'ollama';
	if (hay.includes('orchestrator') || hay.includes('antigravity')) return 'antigravity';
	switch (entry.agent) {
		case 'claude':
			return 'claude';
		case 'gemini':
			return 'gemini';
		case 'codex':
			return 'openai';
		case 'agy':
			return 'antigravity';
		case 'opencode':
			return 'opencode';
		case 'pi':
			return 'pi';
		default:
			return entry.agent;
	}
}

/**
 * Builds the searchable catalog of model families/harnesses and specific grouped
 * models for the multi-select WorkerPoolPicker.
 */
export function buildWorkerPoolCatalog(
	agents: readonly AgentOption[],
	accounts: readonly AccountUsage[],
	nowMs = Date.now()
): WorkerPoolOption[] {
	const families: WorkerPoolOption[] = [];
	const models: WorkerPoolOption[] = [];

	for (const ag of agents) {
		if (!ag.installed) continue;
		const groups = groupModelVariants(ag.models, ag.default_model).filter(
			(g) => !g.key.toLowerCase().includes('orchestrator')
		);

		if (ag.kind === 'agy') {
			const geminiNames = groups
				.filter((g) => g.key.toLowerCase().includes('gemini'))
				.map((g) => g.label.replace(/^Gemini\s+/i, ''))
				.slice(0, 4);
			const claudeNames = groups
				.filter((g) => g.key.toLowerCase().includes('claude'))
				.map((g) => g.label.replace(/^Claude\s+/i, ''))
				.slice(0, 3);
			if (geminiNames.length > 0) {
				const entry: GoalWorkerPoolEntry = {
					agent: 'agy',
					family: 'gemini',
					label: 'Gemini (Antigravity)'
				};
				families.push({
					key: poolEntryKey(entry),
					kind: 'family',
					entry,
					label: 'Gemini (Antigravity)',
					sublabel: `${geminiNames.join(', ')} · dynamic strength & effort`,
					searchText: `gemini antigravity agy ${geminiNames.join(' ')}`.toLowerCase(),
					health: accountHealthFor(accounts, 'agy', 'gemini', nowMs)
				});
			}
			if (claudeNames.length > 0) {
				const entry: GoalWorkerPoolEntry = {
					agent: 'agy',
					family: 'claude',
					label: 'Claude (Antigravity)'
				};
				families.push({
					key: poolEntryKey(entry),
					kind: 'family',
					entry,
					label: 'Claude (Antigravity)',
					sublabel: `${claudeNames.join(', ')} · dynamic strength & effort`,
					searchText: `claude opus sonnet antigravity agy ${claudeNames.join(' ')}`.toLowerCase(),
					health: accountHealthFor(accounts, 'agy', 'claude', nowMs)
				});
			}
		} else {
			const sample = groups
				.filter((g) => !(ag.kind === 'pi' || ag.kind === 'opencode') || !g.key.startsWith('openrouter/'))
				.slice(0, 4)
				.map((g) => g.label);
			const entry: GoalWorkerPoolEntry = {
				agent: ag.kind,
				label: ag.label
			};
			families.push({
				key: poolEntryKey(entry),
				kind: 'family',
				entry,
				label: ag.label,
				sublabel:
					sample.length > 0
						? `${sample.join(', ')} · dynamic strength & effort`
						: 'Dynamic model & effort',
				searchText: `${ag.kind} ${ag.label} ${sample.join(' ')}`.toLowerCase(),
				health: accountHealthFor(accounts, ag.kind, undefined, nowMs)
			});
		}

		// Add specific grouped models (curated cap for 400+ OpenRouter catalogs so search stays crisp).
		const isHugeCatalog = ag.kind === 'pi' || ag.kind === 'opencode';
		let addedForAgent = 0;
		for (const g of groups) {
			if (isHugeCatalog && g.key.startsWith('openrouter/') && !g.key.includes('-latest')) continue;
			if (addedForAgent >= (isHugeCatalog ? 14 : 12)) break;
			addedForAgent++;
			const fam =
				ag.kind === 'agy' && g.key.toLowerCase().includes('claude')
					? 'claude'
					: ag.kind === 'agy'
						? 'gemini'
						: undefined;
			const entry: GoalWorkerPoolEntry = {
				agent: ag.kind,
				model: g.key,
				label: g.label
			};
			const efforts =
				g.effortLevels.length > 0
					? `${formatEffortLabel(g.effortLevels[0])}–${formatEffortLabel(g.effortLevels[g.effortLevels.length - 1])}`
					: '';
			models.push({
				key: poolEntryKey(entry),
				kind: 'model',
				entry,
				label: g.label,
				sublabel: efforts ? `${ag.label} · ${efforts}` : ag.label,
				searchText: `${ag.kind} ${ag.label} ${g.key} ${g.label}`.toLowerCase(),
				health: accountHealthFor(accounts, ag.kind, fam, nowMs)
			});
		}
	}

	// Healthy families first, then limited families; same for models.
	families.sort((a, b) => Number(a.health.limited) - Number(b.health.limited));
	return [...families, ...models];
}

/** Converts legacy single-worker `GoalWorkers` into canonical pool entries when editing. */
export function workersToPoolEntries(
	w: GoalWorkers | null | undefined,
	agents: readonly AgentOption[] = []
): GoalWorkerPoolEntry[] {
	if (!w) return [];
	if (w.mode === 'auto') return [];
	if (w.pool && w.pool.length > 0) return w.pool.map((e) => ({ ...e }));
	if (w.agent) {
		const entry: GoalWorkerPoolEntry = {
			agent: w.agent,
			model: w.model || undefined,
			effort: w.effort || undefined
		};
		entry.label = poolEntryLabel(entry, agents);
		return [entry];
	}
	return [];
}

/** Serializes selected pool entries back into a clean `GoalWorkers` payload (or null for Any/Dynamic). */
export function poolEntriesToWorkers(
	entries: readonly GoalWorkerPoolEntry[],
	opts?: { lockSingle?: boolean; allowFallback?: boolean }
): GoalWorkers | null {
	if (entries.length === 0) return null;
	if (entries.length === 1 && opts?.lockSingle && entries[0].model) {
		return {
			mode: 'pinned',
			agent: entries[0].agent,
			model: entries[0].model,
			effort: entries[0].effort,
			strict: true
		};
	}
	return {
		mode: 'pool',
		pool: entries.map((e) => ({
			agent: e.agent,
			family: e.family || undefined,
			model: e.model || undefined,
			effort: e.effort || undefined,
			label: e.label || undefined
		})),
		allow_fallback: opts?.allowFallback === false ? false : true
	};
}

export function sameGoalWorkers(
	a: GoalWorkers | null | undefined,
	b: GoalWorkers | null | undefined
): boolean {
	const norm = (w: GoalWorkers | null | undefined) => {
		if (!w || w.mode === 'auto') return { mode: 'auto', pool: [] as string[], strict: false, fallback: true };
		if (w.pool && w.pool.length > 0) {
			return {
				mode: 'pool',
				pool: w.pool.map(poolEntryKey),
				strict: false,
				fallback: w.allow_fallback !== false
			};
		}
		if (w.agent) {
			return {
				mode: 'pinned',
				pool: [poolEntryKey({ agent: w.agent, model: w.model, effort: w.effort })],
				strict: Boolean(w.strict),
				fallback: !w.strict
			};
		}
		return { mode: 'auto', pool: [] as string[], strict: false, fallback: true };
	};
	return JSON.stringify(norm(a)) === JSON.stringify(norm(b));
}

export function sameGoalContext(
	a: GoalContext | null | undefined,
	b: GoalContext | null | undefined
): boolean {
	const norm = (c: GoalContext | null | undefined) => ({
		instructions: (c?.instructions ?? '').trim(),
		skills: c?.skills ?? [],
		files: c?.files ?? [],
		attachments: (c?.attachments ?? []).map((x) => x.id || x.path || x.name),
		thread_ids: c?.thread_ids ?? []
	});
	return JSON.stringify(norm(a)) === JSON.stringify(norm(b));
}

export function countGoalContextItems(c: GoalContext | null | undefined): number {
	if (!c) return 0;
	let n = 0;
	if (c.instructions?.trim()) n += 1;
	n += c.skills?.length ?? 0;
	n += c.files?.length ?? 0;
	n += c.attachments?.length ?? 0;
	n += c.thread_ids?.length ?? 0;
	return n;
}

/** Short quiet monochrome label for one thread's model + effort, e.g. "Helium · Low", "Neon · High". */
export function formatThreadModelBadge(
	thread: Pick<ThreadSummary, 'agent' | 'model' | 'effort'> | undefined,
	agents: readonly AgentOption[] = []
): string {
	if (!thread) return '';
	const ag = agents.find((a) => a.kind === thread.agent);
	let label = '';
	let eff = thread.effort;
	if (thread.model) {
		const hit = ag ? findModelVariantGroup(ag, thread.model) : undefined;
		if (hit && hit.group.label && !hit.group.label.includes('/') && !/^[a-z0-9]+(?:-[a-z0-9.]+)+$/.test(hit.group.label)) {
			label = hit.group.label;
			eff = eff ?? hit.effort;
		} else {
			if (hit) eff = eff ?? hit.effort;
			const clean = stripTrailingEffortLabel(thread.model);
			const tail = clean.includes('/') ? clean.split('/').pop()! : clean;
			label = prettifyModelSlug(tail);
		}
		// Shorten "Gemini Neon" -> "Neon", "Gemini Helium" -> "Helium", "Claude Opus 5.5" -> "Opus 5.5"
		label = label.replace(/^(?:Gemini|Claude)\s+/i, '');
	} else {
		label = ag?.label || agentName(thread.agent);
	}
	const effLabel = formatEffortLabel(eff);
	return effLabel ? `${label} · ${effLabel}` : label;
}

function prettifyModelSlug(raw: string): string {
	const cleaned = raw.replace(/-(low|medium|high|xhigh|max)$/i, '');
	if (/^gemini-4-neon$/i.test(cleaned)) return 'Neon';
	if (/^gemini-4-carbon$/i.test(cleaned)) return 'Carbon';
	if (/^gemini-helium$/i.test(cleaned)) return 'Helium';
	if (/^gemini-4-hydrogen$/i.test(cleaned)) return 'Hydrogen';
	if (/^claude-opus-/i.test(cleaned)) return 'Opus ' + cleaned.slice(12).replace(/-/g, '.');
	if (/^claude-sonnet-/i.test(cleaned)) return 'Sonnet ' + cleaned.slice(14).replace(/-/g, '.');
	if (/^claude-haiku-/i.test(cleaned)) return 'Haiku ' + cleaned.slice(13).replace(/-/g, '.');
	if (/^claude-fable-/i.test(cleaned)) return 'Fable ' + cleaned.slice(13).replace(/-/g, '.');
	if (/^deepseek-/i.test(cleaned)) {
		const rest = cleaned
			.slice(9)
			.split('-')
			.map((p) => (p.toLowerCase() === 'pro' ? 'Pro' : p.toLowerCase() === 'flash' ? 'Flash' : p.toUpperCase()))
			.join(' ');
		return `DeepSeek ${rest}`;
	}
	return cleaned;
}

/** Compact summary of the models active/used across a goal for the top bar. */
export function formatGoalModelSummary(
	goal: Pick<Goal, 'lead_thread_id' | 'workers'>,
	threads: readonly Pick<ThreadSummary, 'id' | 'agent' | 'model' | 'effort'>[],
	agents: readonly AgentOption[] = []
): string {
	const lead = threads.find((t) => t.id === goal.lead_thread_id);
	const names: string[] = [];
	const seen = new Set<string>();
	for (const t of threads) {
		const b = formatThreadModelBadge(t, agents).split(' · ')[0];
		if (b && !seen.has(b)) {
			seen.add(b);
			names.push(b);
		}
	}
	if (names.length > 1) {
		return names.length <= 3 ? names.join(' + ') : `${names.slice(0, 2).join(' + ')} +${names.length - 2}`;
	}
	return formatThreadModelBadge(lead, agents);
}
