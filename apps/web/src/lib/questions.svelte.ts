// What agents are waiting on you for, across every project: the count on
// the Questions place in the rail or strip, the "(N)" in every dashboard
// title, and the amber dot on a project's rail row (DECISIONS I-841). One
// store for the whole dashboard, so a page that answers a question or
// reads the pending list updates all three at once. Agents waiting at a
// prompt in their terminal count too, read from the projects list: a
// permission prompt notifies nobody (I-1744).
import { SvelteMap } from 'svelte/reactivity';
import { listQuestions } from './api/client';
import type { Question } from './api/types';
import { projectsStore } from './projects.svelte';
import { promptWaits } from './prompts';

class PendingQuestions {
	/** Pending questions. */
	questions = $state(0);
	/** Pending questions per project id. */
	byProject = new SvelteMap<string, number>();
	#pending = $state<Question[]>([]);
	#at = 0;
	/** Agents at a terminal prompt with no question of theirs pending. */
	prompts = $derived(promptWaits(projectsStore.list ?? [], this.#pending));
	/** Questions and prompts: what waits on the user. */
	count = $derived(this.questions + this.prompts.length);

	/** Sets the store from a pending list a page has just read. */
	set(list: Question[]): void {
		this.#at = Date.now();
		const pending = list.filter((q) => q.state === 'pending');
		this.#pending = pending;
		this.questions = pending.length;
		const per: Record<string, number> = {};
		for (const q of pending) per[q.project_id] = (per[q.project_id] ?? 0) + 1;
		for (const id of [...this.byProject.keys()]) if (!(id in per)) this.byProject.delete(id);
		for (const [id, n] of Object.entries(per)) {
			if (this.byProject.get(id) !== n) this.byProject.set(id, n);
		}
	}

	/** Whether an agent on this project waits on the user: a question or a prompt. */
	waiting(projectId: string): boolean {
		return (
			(this.byProject.get(projectId) ?? 0) > 0 ||
			this.prompts.some((w) => w.project.id === projectId)
		);
	}

	/**
	 * Reads the pending list again, unless it was read less than `maxAge`
	 * ms ago. A failed read keeps the last list and says nothing; the
	 * page's own load reports an outage.
	 */
	async refresh(maxAge = 0): Promise<void> {
		if (Date.now() - this.#at < maxAge) return;
		this.#at = Date.now();
		try {
			// Passive: a background count must not clear an outage the page
			// it sits over has just reported.
			this.set(await listQuestions('pending', { passive: true }));
		} catch {
			// Keep the last list.
		}
	}
}

export const pendingQuestions = new PendingQuestions();
