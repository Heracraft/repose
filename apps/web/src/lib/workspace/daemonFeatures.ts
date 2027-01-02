// What each machine's Workspace daemon can do (docs/interfaces/guest-conventions.md,
// "Workspace daemon"). A page is newer than many daemons it talks to, and a daemon can be
// replaced under an open page, so the page asks for a word before it calls a later route.
import type { HealthResponse } from './types';

export type DaemonFeature =
	| 'agent_logins'
	| 'attention'
	| 'batch'
	| 'desk'
	| 'goals'
	| 'scripts'
	| 'usage';

/** null: a daemon from before the list. It is asked, and a 404 is its no. */
type Known = Set<string> | null;

const known = new Map<string, { said: Promise<Known | undefined>; at: number; lacks: Set<string> }>();
/** A machine whose stream this page does not hold gets another daemon unseen. */
const OLD_MS = 5 * 60_000;

/** Forgets what a machine's daemon said, or all of them: another one may answer now. */
export function forgetDaemon(machine?: string): void {
	if (machine === undefined) known.clear();
	else known.delete(machine);
}

/**
 * False only when the daemon has said that it lacks `feature`. A daemon that does not answer
 * says nothing: the call goes out and fails or works by itself.
 */
export async function daemonCan(
	machine: string,
	feature: DaemonFeature,
	health: () => Promise<HealthResponse | undefined>
): Promise<boolean> {
	let entry = known.get(machine);
	if (!entry || Date.now() - entry.at > OLD_MS) {
		const asked = {
			at: Date.now(),
			lacks: new Set<string>(),
			said: health().then(
				(h): Known => (Array.isArray(h?.features) ? new Set(h.features) : null),
				() => undefined
			)
		};
		entry = asked;
		known.set(machine, asked);
		void asked.said.then((k) => {
			if (k === undefined && known.get(machine) === asked) known.delete(machine);
		});
	}
	const k = await entry.said;
	return k ? k.has(feature) : !entry.lacks.has(feature);
}

/** A daemon from before the list answered that it has no such route: it is not asked again. */
export function daemonLacks(machine: string, feature: DaemonFeature): void {
	known.get(machine)?.lacks.add(feature);
}
