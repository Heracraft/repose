/*
 * The Mac figures of the landing's "03 Your hardware" band (DECISIONS I-1674).
 * Nothing in MacFigures.svelte is typed in: a bar's length, its value, the
 * screen reader's sentence and the notes all come from here, so a better
 * measurement is one edit to one number.
 *
 * `own` is design 2: each sandbox its own Virtualization.framework VM on
 * macOS, hostd native (branch design2). `nested` is repose 0.1.66 on the
 * same Mac: every sandbox inside one Linux VM (design 1's appliance, removed by I-1776), Cloud
 * Hypervisor nested in it. Both were driven through the production api from
 * woker-1 as a customer would, with the CLI of their branch.
 *
 * Rules for an update: a figure is measured, never estimated; it keeps its
 * range (lo..hi) and n; its comment names who measured it, when (UTC) and
 * where the raw data is. Compare like with like, or say what differs in the
 * chart's `note`. When a number moves, change it here and in its comment;
 * the axis (`max`) only when a bar would overrun it (mac-figures.test.ts
 * fails then, and when a title's claim stops being true of the numbers).
 */

export interface Range {
	/** In the chart's unit. */
	lo: number;
	hi: number;
	/** Runs behind the range. */
	n: number;
}

export interface Row {
	label: string;
	own: Range;
	nested: Range;
	/** Words under the own figure's value, if any ("memory kept"). */
	ownSays?: string;
	nestedSays?: string;
}

export interface Chart {
	unit: 's' | 'GB';
	/** The axis's end, in the unit; ticks every `step`. */
	max: number;
	step: number;
	rows: Row[];
	/** What differs between the two runs, or a condition, said on the page. */
	note?: string;
}

/**
 * The switch. Design 2 shipped (main 8e695642, 27 November 2026) and the
 * block was on from 29 November; the owner hid it on 30 November: too much
 * text to decipher. A cut version (titles and bars only) waits on the
 * remote branch landing-macband-cut. Off, the band "03 Your hardware" ends
 * on its three cells.
 */
export const MAC_DESIGN2_LIVE = false;

/** Where and when every figure below was measured. */
export const MEASURED = {
	// AWS mac-m4.metal (Apple M4 Mac mini hardware), eu-west-1b, 10 cores,
	// 24 GiB, macOS 15.8.3, owned host e2e-d2lab. Every own row is the
	// shipped design 2, driven through the production api with the released
	// CLI as a customer would: d2-lab on 27 November (main 8e695642, bundle
	// hostd-2026.11.28.1; docs/reports/2026-11-27-design2-shipped.md
	// "Landing figures", raw data /mnt/nixstore/sharing/d2-lab5/data/) and
	// review pass 2 the same day (main 1483e255, bundle hostd-2026.11.28.2;
	// docs/reports/2026-11-27-design2-review-2.md, raw data
	// /mnt/nixstore/sharing/review-mac/p2/data/). The nested rows are
	// repose 0.1.66 on the same Mac, 26 November
	// (docs/reports/2026-11-26-design2-ux.md).
	machine: 'an M4 Mac mini with 10 cores and 24 GB',
	date: '27 November 2026',
	iso: '2026-11-27'
} as const;

/** The two ways of running sandboxes on one Mac, as the legend names them. */
export const LAYOUTS = {
	own: 'Each sandbox its own VM',
	nested: 'Every sandbox inside one Linux VM',
	nestedVersion: 'repose 0.1.66'
} as const;

