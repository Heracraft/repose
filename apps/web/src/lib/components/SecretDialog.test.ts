import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import SecretDialog from './SecretDialog.svelte';

// jsdom does not implement HTMLDialogElement.prototype.showModal / close.
if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

function walkSvelte(dir: string): string[] {
	const out: string[] = [];
	for (const entry of readdirSync(dir, { withFileTypes: true })) {
		const full = join(dir, entry.name);
		if (entry.isDirectory()) out.push(...walkSvelte(full));
		else if (entry.name.endsWith('.svelte')) out.push(full);
	}
	return out;
}

describe('SecretDialog password manager ignore attributes (ENG-383)', () => {
	it('marks the form, name input and value input to ignore Bitwarden and other password managers', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const comp = mount(SecretDialog, {
			target,
			props: {
				open: true,
				mode: 'add',
				onsave: vi.fn().mockResolvedValue(undefined),
				onclose: vi.fn()
			}
		});
		flushSync();

		const form = target.querySelector('form');
		expect(form?.getAttribute('autocomplete')).toBe('off');

		const nameInput = target.querySelector<HTMLInputElement>('input.sdlg-name-input');
		expect(nameInput).not.toBeNull();
		expect(nameInput?.getAttribute('autocomplete')).toBe('off');
		expect(nameInput?.hasAttribute('data-bwignore')).toBe(true);
		expect(nameInput?.hasAttribute('data-1p-ignore')).toBe(true);
		expect(nameInput?.getAttribute('data-lpignore')).toBe('true');
		expect(nameInput?.getAttribute('data-form-type')).toBe('other');

		const valueInput = target.querySelector<HTMLInputElement>('input.sdlg-value');
		expect(valueInput).not.toBeNull();
		expect(valueInput?.getAttribute('type')).toBe('password');
		expect(valueInput?.getAttribute('autocomplete')).toBe('off');
		expect(valueInput?.hasAttribute('data-bwignore')).toBe(true);
		expect(valueInput?.hasAttribute('data-1p-ignore')).toBe(true);
		expect(valueInput?.getAttribute('data-lpignore')).toBe('true');
		expect(valueInput?.getAttribute('data-form-type')).toBe('other');

		unmount(comp);
		target.remove();
	});

	it('ensures every password-type secret/token input in apps/web/src carries data-bwignore and autocomplete="off"', () => {
		const srcDir = join(process.cwd(), 'src');
		const files = walkSvelte(srcDir);
		const checked: string[] = [];
		const missing: string[] = [];

		for (const file of files) {
			const src = readFileSync(file, 'utf8');
			// Match every <input ...> tag whose type uses 'password'.
			const inputs = src.match(/<input\b[\s\S]*?>/g) ?? [];
			for (const tag of inputs) {
				if (!/type\s*=\s*(?:"password"|'password'|\{[^}]*password[^}]*\})/.test(tag)) continue;
				checked.push(file);
				const req = [
					'data-bwignore',
					'data-1p-ignore',
					'data-lpignore="true"',
					'data-form-type="other"',
					'autocomplete="off"'
				];
				for (const attr of req) {
					if (!tag.includes(attr)) missing.push(`${file}: missing ${attr}`);
				}
			}
		}

		// SecretDialog, connectors/[name], connectors/connect/[kind], settings/notifications.
		expect(checked.length).toBeGreaterThanOrEqual(4);
		expect(missing).toEqual([]);
	});

	it('normalizes hyphenated and spaced secret names to uppercase underscores', async () => {
		const onsave = vi.fn().mockResolvedValue(undefined);
		const target = document.createElement('div');
		document.body.appendChild(target);
		const comp = mount(SecretDialog, {
			target,
			props: {
				open: true,
				mode: 'add',
				onsave,
				onclose: vi.fn()
			}
		});
		flushSync();

		const nameInput = target.querySelector<HTMLInputElement>('input.sdlg-name-input')!;
		nameInput.value = 'neon-founder';
		nameInput.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();
		expect(target.textContent).toContain('Saved as NEON_FOUNDER');

		const valueInput = target.querySelector<HTMLInputElement>('input.sdlg-value')!;
		valueInput.value = 'secret-val';
		valueInput.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		const form = target.querySelector('form')!;
		form.dispatchEvent(new Event('submit', { cancelable: true }));
		await Promise.resolve();

		expect(onsave).toHaveBeenCalledWith('NEON_FOUNDER', expect.any(String));

		unmount(comp);
		target.remove();
	});
});
