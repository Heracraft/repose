import type { PlanLimitHolder } from '$lib/api/types';

const CLASS_MEMORY_GB: Record<string, number> = {
	tiny: 2,
	small: 4,
	large: 8,
	xl: 16
};

export interface FreezeSwapOption {
	key: string;
	ids: string[];
	slugs: string[];
	label: string;
}

function joinSlugs(slugs: string[]): string {
	if (slugs.length <= 1) return slugs[0] ?? '';
	if (slugs.length === 2) return `${slugs[0]} & ${slugs[1]}`;
	return `${slugs.slice(0, -1).join(', ')} & ${slugs[slugs.length - 1]}`;
}

/**
 * Extracts structured plan_limit holders from an API error detail payload
 * (DECISIONS I-2581). Returns an empty array when the server predates
 * detail.holders.
 */
export function parsePlanLimitHolders(detail?: Record<string, unknown>): PlanLimitHolder[] {
	if (!detail || !Array.isArray(detail.holders)) return [];
	const out: PlanLimitHolder[] = [];
	for (const item of detail.holders) {
		if (!item || typeof item !== 'object') continue;
		const rec = item as Record<string, unknown>;
		const id = typeof rec.id === 'string' ? rec.id : '';
		const slug = typeof rec.slug === 'string' ? rec.slug : '';
		if (!id || !slug) continue;
		out.push({
			id,
			slug,
			class: typeof rec.class === 'string' ? rec.class : 'large',
			memory_gb: typeof rec.memory_gb === 'number' ? rec.memory_gb : 0,
			state: typeof rec.state === 'string' ? rec.state : 'running',
			resting_tier: typeof rec.resting_tier === 'string' ? rec.resting_tier : undefined,
			can_freeze: rec.can_freeze === true,
			freeze_reason: typeof rec.freeze_reason === 'string' ? rec.freeze_reason : undefined
		});
	}
	return out;
}

/**
 * Computes actionable Freeze-on-Swap options for a plan_limit refusal
 * (DECISIONS I-2581). When one or more individual freezable machines free
 * enough memory on their own, returns one option per qualifying machine so the
 * user can pick which to freeze. When no single machine suffices (e.g. two
 * smalls -> large on Solo, or two larges -> xl on Plus), returns the minimal
 * multi-victim subset that fits the target.
 */
export function pickFreezeSwapOptions(
	holders: PlanLimitHolder[],
	targetSlug: string,
	detail?: Record<string, unknown>,
	targetClass?: string
): FreezeSwapOption[] {
	const freezable = holders.filter((h) => h.can_freeze);
	if (freezable.length === 0) return [];
	const limitGB = typeof detail?.limit_gb === 'number' ? detail.limit_gb : 0;
	const usedGB = typeof detail?.used_gb === 'number' ? detail.used_gb : 0;
	const targetGB = targetClass ? (CLASS_MEMORY_GB[targetClass] ?? 0) : 0;

	if (limitGB > 0 && targetGB > limitGB) {
		// Target class is larger than the entire plan (e.g. xl on Solo): no swap fits.
		return [];
	}

	const deficit = limitGB > 0 && usedGB > 0 && targetGB > 0 ? usedGB + targetGB - limitGB : 0;
	if (deficit <= 0) {
		return freezable.map((h) => ({
			key: h.id,
			ids: [h.id],
			slugs: [h.slug],
			label: `Freeze ${h.slug} & open ${targetSlug}`
		}));
	}

	const singles = freezable.filter((h) => h.memory_gb >= deficit);
	if (singles.length > 0) {
		return singles.map((h) => ({
			key: h.id,
			ids: [h.id],
			slugs: [h.slug],
			label: `Freeze ${h.slug} & open ${targetSlug}`
		}));
	}

	// No single holder frees enough memory: greedily select the fewest largest
	// freezable holders that cover the deficit (paused before awake on ties).
	const sorted = [...freezable].sort((a, b) => {
		if (b.memory_gb !== a.memory_gb) return b.memory_gb - a.memory_gb;
		const aPaused = a.resting_tier === 'paused' ? 0 : 1;
		const bPaused = b.resting_tier === 'paused' ? 0 : 1;
		return aPaused - bPaused;
	});
	const picked: PlanLimitHolder[] = [];
	let freed = 0;
	for (const h of sorted) {
		picked.push(h);
		freed += h.memory_gb;
		if (freed >= deficit) break;
	}
	if (freed < deficit) return [];
	const ids = picked.map((h) => h.id);
	const slugs = picked.map((h) => h.slug);
	return [
		{
			key: ids.join(','),
			ids,
			slugs,
			label: `Freeze ${joinSlugs(slugs)} & open ${targetSlug}`
		}
	];
}

/**
 * The api's payment_required sentence ends by naming the billing page's
 * URL (the CLI prints it as is). The dashboard's banner has its own link
 * to that page, so the URL, and an "upgrade" clause that only points at
 * it, come out here and the sentence keeps its facts.
 */
export function withoutBillingURL(message: string): string {
	return message
		.replace(/,? or upgrade at https?:\/\/\S+\.$/, '.')
		.replace(/ ?Upgrade(?: to \w+)? at https?:\/\/\S+\.$/, '')
		.replace(/ at https?:\/\/\S*?(?=\.?(?:\s|$))/g, '')
		.trim();
}

/**
 * The api's refusal in the dashboard's words: its second way out names
 * the CLI's flag (I-1654), and here the same choice is New project's Runs
 * on, so the clause says that instead of showing a command in backticks
 * (pass2-dash N2).
 */
export function dashboardWords(message: string): string {
	return message
		.replace(/, or run it on repose's servers: repose run --host repose/, ", or make it on repose's servers with New project")
		.replace(/, or `repose run --host repose` makes this one on repose's servers/, ", or make it on repose's servers with New project");
}
