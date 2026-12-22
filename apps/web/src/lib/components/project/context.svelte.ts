// One project's state, shared by its layout and its six tabs (DECISIONS
// I-841, I-1216). projects/[id]/+layout.svelte creates it, reads the project and
// polls it (10s in view, 60s hidden), and draws the header, the tabs,
// Start and Stop. Each tab reads the project here and fetches only its
// own data, so switching tabs keeps the header, the poll and an op under
// way mounted.
import { dashboardWords, parsePlanLimitHolders, pickFreezeSwapOptions, type FreezeSwapOption } from '$lib/refusal';
import { getContext, setContext } from 'svelte';
import { toast } from 'svelte-sonner';
import {
	getOp,
	getProject,
	listDestroyed,
	listProjects,
	startProject,
	stopProject,
	wakeProject
} from '$lib/api/client';
import { ApiError } from '$lib/api/errors';
import { PollFailure, PollGroup, toastApiError } from '$lib/api/toast';
import { loadErrorText } from '$lib/components/LoadState.svelte';
import { capacityRefusalText } from './host';
import { defaultRestoreName } from '$lib/destroyed';
import { restTier, wakeWords } from '$lib/frozen';
import { pollUntilDone } from '$lib/poll';
import { projectsStore } from '$lib/projects.svelte';
import type { DestroyedProject, PaymentRequiredReason, Project } from '$lib/api/types';

export type OpKind = 'start' | 'stop' | 'wake' | 'swap' | 'destroy' | 'resize' | 'snapshot' | 'restore';

/** A payment_required refusal, kept whole: api.md's sentence, its reason, and the machines it names. */
export interface Refusal {
	message: string;
	reason?: PaymentRequiredReason;
	projects: { slug: string; id: string; can_freeze?: boolean }[];
	swapOptions: FreezeSwapOption[];
}

const KEY = Symbol('project');

export class ProjectState {
	readonly id: string;
	/** Undefined until the first answer. */
	project = $state<Project | undefined>(undefined);
	/** The api said 404: the project is gone or never was. */
	notFound = $state(false);
	/** The first read failed; the poll keeps trying, and Retry asks now. */
	loadFailed = $state(false);
	loadError = $state<string | undefined>(undefined);
	lastUpdated = $state<Date | undefined>(undefined);
	/** The one operation under way; every action waits on it. */
	opBusy = $state<OpKind | undefined>(undefined);
	/** Identifies which swap option is currently running so only its button shows progress. */
	opBusyKey = $state<string | undefined>(undefined);
	/** Start's refusal, shown under the tabs on every tab. */
	startBanner = $state<'payment_required' | 'capacity' | undefined>(undefined);
	/** The sentence for a `capacity` refusal on Start/Restart (own-host or fleet). */
	capacityMessage = $state<string | undefined>(undefined);
	refusal = $state<Refusal | undefined>(undefined);
	/**
	 * Config's Apply bar is on screen: the header's Start or Restart draws
	 * secondary there, so the page has one primary.
	 */
	holdPrimary = $state(false);
	/**
	 * The header's button is the filled one (Start, Restart or Wake):
	 * the Overview's Open in Workspace then draws secondary, so the page
	 * has one primary (system.md "Buttons", I-2615). The frame sets it.
	 */
	headFilled = $state(false);
	/**
	 * The api's sentence when the host refused this project's create for
	 * room and the project was removed (I-1648): "<name> was not created:
	 * why". The 404 page shows it instead of a bare "Not found".
	 */
	notCreated = $state<string | undefined>(undefined);
	/** A destroyed project's row from "Recently destroyed", with a name to restore it under. */
	gone = $state<DestroyedProject | undefined>(undefined);
	goneName = $state('');

	/**
	 * One failure, one report (I-393): the layout's poll and every tab's
	 * share one toast, raised by the first to fail and gone when all of
	 * them get through (I-395).
	 */
	readonly pollFailures = new PollGroup();
	readonly #failure: PollFailure;
	/** Ticks of the poll since the api first said the project is gone. */
	#goneTicks = 0;
	/** Active op pollers, stopped if the frame unmounts before they finish. */
	// eslint-disable-next-line svelte/prefer-svelte-reactivity -- stop callbacks, never rendered
	#opStops = new Set<() => void>();

	constructor(id: string) {
		this.id = id;
		this.#failure = new PollFailure('Could not load the project.', this.pollFailures);
	}

