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
	#inflight: Promise<void> | undefined;
	/** Agents at a terminal prompt with no question of theirs pending. */
	prompts = $derived(promptWaits(projectsStore.list ?? [], this.#pending));
	/** Questions and prompts: what waits on the user. */
	count = $derived(this.questions + this.prompts.length);

	#apply(pending: Question[]): void {
		this.#pending = pending;
		this.questions = pending.length;
		const per: Record<string, number> = {};
		for (const q of pending) per[q.project_id] = (per[q.project_id] ?? 0) + 1;
		for (const id of [...this.byProject.keys()]) if (!(id in per)) this.byProject.delete(id);
		for (const [id, n] of Object.entries(per)) {
			if (this.byProject.get(id) !== n) this.byProject.set(id, n);
		}
	}

	/** Sets the store from a full pending list a page has just read. */
	set(list: Question[]): void {
		this.#at = Date.now();
		this.#apply(list.filter((q) => q.state === 'pending'));
	}

	/**
	 * Merges one project's pending questions into the global store so the
	 * rail badge, title count and project dot follow a project page's poll.
	 */
	setForProject(projectId: string, list: Question[]): void {
		const next = list.filter((q) => q.state === 'pending');
		this.#apply([...this.#pending.filter((q) => q.project_id !== projectId), ...next]);
	}

	/** Removes one question immediately when answered/dismissed/closed locally. */
	remove(questionId: string): void {
		if (!this.#pending.some((q) => q.id === questionId)) return;
		this.#apply(this.#pending.filter((q) => q.id !== questionId));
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
	 * ms ago. Concurrent calls share one request. A failed read keeps the
	 * last list and says nothing; the page's own load reports an outage.
	 */
	async refresh(maxAge = 0): Promise<void> {
		if (this.#inflight) return this.#inflight;
		if (Date.now() - this.#at < maxAge) return;
		this.#at = Date.now();
		this.#inflight = (async () => {
			try {
				// Passive: a background count must not clear an outage the page
				// it sits over has just reported.
				this.set(await listQuestions('pending', { passive: true }));
			} catch {
				// Keep the last list.
			} finally {
				this.#inflight = undefined;
			}
		})();
		return this.#inflight;
	}
}

export const pendingQuestions = new PendingQuestions();
