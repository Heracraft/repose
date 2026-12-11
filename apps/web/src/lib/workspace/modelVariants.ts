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

const EFFORT_ORDER: EffortLevel[] = ['low', 'medium', 'high', 'max'];

const ID_EFFORT_RE = /-(low|medium|high|xhigh|max)$/i;
const LABEL_EFFORT_RE = /\s*\((low|med|medium|high|xhigh|max)\)\s*$/i;

function parseIdEffort(id: string): { baseId: string; effort: EffortLevel; rawToken: string } | null {
	const match = ID_EFFORT_RE.exec(id.trim());
	if (!match) return null;
	const rawToken = match[1].toLowerCase();
	const baseId = id.trim().slice(0, match.index);
	if (!baseId) return null;
	const effort: EffortLevel =
		rawToken === 'xhigh' || rawToken === 'max'
			? 'max'
			: (rawToken as 'low' | 'medium' | 'high');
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
	if (m && m[1].toLowerCase() === 'xhigh') return 'XHigh';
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
		return { model: group.defaultModel, effort: group.defaultEffort };
	}
	const effort =
		preferredEffort && group.effortLevels.includes(preferredEffort)
			? preferredEffort
			: group.defaultEffort;
	return { model: group.defaultModel, effort };
}
