// Machine on a project's Overview and its Usage tab (DECISIONS I-492,
// I-841): the size spelled out, and the minute samples drawn from GET
// /projects/:id/samples.
import { test, expect } from '@playwright/test';
import {
	signIn,
	createProject,
	apiURLFromEnv,
	cleanSlate,
	setCores,
	setBilling,
	resetBilling
} from './helpers';

cleanSlate();

test.beforeEach(async ({ page }) => {
	await signIn(page);
});

test('the status line says what the size gives and the machine card reads memory and disk', async ({
	page
}) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'machine-card-app',
		remote_url: 'github.com/heracraft/machine-card-app',
		class: 'small'
	});
	await page.goto(`/projects/${p.id}`);
	await expect(page.getByTestId('project-class')).toHaveText('small');
	await expect(page.getByText('1 core', { exact: true })).toBeVisible();
	const card = page.getByTestId('machine-card');
	// The newest sample's memory, of the size's 4 GB.
	await expect(card.getByRole('meter', { name: 'Memory in use' })).toHaveAttribute(
		'aria-valuetext',
		/ of 4 GB$/
	);
	await expect(card.getByRole('meter', { name: 'Disk' })).toBeVisible();
});

test('usage draws the samples and switches window', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'usage-app',
		remote_url: 'github.com/heracraft/usage-app',
		class: 'large'
	});
	const asked: string[] = [];
	page.on('request', (r) => {
		if (r.url().includes('/samples')) asked.push(new URL(r.url()).searchParams.get('window') ?? '');
	});
	await page.goto(`/projects/${p.id}/usage`);
	const card = page.getByTestId('usage-card');
	await expect(card.getByTestId('chart-cpu')).toBeVisible();
	await expect(card.getByTestId('chart-memory')).toContainText('3.6 GB');
	await expect(card.getByTestId('chart-waiting-for-a-core')).toContainText('62%');
	await expect(card.getByTestId('chart-waiting-for-the-server')).toContainText('2%');
	// The processes are folded until opened.
	await expect(card.getByRole('cell', { name: 'cc1plus' })).toBeHidden();
	await card.getByText('Busiest processes').click();
	await expect(card.getByRole('cell', { name: 'cc1plus' })).toBeVisible();
	// The fake's fleet lends idle cores, so the CPU chart marks the
	// size's own under its ceiling (I-1902).
	await expect(card.getByTestId('chart-cpu').getByTestId('chart-mark')).toHaveCount(1);

	// The arrow keys read one point.
	const cpuTip = card.getByTestId('chart-cpu').getByTestId('chart-tip');
	await expect(cpuTip).toHaveCount(0);
	await card.getByTestId('chart-cpu').locator('svg').focus();
	await page.keyboard.press('ArrowLeft');
	await expect(cpuTip).toBeVisible();

	await card.getByRole('button', { name: 'Day' }).click();
	await expect(card.getByRole('button', { name: 'Day' })).toHaveAttribute('aria-pressed', 'true');
	await expect.poll(() => asked).toContain('24h');
	await expect(card.getByText('24 hours ago').first()).toBeVisible();
});

// A machine bursting above its size's cores carries a burst tag beside
// its state, the size stays as it is, and one within its size has none
// (DECISIONS I-1902).
test('a burst tag shows only while the machine bursts', async ({ page }) => {
	const busy = await createProject(apiURLFromEnv(), {
		name: 'burst-app',
		remote_url: 'github.com/heracraft/burst-app',
		class: 'large'
	});
	await setCores(busy.id, [...Array(59).fill(0.3), 5.9]);
	await page.goto(`/projects/${busy.id}`);
	await expect(page.getByTestId('project-burst')).toBeVisible();
	await expect(page.getByTestId('project-class')).toHaveText('large');

	const calm = await createProject(apiURLFromEnv(), {
		name: 'calm-app',
		remote_url: 'github.com/heracraft/calm-app',
		class: 'large'
	});
	await setCores(calm.id, Array(60).fill(1.9));
	await page.goto(`/projects/${calm.id}`);
	await expect(page.getByTestId('project-state')).toBeVisible();
	await expect(page.getByTestId('project-burst')).toHaveCount(0);
});

