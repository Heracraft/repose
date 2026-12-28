import { flushSync, mount, unmount } from 'svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ToolStep } from '$lib/workspace/types';

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));

import WorkLogFold from './WorkLogFold.svelte';

const bash = (over: Partial<ToolStep>): ToolStep => ({
	id: 's',
	kind: 'bash',
	label: 'Run',
	command: 'ls',
	output: 'README.md',
	status: 'ok',
	...over
});
let app: ReturnType<typeof mount>;
function show(steps: ToolStep[], shell = false): void {
	app = mount(WorkLogFold, { target: document.body, props: { steps, shell } });
	flushSync();
}
const item = (id: string) => document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!;
const trigger = (id: string) => item(id).querySelector<HTMLButtonElement>('.step-trigger')!;

afterEach(async () => {
	await unmount(app);
	document.body.innerHTML = '';
});

describe('a ! command in the work log', () => {
	it('is a row like the agent’s, open from the start, and stays when the turn folds', () => {
		show([bash({ id: 'agent', command: 'pwd' }), bash({ id: 'mine', by_user: true })]);
		expect(item('agent')).toBeNull();
		document.querySelector<HTMLButtonElement>('.worklog-head')!.click();
		flushSync();
		expect(trigger('mine').className).toBe(trigger('agent').className);
		expect(trigger('agent').getAttribute('aria-expanded')).toBe('false');
		expect(trigger('mine').getAttribute('aria-expanded')).toBe('true');
		expect(item('mine').querySelector('pre')?.textContent).toBe('README.md');
		trigger('mine').click();
		flushSync();
		expect(item('mine').querySelector('pre')).toBeNull();
	});

	it('shows a command whole when its row cuts it', () => {
		const long = `for f in *; do\n  echo "$f"\ndone`;
		show([bash({ command: long })], true);
		expect(item('s').querySelector('.mine code')?.textContent).toBe(long);
	});

	it('is one level, the same alone as in a turn', () => {
		show([bash({})], true);
		const alone = item('s').outerHTML;
		expect(item('s').parentElement!.className).toContain('worklog-card');
		expect(item('s').querySelector('.l2-out-wrap, .l2-out-head, .bash-cmd-box')).toBeNull();
		unmount(app);
		show([bash({ id: 'agent' }), bash({ by_user: true })]);
		expect(item('s').outerHTML).toBe(alone);
	});

	it('says how it failed, once', () => {
		show([bash({ status: 'error', exit_code: 7, error_msg: 'exited with code 7' })], true);
		expect(trigger('s').textContent).toContain('7');
		expect(item('s').querySelector('.l2-err')).toBeNull();
	});

	it('says why it did not run, when there is no exit code', () => {
		show([bash({ status: 'error', output: '', error_msg: 'no such shell' })], true);
		expect(item('s').querySelector('.l2-err')?.textContent).toBe('no such shell');
	});
});

describe('copying from a ! command', () => {
	const writeText = vi.fn<(text: string) => Promise<void>>(async () => undefined);
	const button = (name: string) =>
		[...item('s').querySelectorAll('button')].find(
			(b) => (b.getAttribute('aria-label') ?? b.textContent?.trim()) === name
		);
	const caret = () => item('s').querySelector<HTMLButtonElement>('[aria-haspopup="menu"]')!;
	const menu = () => item('s').querySelector('[role="menu"]');
	const press = (el: HTMLElement) => {
		el.click();
		flushSync();
	};

	beforeEach(() => {
		writeText.mockClear();
		vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } });
	});
	afterEach(() => vi.unstubAllGlobals());

	it('copies the output from the button, and the command from its menu', () => {
		show([bash({})], true);
		press(button('Copy output')!);
		expect(writeText).toHaveBeenLastCalledWith('README.md');
		expect(menu()).toBeNull();
		press(caret());
		expect(caret().getAttribute('aria-expanded')).toBe('true');
		press(menu()!.querySelector('button')!);
		expect(writeText).toHaveBeenLastCalledWith('ls');
		expect(writeText).toHaveBeenCalledTimes(2);
		expect(menu()).toBeNull();
	});

	it('copies the command at once when nothing was printed', () => {
		show([bash({ output: '' })], true);
		expect(caret()).toBeNull();
		press(button('Copy command')!);
		expect(writeText).toHaveBeenCalledWith('ls');
	});

	it('closes the menu on Escape, which goes no further, and on a press outside', () => {
		show([bash({})], true);
		const others = vi.fn();
		window.addEventListener('keydown', others);
		press(caret());
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }));
		flushSync();
		expect(menu()).toBeNull();
		expect(others).not.toHaveBeenCalled();
		expect(document.activeElement).toBe(caret());
		window.removeEventListener('keydown', others);

		press(caret());
		document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		flushSync();
		expect(menu()).toBeNull();
	});
});
