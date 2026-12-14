import type { Project } from './api/types';

/**
 * The api's sentence for a project the platform stopped because a
 * cryptocurrency miner was running (DECISIONS I-239), from last_error
 * "abuse_stopped: stopped: a cryptocurrency miner (xmrig) was running; ...".
 * Empty for any other project, including a stopped one whose last_error is
 * an older, unrelated failure.
 */
export function abuseStopReason(p: Pick<Project, 'state' | 'last_error'>): string {
	if (p.state !== 'stopped' || !p.last_error) return '';
	const prefix = 'abuse_stopped: ';
	return p.last_error.startsWith(prefix) ? p.last_error.slice(prefix.length) : '';
}

/**
 * Strips the CLI start/restart clause (`repose start ...` or `repose restart ...`)
 * from a host-generated stop/error sentence because the dashboard puts the
 * Start or Restart button beside it, while keeping follow-up recovery advice
 * such as `sudo fstrim -a` from DiskStoppedMessage (I-1992).
 */
function stripCliCommand(text: string): string {
	const afterStart = text.replace(
		/\. `repose start [^`]+` starts it again;\s*([a-z])/,
		(_, ch: string) => `. ${ch.toUpperCase()}`
	);
	if (afterStart !== text) return afterStart;
	const strippedStart = text.replace(/\. `repose start [^`]+`[^.]*$/, '.');
	if (strippedStart !== text) return strippedStart;
	const strippedRestart = text.replace(/\. `repose restart [^`]+`[^.]*$/, '.');
	if (strippedRestart !== text) return strippedRestart;
	return text;
}

/**
 * The api's sentence for a machine repose stopped because a host of
 * the account's own ran out of memory (DECISIONS I-1632), from last_error
 * "oom_stopped: stopped: your host mac-mini ran out of memory, so repose
 * stopped api to keep the others running. `repose start api` starts it
 * again" (I-1650; I-1654's "..., the machine started last, ..." reads the
 * same way). The dashboard has a Start button beside it, so the
 * command is left off. Empty for any other project.
 */
export function oomStopReason(p: Pick<Project, 'state' | 'last_error'>): string {
	if (p.state !== 'stopped' || !p.last_error) return '';
	const prefix = 'oom_stopped: ';
	if (!p.last_error.startsWith(prefix)) return '';
	return stripCliCommand(p.last_error.slice(prefix.length));
}

/**
 * The api's sentence for a machine repose stopped because it was filling
 * an owned host's disk pool (DECISIONS I-1992, ENG-448), from last_error
 * "disk_stopped: ...". Empty for any other project.
 */
export function diskStopReason(p: Pick<Project, 'state' | 'last_error'>): string {
	if (p.state !== 'stopped' || !p.last_error) return '';
	const prefix = 'disk_stopped: ';
	if (!p.last_error.startsWith(prefix)) return '';
	return stripCliCommand(p.last_error.slice(prefix.length));
}

/**
 * The api's sentence for a running machine whose owned host's disk pool
 * filled while it ran so its disk may be read-only (DECISIONS I-1992,
 * ENG-448), from last_error "disk_errors: ...". Empty for any other project.
 */
export function diskErrorsReason(p: Pick<Project, 'state' | 'last_error'>): string {
	if (p.state !== 'running' || !p.last_error) return '';
	const prefix = 'disk_errors: ';
	if (!p.last_error.startsWith(prefix)) return '';
	return stripCliCommand(p.last_error.slice(prefix.length));
}

/** Why the platform stopped a machine: a miner (I-239), its host out of
 * memory (I-1632), or its host's disk pool full (I-1992); '' otherwise. */
export function platformStopReason(p: Pick<Project, 'state' | 'last_error'>): string {
	return abuseStopReason(p) || oomStopReason(p) || diskStopReason(p);
}
