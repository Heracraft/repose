import type { AgentModelOption, AgentOption, EffortLevel } from './types';

export interface ModelVariantGroup {
	/** Stable row key: stripped base ID for grouped families, or raw model.id for singletons. */
	key: string;
	/** Clean display label without trailing effort suffix when grouped. */
	label: string;
	provider?: string;
	section?: string;
	isDefault: boolean;
	/** Present only when 2+ effort-suffixed models were collapsed into one family row. */
	variants?: Partial<Record<EffortLevel, AgentModelOption>>;
	/** Effort levels available for this row (only actual variant levels when grouped). */
	effortLevels: EffortLevel[];
	/** Optional display override per effort level (e.g. 'XHigh' for -xhigh variants). */
	effortLabels: Partial<Record<EffortLevel, string>>;
	defaultEffort?: EffortLevel;
	/** Default model option when selecting this family. */
	defaultModel: AgentModelOption;
	/** All underlying model options belonging to this row. */
	members: AgentModelOption[];
}

const EFFORT_ORDER: EffortLevel[] = ['low', 'medium', 'high', 'xhigh', 'max'];

const EFFORT_LABELS: Record<EffortLevel, string> = {
	low: 'Low',
	medium: 'Med',
	high: 'High',
	xhigh: 'XHigh',
	max: 'Max'
};

const EFFORT_FULL_LABELS: Record<EffortLevel, string> = {
	low: 'Low',
	medium: 'Medium',
	high: 'High',
	xhigh: 'Extra high',
	max: 'Max'
};

export function formatEffortLabel(effort?: EffortLevel, opts?: { full?: boolean }): string {
	if (!effort) return '';
	const table = opts?.full ? EFFORT_FULL_LABELS : EFFORT_LABELS;
	return table[effort] ?? effort;
}

const ID_EFFORT_RE = /-(low|medium|high|xhigh|max)$/i;
const LABEL_EFFORT_RE = /\s*\((low|med|medium|high|xhigh|extra\s*high|extra|max)\)\s*$/i;

function parseIdEffort(id: string): { baseId: string; effort: EffortLevel; rawToken: string } | null {
	const match = ID_EFFORT_RE.exec(id.trim());
	if (!match) return null;
	const rawToken = match[1].toLowerCase();
	const baseId = id.trim().slice(0, match.index);
	if (!baseId) return null;
	const effort = rawToken as EffortLevel;
	return { baseId, effort, rawToken };
}

export function stripTrailingEffortLabel(label: string): string {
	return label.replace(LABEL_EFFORT_RE, '').trim();
}

function cleanSingleLabel(m: AgentModelOption): string {
	const raw = (m.label || '').trim();
	if (!raw) return m.id;
	const prov = m.provider?.trim();
	if (prov) {
		const prefix = `${prov}/`;
		if (raw.toLowerCase().startsWith(prefix.toLowerCase()) && raw.length > prefix.length) {
			return raw.slice(prefix.length);
		}
	}
	return raw;
}

function effortLabelForVariant(rawToken: string, modelLabel: string): string | undefined {
	if (rawToken === 'xhigh') return 'XHigh';
	const m = LABEL_EFFORT_RE.exec(modelLabel);
	if (m && (m[1].toLowerCase() === 'xhigh' || m[1].toLowerCase().startsWith('extra'))) return 'XHigh';
	return undefined;
}

/**
 * Collapses effort-suffixed sibling models (e.g. `gemini-4-neon-low`, `-medium`, `-high`, `-xhigh`)
 * into a single picker family row so users pick the model once and adjust effort in the footer bar
 * without duplicate rows or conflicting `(Low)` + `Effort: Max` states.
 *
 * Non-grouped models (and harnesses like Claude Code / Codex that expose a single ID per model)
 * pass through unchanged.
 */
