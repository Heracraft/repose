import type {
	GitBranchesResponse,
	GitShipAction,
	GitState,
	ThreadCheckpointsResponse,
	TurnCheckpoint
} from './types';

export interface RewindAvailability {
	checkpointReady: boolean;
	isGitRepo: boolean;
	isIsolatedWorktree: boolean;
	sharedCheckoutWarning: boolean;
	disabledReason: string | null;
	targetCheckpoint?: TurnCheckpoint;
}

/**
 * Validates that a URL is an http/https URL with a non-empty host before rendering
 * it in an anchor href (blocking javascript:, data:, or non-URL strings).
 */
export function safeHttpUrl(raw?: string | null): string | null {
	const trimmed = (raw ?? '').trim();
	if (!trimmed) return null;
	try {
		const u = new URL(trimmed);
		if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.host) {
			return null;
		}
		return u.toString();
	} catch {
		return null;
	}
}

/**
 * Evaluates whether "Revert files too" is available for rewinding before `turnIndex`
 * (which restores hidden checkpoint ordinal `turnIndex`).
 */
export function evaluateRewindAvailability(
	info: ThreadCheckpointsResponse | null | undefined,
	turnIndex: number
): RewindAvailability {
	if (!info || !info.is_git_repo) {
		return {
			checkpointReady: false,
			isGitRepo: false,
			isIsolatedWorktree: false,
			sharedCheckoutWarning: false,
			disabledReason: 'File checkpoints require a Git repository.'
		};
	}
	const target = info.checkpoints.find((cp) => cp.ordinal === turnIndex);
	if (!target || target.status !== 'ready') {
		return {
			checkpointReady: false,
			isGitRepo: true,
			isIsolatedWorktree: info.is_isolated_worktree,
			sharedCheckoutWarning: false,
			disabledReason: 'No file checkpoint recorded before this message.'
		};
	}
	return {
		checkpointReady: true,
		isGitRepo: true,
		isIsolatedWorktree: info.is_isolated_worktree,
		sharedCheckoutWarning: !info.is_isolated_worktree,
		disabledReason: null,
		targetCheckpoint: target
	};
}

/**
 * Re-hydrates the composer with a rewound prompt, preserving any draft the user
 * had already started typing.
 */
export function mergeRewoundPrompt(existingDraft: string, rewoundPrompt: string): string {
	const existing = existingDraft.trim();
	const rewound = rewoundPrompt.trim();
	if (!rewound) return existingDraft;
	if (!existing) return rewound;
	if (existing === rewound) return rewound;
	return `${rewound}\n\n${existing}`;
}

/**
 * Middle-truncates long branch names while keeping the prefix and trailing tokens legible.
 */
export function middleTruncateBranch(name: string, maxLen = 28): string {
	const trimmed = name.trim();
	if (trimmed.length <= maxLen) return trimmed;
	if (maxLen < 6) return trimmed.slice(0, maxLen);
	const keep = maxLen - 1;
	const head = Math.ceil(keep * 0.45);
	const tail = Math.floor(keep * 0.55);
	return `${trimmed.slice(0, head)}…${trimmed.slice(trimmed.length - tail)}`;
}

/**
 * Sanitizes free-form text typed in the branch combobox into a valid Git branch name.
 */
export function sanitizeBranchInput(raw: string): string {
	const cleaned = raw
		.trim()
		.toLowerCase()
		.replace(/\s+/g, '-')
		.replace(/[^a-z0-9._/-]+/g, '-')
		.replace(/\/+/g, '/')
		.replace(/\.{2,}/g, '.')
		.replace(/-+/g, '-')
		.replace(/^[-/.]+|[-/.]+$/g, '');
	if (!cleaned || cleaned === '@' || cleaned.toUpperCase() === 'HEAD') return '';
	if (cleaned.startsWith('refs/')) return cleaned.replace(/^refs\/+/, '');
	if (cleaned.endsWith('.lock')) return cleaned.slice(0, -5).replace(/[-/.]+$/, '');
	return cleaned.slice(0, 100);
}

