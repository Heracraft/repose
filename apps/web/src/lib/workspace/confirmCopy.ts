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

export function deleteThreadDescription(threadTitle?: string): string {
	const trimmed = (threadTitle ?? '').trim();
	if (trimmed) {
		return `Removes "${trimmed}" and its conversation history.`;
	}
	return 'Removes this thread and its conversation history.';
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
