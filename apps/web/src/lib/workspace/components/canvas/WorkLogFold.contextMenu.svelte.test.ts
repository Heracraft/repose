import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
	resolveContextMenuTarget,
	type ContextMenuEntry,
	type ContextMenuItem
} from '$lib/workspace/contextMenu.svelte';
import { workspaceStore } from '$lib/workspace/store.svelte';
import type { ThreadSummary, ToolStep } from '$lib/workspace/types';

vi.mock('$env/dynamic/public', () => ({ env: {} }));
vi.mock('$lib/auth.svelte', () => ({ getAccessToken: vi.fn(async () => 'jwt') }));
vi.mock('$lib/workspace/featureFlags', () => ({ isWorkspaceFeatureEnabled: () => true }));

import WorkLogFold from './WorkLogFold.svelte';

const step = (over: Partial<ToolStep>): ToolStep => ({
	id: 's',
	kind: 'bash',
	label: 'Run',
	status: 'ok',
	...over
});

let app: ReturnType<typeof mount>;
const writeText = vi.fn(async () => {});

function show(steps: ToolStep[]): void {
	vi.stubGlobal('navigator', { clipboard: { writeText } });
	app = mount(WorkLogFold, { target: document.body, props: { steps, machine: 'm1' } });
	flushSync();
	document.querySelector<HTMLButtonElement>('.worklog-head')?.click();
	flushSync();
}

function menuOn(stepId: string): ContextMenuEntry[] | null {
	const el = document.querySelector(`[data-step-id="${stepId}"] .step-trigger`);
	if (!el) throw new Error(`no step ${stepId}`);
	const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 });
	Object.defineProperty(event, 'target', { value: el });
	return resolveContextMenuTarget(event)?.entries ?? null;
}
const ids = (entries: readonly ContextMenuEntry[] | null) =>
	(entries ?? []).flatMap((entry) => (entry.type === 'item' ? [entry.id] : []));
const pick = (entries: readonly ContextMenuEntry[] | null, id: string) =>
	(entries ?? []).find((e): e is ContextMenuItem => e.type === 'item' && e.id === id)!;

afterEach(async () => {
	await unmount(app);
	document.body.innerHTML = '';
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
	vi.clearAllMocks();
});

describe('WorkLogFold right-click menu', () => {
	it('copies a command and its output', () => {
		show([
			step({ id: 'cmd', command: 'pnpm test', output: '12 passed' }),
			step({ id: 'quiet', command: 'true' })
		]);
		const entries = menuOn('cmd');
		expect(ids(entries)).toEqual(expect.arrayContaining(['copy-command', 'copy-output']));
		void pick(entries, 'copy-command').run();
		expect(writeText).toHaveBeenLastCalledWith('pnpm test');
		void pick(entries, 'copy-output').run();
		expect(writeText).toHaveBeenLastCalledWith('12 passed');
	});

	it('opens a file step at its lines, under the file name', () => {
		const openFile = vi.spyOn(workspaceStore, 'openFile').mockImplementation(() => {});
		show([
			step({ id: 'read', kind: 'read', label: 'Read', file_path: '/repo/src/app.ts', start_line: 4, end_line: 9 }),
			step({ id: 'other', command: 'ls', output: 'a' })
		]);
		const entries = menuOn('read');
		expect(entries?.[0]).toEqual({ type: 'header', label: 'app.ts' });
		expect(ids(entries)).toEqual(['open-file', 'copy-path']);
		void pick(entries, 'open-file').run();
		expect(openFile).toHaveBeenCalledWith(
			'/repo/src/app.ts',
			expect.objectContaining({ startLine: 4, endLine: 9 })
		);
		void pick(entries, 'copy-path').run();
		expect(writeText).toHaveBeenLastCalledWith('/repo/src/app.ts');
	});

	it('opens a delegated thread beside or in the centre, and stops it while it works', () => {
		vi.spyOn(workspaceStore, 'threads', 'get').mockReturnValue([
			{ id: 'child', machine: 'm1', title: 'Worker', status: 'working', turn_count: 1 } as ThreadSummary
		]);
		const side = vi.spyOn(workspaceStore, 'openSideThread').mockImplementation(() => {});
		const centre = vi.spyOn(workspaceStore, 'selectThread').mockImplementation(async () => {});
		show([
			step({ id: 'sub', kind: 'subagent', label: 'Delegate', thread_id: 'child', output: 'done' }),
			step({ id: 'other', command: 'ls', output: 'a' })
		]);
		const entries = menuOn('sub');
		expect(ids(entries)).toEqual(['open-split', 'open-centre', 'copy-result', 'stop']);
		void pick(entries, 'open-split').run();
		expect(side).toHaveBeenCalledWith('m1', 'child');
		void pick(entries, 'open-centre').run();
		expect(centre).toHaveBeenCalledWith('m1', 'child');
	});

	it('has no menu on a thinking step or a step with one action', () => {
		show([
			step({ id: 'think', kind: 'think', label: 'Thinking', detail: 'hmm' }),
			step({ id: 'quiet', kind: 'other', label: 'Note' })
		]);
		expect(menuOn('think')).toBeNull();
		expect(menuOn('quiet')).toBeNull();
	});
});
