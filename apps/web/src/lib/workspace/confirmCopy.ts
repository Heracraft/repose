import type { ThreadSummary } from './types';

/**
 * Counts live threads on a machine whose in-flight work stops if the VM shuts down or restarts.
 */
export function countActiveThreadsForMachine(
	threads: readonly ThreadSummary[],
	machineSlug: string
): number {
	let count = 0;
	for (const thread of threads) {
		if (thread.machine !== machineSlug || thread.settled || thread.bucket === 'settled') {
			continue;
		}
		if (
			thread.status === 'working' ||
			thread.status === 'needs_you' ||
			Boolean(thread.waiting_background)
		) {
			count += 1;
		}
	}
	return count;
}

export function shutdownMachineDescription(machineName: string, activeThreadCount: number): string {
	if (activeThreadCount > 0) {
		const noun = activeThreadCount === 1 ? 'active thread' : 'active threads';
		return `${activeThreadCount} ${noun} on ${machineName} will stop. ${machineName} saves a snapshot before stopping.`;
	}
	return `Running processes on ${machineName} will stop. ${machineName} saves a snapshot before stopping.`;
}

export function restartMachineDescription(machineName: string, activeThreadCount: number): string {
	if (activeThreadCount > 0) {
		const noun = activeThreadCount === 1 ? 'active thread' : 'active threads';
		return `${activeThreadCount} ${noun} and running processes on ${machineName} will stop without a snapshot.`;
	}
	return `Running processes on ${machineName} will stop without a snapshot.`;
}

/** What a new size costs: a running machine goes down for it, a stopped one does not. */
export function changeSizeDescription(
	machineName: string,
	running: boolean,
	activeThreadCount: number
): string {
	if (!running) return `${machineName} is off. It has its new size the next time it starts.`;
	const threads =
		activeThreadCount > 0
			? `${activeThreadCount} ${activeThreadCount === 1 ? 'active thread' : 'active threads'} and running processes`
			: 'Running processes';
	return `${machineName} restarts at its new size. ${threads} on it will stop. Your files stay.`;
}

export function deleteThreadDescription(threadTitle?: string): string {
	const trimmed = (threadTitle ?? '').trim();
	if (trimmed) {
		return `Removes "${trimmed}" and its conversation history.`;
	}
	return 'Removes this thread and its conversation history.';
}

export function deleteThreadsTitle(count: number): string {
	return count === 1 ? 'Delete 1 thread?' : `Delete ${count} threads?`;
}

/**
 * What you lose when you delete the selected threads, with a second sentence when some of
 * them are working or pinned.
 */
export function deleteThreadsDescription(
	count: number,
	opts?: { workingCount?: number; pinnedCount?: number }
): string {
	const base =
		count === 1
			? "Its conversation history is deleted too. This can't be undone."
			: "Their conversation history is deleted too. This can't be undone.";
	const working = Math.max(0, opts?.workingCount ?? 0);
	const pinned = Math.max(0, opts?.pinnedCount ?? 0);
	if (working === 0 && pinned === 0) return base;
	if (count === 1) {
		const states = [working > 0 ? 'working now' : '', pinned > 0 ? 'pinned' : ''].filter(Boolean);
		return `${base} It is ${states.join(' and ')}.`;
	}
	const parts: string[] = [];
	if (working > 0) parts.push(`${working} ${working === 1 ? 'is' : 'are'} working now`);
	if (pinned > 0) parts.push(`${pinned} ${pinned === 1 ? 'is' : 'are'} pinned`);
	return `${base} ${parts.join(' and ')}.`;
}

export function restoreSnapshotDescription(machineName: string): string {
	return `Replaces current disk files on ${machineName}.`;
}

export function deleteSnapshotDescription(machineName: string): string {
	return `Removes this snapshot from ${machineName}.`;
}

export function deleteScheduleDescription(scheduleName: string): string {
	return `Scheduled runs for ${scheduleName} will stop.`;
}

export function discardFileChangesDescription(filePath: string, isUntracked: boolean): string {
	if (isUntracked) {
		return `Removes untracked file ${filePath} from disk.`;
	}
	return `Reverts uncommitted changes to ${filePath}.`;
}

export function revokeConnectorGrantDescription(connectorName: string, machineName: string): string {
	return `Agents on ${machineName} lose ${connectorName} access.`;
}

export function removeMcpServerDescription(serverName: string): string {
	return `Removes ${serverName} from every agent on this machine.`;
}
