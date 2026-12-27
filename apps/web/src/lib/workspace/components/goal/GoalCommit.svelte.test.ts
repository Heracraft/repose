import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { CommitProof } from '$lib/workspace/goals';
import GoalCommit from './GoalCommit.svelte';

const NOW = Date.parse('2026-12-24T15:00:00Z');

const MULTI_FILE_PATCH = `diff --git a/lib/ledger.js b/lib/ledger.js
index 1111111..2222222 100644
--- a/lib/ledger.js
+++ b/lib/ledger.js
@@ -1,3 +1,4 @@
 import fs from 'node:fs';
-export function computeTotal(amount) {
+export function computeTotalCents(amount) {
+  return Math.round(amount * 100);
 }
diff --git a/server.js b/server.js
index 3333333..4444444 100644
--- a/server.js
+++ b/server.js
@@ -10,2 +10,2 @@
-const port = 3000;
+const port = 5850;
 app.listen(port);
`;

const SAMPLE_COMMIT: CommitProof = {
	sha: '270055a99bcdef',
	subject: 'fix(backend): cent-accurate arithmetic',
	author_time: '2026-12-24T14:00:00Z',
	files: [
		{ path: 'lib/ledger.js', additions: 2, deletions: 1 },
		{ path: 'server.js', additions: 1, deletions: 1 }
	],
	additions: 3,
	deletions: 2,
	patch: MULTI_FILE_PATCH
};

describe('GoalCommit', () => {
	let app: ReturnType<typeof mount> | undefined;
	afterEach(() => {
		if (app) void unmount(app);
		app = undefined;
		document.body.innerHTML = '';
		vi.restoreAllMocks();
	});

	it('renders syntax-highlighted gutter-stripe accordion cards, word diffs, and Unified/Split + Wrap controls', async () => {
		app = mount(GoalCommit, {
			target: document.body,
			props: {
				sha: SAMPLE_COMMIT.sha,
				nowMs: NOW,
				load: async () => SAMPLE_COMMIT
			}
		});

		await vi.waitFor(() => {
			flushSync();
			expect(document.querySelectorAll('[data-testid="goal-diff-file-card"]').length).toBe(2);
		});

		// Shows clickable file navigation rows and per-file accordion cards.
		const jumps = document.querySelectorAll<HTMLButtonElement>('[data-testid="goal-diff-file-jump"]');
		expect(jumps).toHaveLength(2);
		expect(jumps[0].textContent).toContain('lib/');
		expect(jumps[0].textContent).toContain('ledger.js');

		// Renders intra-line word-diff <mark> spans and calm .ws-diff-code containers.
		expect(document.querySelectorAll('.ws-diff-code').length).toBe(2);
		expect(document.querySelectorAll('mark.ws-diff-word-add, mark.ws-diff-word-del').length).toBeGreaterThan(0);

		// Switches between Unified and Split diff layouts via GoalHead segmented control.
		const splitTab = [...document.querySelectorAll<HTMLButtonElement>('button[role="tab"]')].find(
			(b) => b.textContent?.trim() === 'Split'
		)!;
		expect(splitTab).toBeTruthy();
		splitTab.click();
		flushSync();
		expect(document.querySelectorAll('.gc-s-row').length).toBeGreaterThan(0);

		// Toggles Wrap via GoalHead button.
		const wrapBtn = document.querySelector<HTMLButtonElement>('[data-testid="goal-diff-wrap"]')!;
		expect(wrapBtn.getAttribute('aria-pressed')).toBe('true');
		wrapBtn.click();
		flushSync();
		expect(wrapBtn.getAttribute('aria-pressed')).toBe('false');

		// Collapses and expands all file cards cleanly.
		const toggleAll = document.querySelector<HTMLButtonElement>('[data-testid="goal-diff-toggle-all"]')!;
		expect(toggleAll.textContent?.trim()).toBe('Collapse all');
		toggleAll.click();
		flushSync();
		expect(document.querySelectorAll('.ws-diff-code').length).toBe(0);
		expect(toggleAll.textContent?.trim()).toBe('Expand all');
		toggleAll.click();
		flushSync();
		expect(document.querySelectorAll('.ws-diff-code').length).toBe(2);
	});

	it('renders truncated mid-hunk patches safely without throwing', async () => {
		const truncatedPatch = `diff --git a/big.js b/big.js
--- a/big.js
+++ b/big.js
@@ -1,20 +1,25 @@
 const a = 1;
-const b = 2;
+const b = 3;`;

		app = mount(GoalCommit, {
			target: document.body,
			props: {
				sha: 'abc1234',
				nowMs: NOW,
				load: async () => ({
					sha: 'abc1234',
					subject: 'large patch',
					files: [{ path: 'big.js', additions: 1, deletions: 1 }],
					additions: 1,
					deletions: 1,
					patch: truncatedPatch,
					truncated: true
				})
			}
		});

		await vi.waitFor(() => {
			flushSync();
			expect(document.querySelectorAll('[data-testid="goal-diff-file-card"]').length).toBe(1);
		});
		expect(document.body.textContent).toContain('const b = 3;');
		expect(document.body.textContent).toContain('The commit is longer than this.');
	});
});