// The plan's burst this month is a meter on Usage; used up, the meter
// gives way to the size the machines are back on, and the tag goes, as
// the api holds every machine at its size (I-1128, I-1902). A machine
// that bursts most of the hour is pointed at the next size up.
test('usage shows the burst left, and when it is used up', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'allowance-app',
		remote_url: 'github.com/heracraft/allowance-app',
		class: 'large'
	});
	await setCores(p.id, Array(60).fill(5.9));
	await setBilling({ mode: 'active', plan: 'plus', burst_core_hours: 19 });
	try {
		await page.goto(`/projects/${p.id}/usage`);
		// The bar holds what is left, as its sentence says: 31 of 50.
		const meter = page.getByTestId('burst-allowance').getByRole('meter');
		await expect(meter).toHaveAttribute('aria-valuenow', '31');
		await expect(meter).toHaveAttribute('aria-valuemax', '50');
		await expect(page.getByTestId('burst-next-size').getByRole('link')).toBeVisible();
		await expect(page.getByTestId('project-burst')).toBeVisible();

		await setBilling({ burst_core_hours: 50 });
		await page.reload();
		await expect(page.getByTestId('burst-used-up')).toBeVisible();
		await expect(page.getByTestId('project-burst')).toHaveCount(0);
	} finally {
		await resetBilling();
	}
});

test('a stopped machine has no samples to draw', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'usage-stopped-app',
		remote_url: 'github.com/heracraft/usage-stopped-app'
	});
	await page.goto(`/projects/${p.id}`);
	await page.getByRole('button', { name: 'Stop', exact: true }).click();
	await expect(page.getByTestId('project-state')).toHaveText('stopped', { timeout: 10_000 });
	// The header and its poll stay as the tab changes, so Usage reads the
	// state the Stop left.
	await page
		.getByRole('navigation', { name: 'Project' })
		.getByRole('link', { name: 'Usage' })
		.click();
	await page.getByTestId('usage-card').getByRole('button', { name: 'Week' }).click();
	await expect(page.getByTestId('usage-not-running')).toBeVisible();
	await expect(page.getByTestId('chart-cpu')).toHaveCount(0);
});

// The empty state asserted a cause nobody had checked: a machine started
// a moment ago hit it while the status line above read "running · up 0m".
test('a running machine with nothing reported yet does not claim it was off', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'usage-fresh',
		remote_url: 'github.com/h/usage-fresh'
	});
	await page.goto(`/projects/${p.id}/usage`);
	await expect(page.getByTestId('project-state')).toContainText('running');
	const usage = page.getByRole('region', { name: 'Usage' });
	// Charts, or the empty row for a machine that is running.
	await expect(usage.locator('.charts, [data-testid="usage-none-yet"]')).toBeVisible();
	await expect(usage.getByTestId('usage-not-running')).toHaveCount(0);
});

// Two by two from a 640px column: at 1440 the four charts make two rows.
test('the four charts sit two by two at 1440 and in one column at 390', async ({ page }) => {
	const p = await createProject(apiURLFromEnv(), {
		name: 'usage-grid',
		remote_url: 'github.com/h/usage-grid'
	});
	for (const [width, cols] of [
		[1440, 2],
		[390, 1]
	] as const) {
		await page.setViewportSize({ width, height: 900 });
		await page.goto(`/projects/${p.id}/usage`);
		await expect(page.getByTestId('chart-cpu')).toBeVisible();
		const xs = new Set<number>();
		for (const id of [
			'chart-cpu',
			'chart-memory',
			'chart-waiting-for-a-core',
			'chart-waiting-for-the-server'
		])
			xs.add(Math.round((await page.getByTestId(id).boundingBox())!.x));
		expect(xs.size, `at ${width}`).toBe(cols);
	}
});