/** 3.1 Start: from the command to the sandbox answering. */
export const START: Chart = {
	unit: 's',
	max: 35,
	step: 5,
	rows: [
		{
			label: 'New sandbox from your repo',
			// own: warm create, `repose run -d` from a checkout to the first
			// `ssh SLUG.repose true`: 13.6, 8.5, 10.3, 12.1, 8.7 s, n=5,
			// median 10.3 (d2-lab, shipped build, 2026-11-27 08:28-08:30Z;
			// shipped report "Landing figures", create.csv).
			own: { lo: 8.5, hi: 13.6, n: 5 },
			// nested: warm create, a further machine on a running design 1 appliance,
			// `run -d` to the first `ssh SLUG.repose true`: 19.9, 20.9, 23.1 s
			// (d2-lab, 12:57Z and 15:13Z; report section 2, create.csv).
			nested: { lo: 19.9, hi: 23.1, n: 3 }
		},
		{
			label: 'Start a stopped one',
			// own: `repose start`, command returns: 1.57-1.99 s, n=9 (d2-lab,
			// shipped build, 2026-11-27 08:30-08:31Z, stopstart.csv; to the
			// first ssh 2.33-2.76 s) and 3.59-3.69 s, n=3 (review pass 2, on
			// the Mac with its screen locked, 21:35Z): the bar spans both.
			own: { lo: 1.6, hi: 3.7, n: 12 },
			// nested: `repose start`, command returns: 10.3-13.5 s, n=6
			// (d2-lab 12:59-13:01Z; report section 3, stopstart.csv).
			nested: { lo: 10.3, hi: 13.5, n: 6 }
		}
	]
};

/** 3.2 Snapshots: taking one of a running sandbox, and restoring one. */
export const SNAPSHOT: Chart = {
	unit: 's',
	max: 90,
	step: 30,
	rows: [
		{
			label: 'Take a snapshot',
			// own: `repose snapshots create` on a running machine with 2.0 GB
			// in use, 858-873 MB stored each: 5.7-6.3 s, n=3 (d2-lab, shipped
			// build, 2026-11-27 08:38Z; shipped report "Landing figures",
			// snap.csv).
			own: { lo: 5.7, hi: 6.3, n: 3 },
			// nested: 16.3-25.4 s, n=3, a full copy, 1.5 GB stored each, on a
			// machine holding a 500 MB file (d2-lab 14:19Z, snap.csv).
			nested: { lo: 16.3, hi: 25.4, n: 3 }
		},
		{
			label: 'Restore one',
			// own: `repose snapshots restore -y` in place, to the command's
			// return: 1.986, 1.992, 1.994 s, n=3 (d2-lab, shipped build,
			// 2026-11-27 08:38-08:40Z) and 8.7-9.3 s, n=5 (review pass 2, the
			// Mac locked, 21:36-21:40Z, P2-4): the bar spans both.
			own: { lo: 2.0, hi: 9.3, n: 8 },
			// nested: the same command in place, to its return: 80.9, 66.9,
			// 66.0 s, n=3 (d2-lab 14:20-14:23Z, snap.csv; the report's 67-83 s
			// is to the 500 MB file reading back over ssh).
			nested: { lo: 66.0, hi: 80.9, n: 3 }
		}
	],
	note: 'Each own-VM snapshot stored 0.9 GB of a sandbox using 2.0 GB; each one inside the Linux VM stored 1.5 GB.'
};

/** 3.3 Memory: what a stopped sandbox, and an idle one, do with the Mac's memory. */
export const REST = {
	// An idle sandbox rests in two steps (I-1682 amended, shipped in
	// hostd-2026.11.28.2): paused first, its memory held; after 30 minutes
	// of rest, and only while the Mac's screen is unlocked, saved to disk
	// with its memory given back to macOS. A Mac left alone locks itself
	// about 20 minutes after its last use, before that save (review pass 2,
	// P1-1), so the copy says the condition and no "memory held while
	// resting" row is drawn.
	// pauseWake: the first touch of a machine resting by pause on the
	// shipped build: ssh 0.92, 1.13 s; exec 1.10, 1.19 s, n=4 (review-cli,
	// 2026-11-27 11:42-11:59Z, docs/reports/2026-11-27-design2-review.md).
	pauseWake: { lo: 0.92, hi: 1.19, n: 4 } satisfies Range,
	// wake: the first touch of a machine rested by save after two Go
	// builds, 46 min after its last use: plain ssh 2.34, 2.83, 2.34 s and
	// `repose exec` 3.00, 3.19, 3.04 s, n=6, memory kept (review pass 2,
	// 18:42-20:31Z, hostd restore_ms 1154-1826). The shipped report's
	// 19.4-37.6 s and failing ssh were before PR #238's wake wait and
	// read-ahead.
	wake: { lo: 2.3, hi: 3.2, n: 6 } satisfies Range,
	chart: {
		unit: 'GB',
		max: 20,
		step: 5,
		rows: [
			{
				label: 'Memory held once stopped',
				// own: 0, each VM process ends at its stop: three machines
				// stopped, no VZ process 3 s later (d2-lab, shipped build,
				// 2026-11-27 10:34:24Z; shipped report "Landing figures").
				own: { lo: 0, hi: 0, n: 1 },
				// nested: design 1's appliance (the whole Linux VM) held 7.63 GB 4 min
				// after every machine was stopped (14:50-14:54Z), and its whole
				// 18 GB after builds (13:19Z), never returned while it runs
				// (d2-lab, report section 8 and finding 3, mac.csv).
				nested: { lo: 7.63, hi: 7.63, n: 1 }
			}
		],
		note: 'For the Linux VM, 4 minutes after every sandbox in it stopped; it gives nothing back while it runs.'
	} as Chart
};

