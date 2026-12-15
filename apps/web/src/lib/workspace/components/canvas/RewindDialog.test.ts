import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';
import RewindDialog from './RewindDialog.svelte';
import type { ThreadCheckpointsResponse } from '$lib/workspace/types';

// jsdom does not implement HTMLDialogElement.prototype.showModal / close.
if (typeof HTMLDialogElement !== 'undefined') {
	HTMLDialogElement.prototype.showModal ??= function () {
		this.open = true;
	};
	HTMLDialogElement.prototype.close ??= function () {
		this.open = false;
	};
}

function makeSharedCheckpoints(): ThreadCheckpointsResponse {
	return {
		thread_id: 'th-1',
		worktree: '/repo',
		is_git_repo: true,
		is_isolated_worktree: false,
		checkpoints: [
			{ ordinal: 0, turn_index: -1, status: 'ready', files: [], additions: 0, deletions: 0 },
			{
				ordinal: 1,
				turn_index: 0,
				status: 'ready',
				files: [{ path: 'a.ts', status: 'M', additions: 4, deletions: 1 }],
				additions: 4,
				deletions: 1
			}
		]
	};
}

function mountRewind(props: {
	open?: boolean;
	turnIndex?: number;
	laterTurnsCount?: number;
	checkpoints?: ThreadCheckpointsResponse | null;
	loadingCheckpoints?: boolean;
	busy?: boolean;
	onCancel?: () => void;
	onConfirm?: (revertFiles: boolean) => void;
	onInspectDiff?: (ordinal: number) => void;
}) {
	const target = document.createElement('div');
	target.className = 'hk ws-root';
	document.body.appendChild(target);
	const onCancel = props.onCancel ?? vi.fn();
	const onConfirm = props.onConfirm ?? vi.fn();
	const comp = mount(RewindDialog, {
		target,
		props: {
			open: props.open ?? true,
			turnIndex: props.turnIndex ?? 0,
			laterTurnsCount: props.laterTurnsCount ?? 0,
			checkpoints: props.checkpoints ?? makeSharedCheckpoints(),
			loadingCheckpoints: props.loadingCheckpoints ?? false,
			busy: props.busy ?? false,
			onCancel,
			onConfirm,
			onInspectDiff: props.onInspectDiff
		}
	});
	flushSync();
	return {
		target,
		onCancel,
		onConfirm,
		cleanup() {
			unmount(comp);
			target.remove();
		}
	};
}

describe('RewindDialog (I-2339)', () => {
	it('renders via shared Dialog.svelte and stays calm by default on a shared checkout', () => {
		const { target, onConfirm, cleanup } = mountRewind({ laterTurnsCount: 2 });
		try {
			const dialog = target.querySelector<HTMLDialogElement>('dialog.hk-dialog');
			expect(dialog).not.toBeNull();
			expect(dialog?.open).toBe(true);

			// No unprompted shared-checkout alert banner before the user opts in.
			expect(target.querySelector('[role="alert"]')).toBeNull();

			const checkbox = target.querySelector<HTMLInputElement>('input[type="checkbox"]');
			expect(checkbox).not.toBeNull();
			expect(checkbox?.checked).toBe(false);

			const confirmBtn = target.querySelector<HTMLButtonElement>('footer button.hk-btn');
			expect(confirmBtn?.textContent?.trim()).toBe('Rewind');
			expect(target.querySelector('footer button.hk-btn-danger')).toBeNull();

			confirmBtn?.click();
			expect(onConfirm).toHaveBeenCalledWith(false);
		} finally {
			cleanup();
		}
	});

	it('reveals the shared-checkout warning and danger CTA only when restore files is checked', () => {
		const onInspectDiff = vi.fn();
		const { target, onConfirm, onCancel, cleanup } = mountRewind({ onInspectDiff });
		try {
			const checkbox = target.querySelector<HTMLInputElement>('input[type="checkbox"]')!;
			checkbox.click();
			flushSync();

			const alert = target.querySelector('[role="alert"]');
			expect(alert).not.toBeNull();
			expect(alert?.textContent).toContain('shares a checkout');

			const diffBtn = alert?.querySelector<HTMLButtonElement>('button.hk-banner-action');
			expect(diffBtn?.textContent?.trim()).toBe('View Turn 1 diff');

			const dangerBtn = target.querySelector<HTMLButtonElement>(
				'footer button.hk-btn-danger.hk-btn-danger--armed'
			);
			expect(dangerBtn?.textContent?.trim()).toBe('Rewind and restore files');

			dangerBtn?.click();
			expect(onConfirm).toHaveBeenCalledWith(true);

			diffBtn?.click();
			expect(onCancel).toHaveBeenCalledTimes(1);
			expect(onInspectDiff).toHaveBeenCalledWith(1);
		} finally {
			cleanup();
		}
	});

	it('shows Rewinding… on a single primary button and blocks cancel while busy', () => {
		const { target, onCancel, onConfirm, cleanup } = mountRewind({ busy: true });
		try {
			const footerButtons = [...target.querySelectorAll<HTMLButtonElement>('footer button')];
			const rewindingLabels = footerButtons.filter(
				(b) => b.textContent?.trim() === 'Rewinding…'
			);
			expect(rewindingLabels).toHaveLength(1);
			expect(rewindingLabels[0]?.getAttribute('aria-busy')).toBe('true');

			const cancelBtn = footerButtons.find((b) => b.textContent?.trim() === 'Cancel');
			cancelBtn?.click();
			rewindingLabels[0]?.click();
			expect(onCancel).not.toHaveBeenCalled();
			expect(onConfirm).not.toHaveBeenCalled();
		} finally {
			cleanup();
		}
	});

	it('omits file-restore controls when no checkpoint is available', () => {
		const { target, cleanup } = mountRewind({
			checkpoints: {
				thread_id: 'th-1',
				worktree: '/tmp/notes',
				is_git_repo: false,
				is_isolated_worktree: false,
				checkpoints: []
			}
		});
		try {
			expect(target.querySelector('input[type="checkbox"]')).toBeNull();
			expect(target.querySelector('[role="alert"]')).toBeNull();
			expect(target.textContent).toContain('Files stay unchanged.');
		} finally {
			cleanup();
		}
	});

	it('keeps RewindDialog and GitShipControl on shared Dialog primitives', () => {
		const rewindSrc = readFileSync(
			join(import.meta.dirname, 'RewindDialog.svelte'),
			'utf8'
		);
		const shipSrc = readFileSync(
			join(import.meta.dirname, '../shell/GitShipControl.svelte'),
			'utf8'
		);
		expect(rewindSrc).toContain("import ConfirmDialog from '$lib/components/ConfirmDialog.svelte'");
		expect(rewindSrc).not.toContain('rw-scrim');
		expect(shipSrc).toContain("import Dialog from '$lib/components/Dialog.svelte'");
		expect(shipSrc).not.toContain('gsc-scrim');
	});
});