export interface GitChangeSummary {
	additions: number;
	deletions: number;
	fileCount: number;
	dirty: boolean;
}

export function summarizeGitChanges(gitState: GitState | undefined): GitChangeSummary {
	const files = gitState?.files ?? [];
	const seen = new Set<string>();
	let additions = 0;
	let deletions = 0;
	for (const f of files) {
		seen.add(f.path);
		additions += f.additions || 0;
		deletions += f.deletions || 0;
	}
	return {
		additions,
		deletions,
		fileCount: seen.size,
		dirty: seen.size > 0
	};
}

export interface ShipCTADescriptor {
	action: GitShipAction;
	label: string;
	shortLabel: string;
	disabled: boolean;
	disabledReason?: string;
	opensCommitDialog?: boolean;
	needsDefaultBranchGuard: boolean;
}

/**
 * Contextual primary CTA state machine for the 1-Click Ship / PR split button.
 */
export function resolveShipCTA(
	gitState: GitState | undefined,
	branches: GitBranchesResponse | null | undefined
): ShipCTADescriptor {
	if (branches && !branches.is_git_repo) {
		return {
			action: 'init',
			label: 'Initialize Git',
			shortLabel: 'Init Git',
			disabled: false,
			needsDefaultBranchGuard: false
		};
	}

	const changes = summarizeGitChanges(gitState);
	const hasRemote = branches?.has_remote ?? false;
	const current = branches?.current_branch ?? '';
	const def = branches?.default_branch ?? 'main';
	const isDefaultBranch = Boolean(current && current === def);
	const hasOpenPR = Boolean(branches?.pr && branches.pr.state === 'OPEN');
	const ahead = branches?.ahead ?? gitState?.ahead ?? 0;
	const behind = branches?.behind ?? gitState?.behind ?? 0;
	const aheadOfDefault = branches?.ahead_of_default ?? 0;

	if (changes.dirty) {
		if (!hasRemote) {
			return {
				action: 'commit',
				label: 'Commit',
				shortLabel: 'Commit',
				disabled: false,
				opensCommitDialog: true,
				needsDefaultBranchGuard: false
			};
		}
		if (!isDefaultBranch && !hasOpenPR) {
			return {
				action: 'commit_push_pr',
				label: 'Commit, push & PR',
				shortLabel: 'Ship PR',
				disabled: false,
				opensCommitDialog: true,
				needsDefaultBranchGuard: false
			};
		}
		return {
			action: 'commit_push',
			label: 'Commit & push',
			shortLabel: 'Commit & push',
			disabled: false,
			opensCommitDialog: true,
			needsDefaultBranchGuard: isDefaultBranch
		};
	}

	if (hasRemote && ahead > 0) {
		if (!isDefaultBranch && !hasOpenPR) {
			return {
				action: 'push_pr',
				label: 'Push & create PR',
				shortLabel: 'Push & PR',
				disabled: false,
				needsDefaultBranchGuard: false
			};
		}
		return {
			action: 'push',
			label: 'Push',
			shortLabel: 'Push',
			disabled: false,
			needsDefaultBranchGuard: isDefaultBranch
		};
	}

	if (hasRemote && behind > 0) {
		return {
			action: 'pull',
			label: 'Pull',
			shortLabel: 'Pull',
			disabled: false,
			needsDefaultBranchGuard: false
		};
	}

	if (hasRemote && !isDefaultBranch && aheadOfDefault > 0 && !hasOpenPR) {
		return {
			action: 'create_pr',
			label: 'Create PR',
			shortLabel: 'Create PR',
			disabled: false,
			needsDefaultBranchGuard: false
		};
	}

	return {
		action: 'commit',
		label: 'Up to date',
		shortLabel: 'Synced',
		disabled: true,
		disabledReason: 'Working tree is clean and synced.',
		needsDefaultBranchGuard: false
	};
}

