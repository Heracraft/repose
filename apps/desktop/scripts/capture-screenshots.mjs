#!/usr/bin/env node
import { createRequire } from 'node:module';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const desktopRoot = path.resolve(__dirname, '..');
const webRoot = path.resolve(desktopRoot, '../web');

const webRequire = createRequire(path.join(webRoot, 'package.json'));
const { _electron: electron } = webRequire('@playwright/test');

const electronBin = path.join(desktopRoot, 'node_modules/electron/dist/electron');

async function waitForFonts(page) {
	await page.evaluate(async () => {
		if (document.fonts && document.fonts.ready) {
			await document.fonts.ready;
		}
	});
}

async function run() {
	const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'repose-desktop-shots-'));
	const consoleErrors = [];
	const pageErrors = [];

	const electronApp = await electron.launch({
		executablePath: electronBin,
		args: [
			desktopRoot,
			'--no-sandbox',
			'--disable-gpu-sandbox',
			`--user-data-dir=${userDataDir}`,
			'--mode',
			'demo',
			'--allow-multiple'
		],
		env: {
			...process.env,
			REPOSE_DESKTOP_MODE: 'demo',
			REPOSE_DESKTOP_HEADLESS: '1',
			REPOSE_DESKTOP_NO_TRAY: '1',
			REPOSE_DESKTOP_ALLOW_MULTIPLE: '1',
			REPOSE_DESKTOP_WIDTH: '1440',
			REPOSE_DESKTOP_HEIGHT: '900'
		}
	});

	try {
		const page = await electronApp.firstWindow();
		page.on('console', (msg) => {
			if (msg.type() === 'error') consoleErrors.push(msg.text());
		});
		page.on('pageerror', (err) => {
			pageErrors.push(err.message);
		});

		await page.setViewportSize({ width: 1440, height: 900 });
		await page.locator('.ws-shell').waitFor({ state: 'visible', timeout: 20_000 });
		await page.locator('text=Build native desktop sidecar daemon').first().waitFor({
			state: 'visible',
			timeout: 20_000
		});
		await waitForFonts(page);
		await page.waitForTimeout(400);

		// Verify Preview button is completely absent in Desktop mode.
		const previewBtnCount = await page.locator('.inspector-seg button:has-text("Preview")').count();
		if (previewBtnCount !== 0) {
			throw new Error(`Expected 0 Preview buttons in Desktop mode, found ${previewBtnCount}`);
		}

		// Verify fonts loaded.
		const loadedFonts = await page.evaluate(() => {
			const families = new Set();
			for (const f of document.fonts) {
				if (f.status === 'loaded') families.add(f.family.replace(/['"]/g, ''));
			}
			return Array.from(families);
		});

		// 1. Dark theme (1440x900)
		await page.evaluate(() => {
			localStorage.setItem('hk-theme', 'dark');
			document.documentElement.dataset.theme = 'dark';
		});
		await page.waitForTimeout(250);
		await page.screenshot({ path: '/tmp/electron-v1-dark.png' });

		// 2. Light theme (1440x900)
		await page.evaluate(() => {
			localStorage.setItem('hk-theme', 'light');
			document.documentElement.dataset.theme = 'light';
		});
		await page.waitForTimeout(250);
		await page.screenshot({ path: '/tmp/electron-v1-light.png' });

		// Switch back to dark for palette & machine shots
		await page.evaluate(() => {
			localStorage.setItem('hk-theme', 'dark');
			document.documentElement.dataset.theme = 'dark';
		});
		await page.waitForTimeout(200);

		// 3. Command Palette (⌘K / Ctrl+K)
		await page.keyboard.press('Control+k');
		await page.locator('.ws-palette-backdrop').waitFor({ state: 'visible', timeout: 5000 });
		await page.waitForTimeout(250);
		await page.screenshot({ path: '/tmp/electron-v1-palette.png' });
		await page.keyboard.press('Escape');
		await page.waitForTimeout(200);

		// 4. Machine Inspector (Overview tab showing Local tunnels + Chrome bridge + Open locally)
		await page.locator('.inspector-seg button[aria-label="Machine"]').click();
		await page.locator('.mi-desktop-section').first().waitFor({ state: 'visible', timeout: 5000 });
		await page.waitForTimeout(300);
		await page.screenshot({ path: '/tmp/electron-v1-machine.png' });
		// Close Machine inspector before compact capture
		await page.locator('.mi-header button[aria-label="Close panel"]').click();
		await page.waitForTimeout(200);

		// 5. Compact 390x844
		const win = await electronApp.browserWindow(page);
		await win.evaluate((w) => w.setContentSize(390, 844));
		await page.setViewportSize({ width: 390, height: 844 });
		await page.waitForTimeout(350);
		await page.screenshot({ path: '/tmp/electron-v1-compact.png' });

		console.log(
			JSON.stringify(
				{
					ok: true,
					preview_buttons_in_desktop: previewBtnCount,
					loaded_fonts: loadedFonts,
					console_errors: consoleErrors,
					page_errors: pageErrors,
					screenshots: [
						'/tmp/electron-v1-dark.png',
						'/tmp/electron-v1-light.png',
						'/tmp/electron-v1-palette.png',
						'/tmp/electron-v1-machine.png',
						'/tmp/electron-v1-compact.png'
					]
				},
				null,
				2
			)
		);

		if (pageErrors.length > 0 || consoleErrors.length > 0) {
			process.exitCode = 1;
		}
	} finally {
		await electronApp.close();
		fs.rmSync(userDataDir, { recursive: true, force: true });
	}
}

run().catch((err) => {
	console.error(err);
	process.exit(1);
});