export function groupModelVariants(
	models: AgentModelOption[],
	defaultModelId?: string
): ModelVariantGroup[] {
	if (!models || models.length === 0) return [];

	// Count how many distinct effort levels exist for each candidate baseId.
	const buckets = new Map<
		string,
		{
			order: number;
			entries: { model: AgentModelOption; effort: EffortLevel; rawToken: string }[];
		}
	>();

	for (let i = 0; i < models.length; i += 1) {
		const m = models[i];
		const parsed = parseIdEffort(m.id);
		if (!parsed) continue;
		const key = parsed.baseId.toLowerCase();
		let bucket = buckets.get(key);
		if (!bucket) {
			bucket = { order: i, entries: [] };
			buckets.set(key, bucket);
		}
		// Keep first occurrence per effort level.
		if (!bucket.entries.some((e) => e.effort === parsed.effort)) {
			bucket.entries.push({ model: m, effort: parsed.effort, rawToken: parsed.rawToken });
		}
	}

	const emittedGroupKeys = new Set<string>();
	const groups: ModelVariantGroup[] = [];

	for (const m of models) {
		const parsed = parseIdEffort(m.id);
		const key = parsed ? parsed.baseId.toLowerCase() : '';
		const bucket = key ? buckets.get(key) : undefined;

		if (bucket && bucket.entries.length >= 2) {
			if (emittedGroupKeys.has(key)) continue;
			emittedGroupKeys.add(key);

			const variants: Partial<Record<EffortLevel, AgentModelOption>> = {};
			const effortLabels: Partial<Record<EffortLevel, string>> = {};
			for (const entry of bucket.entries) {
				variants[entry.effort] = entry.model;
				const customLabel = effortLabelForVariant(entry.rawToken, entry.model.label || '');
				if (customLabel) {
					effortLabels[entry.effort] = customLabel;
				}
			}

			const effortLevels = EFFORT_ORDER.filter((lvl) => Boolean(variants[lvl]));
			const members = bucket.entries.map((e) => e.model);
			const defaultMatch = defaultModelId
				? bucket.entries.find((e) => e.model.id === defaultModelId)
				: undefined;
			const preferredEntry =
				defaultMatch ??
				bucket.entries.find((e) => e.effort === 'high') ??
				bucket.entries.find((e) => e.effort === 'medium') ??
				bucket.entries[0];

			const baseLabel =
				stripTrailingEffortLabel(cleanSingleLabel(preferredEntry.model)) ||
				parsed!.baseId;

			groups.push({
				key: parsed!.baseId,
				label: baseLabel,
				provider: preferredEntry.model.provider,
				section: members.some((x) => x.section === 'main') ? 'main' : preferredEntry.model.section,
				isDefault: Boolean(defaultMatch),
				variants,
				effortLevels,
				effortLabels,
				defaultEffort: preferredEntry.effort,
				defaultModel: preferredEntry.model,
				members
			});
			continue;
		}

		// Singleton model (no sibling effort variants).
		groups.push({
			key: m.id,
			label: cleanSingleLabel(m),
			provider: m.provider,
			section: m.section,
			isDefault: Boolean(defaultModelId && m.id === defaultModelId),
			effortLevels: m.effort_levels ?? [],
			effortLabels: {},
			defaultEffort: m.default_effort,
			defaultModel: m,
			members: [m]
		});
	}

	return groups;
}

/** Find the variant group containing `modelId`, plus its embedded effort level if grouped. */
export function findModelVariantGroup(
	agent: AgentOption | undefined,
	modelId: string
): { group: ModelVariantGroup; effort?: EffortLevel } | undefined {
	if (!agent || !modelId) return undefined;
	const groups = groupModelVariants(agent.models, agent.default_model);
	for (const group of groups) {
		if (group.variants) {
			for (const lvl of group.effortLevels) {
				if (group.variants[lvl]?.id === modelId) {
					return { group, effort: lvl };
				}
			}
		} else if (group.defaultModel.id === modelId) {
			return { group };
		}
	}
	return undefined;
}

/** Resolve which model ID + effort to pick when selecting a family row with an optional preferred effort. */
export function resolveVariantForEffort(
	group: ModelVariantGroup,
	preferredEffort?: EffortLevel
): { model: AgentModelOption; effort?: EffortLevel } {
	if (group.variants) {
		if (preferredEffort && group.variants[preferredEffort]) {
			return { model: group.variants[preferredEffort]!, effort: preferredEffort };
		}
		// Legacy clients saved 'max' for -xhigh variants before 'xhigh' became first-class.
		if (preferredEffort === 'max' && !group.variants.max && group.variants.xhigh) {
			return { model: group.variants.xhigh, effort: 'xhigh' };
		}
		return { model: group.defaultModel, effort: group.defaultEffort };
	}
	const effort =
		preferredEffort && group.effortLevels.includes(preferredEffort)
			? preferredEffort
			: preferredEffort === 'max' &&
				  !group.effortLevels.includes('max') &&
				  group.effortLevels.includes('xhigh')
				? 'xhigh'
				: (group.defaultEffort ?? group.effortLevels[0]);
	return { model: group.defaultModel, effort };
}

/**
 * Reconciles an agent's model ID and effort against its grouped model list so
 * effort-suffixed families (e.g. Antigravity's `gemini-4-neon-xhigh`) always
 * carry a matching model ID and effort level, never a conflicting pair.
 */
export function resolveAgentModelChoice(
	agent: AgentOption | undefined,
	modelId?: string,
	preferredEffort?: EffortLevel
): { model?: string; effort?: EffortLevel; group?: ModelVariantGroup } {
	if (!agent) return { model: modelId, effort: preferredEffort };
	const groups = groupModelVariants(agent.models, agent.default_model);
	if (groups.length === 0) return { model: modelId || agent.default_model || undefined, effort: undefined };

	const targetId = modelId || agent.default_model || groups[0].defaultModel.id;
	if (targetId) {
		const hit = findModelVariantGroup(agent, targetId);
		if (hit) {
			if (hit.group.variants) {
				// Embedded effort on a concrete variant model ID wins when no conflicting
				// effort was requested; if a legacy 'max' was saved on '-xhigh', heal it.
				const resolved = resolveVariantForEffort(
					hit.group,
					hit.effort ?? preferredEffort
				);
				return { model: resolved.model.id, effort: resolved.effort, group: hit.group };
			}
			const resolved = resolveVariantForEffort(hit.group, preferredEffort);
			return { model: resolved.model.id, effort: resolved.effort, group: hit.group };
		}
		// Unknown or historical model ID not in current discovery list: preserve it.
		if (modelId) {
			return { model: modelId, effort: preferredEffort };
		}
	}

	const defGroup = groups.find((g) => g.isDefault) ?? groups[0];
	const resolved = resolveVariantForEffort(defGroup, preferredEffort);
	return { model: resolved.model.id, effort: resolved.effort, group: defGroup };
}