export interface ShipMenuAction {
	action: GitShipAction;
	label: string;
	disabled: boolean;
	disabledReason?: string;
	opensCommitDialog?: boolean;
}

export function resolveShipMenuActions(
	gitState: GitState | undefined,
	branches: GitBranchesResponse | null | undefined
): ShipMenuAction[] {
	const isGit = branches?.is_git_repo ?? true;
	if (!isGit) {
		return [{ action: 'init', label: 'Initialize Git', disabled: false }];
	}
	const changes = summarizeGitChanges(gitState);
	const hasRemote = branches?.has_remote ?? false;
	const current = branches?.current_branch ?? '';
	const def = branches?.default_branch ?? 'main';
	const isDefaultBranch = Boolean(current && current === def);
	const hasOpenPR = Boolean(branches?.pr && branches.pr.state === 'OPEN');
	const ahead = branches?.ahead ?? gitState?.ahead ?? 0;
	const behind = branches?.behind ?? gitState?.behind ?? 0;
	const aheadOfDefault = branches?.ahead_of_default ?? 0;

	const canPush = hasRemote && ahead > 0;
	const canCreatePR =
		hasRemote &&
		!hasOpenPR &&
		(isDefaultBranch ? changes.dirty || ahead > 0 : aheadOfDefault > 0 || ahead > 0 || changes.dirty);

	return [
		{
			action: 'commit',
			label: 'Commit…',
			disabled: !changes.dirty,
			disabledReason: changes.dirty ? undefined : 'No uncommitted changes',
			opensCommitDialog: true
		},
		{
			action: 'push',
			label: 'Push',
			disabled: !canPush,
			disabledReason: !hasRemote
				? 'No Git remote configured'
				: ahead === 0
					? 'No commits ahead of remote'
					: undefined
		},
		{
			action: 'create_pr',
			label: 'Create PR',
			disabled: !canCreatePR,
			disabledReason: !hasRemote
				? 'No Git remote configured'
				: hasOpenPR
					? `PR #${branches?.pr?.number ?? ''} already open`
					: isDefaultBranch
						? 'No uncommitted changes or commits to open a PR from'
						: 'No commits ahead of default branch'
		},
		{
			action: 'pull',
			label: 'Pull',
			disabled: !hasRemote || behind === 0,
			disabledReason: !hasRemote
				? 'No Git remote configured'
				: behind === 0
					? 'Branch is up to date with remote'
					: undefined
		}
	];
}

/**
 * Promotes a default-branch guardrail action when creating a new feature branch
 * so `create_pr` pushes (and commits when dirty) before opening the PR.
 */
export function promoteDefaultBranchShipAction(
	action: GitShipAction,
	dirty: boolean
): GitShipAction {
	if (action === 'create_pr') {
		return dirty ? 'commit_push_pr' : 'push_pr';
	}
	return action;
}

export function needsDefaultBranchGuard(
	action: GitShipAction,
	branches: GitBranchesResponse | null | undefined
): boolean {
	if (!branches?.is_git_repo) return false;
	const current = branches.current_branch;
	const def = branches.default_branch;
	if (!current || !def || current !== def) return false;
	return (
		action === 'push' ||
		action === 'commit_push' ||
		action === 'commit_push_pr' ||
		action === 'push_pr' ||
		action === 'create_pr'
	);
}

export function shipPhaseLabel(action: GitShipAction, creatingBranch: boolean): string {
	if (creatingBranch) return 'branch';
	switch (action) {
		case 'init':
			return 'init';
		case 'commit':
			return 'commit';
		case 'commit_push':
			return 'commit & push';
		case 'commit_push_pr':
			return 'commit, push & PR';
		case 'push':
			return 'push';
		case 'push_pr':
			return 'push & PR';
		case 'create_pr':
			return 'PR';
		case 'pull':
			return 'pull';
	}
}