	/** Stops any in-flight op pollers when the project frame unmounts. */
	destroy(): void {
		for (const stop of this.#opStops) stop();
		this.#opStops.clear();
	}

	/** Takes a fresher copy of the project (a PATCH's answer, a poll). */
	set(p: Project): void {
		this.project = p;
		// Replaced whole on each read, never mutated.
		// eslint-disable-next-line svelte/prefer-svelte-reactivity
		this.lastUpdated = new Date();
		// The rail's row follows: its dot is this project's state.
		projectsStore.patch(p);
	}

	/** Reads the project; the layout's poll calls it every tick. */
	refresh = async (): Promise<void> => {
		// Gone: one cheap ask a minute (every sixth 10 s tick), in case it
		// comes back.
		if (this.notFound && ++this.#goneTicks % 6 !== 0) return;
		try {
			this.set(await getProject(this.id));
			this.notFound = false;
			this.loadFailed = false;
			this.#failure.ok();
		} catch (err) {
			if (err instanceof ApiError && err.code === 'not_found') {
				if (err.detail?.reason === 'create_refused') {
					// Never made: nothing was destroyed and nothing restores.
					this.notCreated = dashboardWords(err.message);
					projectsStore.drop(this.id);
				} else if (!this.notFound) void this.#findDestroyed();
				this.notFound = true;
				return;
			}
			// Before the first answer the banner says why, in the toast's
			// words; after it, what is on screen stays and one toast reports.
			if (!this.project) {
				this.loadFailed = true;
				this.loadError = loadErrorText(err, 'Could not load the project.');
			}
			this.#failure.fail(err, !this.project);
		}
	};

	/** A project that is gone may be one the user destroyed: "Recently destroyed" says when. */
	async #findDestroyed() {
		try {
			const gone = (await listDestroyed()).find((d) => d.id === this.id || d.slug === this.id);
			if (!gone) return;
			const live = await listProjects().catch(() => []);
			this.goneName = defaultRestoreName(
				gone,
				live.map((p) => p.slug)
			);
			this.gone = gone;
		} catch {
			// The 404 stands on its own.
		}
	}

	/** Polls an op until it ends; onDone on success. Resolves true when it ended done. */
	waitForOp = (opId: string, onDone: () => void, projectId = this.id): Promise<boolean> =>
		new Promise((settle) => {
			let stop: () => void = () => {};
			const finish = (ok: boolean) => {
				this.#opStops.delete(stop);
				settle(ok);
			};
			stop = pollUntilDone(async () => {
				try {
					const op = await getOp(projectId, opId);
					if (op.state === 'done') {
						if (op.result?.warning?.message) {
							toast.warning(op.result.warning.message);
						}
						onDone();
						finish(true);
						return true;
					}
					if (op.state === 'error') {
						toast.error(op.error ?? 'The operation failed.');
						this.opBusy = undefined;
						void this.refresh();
						finish(false);
						return true;
					}
					return false;
				} catch (err) {
					toastApiError(err);
					this.opBusy = undefined;
					finish(false);
					return true;
				}
			});
			this.#opStops.add(stop);
		});

	/**
	 * Shows a payment_required refusal (Start, or a resize past the plan's
	 * disk) under the tabs: its sentence, its reason, and for plan_limit
	 * the machines using the memory, each with a Stop.
	 */
	refuse = async (err: ApiError): Promise<void> => {
		const detail = err.detail ?? {};
		const reason =
			typeof detail.reason === 'string' ? (detail.reason as PaymentRequiredReason) : undefined;
		const holders = parsePlanLimitHolders(detail);
		let named: { slug: string; id: string; can_freeze?: boolean }[] = [];
		if (holders.length > 0) {
			named = holders.map((h) => ({ id: h.id, slug: h.slug, can_freeze: h.can_freeze }));
		} else {
			const slugs = Array.isArray(detail.projects)
				? detail.projects.filter((s): s is string => typeof s === 'string')
				: [];
			if (slugs.length > 0) {
				try {
					const mine = await listProjects();
					named = slugs.flatMap((slug) => {
						const p = mine.find((q) => q.slug === slug);
						return p ? [{ slug, id: p.id, can_freeze: false }] : [];
					});
				} catch {
					// The sentence still names them.
				}
			}
		}
		const swapOptions = pickFreezeSwapOptions(
			holders,
			this.project?.slug ?? 'machine',
			detail,
			this.project?.class
		);
		this.startBanner = 'payment_required';
		this.refusal = { message: err.message, reason, projects: named, swapOptions };
	};

	/** Wakes/thaws a paused or frozen machine. */
	wake = async (): Promise<boolean> => {
		if (this.opBusy) return false;
		const verb = wakeWords(this.project ? restTier(this.project) : undefined).verb.toLowerCase();
		this.opBusy = 'wake';
		this.startBanner = undefined;
		this.capacityMessage = undefined;
		try {
			await wakeProject(this.id);
			this.opBusy = undefined;
			await this.refresh();
			void projectsStore.refresh();
			return true;
		} catch (err) {
			this.opBusy = undefined;
			if (err instanceof ApiError && err.code === 'payment_required') {
				await this.refuse(err);
				return false;
			}
			if (err instanceof ApiError && (err.code === 'capacity' || err.code === 'host_busy')) {
				this.startBanner = 'capacity';
				this.capacityMessage = err.code === 'host_busy' ? err.message : capacityRefusalText(err);
				return false;
			}
			toastApiError(err, `Could not ${verb} the machine.`);
			return false;
		}
	};

	/** Freezes one or more running machines and opens (wakes or starts) this one in a single swap (DECISIONS I-2581). */
	swapFreezeAndOpen = async (opt: FreezeSwapOption): Promise<boolean> => {
		if (this.opBusy || opt.ids.length === 0) return false;
		const isFrozen = this.project?.state === 'running' && restTier(this.project) === 'frozen';
		const joinedSlugs = opt.slugs.join(', ');
		this.opBusy = 'swap';
		this.opBusyKey = opt.key;
		this.capacityMessage = undefined;
		try {
			if (isFrozen) {
				await wakeProject(this.id, { swapFreezeProjectIds: opt.ids });
				this.opBusy = undefined;
				this.opBusyKey = undefined;
				this.startBanner = undefined;
				this.refusal = undefined;
				toast.success(`Froze ${joinedSlugs} and opened ${this.project?.slug ?? 'machine'}.`);
				await this.refresh();
				void projectsStore.refresh();
				return true;
			}
			const { op_id } = await startProject(this.id, { swapFreezeProjectIds: opt.ids });
			this.startBanner = undefined;
			const done = await this.waitForOp(op_id, () => {
				this.opBusy = undefined;
				this.opBusyKey = undefined;
			});
			if (done) {
				this.refusal = undefined;
				toast.success(`Froze ${joinedSlugs} and started ${this.project?.slug ?? 'machine'}.`);
				await this.refresh();
				void projectsStore.refresh();
			}
			return done;
		} catch (err) {
			this.opBusy = undefined;
			this.opBusyKey = undefined;
			if (err instanceof ApiError && err.code === 'payment_required') {
				await this.refuse(err);
				return false;
			}
			if (err instanceof ApiError && (err.code === 'capacity' || err.code === 'host_busy')) {
				this.startBanner = 'capacity';
				this.capacityMessage = err.code === 'host_busy' ? err.message : capacityRefusalText(err);
				return false;
			}
			// Keep the existing refusal banner (with Stop fallback) intact when a swap freeze fails.
			toastApiError(err, `Could not freeze ${joinedSlugs}.`);
			return false;
		}
	};

	/**
	 * Start, as the header's button does it: a payment or capacity
	 * refusal goes under the tabs, an op's failure is its own toast.
	 * Resolves true once the machine is started and read again (the
	 * header's Start and Open in Claude, I-1606).
	 */
	start = async (): Promise<boolean> => {
		if (this.opBusy) return false;
		this.opBusy = 'start';
		this.startBanner = undefined;
		this.capacityMessage = undefined;
		try {
			const { op_id } = await startProject(this.id);
			const done = await this.waitForOp(op_id, () => {
				this.opBusy = undefined;
			});
			if (done) await this.refresh();
			return done;
		} catch (err) {
			this.opBusy = undefined;
			if (err instanceof ApiError && err.code === 'payment_required') {
				await this.refuse(err);
				return false;
			}
			if (err instanceof ApiError && err.code === 'capacity') {
				this.startBanner = err.code;
				this.capacityMessage = capacityRefusalText(err);
				return false;
			}
			toastApiError(err, 'Could not start the project.');
			return false;
		}
	};

	/** Stops a machine the refusal named, so this one can start. */
	stopNamed = async (target: { slug: string; id: string }): Promise<void> => {
		this.opBusy = 'stop';
		try {
			const { op_id } = await stopProject(target.id, true);
			void this.waitForOp(
				op_id,
				() => {
					this.opBusy = undefined;
					if (this.refusal)
						this.refusal = {
							...this.refusal,
							projects: this.refusal.projects.filter((p) => p.id !== target.id)
						};
					toast.success(`Stopped ${target.slug}.`);
					void projectsStore.refresh();
				},
				target.id
			);
		} catch (err) {
			this.opBusy = undefined;
			toastApiError(err, `Could not stop ${target.slug}.`);
		}
	};
}

/** Called once, by the project layout. */
export function provideProject(state: ProjectState): ProjectState {
	return setContext(KEY, state);
}

/** The project the layout above this tab holds. */
export function useProject(): ProjectState {
	const s = getContext<ProjectState | undefined>(KEY);
	if (!s) throw new Error('useProject() outside projects/[id]/+layout.svelte');
	return s;
}
