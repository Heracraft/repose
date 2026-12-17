import { expect, test } from '@playwright/test';
import {
	apiGet,
	apiURLFromEnv,
	cleanSlate,
	createProject,
	pruneProjects,
	resetBilling,
	setBilling,
	setResting,
	signIn
} from './helpers';

cleanSlate();

test.describe('Freeze-on-Swap end-to-end (Dashboard + Workspace)', () => {
	test.afterEach(async () => {
		await resetBilling();
		await pruneProjects(apiURLFromEnv());
	});

	test('Solo user swaps between running and frozen machines on /projects, /projects/[id], and /workspace', async ({
		page
	}) => {
		const apiURL = apiURLFromEnv();
		await pruneProjects(apiURL);
		await signIn(page);
		await page.evaluate(() => {
			localStorage.setItem('repose-onboarding', JSON.stringify({ walkthrough: true, nudge: true }));
		});

		// Create two large machines while billing is off, then freeze repo-b and enable Solo (8 GB).
		const repoA = await createProject(apiURL, {
			name: 'repo-a',
			remote_url: 'github.com/heracraft/repo-a',
			class: 'large'
		});
		const repoB = await createProject(apiURL, {
			name: 'repo-b',
			remote_url: 'github.com/heracraft/repo-b',
			class: 'large'
		});
		await setResting(repoB.id, 15, 'frozen');
		await setBilling({ mode: 'active', plan: 'solo' });

		// 1. Dashboard /projects: clicking Wake on frozen repo-b hits plan_limit and offers Freeze repo-a & open repo-b.
		await page.setViewportSize({ width: 1440, height: 900 });
		await page.goto('/projects');

		const wakeBtnB = page.getByRole('button', { name: `Wake ${repoB.name}` });
		await expect(wakeBtnB).toBeVisible();
		await wakeBtnB.click();

		const swapBtnProjects = page.getByRole('button', {
			name: `Freeze ${repoA.slug} & open ${repoB.slug}`
		});
		await expect(swapBtnProjects).toBeVisible();

		// Click Freeze repo-a & open repo-b and verify live API state swapped cleanly.
		await swapBtnProjects.click();
		await expect(swapBtnProjects).toBeHidden();

		const afterFirstSwap = await apiGet<
			Array<{ id: string; slug: string; resting?: { tier?: string } | null }>
		>('/projects');
		const pA1 = afterFirstSwap.find((p) => p.id === repoA.id);
		const pB1 = afterFirstSwap.find((p) => p.id === repoB.id);
		expect(pA1?.resting?.tier).toBe('frozen');
		expect(pB1?.resting ?? null).toBeNull();

		// 2. Dashboard /projects/[id] (ProjectFrame): opening frozen repo-a and clicking Wake offers Freeze repo-b & open repo-a.
		await page.goto(`/projects/${repoA.id}`);
		const wakeBtnFrame = page.getByRole('button', { name: 'Wake' }).first();
		await expect(wakeBtnFrame).toBeVisible();
		await wakeBtnFrame.click();

		const swapBtnFrame = page.getByRole('button', {
			name: `Freeze ${repoB.slug} & open ${repoA.slug}`
		});
		await expect(swapBtnFrame).toBeVisible();
		await swapBtnFrame.click();
		await expect(swapBtnFrame).toBeHidden();

		const afterSecondSwap = await apiGet<
			Array<{ id: string; slug: string; resting?: { tier?: string } | null }>
		>('/projects');
		const pA2 = afterSecondSwap.find((p) => p.id === repoA.id);
		const pB2 = afterSecondSwap.find((p) => p.id === repoB.id);
		expect(pA2?.resting ?? null).toBeNull();
		expect(pB2?.resting?.tier).toBe('frozen');

		// 3. Workspace /workspace/[slug]: opening frozen repo-b shows the monochrome-first Freeze-on-Swap card.
		await page.goto(`/workspace/${repoB.slug}`);

		// Wait for the frozen banner's Wake button and click it to trigger plan_limit -> Freeze-on-Swap.
		const wakeWorkspaceBtn = page.getByRole('button', { name: 'Wake', exact: true });
		await expect(wakeWorkspaceBtn).toBeVisible({ timeout: 10000 });
		await wakeWorkspaceBtn.click();

		const swapBtnWorkspace = page.getByRole('button', {
			name: `Freeze ${repoA.slug} & open ${repoB.slug}`
		});
		await expect(swapBtnWorkspace).toBeVisible({ timeout: 10000 });

		// Click Freeze repo-a & open repo-b in Workspace and verify live API state swapped cleanly.
		await swapBtnWorkspace.click();
		await expect(swapBtnWorkspace).toBeHidden({ timeout: 10000 });

		const afterWorkspaceSwap = await apiGet<
			Array<{ id: string; slug: string; resting?: { tier?: string } | null }>
		>('/projects');
		const pA3 = afterWorkspaceSwap.find((p) => p.id === repoA.id);
		const pB3 = afterWorkspaceSwap.find((p) => p.id === repoB.id);
		expect(pA3?.resting?.tier).toBe('frozen');
		expect(pB3?.resting ?? null).toBeNull();
	});
});