/** 3.4 Restart: a Mac restart, from the command to the sandboxes back. */
export const RESTART: Chart = {
	unit: 's',
	max: 75,
	step: 15,
	rows: [
		{
			label: 'Restart to sandboxes back',
			// own: `repose host restart -y` with three running machines, from
			// the command to all three answering ssh: 52.4-54.5 s, n=4, parked
			// in 9.0-9.2 s, memory kept 12 of 12 (same boot_ids), two of the
			// three just woken from a save each time (review pass 2,
			// 2026-11-27 18:43-18:51Z, hr-ls-HR1..4). The shipped report's
			// 78-84 s (n=3, 9 of 9 kept) was on hostd-2026.11.28.1.
			own: { lo: 52.4, hi: 54.5, n: 4 },
			ownSays: 'memory kept',
			// nested: `sudo shutdown -r now` with the user logged in, to every
			// machine answering ssh: 51-65 s and 59-72 s, n=2 restarts, 6
			// machines, each with a new boot_id; the Apple menu path ~57-61 s;
			// 0 of 6 kept memory on any path (d2-lab, report section 11).
			nested: { lo: 51, hi: 72, n: 2 },
			nestedSays: 'memory lost'
		}
	],
	// I-1662: a restart repose does not start (Apple menu, a macOS update, a
	// power loss) ends every VZ VM at its first signal, so memory is lost
	// there in design 2 too (shipped build: shutdown -r, 0 of 3 kept).
	// Parked sandboxes are restored once the user's session is unlocked;
	// the restarts above ran with automatic login.
	note: 'A restart from the Apple menu, a macOS update or a power cut still loses memory. Timed to every sandbox answering ssh, with automatic login.'
};

function num(v: number, unit: Chart['unit']): string {
	if (unit === 'GB') return v === 0 ? '0' : v.toFixed(1);
	return v >= 30 ? String(Math.round(v)) : v.toFixed(1);
}

/** "6.4–6.8 s", "43 s", "0.7 s", "7.6 GB": a range as the page prints it. */
export function figure(r: Range, unit: Chart['unit'] = 's'): string {
	const lo = num(r.lo, unit);
	const hi = num(r.hi, unit);
	return lo === hi ? `${lo} ${unit}` : `${lo}–${hi} ${unit}`;
}

/** The same, for seconds. */
export const seconds = (r: Range) => figure(r, 's');

/** A bar's two lengths on its chart, in percent: solid to lo, light to hi. */
export function bar(r: Range, max: number): { lo: number; hi: number } {
	const pct = (v: number) => Math.min(100, Math.max(0, (v / max) * 100));
	return { lo: pct(r.lo), hi: pct(r.hi) };
}

/** The axis's ticks, 0 to max. */
export function ticks(c: Chart): number[] {
	const out: number[] = [];
	for (let t = 0; t <= c.max; t += c.step) out.push(t);
	return out;
}
