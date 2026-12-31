<script lang="ts">
	// One connector (DECISIONS I-1834..I-1862, round 3). What machines hold
	// now leads: live grants with Revoke and Grant…, then standing grants.
	// Under them the connector's facts, a federated provider's setup, the
	// grant history and Manage. A connector that is not set up yet shows its
	// setup first. Manual granting lives here and nowhere else (owner, round
	// 3): a project, one of the connector's own named scopes and a duration.
	// Every form is the shared Dialog; Revoke and Disconnect confirm.
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { resolve } from '$app/paths';
	import { page } from '$app/state';
	import { toast } from 'svelte-sonner';
	import {
		checkConnector,
		createProjectGrant,
		deleteConnector,
		getConnector,
		getConnectorSetup,
		listConnectorGrants,
		listConnectorKinds,
		patchConnector,
		putConnectorProjects,
		putConnectorStanding,
		revokeProjectGrant
	} from '$lib/api/client';
	import { ApiError, errorText } from '$lib/api/errors';
	import { PollFailure, toastApiError } from '$lib/api/toast';
	import { pollWhileVisible } from '$lib/poll';
	import { clockTime, dayLabel, stampTime } from '$lib/format';
	import { clock } from '$lib/clock.svelte';
	import { title } from '$lib/title';
	import { focusAfterRender } from '$lib/focus';
	import { checkConnectorName, savedAsPreview } from '$lib/names';
	import { projectsStore } from '$lib/projects.svelte';
	import LoadState, { loadErrorText } from '$lib/components/LoadState.svelte';
	import CodeBlock from '$lib/hk/CodeBlock.svelte';
	import ProviderIcon from '$lib/components/ProviderIcon.svelte';
	import PageShell from '$lib/components/PageShell.svelte';
	import FactList from '$lib/components/FactList.svelte';
	import Dialog from '$lib/components/Dialog.svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import Disclosure from '$lib/components/Disclosure.svelte';
	import ScopeValue from '$lib/components/ScopeValue.svelte';
	import {
		buildAzureCLICommand,
		customizeAzureCloudShellScript,
		parseAzureConfigBlob
	} from '$lib/azureSetup';
	import { grantPendingWord, isGrantRefused } from '$lib/connectorState';
	import { historyRows, type HistoryRow } from '$lib/grantHistory';
	import ConnectorStatus from '$lib/components/ConnectorStatus.svelte';
	import type { Connector, ConnectorGrant, ConnectorKind, ConnectorSetup } from '$lib/api/types';

	let c = $state<Connector | undefined>(undefined);
	let grants = $state<ConnectorGrant[]>([]);
	let setup = $state<ConnectorSetup | undefined>(undefined);
	let loadError = $state<string | undefined>(undefined);
	let checking = $state(false);
	let checkNote = $state<string | undefined>(undefined);

	// Dialog states (every edit opens in Dialog, Disconnect in ConfirmDialog)
	let renaming = $state(false);
	let newName = $state('');
	let renameSaving = $state(false);
	let renameError = $state<string | undefined>(undefined);
	let renameField = $state<HTMLInputElement | undefined>(undefined);
	let renameCheck = $derived(checkConnectorName(newName));
	let renameSavedAs = $derived(savedAsPreview(newName, renameCheck));

	let replacing = $state(false);
	let newToken = $state('');
	let replaceSaving = $state(false);
	let replaceError = $state<string | undefined>(undefined);

	let editing = $state(false);
	let draft = $state<Record<string, string>>({});
	let editSaving = $state(false);
	let editError = $state<string | undefined>(undefined);

	let changingProjects = $state(false);
	let narrow = $state(false);
	let chosen = $state<string[]>([]);
	let projectFilter = $state('');
	let projectsSaving = $state(false);
	let projectsError = $state<string | undefined>(undefined);
	let narrowing = $state<{ grants: string[]; standing: string[] } | undefined>(undefined);

	let addingStanding = $state(false);
	let standingProject = $state('');
	let standingScope = $state('');
	let standingHours = $state(8);
	let standingSaving = $state(false);
	let standingError = $state<string | undefined>(undefined);

	// Grant… (the one place a grant is given by hand).
	let granting = $state(false);
	let grantTo = $state('');
	let grantScope = $state('');
	let grantHours = $state(1);
	let grantSaving = $state(false);
	let grantError = $state<string | undefined>(undefined);
	let revoking = $state<ConnectorGrant | undefined>(undefined);
	let revokeBusy = $state(false);

	/** Rows of History drawn before "Show all N". */
	const HISTORY_SHOWN = 5;
	let historyAll = $state(false);

	let confirmDisconnect = $state(false);
	let disconnecting = $state(false);
	let tokensLeft = $state<{ message: string; tokens: string[] } | undefined>(undefined);

	let templateOpen = $state(false);
	const AZURE_TABS = [
		{ value: 'deploy', label: 'Azure Portal' },
		{ value: 'shell', label: 'Cloud Shell' },
		{ value: 'cli', label: 'CLI' }
	] as const;
	let azureTab = $state<(typeof AZURE_TABS)[number]['value']>('deploy');
	let azureScope = $state<'subscription' | 'rg'>('subscription');

	function onAzureTabKeydown(e: KeyboardEvent, idx: number) {
		let next = -1;
		if (e.key === 'ArrowRight') next = (idx + 1) % AZURE_TABS.length;
		else if (e.key === 'ArrowLeft') next = (idx - 1 + AZURE_TABS.length) % AZURE_TABS.length;
		else if (e.key === 'Home') next = 0;
		else if (e.key === 'End') next = AZURE_TABS.length - 1;
		if (next === -1) return;
		e.preventDefault();
		azureTab = AZURE_TABS[next].value;
		const list = (e.currentTarget as HTMLElement).parentElement;
		list?.querySelectorAll<HTMLElement>('[role="tab"]')[next]?.focus();
	}
	let azureDataPlanes = $state(true);
	let azureRG = $state('');
	let azureConfigBlob = $state('');
	let azureManualOpen = $state(false);
	let azureManual = $state<{
		tenant_id: string;
		viewer_client_id: string;
		editor_client_id: string;
	}>({ tenant_id: '', viewer_client_id: '', editor_client_id: '' });
	let azureSaving = $state(false);
	let azureError = $state<string | undefined>(undefined);
	let azureSaved = $state(false);
	let azureAutoChecks = 0;
	let azureLastAutoCheck = 0;

	const name = $derived(page.params.name ?? '');
	let kind = $state<ConnectorKind | undefined>(undefined);
	const labelOf = (k: string) =>
		kind?.inputs.find((i) => i.name === k)?.label ?? k.replaceAll('_', ' ');
	let gone = $state<string | undefined>(undefined);
	const pollFailure = new PollFailure('Could not refresh the connector.');

	async function load() {
		try {
			c = await getConnector(name);
			kind = (await listConnectorKinds()).kinds.find((k) => k.kind === c?.kind);
			grants = await listConnectorGrants(name);
			if (c.method === 'federate') setup = await getConnectorSetup(name);
			arns = Object.fromEntries(
				(kind?.inputs ?? [])
					.filter((i) => i.kind === 'arn')
					.map((i) => [i.name, c?.inputs[i.name] ?? ''])
			);
			if (c.kind === 'azure') {
				azureManual = {
					tenant_id: c.inputs.tenant_id ?? '',
					viewer_client_id: c.inputs.viewer_client_id ?? '',
					editor_client_id: c.inputs.editor_client_id ?? ''
				};
				azureConfigBlob = '';
				azureError = undefined;
				azureSaved = false;
				azureAutoChecks = 0;
				azureLastAutoCheck = 0;
			}
			narrow = c.projects.length > 0;
			chosen = [...c.projects];
			standingScope = c.scopes.find((s) => s.ready)?.name ?? '';
			loadError = undefined;
			pollFailure.ok();
		} catch (err) {
			if (
				err instanceof ApiError &&
				(err.code === 'not_found' || err.code === 'connectors_not_enabled')
			) {
				gone =
					err.code === 'not_found'
						? `You have no connector named ${name}.`
						: 'Connectors are not on for this account yet.';
				return;
			}
			loadError = loadErrorText(err, 'Could not load the connector.');
		}
	}

	/** Polls connector status and grants without clobbering in-progress form edits. */
	async function refresh() {
		if (gone) return;
		if (!c) return load();
		try {
			const prevStatus = c.status;
			const prevReason = c.status_reason;
			const [next, nextGrants] = await Promise.all([
				getConnector(name, { passive: true }),
				listConnectorGrants(name, { passive: true })
			]);
			c = next;
			grants = nextGrants;
			if (prevStatus === 'broken' && prevReason === 'setup' && next.status === 'ok') {
				checkNote = undefined;
				azureError = undefined;
				azureSaved = true;
				toast.success(`${next.name} works.`);
				if (next.method === 'federate') {
					setup = await getConnectorSetup(name).catch(() => setup);
				}
			} else if (
				next.kind === 'azure' &&
				next.status === 'broken' &&
				next.status_reason === 'setup' &&
				next.inputs.tenant_id &&
				(next.inputs.viewer_client_id || next.inputs.editor_client_id) &&
				!checking &&
				azureAutoChecks < 12 &&
				Date.now() - azureLastAutoCheck >= 10_000
			) {
				// Cloud Shell callback or paste saved the IDs while Entra was still
				// propagating the new federated credentials; retry check in background.
				azureAutoChecks++;
				azureLastAutoCheck = Date.now();
				checkConnector(next.name)
					.then((ok) => {
						c = ok;
						checkNote = undefined;
						azureError = undefined;
						azureSaved = true;
						toast.success(`${ok.name} works.`);
					})
					.catch(() => {});
			}
			if (!changingProjects) {
				narrow = next.projects.length > 0;
				chosen = [...next.projects];
			}
			if (!standingScope || !next.scopes.some((s) => s.ready && s.name === standingScope)) {
				standingScope = next.scopes.find((s) => s.ready)?.name ?? '';
			}
			pollFailure.ok();
		} catch (err) {
			if (
				err instanceof ApiError &&
				(err.code === 'not_found' || err.code === 'connectors_not_enabled')
			) {
				gone =
					err.code === 'not_found'
						? `You have no connector named ${name}.`
						: 'Connectors are not on for this account yet.';
				return;
			}
			pollFailure.fail(err);
		}
	}

	onMount(() => {
		const stopClock = clock.use();
		void projectsStore.refresh(30_000);
		const stopPoll = pollWhileVisible(refresh);
		return () => {
			stopPoll();
			stopClock();
		};
	});

	const projectName = (id: string) => projectsStore.list?.find((p) => p.id === id)?.name ?? id;
	const grantProject = (g: ConnectorGrant) => g.project || projectName(g.project_id);
	const exists = (id: string) => projectsStore.list?.some((p) => p.id === id) ?? true;
	let picked = $derived(chosen.filter(exists));
	let live = $derived(grants.filter((g) => g.state !== 'ended'));
	let past = $derived(grants.filter((g) => g.state === 'ended'));

	let history = $derived(historyRows(past));
	/** A short history shows whole: "Show all 6" under five rows saves nothing. */
	let historyCapped = $derived(history.length > HISTORY_SHOWN + 3);
	let historyShown = $derived(
		historyCapped && !historyAll ? history.slice(0, HISTORY_SHOWN) : history
	);
	/** A history row's day is the day it ended, which is what the rows sort by. */
	const rowDay = (r: HistoryRow, now: Date) => dayLabel(r.ended_at ?? r.starts_at, now);
	/** History under one head a day ("Today", "Yesterday", "Thu 3 Dec"). */
	let historyDays = $derived.by(() => {
		const out: { day: string; rows: HistoryRow[] }[] = [];
		const now = new Date(clock.now);
		for (const r of historyShown) {
			const day = rowDay(r, now);
			const last = out.at(-1);
			if (last && last.day === day) last.rows.push(r);
			else out.push({ day, rows: [r] });
		}
		return out;
	});

	async function runCheck(successMessage?: string) {
		if (!c || checking) return;
		checking = true;
		checkNote = undefined;
		try {
			c = await checkConnector(c.name);
			editError = undefined;
			toast.success(successMessage ?? `${c.name} works.`);
		} catch (err) {
			checkNote = errorText(err, 'The check failed.');
			c = await getConnector(name).catch(() => c);
		} finally {
			checking = false;
		}
	}

	function openRename() {
		if (!c) return;
		newName = c.name;
		renameError = undefined;
		renaming = true;
	}

	async function rename() {
		if (!c || renameSaving) return;
		const checked = checkConnectorName(newName);
		if (checked.error) {
			renameError = checked.error;
			renameField?.focus();
			return;
		}
		renameSaving = true;
		renameError = undefined;
		try {
			const r = await patchConnector(c.name, { name: checked.value });
			renaming = false;
			await goto(resolve('/connectors/[name]', { name: r.name }), { replaceState: true });
			c = r;
		} catch (err) {
			renameError = errorText(err, 'Could not rename it.');
		} finally {
			renameSaving = false;
		}
	}

	function openReplace() {
		newToken = '';
		replaceError = undefined;
		replacing = true;
	}

	async function replace() {
		if (!c || replaceSaving) return;
		replaceSaving = true;
		replaceError = undefined;
		try {
			c = await patchConnector(c.name, { token: newToken });
			newToken = '';
			replacing = false;
			checkNote = undefined;
			toast.success('Token replaced.');
		} catch (err) {
			replaceError = errorText(err, 'Could not replace the token.');
		} finally {
			replaceSaving = false;
		}
	}

	/** AWS's role ARNs, pasted in step 4 of the setup. */
	let arns = $state<Record<string, string>>({});
	let arnsError = $state<string | undefined>(undefined);
	let arnsSaved = $state(false);
	let savingArns = $state(false);
	const arnInputs = $derived(kind?.inputs.filter((i) => i.kind === 'arn') ?? []);

	async function saveArns(e: SubmitEvent) {
		e.preventDefault();
		if (!c || savingArns) return;
		savingArns = true;
		arnsError = undefined;
		arnsSaved = false;
		try {
			c = await patchConnector(c.name, { inputs: { ...c.inputs, ...arns } });
			checkNote = undefined;
			editError = undefined;
			arnsSaved = true;
		} catch (err) {
			arnsError = errorText(err, 'Could not save the roles.');
			c = await getConnector(name).catch(() => c);
		} finally {
			savingArns = false;
		}
	}

	async function saveAzureConfig(e: SubmitEvent) {
		e.preventDefault();
		if (!c || azureSaving) return;
		const parsed = parseAzureConfigBlob(azureConfigBlob);
		if (!parsed.ok) {
			azureError = parsed.error;
			return;
		}
		await submitAzureInputs({ ...parsed.value });
	}

	async function saveAzureManual(e: SubmitEvent) {
		e.preventDefault();
		if (!c || azureSaving) return;
		const next: Record<string, string> = {};
		if (azureManual.tenant_id.trim()) next.tenant_id = azureManual.tenant_id.trim();
		if (azureManual.viewer_client_id.trim())
			next.viewer_client_id = azureManual.viewer_client_id.trim();
		if (azureManual.editor_client_id.trim())
			next.editor_client_id = azureManual.editor_client_id.trim();
		if (!next.tenant_id || (!next.viewer_client_id && !next.editor_client_id)) {
			azureError = 'Enter your tenant id and at least one client id.';
			return;
		}
		await submitAzureInputs(next);
	}

	async function submitAzureInputs(vals: Record<string, string | undefined>) {
		if (!c) return;
		azureSaving = true;
		azureError = undefined;
		azureSaved = false;
		const merged: Record<string, string> = { ...c.inputs };
		for (const [k, v] of Object.entries(vals)) {
			if (v) merged[k] = v;
		}
		try {
			c = await patchConnector(c.name, { inputs: merged });
			checkNote = undefined;
			editError = undefined;
			azureSaved = true;
			setup = await getConnectorSetup(c.name).catch(() => setup);
			toast.success(`${c.name} works.`);
		} catch (err) {
			azureError = errorText(err, 'Could not save the identities.');
			c = await getConnector(name).catch(() => c);
			if (c) {
				azureManual = {
					tenant_id: c.inputs.tenant_id ?? '',
					viewer_client_id: c.inputs.viewer_client_id ?? '',
					editor_client_id: c.inputs.editor_client_id ?? ''
				};
				azureAutoChecks = 0;
				azureLastAutoCheck = 0;
			}
		} finally {
			azureSaving = false;
		}
	}

	function openDetails() {
		if (!c) return;
		draft = { ...c.inputs };
		editError = undefined;
		editing = true;
	}

	let detailKeys = $derived.by(() => {
		if (!c) return [];
		return Object.keys(draft).concat(
			c.scopes
				.filter((s) => !s.ready || c?.kind === 'gcp' || c?.kind === 'grafana')
				.map((s) => `${s.name}_${scopeInput[c?.kind ?? ''] ?? 'service_account_id'}`)
				.filter((k) => !(k in draft))
		);
	});

	async function saveDetails() {
		if (!c || editSaving) return;
		editSaving = true;
		editError = undefined;
		try {
			c = await patchConnector(c.name, { inputs: draft });
			editing = false;
			checkNote = undefined;
			if (c.method === 'federate') setup = await getConnectorSetup(c.name);
			toast.success('Saved and checked.');
		} catch (err) {
			editError = errorText(err, 'Could not save the details.');
			c = await getConnector(name).catch(() => c);
		} finally {
			editSaving = false;
		}
	}

	async function setEnvDefault(on: boolean) {
		if (!c) return;
		try {
			c = await patchConnector(c.name, { env_default: on });
		} catch (err) {
			toastApiError(err, 'Could not change it.');
		}
	}

	async function setAutoExtend(input: HTMLInputElement) {
		if (!c) return;
		const on = input.checked;
		try {
			c = await patchConnector(c.name, { auto_extend: on });
		} catch (err) {
			input.checked = Boolean(c.auto_extend);
			toastApiError(err, 'Could not update auto-extend.');
		}
	}

	async function setAutoRead(input: HTMLInputElement) {
		if (!c) return;
		const on = input.checked;
		try {
			c = await patchConnector(c.name, { auto_read: on });
		} catch (err) {
			input.checked = Boolean(c.auto_read);
			toastApiError(err, 'Could not update auto-read.');
		}
	}

	const supportsNarrow = (conn: Connector) =>
		conn.has_narrow ??
		(conn.kind === 'aws' ||
			conn.kind === 'azure' ||
			conn.kind === 'cloudflare' ||
			conn.kind === 'github');

	function openProjectsSheet() {
		if (!c) return;
		narrow = c.projects.length !== 0;
		chosen = c.projects.filter(exists);
		projectFilter = '';
		projectsError = undefined;
		narrowing = undefined;
		changingProjects = true;
	}

	function saveProjects() {
		if (!c) return;
		projectsError = undefined;
		if (narrow && picked.length === 0) {
			projectsError = 'Tick at least one project.';
			return;
		}
		const keep = (id: string) => !narrow || picked.includes(id);
		const ending = live.filter((g) => !keep(g.project_id)).map(grantProject);
		const pausing = c.standing
			.filter((s) => !s.paused && !keep(s.project_id))
			.map((s) => projectName(s.project_id));
		if ((ending.length > 0 || pausing.length > 0) && !narrowing) {
			narrowing = { grants: ending, standing: pausing };
			return;
		}
		void commitProjects();
	}

	async function commitProjects() {
		if (!c || projectsSaving) return;
		projectsSaving = true;
		narrowing = undefined;
		try {
			c = await putConnectorProjects(c.name, narrow ? picked : []);
			grants = await listConnectorGrants(c.name);
			changingProjects = false;
			toast.success('Saved.');
		} catch (err) {
			projectsError = errorText(err, 'Could not save the list.');
		} finally {
			projectsSaving = false;
		}
	}

	function openStandingSheet() {
		if (!c) return;
		standingProject = '';
		standingScope = c.scopes.find((s) => s.ready)?.name ?? '';
		standingHours = 8;
		standingError = undefined;
		addingStanding = true;
	}

	async function addStanding() {
		if (!c || !standingProject || standingSaving) return;
		standingSaving = true;
		standingError = undefined;
		const rest = c.standing.filter((s) => s.project_id !== standingProject);
		try {
			c = await putConnectorStanding(c.name, [
				...rest,
				{
					project_id: standingProject,
					scope: standingScope,
					max_duration_s: standingHours * 3600
				}
			]);
			standingProject = '';
			addingStanding = false;
		} catch (err) {
			standingError = errorText(err, 'Could not save the standing grant.');
		} finally {
			standingSaving = false;
		}
	}

	async function removeStanding(projectId: string) {
		if (!c) return;
		try {
			c = await putConnectorStanding(
				c.name,
				c.standing.filter((s) => s.project_id !== projectId)
			);
		} catch (err) {
			toastApiError(err, 'Could not remove it.');
		}
	}

	let scopesReady = $derived(c?.scopes.filter((s) => s.ready) ?? []);
	/** A grant needs a running machine on a project the connector allows. */
	let grantable = $derived(
		(projectsStore.list ?? []).filter(
			(p) => p.state === 'running' && (!c || c.projects.length === 0 || c.projects.includes(p.id))
		)
	);
	/** A new grant ends the one the machine holds, so the dialog says which. */
	let grantReplaces = $derived(live.find((g) => g.project_id === grantTo));

	function openGrant() {
		if (!c) return;
		grantTo = grantable.length === 1 ? grantable[0].id : '';
		grantScope = scopesReady[0]?.name ?? '';
		grantHours = 1;
		grantError = undefined;
		granting = true;
	}

	async function grant() {
		if (!c || !grantTo || grantSaving) return;
		grantSaving = true;
		grantError = undefined;
		try {
			await createProjectGrant(grantTo, {
				connector: c.name,
				scope: grantScope || undefined,
				duration_s: grantHours * 3600
			});
			grants = await listConnectorGrants(c.name);
			granting = false;
			void focusAfterRender('grant-open');
		} catch (err) {
			grantError = errorText(err, 'Could not grant access.');
		} finally {
			grantSaving = false;
		}
	}

	async function revoke() {
		const g = revoking;
		if (!g || revokeBusy) return;
		revokeBusy = true;
		try {
			await revokeProjectGrant(g.project_id, g.id);
			grants = await listConnectorGrants(name);
			revoking = undefined;
			void focusAfterRender('grant-open');
		} catch (err) {
			toastApiError(err, 'Could not revoke the grant.');
		} finally {
			revokeBusy = false;
		}
	}

	async function disconnect(anyway = false) {
		if (!c || disconnecting) return;
		disconnecting = true;
		try {
			await deleteConnector(c.name, anyway);
			confirmDisconnect = false;
			toast.success(`Disconnected ${c.name}.`);
			await goto(resolve('/connectors'));
		} catch (err) {
			if (err instanceof ApiError && err.code === 'connector_tokens_live') {
				tokensLeft = {
					message: err.message,
					tokens: (err.detail?.tokens as string[] | undefined) ?? []
				};
				grants = await listConnectorGrants(c.name).catch(() => grants);
			} else {
				toastApiError(err, 'Could not disconnect it.');
			}
		} finally {
			disconnecting = false;
		}
	}

	function hours(s: number): string {
		const h = Math.round(s / 360) / 10;
		return h === 1 ? '1 hour' : `${h} hours`;
	}

	const VIA: Record<string, string> = {
		dashboard: 'You granted it from the dashboard',
		link: 'You granted it by a one-tap link',
		cli: 'You granted it from the CLI',
		standing: 'Granted by a standing grant',
		automatic: 'Automatic for its own repository'
	};
	const ENDED: Record<string, string> = {
		expired: 'expired',
		revoked: 'revoked',
		stopped: 'machine stopped',
		destroyed: 'machine destroyed',
		restored: 'machine restored',
		disconnected: 'disconnected',
		replaced: 'replaced'
	};

	/** How a past grant was given and how it ended, under its end day's head. */
	function historyMeta(r: HistoryRow): string {
		const now = new Date(clock.now);
		const via = VIA[r.first.granted_via] ?? `Granted via ${r.first.granted_via}`;
		const reason = ENDED[r.end_reason ?? ''] ?? 'ended';
		if (!r.ended_at) return `${via} at ${clockTime(r.starts_at)} · ${reason}`;
		const startDay = dayLabel(r.starts_at, now);
		const at = `at ${clockTime(r.starts_at)}`;
		const began =
			startDay === rowDay(r, now)
				? at
				: startDay === 'Yesterday'
					? `yesterday ${at}`
					: `on ${startDay} ${at}`;
		return `${via} ${began} · ${reason} ${clockTime(r.ended_at)}`;
	}

	const scopeInput: Record<string, string> = {
		aws: 'role_arn',
		azure: 'client_id',
		gcp: 'service_account',
		grafana: 'service_account_id'
	};

	const GITHUB_INTERNAL = new Set(['installation_id', 'org', 'owner', 'account']);
	function details(
		conn: Connector
	): { key: string; label: string; value: string; mono: boolean }[] {
		if (conn.kind === 'github') {
			const i = conn.inputs;
			const list = (i.accounts || i.account || '')
				.split(',')
				.map((a) => a.trim())
				.filter(Boolean);
			const value = list
				.map((a) => (i.org === 'true' && a === i.owner ? `${a} (organization)` : a))
				.join(', ');
			const rest = Object.entries(i)
				.filter(([k]) => k !== 'accounts' && !GITHUB_INTERNAL.has(k))
				.map(([k, v]) => ({ key: k, label: labelOf(k), value: v, mono: true }));
			return [
				...(value
					? [
							{
								key: 'accounts',
								label: list.length === 1 ? 'Account' : 'Accounts',
								value,
								mono: false
							}
						]
					: []),
				...rest
			];
		}
		return Object.entries(conn.inputs)
			.filter(([k]) => !(k === 'account' && conn.inputs.accounts))
			.map(([k, v]) => ({ key: k, label: labelOf(k), value: v, mono: true }));
	}

	function repoSummary(repos: { push: boolean }[]): string {
		const ro = repos.filter((r) => !r.push).length;
		const n = `${repos.length} ${repos.length === 1 ? 'repository' : 'repositories'}`;
		return ro > 0 ? `${n}, ${ro} read only` : n;
	}
</script>

<svelte:head><title>{title(`${name} · Connectors`)}</title></svelte:head>

<!-- The head's line is the connector's state: its provider and whether it works. -->
{#snippet stateLine()}
	{#if c}<span class="state-line"
			><ProviderIcon kind={c.kind} size={16} /><span>{c.title}</span><span
				class="state-sep"
				aria-hidden="true">·</span
			><ConnectorStatus {c} /></span
		>{/if}
{/snippet}

{#snippet headerAction()}
	{#if c}
		{#if c.kind === 'github'}
			<a
				class="hk-btn-secondary hk-btn-sm"
				href={resolve('/connectors/connect/[kind]', { kind: 'github' })}
				data-testid="change-repos">Change repositories</a
			>
		{:else}
			<a
				class="hk-btn-secondary hk-btn-sm"
				href={resolve('/connectors/connect/[kind]', { kind: c.kind })}
				data-testid="connect-another">Connect another</a
			>
		{/if}
	{/if}
{/snippet}

<!-- A scope as a cell prints it: a named scope in mono, a narrow one grouped with +N more. -->
{#snippet scopeCell(scope: string)}
	<ScopeValue {scope} />
{/snippet}

<!-- The connector's own named scopes, each with what it allows. One scope needs no choice. -->
{#snippet scopePick(id: string, value: string, set: (v: string) => void)}
	{#if scopesReady.length === 0}
		<div>
			<span class="hk-field-label">Scope</span>
			<p class="hk-field-help scope-none">You have no scope set up on this connector.</p>
		</div>
	{:else if scopesReady.length === 1}
		<div>
			<span class="hk-field-label">Scope</span>
			<p class="scope-one">
				<span class="hk-mono">{scopesReady[0].name}</span>
				<span class="scope-means">{scopesReady[0].description}</span>
			</p>
		</div>
	{:else}
		<fieldset class="scope-set">
			<legend class="hk-field-label">Scope</legend>
			{#each scopesReady as s (s.name)}
				<label class="hk-check scope-opt">
					<input
						type="radio"
						name={`${id}-scope`}
						value={s.name}
						checked={value === s.name}
						onchange={() => set(s.name)}
					/>
					<span>
						<span class="hk-mono scope-name">{s.name}</span>
						<span class="scope-means">{s.description}</span>
					</span>
				</label>
			{/each}
		</fieldset>
	{/if}
{/snippet}

{#snippet hoursPick(id: string, label: string, value: number, set: (v: number) => void)}
	<div>
		<label class="hk-field-label" for={id}>{label}</label>
		<select {id} class="hk-select" {value} onchange={(e) => set(Number(e.currentTarget.value))}>
			{#each [1, 4, 8, 12, 24] as h (h)}
				<option value={h}>{h === 1 ? '1 hour' : `${h} hours`}</option>
			{/each}
		</select>
	</div>
{/snippet}

{#snippet setupSection(conn: Connector, st: ConnectorSetup)}
	<section class="hk-section" aria-labelledby="setup-h" data-testid="connector-setup">
		<div class="hk-section-head">
			<h2 id="setup-h" class="hk-h2-app">Setup in {conn.title}</h2>
		</div>
		{#if conn.kind === 'azure' && (st.deploy_url || st.cloud_shell_script)}
			{@const activeTemplate = azureScope === 'rg' && st.template_rg ? st.template_rg : (st.template ?? '')}
			{@const activeDeployUrl = azureScope === 'rg' && st.deploy_rg_url ? st.deploy_rg_url : st.deploy_url}
			{@const activeShellScript = st.cloud_shell_script
				? customizeAzureCloudShellScript(st.cloud_shell_script, {
						includeDataPlanes: azureDataPlanes,
						scope: azureScope,
						resourceGroup: azureRG
					})
				: ''}
			{@const activeCliCmd = buildAzureCLICommand(
				st.cli_command ?? `repose connectors setup ${conn.name}`,
				{
					includeDataPlanes: azureDataPlanes,
					scope: azureScope,
					resourceGroup: azureRG
				}
			)}
			<div
				class="hk-tabs hk-tabs--rule hk-col-form"
				role="tablist"
				aria-label="Azure setup method"
				data-testid="azure-setup-tabs"
			>
				{#each AZURE_TABS as t, i (t.value)}
					<button
						type="button"
						role="tab"
						id={`azure-tab-${t.value}`}
						aria-selected={azureTab === t.value}
						aria-controls={`azure-panel-${t.value}`}
						tabindex={azureTab === t.value ? 0 : -1}
						onclick={() => (azureTab = t.value)}
						onkeydown={(e) => onAzureTabKeydown(e, i)}>{t.label}</button
					>
				{/each}
			</div>

			<div
				id={`azure-panel-${azureTab}`}
				role="tabpanel"
				aria-labelledby={`azure-tab-${azureTab}`}
				class="azure-panel"
			>
				<div class="azure-controls hk-col-form">
					<label class="hk-check">
						<input
							type="checkbox"
							checked={azureScope === 'rg'}
							onchange={(e) => (azureScope = e.currentTarget.checked ? 'rg' : 'subscription')}
							data-testid="azure-scope-rg"
						/>
						<span>Limit roles to one resource group</span>
					</label>
					{#if azureTab !== 'deploy'}
						{#if azureScope === 'rg'}
							<div class="azure-rg-field">
								<label class="hk-field-label" for="az-rg">Existing resource group</label>
								<input
									id="az-rg"
									class="hk-input mono"
									bind:value={azureRG}
									placeholder="my-resource-group"
									autocomplete="off"
									spellcheck="false"
								/>
							</div>
						{/if}
						<label class="hk-check">
							<input
								type="checkbox"
								bind:checked={azureDataPlanes}
								data-testid="azure-data-planes"
							/>
							<span>Include data-plane roles (Storage, ACR, Key Vault, OpenAI, Log Analytics)</span>
						</label>
					{/if}
				</div>

				{#if azureTab === 'deploy'}
					<ol class="steps hk-col-form" data-testid="azure-deploy-steps">
						<li>
							<div class="step-body">
								<p class="step-lead">
									Open the {azureScope === 'rg' ? 'resource-group' : 'subscription'} ARM template in Azure
									Portal.
								</p>
								<div class="azure-action-row">
									{#if activeDeployUrl}
										<!-- eslint-disable svelte/no-navigation-without-resolve -- an Azure portal URL -->
										<a
											class="hk-btn hk-btn-sm"
											data-testid="azure-deploy-btn"
											href={activeDeployUrl}
											target="_blank"
											rel="noopener noreferrer"
											>Deploy to Azure<span class="ext-arrow" aria-hidden="true">↗</span></a
										>
										<!-- eslint-enable svelte/no-navigation-without-resolve -->
									{/if}
									{#if activeTemplate}
										<a
											class="hk-btn-ghost hk-btn-sm"
											data-testid="azure-template-download"
											download={`repose-${conn.name}-${azureScope}.json`}
											href={`data:application/json;charset=utf-8,${encodeURIComponent(activeTemplate)}`}
											>Download JSON</a
										>
									{/if}
								</div>
							</div>
						</li>
						<li>
							<span>
								In Azure Portal, pick your {azureScope === 'rg'
									? 'subscription and resource group'
									: 'subscription and region'}, review the data-plane checkboxes, and create the
								deployment.
							</span>
						</li>
						<li>
							<span>
								Open the deployment’s <span class="step-em">Outputs</span> tab and copy
								<code>reposeConfig</code>.
							</span>
						</li>
						<li>
							<form
								autocomplete="off"
								class="arns"
								onsubmit={saveAzureConfig}
								data-testid="azure-config-form"
							>
								<label class="step-label" for="azure-config-blob"
									>Paste <code>reposeConfig</code></label
								>
								<input
									id="azure-config-blob"
									class="hk-input mono"
									bind:value={azureConfigBlob}
									placeholder={'{"tenant_id":"...","viewer_client_id":"...","editor_client_id":"..."}'}
									autocomplete="off"
									spellcheck="false"
									data-bwignore
									data-1p-ignore
									data-lpignore="true"
									data-form-type="other"
								/>
								<div>
									<button
										type="submit"
										class="hk-btn-secondary hk-btn-sm"
										aria-disabled={azureSaving ? 'true' : undefined}
										>{azureSaving ? 'Checking…' : 'Save and check'}</button
									>
								</div>
								{#if azureError}<p class="hk-field-error" role="alert">{azureError}</p>{/if}
								{#if azureSaved && conn.status !== 'broken'}<p
										class="ok"
										role="status"
										data-testid="azure-saved-ok"
									>
										Azure accepted the identities.
									</p>{/if}
							</form>
						</li>
					</ol>
					{#if activeTemplate}
						<div class="hk-col-list azure-disc">
							<Disclosure
								bind:open={templateOpen}
								label="Show the ARM template"
								openLabel="Hide the ARM template"
							>
								<CodeBlock
									code={activeTemplate}
									lang="text"
									title={`repose-${conn.name}-${azureScope}.json`}
									copyLabel="Copy the template"
									maxHeight="24rem"
								/>
							</Disclosure>
						</div>
					{/if}
				{:else if azureTab === 'shell'}
					<ol class="steps hk-col-form" data-testid="azure-shell-steps">
						<li>
							<span>
								Open
								<!-- eslint-disable svelte/no-navigation-without-resolve -- Azure Cloud Shell URL -->
								<a
									class="hk-link"
									href={st.cloud_shell_url ?? 'https://shell.azure.com/bash'}
									target="_blank"
									rel="noopener noreferrer">Azure Cloud Shell</a
								>, pick <span class="step-em">Bash</span>, and choose
								<span class="step-em">No storage account required</span>.
								<!-- eslint-enable svelte/no-navigation-without-resolve -->
							</span>
						</li>
						<li>
							<span>Paste and run the script below.</span>
						</li>
					</ol>
					<div class="hk-col-list">
						<CodeBlock
							code={activeShellScript}
							lang="text"
							title="azure-cloud-shell.sh"
							copyLabel="Copy the script"
							maxHeight="24rem"
						/>
					</div>
					{#if conn.status === 'broken' && conn.status_reason === 'setup'}
						<p class="note hk-col-prose azure-wait" role="status" data-testid="azure-shell-wait">
							{st.callback_url
								? 'This page updates on its own when the script finishes.'
								: 'Paste the JSON printed at the end under Azure Portal, or check again.'}
						</p>
					{/if}
				{:else}
					<p class="note hk-col-prose azure-cli-note">
						Sign in with <code>az login</code> on your laptop, then run:
					</p>
					<div class="hk-col-list" data-testid="azure-cli-block">
						<CodeBlock
							code={activeCliCmd}
							lang="text"
							title="Local CLI"
							copyLabel="Copy the command"
						/>
					</div>
				{/if}
			</div>

			<div class="hk-col-list azure-disc">
				<Disclosure
					bind:open={azureManualOpen}
					label="Manual setup and OIDC details"
					openLabel="Hide manual setup"
				>
					<dl class="hk-facts hk-col-form">
						<div>
							<dt>Identity provider</dt>
							<dd class="mono">{st.issuer}</dd>
						</div>
						<div>
							<dt>Audience</dt>
							<dd class="mono">{st.audience}</dd>
						</div>
						{#each st.scopes as s (s.name)}
							<div>
								<dt>{s.name}</dt>
								<dd>
									<span class="mono sub">{s.sub}</span>
									{#if s.client_id}<span class="muted"
											>identity <span class="mono">{s.client_id}</span></span
										>{/if}
								</dd>
							</div>
						{/each}
					</dl>
					<form
						autocomplete="off"
						class="arns hk-col-form azure-manual-form"
						onsubmit={saveAzureManual}
						data-testid="azure-manual-form"
					>
						<label class="hk-field-label" for="az-man-tenant">Tenant id</label>
						<input
							id="az-man-tenant"
							class="hk-input mono"
							bind:value={azureManual.tenant_id}
							placeholder="00000000-0000-0000-0000-000000000000"
							autocomplete="off"
							spellcheck="false"
						/>
						<label class="hk-field-label" for="az-man-viewer">Viewer client id</label>
						<input
							id="az-man-viewer"
							class="hk-input mono"
							bind:value={azureManual.viewer_client_id}
							placeholder="00000000-0000-0000-0000-000000000000"
							autocomplete="off"
							spellcheck="false"
						/>
						<label class="hk-field-label" for="az-man-editor">Editor client id</label>
						<input
							id="az-man-editor"
							class="hk-input mono"
							bind:value={azureManual.editor_client_id}
							placeholder="00000000-0000-0000-0000-000000000000"
							autocomplete="off"
							spellcheck="false"
						/>
						<div>
							<button
								type="submit"
								class="hk-btn-secondary hk-btn-sm"
								aria-disabled={azureSaving ? 'true' : undefined}
								>{azureSaving ? 'Checking…' : 'Save and check'}</button
							>
						</div>
						{#if azureError}<p class="hk-field-error" role="alert">{azureError}</p>{/if}
					</form>
					{#if st.commands}
						<h3 class="hk-group-label cmd-h">Existing app registrations</h3>
						<CodeBlock
							code={st.commands}
							lang="text"
							title="azure-app-credentials.sh"
							copyLabel="Copy the commands"
							maxHeight="20rem"
						/>
					{/if}
				</Disclosure>
			</div>
		{:else}
			<dl class="hk-facts hk-col-form">
				<div>
					<dt>Identity provider</dt>
					<dd class="mono">{st.issuer}</dd>
				</div>
				<div>
					<dt>Audience</dt>
					<dd class="mono">{st.audience}</dd>
				</div>
				{#each st.scopes as s (s.name)}
					<div>
						<dt>{s.name}</dt>
						<dd>
							<span class="mono sub">{s.sub}</span>
							{#if s.role_name}<span class="muted">role {s.role_name}</span>{/if}
							{#if s.client_id}<span class="muted"
									>identity <span class="mono">{s.client_id}</span></span
								>{/if}
							{#if s.principal}<span class="mono sub">{s.principal}</span>{/if}
						</dd>
					</div>
				{/each}
			</dl>
			{#if st.template}
				<ol class="steps hk-col-form" data-testid="aws-steps">
					<li>
						<div class="step-body">
							<p class="step-lead">Download the CloudFormation template.</p>
							<div class="azure-action-row">
								<a
									class="hk-btn-secondary hk-btn-sm"
									data-testid="template-download"
									download={`repose-${conn.name}.yaml`}
									href={`data:application/x-yaml;charset=utf-8,${encodeURIComponent(st.template)}`}
									>Download the template</a
								>
							</div>
						</div>
					</li>
					<li>
						<span>
							Open the
							<!-- eslint-disable svelte/no-navigation-without-resolve -- an AWS console URL -->
							<a class="hk-link" href={st.console_url} target="_blank" rel="noopener noreferrer"
								>CloudFormation console</a
							>, choose <span class="step-em">Upload a template file</span>, pick the file, and create the stack.
							<!-- eslint-enable svelte/no-navigation-without-resolve -->
						</span>
					</li>
					<li>
						<span
							>When the stack is complete, open its <span class="step-em">Outputs</span> tab and copy the two role ARNs.</span
						>
					</li>
					<li>
						<form autocomplete="off" class="arns" onsubmit={saveArns} data-testid="arns-form">
							<span>Paste them here.</span>
							{#each arnInputs as i (i.name)}
								<label class="hk-field-label" for={`arn-${i.name}`}>{i.label}</label>
								<input
									id={`arn-${i.name}`}
									class="hk-input mono"
									bind:value={arns[i.name]}
									placeholder="arn:aws:iam::123456789012:role/…"
									autocomplete="off"
									spellcheck="false"
									data-bwignore
									data-1p-ignore
									data-lpignore="true"
									data-form-type="other"
								/>
							{/each}
							<div>
								<button
									type="submit"
									class="hk-btn-secondary hk-btn-sm"
									aria-disabled={savingArns ? 'true' : undefined}
									>{savingArns ? 'Checking…' : 'Save and check'}</button
								>
							</div>
							{#if arnsError}<p class="hk-field-error" role="alert">{arnsError}</p>{/if}
							{#if arnsSaved && conn.status !== 'broken'}<p
									class="ok"
									role="status"
									data-testid="arns-ok"
								>
									AWS accepted the roles.
								</p>{/if}
						</form>
					</li>
				</ol>
				<div class="hk-col-list">
					<Disclosure
						bind:open={templateOpen}
						label="Show the template"
						openLabel="Hide the template"
					>
						<CodeBlock
							code={st.template}
							lang="text"
							title="repose-connector.yaml"
							copyLabel="Copy the template"
							maxHeight="24rem"
						/>
					</Disclosure>
				</div>
			{/if}
			{#if st.commands}
				<h3 class="hk-group-label cmd-h">{st.commands_title}</h3>
				<p class="note hk-col-prose">
					{#if conn.kind === 'azure'}
						Run these after <code>az login</code>, or do the same in the
					{:else}
						Run these after <code>gcloud auth login</code>, or do the same in the
					{/if}
					<!-- eslint-disable-next-line svelte/no-navigation-without-resolve -- a cloud console URL -->
					<a class="hk-link" href={st.console_url} target="_blank" rel="noopener noreferrer"
						>{conn.kind === 'azure' ? 'Azure portal' : 'Google Cloud console'}</a
					>.
				</p>
				<CodeBlock
					code={st.commands}
					lang="text"
					title={conn.kind === 'azure' ? 'azure-setup.sh' : 'gcp-setup.sh'}
					copyLabel="Copy the commands"
					maxHeight="24rem"
				/>
			{/if}
		{/if}
	</section>
{/snippet}

<PageShell
	title={name}
	crumbs={[{ label: 'Connectors', href: resolve('/connectors') }]}
	lede={c ? stateLine : undefined}
	width="list"
	action={headerAction}
>
	{#if gone}
		<section class="hk-section" data-testid="connector-gone">
			<div class="hk-empty-row">
				<h3 class="hk-empty-title">{gone}</h3>
				<a class="hk-link hk-link--solo" href={resolve('/connectors')}>All connectors</a>
			</div>
		</section>
	{/if}
	<LoadState
		status={c ? 'ready' : loadError ? 'failed' : gone ? 'ready' : 'loading'}
		error={loadError}
		onretry={load}
	>
		{#if c}
			{@const setupFirst = c.status === 'broken' && c.status_reason === 'setup'}
			{#if c.status === 'broken' || checkNote}
				<div class="notice hk-col-form">
					{#if c.status === 'broken'}
						<div
							class="hk-banner"
							class:hk-banner--err={c.status_reason !== 'setup'}
							class:hk-banner--info={c.status_reason === 'setup'}
							role="status"
							data-testid="connector-broken"
							data-reason={c.status_reason}
						>
							<p>
								{#if c.status_reason === 'setup' && c.kind === 'azure'}
									Not set up yet. Deploy the Azure template or run a setup command below.
								{:else if c.status_reason === 'setup' && c.kind === 'gcp'}
									Not set up yet. Run the commands below, then check again.
								{:else if c.status_reason === 'setup'}
									Not set up yet. Follow the steps below.
								{:else if c.status_reason === 'signin_needed'}
									GitHub needs you to sign in again.
									<a
										href={resolve('/connectors/connect/[kind]', { kind: 'github' })}
										data-testid="github-signin">Sign in to GitHub</a
									>
								{:else if c.method === 'federate'}
									{c.title} refused the roles. Check them below.
								{:else if c.status_reason === 'check_failed'}
									The last check failed. Replace the token or check again.
								{:else}
									{c.title} refused the token. Replace it to keep using this connector.
								{/if}
							</p>
							{#if c.status_reason !== 'signin_needed'}
								<div class="banner-actions">
									{#if c.has_token}
										<button type="button" class="hk-btn-secondary hk-btn-sm" onclick={openReplace}
											>Replace token</button
										>
									{/if}
									<button
										type="button"
										class="hk-btn-secondary hk-btn-sm"
										aria-disabled={checking ? 'true' : undefined}
										onclick={() => runCheck()}>{checking ? 'Checking…' : 'Check again'}</button
									>
								</div>
							{/if}
						</div>
					{/if}
					{#if checkNote}<p class="hk-field-error" role="alert" data-testid="check-note">
							{checkNote}
						</p>{/if}
				</div>
			{/if}

			{#if setup && setupFirst}{@render setupSection(c, setup)}{/if}

			<section class="hk-section" aria-labelledby="grants-h">
				<div class="hk-section-head">
					<h2 id="grants-h" class="hk-h2-app">
						Grants{#if live.length > 0}<span class="hk-count">{live.length}</span>{/if}
					</h2>
					<button
						type="button"
						id="grant-open"
						class="hk-btn-secondary hk-btn-sm"
						aria-haspopup="dialog"
						data-testid="grant-open"
						onclick={openGrant}>Grant…</button
					>
				</div>
				{#if live.length === 0}
					<div class="hk-empty-row" data-testid="no-live-grants">
						<h3 class="hk-empty-title">You have no live grants.</h3>
					</div>
				{:else}
					<table class="hk-table hk-list" data-testid="live-grants" aria-label="Live grants">
						<thead>
							<tr>
								<th scope="col">Project</th>
								<th scope="col" class="hk-cell-fit hk-desk">Scope</th>
								<th scope="col" class="hk-cell-fit hk-desk">Ends</th>
								<th scope="col" class="hk-cell-act"><span class="hk-sr">Revoke</span></th>
							</tr>
						</thead>
						<tbody>
							{#each live as g (g.id)}
								<tr>
									<td class="hk-cell-name">
										{#if exists(g.project_id)}
											<a class="hk-name-link" href={resolve('/projects/[id]', { id: g.project_id })}
												>{grantProject(g)}</a
											>
										{:else}
											{grantProject(g)}
										{/if}
										{#if g.state === 'pending'}<span
												class="pending"
												class:pending--refused={isGrantRefused(g.pending_reason)}
												>{grantPendingWord(g.pending_reason).toLowerCase()}</span
											>{/if}
										<span class="hk-row-sub"
											><ScopeValue scope={g.scope} mono={false} /> · ends {stampTime(
												g.expires_at
											)}</span
										>
									</td>
									<td class="hk-cell-fit hk-desk scope-cell">{@render scopeCell(g.scope)}</td>
									<td class="hk-cell-fit hk-desk">{stampTime(g.expires_at)}</td>
									<td class="hk-cell-act"
										><button
											type="button"
											class="hk-btn-ghost hk-btn-sm"
											aria-label={`Revoke ${grantProject(g)}'s grant…`}
											onclick={() => (revoking = g)}>Revoke…</button
										></td
									>
								</tr>
							{/each}
						</tbody>
					</table>
				{/if}
			</section>

			<section class="hk-section" aria-labelledby="standing-h">
				<div class="hk-section-head">
					<h2 id="standing-h" class="hk-h2-app">Standing grants</h2>
					<button
						type="button"
						id="standing-open"
						class="hk-btn-secondary hk-btn-sm"
						aria-haspopup="dialog"
						onclick={openStandingSheet}>Add standing grant</button
					>
				</div>
				{#if c.standing.length === 0}
					<div class="hk-empty-row">
						<h3 class="hk-empty-title">You have no standing grants.</h3>
					</div>
				{:else}
					<table class="hk-table hk-list" data-testid="standing" aria-label="Standing grants">
						<thead>
							<tr>
								<th scope="col">Project</th>
								<th scope="col" class="hk-cell-fit hk-desk">Scope</th>
								<th scope="col" class="hk-cell-fit hk-desk">Renewed every</th>
								<th scope="col" class="hk-cell-act"><span class="hk-sr">Remove</span></th>
							</tr>
						</thead>
						<tbody>
							{#each c.standing as s (s.project_id)}
								<tr>
									<td class="hk-cell-name">
										{#if exists(s.project_id)}
											<a class="hk-name-link" href={resolve('/projects/[id]', { id: s.project_id })}
												>{projectName(s.project_id)}</a
											>
										{:else}
											{projectName(s.project_id)}
										{/if}
										{#if s.paused}<span class="pending" data-testid="standing-paused"
												>paused, not an allowed project</span
											>{/if}
										<span class="hk-row-sub"
											><ScopeValue scope={s.scope} mono={false} /> · every {hours(
												s.max_duration_s
											)}</span
										>
									</td>
									<td class="hk-cell-fit hk-desk scope-cell">{@render scopeCell(s.scope)}</td>
									<td class="hk-cell-fit hk-desk">{hours(s.max_duration_s)}</td>
									<td class="hk-cell-act">
										<button
											type="button"
											class="hk-btn-ghost hk-btn-sm"
											aria-label={`Remove ${projectName(s.project_id)}'s standing grant`}
											onclick={() => removeStanding(s.project_id)}>Remove</button
										>
									</td>
								</tr>
							{/each}
						</tbody>
					</table>
				{/if}
			</section>

			<section class="hk-section" aria-labelledby="details-h">
				<div class="hk-section-head">
					<h2 id="details-h" class="hk-h2-app">Details</h2>
				</div>
				<dl class="hk-facts hk-col-form">
					<div>
						<dt>Projects</dt>
						<dd class="fact-row" data-testid="connector-reach">
							<span>
								{#if c.projects.length === 0}
									Every project
								{:else}
									{c.projects.filter(exists).map(projectName).join(', ') || 'No projects'}
								{/if}
							</span>
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm fact-action"
								aria-haspopup="dialog"
								onclick={openProjectsSheet}>Change</button
							>
						</dd>
					</div>
					<div>
						<dt>Status</dt>
						<dd class="fact-row">
							<span class="status-val">
								<ConnectorStatus {c} />
								{#if c.checked_at}<span class="muted">checked {stampTime(c.checked_at)}</span>{/if}
							</span>
							{#if c.status !== 'broken'}
								<button
									type="button"
									class="hk-btn-ghost hk-btn-sm fact-action"
									aria-disabled={checking ? 'true' : undefined}
									onclick={() => runCheck()}>{checking ? 'Checking…' : 'Check now'}</button
								>
							{/if}
						</dd>
					</div>
					{#each details(c) as d (d.key)}
						<div>
							<dt>{d.label}</dt>
							<dd class:mono={d.mono}>{d.value}</dd>
						</div>
					{/each}
					{#if c.upstream_mcp}
						<div>
							<dt>MCP server</dt>
							<dd class="mono">{c.upstream_mcp}</dd>
						</div>
					{/if}
					<div>
						<dt>Tools</dt>
						<dd data-testid="connector-tools">
							{#if c.mcp_off}
								You get tools once you turn on MCP in {c.title}. Until then, agents reach its API at
								<code>$COOLIFY_URL</code>.
							{:else if c.tools.length > 0}
								<FactList items={c.tools.map((name) => ({ name }))} noun="tools" mono />
							{:else}
								Shown after first use
							{/if}
						</dd>
					</div>
					{#if c.repositories && c.repositories.length > 0}
						<div>
							<dt>Repositories</dt>
							<dd data-testid="connector-repos">
								<FactList
									items={c.repositories.map((rp) => ({
										name: rp.name,
										note: rp.push ? undefined : 'read only'
									}))}
									noun="repositories"
									summary={repoSummary(c.repositories)}
									mono
									onrefresh={c.kind === 'github'
										? () => runCheck('Repositories refreshed.')
										: undefined}
									refreshing={checking}
								/>
							</dd>
						</div>
					{/if}
					<div>
						<dt>Scopes</dt>
						<dd>
							{#each c.scopes as s (s.name)}
								<span class="scope"
									><span class="mono">{s.name}</span>
									<span class="scope-means">{s.description}{s.ready ? '' : ' (not set up)'}</span
									></span
								>
							{/each}
						</dd>
					</div>
					{#if c.has_env}
						<div>
							<dt>Command line</dt>
							<dd>
								<label class="hk-check env-check">
									<input
										type="checkbox"
										checked={c.env_default}
										onchange={(e) => setEnvDefault(e.currentTarget.checked)}
										data-testid="env-default"
									/>
									<span>Your command-line tools use this connector</span>
								</label>
							</dd>
						</div>
					{/if}
					<div>
						<dt>Approvals</dt>
						<dd class="approval-checks">
							<label class="hk-check env-check">
								<input
									type="checkbox"
									checked={Boolean(c.auto_extend)}
									onchange={(e) => setAutoExtend(e.currentTarget)}
									data-testid="auto-extend"
								/>
								<span>Auto-extend live grants on covered scopes</span>
							</label>
							{#if supportsNarrow(c)}
								<label class="hk-check env-check">
									<input
										type="checkbox"
										checked={Boolean(c.auto_read)}
										onchange={(e) => setAutoRead(e.currentTarget)}
										data-testid="auto-read"
									/>
									<span>Auto-approve safe reads (metadata, logs, and repos)</span>
								</label>
							{/if}
						</dd>
					</div>
				</dl>
			</section>

			{#if setup && !setupFirst}{@render setupSection(c, setup)}{/if}

			{#if history.length > 0}
				<section class="hk-section" aria-labelledby="history-h" data-testid="grant-history">
					<div class="hk-section-head">
						<h2 id="history-h" class="hk-h2-app">History</h2>
					</div>
					<table class="hk-table hk-list history" aria-labelledby="history-h">
						<thead>
							<tr>
								<th scope="col">Project</th>
								<th scope="col" class="hk-cell-fit hk-desk">Scope</th>
								<th scope="col" class="hk-cell-fit hk-desk">Granted</th>
							</tr>
						</thead>
						{#each historyDays as d, i (i)}
							<tbody>
								<tr class="day">
									<th scope="colgroup" colspan="3" class="hk-group-label">{d.day}</th>
								</tr>
								{#each d.rows as r (r.first.id)}
									<tr data-end={r.end_reason ?? ''}>
										<td class="hk-cell-name">
											{grantProject(r.first)}
											<span class="hk-row-sub"
												><ScopeValue scope={r.first.scope} mono={false} /> · {historyMeta(r)}</span
											>
										</td>
										<td class="hk-cell-fit hk-desk scope-cell"
											>{@render scopeCell(r.first.scope)}</td
										>
										<td class="hk-cell-fit hk-desk">{historyMeta(r)}</td>
									</tr>
								{/each}
							</tbody>
						{/each}
					</table>
					{#if historyCapped}
						<div class="more">
							<button
								type="button"
								class="hk-btn-ghost hk-btn-sm"
								aria-expanded={historyAll}
								onclick={() => (historyAll = !historyAll)}
								>{historyAll ? 'Show fewer' : `Show all ${history.length}`}</button
							>
						</div>
					{/if}
				</section>
			{/if}

			<section class="hk-section" aria-labelledby="manage-h">
				<div class="hk-section-head">
					<h2 id="manage-h" class="hk-h2-app">Manage</h2>
				</div>
				<div class="row-actions">
					<button
						type="button"
						class="hk-btn-secondary hk-btn-sm"
						aria-haspopup="dialog"
						onclick={openRename}>Rename</button
					>
					{#if c.kind !== 'github'}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							aria-haspopup="dialog"
							data-testid="change-details"
							onclick={openDetails}>Change details</button
						>
					{/if}
					{#if c.has_token}
						<button
							type="button"
							class="hk-btn-secondary hk-btn-sm"
							aria-haspopup="dialog"
							onclick={openReplace}>Replace token</button
						>
					{/if}
					<button
						type="button"
						class="hk-btn-danger hk-btn-sm"
						aria-haspopup="dialog"
						onclick={() => {
							tokensLeft = undefined;
							confirmDisconnect = true;
						}}>Disconnect…</button
					>
				</div>
			</section>
		{/if}
	</LoadState>
</PageShell>

{#if c}
	<Dialog
		bind:open={granting}
		title={`Grant ${c.name}`}
		size="md"
		onsubmit={grant}
		submitLabel="Grant"
		submitDisabled={!grantTo || scopesReady.length === 0}
		busy={grantSaving}
		busyLabel="Granting…"
		testid="grant-form"
		onclose={() => (granting = false)}
	>
		<div class="hk-fields">
			<div>
				<label class="hk-field-label" for="grant-project">Project</label>
				<select
					id="grant-project"
					class="hk-select"
					bind:value={grantTo}
					disabled={grantable.length === 0}
					aria-describedby={grantReplaces ? 'grant-replaces' : undefined}
					data-autofocus
				>
					{#if grantable.length === 0}
						<option value="">No project is running</option>
					{:else}
						<option value="">Choose…</option>
						{#each grantable as p (p.id)}
							<option value={p.id}>{p.name}</option>
						{/each}
					{/if}
				</select>
				{#if grantReplaces}
					<p class="hk-field-help" id="grant-replaces" data-testid="grant-replaces">
						You replace its live grant (<ScopeValue scope={grantReplaces.scope} mono={false} />,
						ends {stampTime(grantReplaces.expires_at)}).
					</p>
				{/if}
			</div>
			{@render scopePick('grant', grantScope, (v) => (grantScope = v))}
			{@render hoursPick('grant-hours', 'Duration', grantHours, (v) => (grantHours = v))}
			{#if grantError}<p class="hk-field-error" role="alert" data-testid="grant-error">
					{grantError}
				</p>{/if}
		</div>
	</Dialog>

	{#if revoking}
		{@const g = revoking}
		<ConfirmDialog
			open={!!revoking}
			title={`Revoke ${grantProject(g)}'s grant?`}
			description={`Agents on ${grantProject(g)} lose ${c.name} right away.`}
			confirmLabel="Revoke"
			cancelLabel="Keep it"
			tone="danger"
			busy={revokeBusy}
			busyLabel="Revoking…"
			testid="confirm-revoke-grant"
			onconfirm={revoke}
			onclose={() => (revoking = undefined)}
		/>
	{/if}

	<Dialog
		bind:open={renaming}
		title="Rename connector"
		size="sm"
		onsubmit={rename}
		submitLabel="Rename"
		busy={renameSaving}
		busyLabel="Renaming…"
		onclose={() => (renaming = false)}
	>
		<div>
			<label for="cn-rename" class="hk-field-label">Name</label>
			<input
				id="cn-rename"
				class="hk-input mono"
				bind:this={renameField}
				bind:value={newName}
				oninput={() => (renameError = undefined)}
				autocomplete="off"
				spellcheck="false"
				data-autofocus
				data-bwignore
				data-1p-ignore
				data-lpignore="true"
				data-form-type="other"
				aria-invalid={renameError ? 'true' : undefined}
				aria-describedby={renameError ? 'cn-rename-error' : 'cn-rename-help'}
			/>
			<p class="hk-field-help" id="cn-rename-help">
				{#if renameSavedAs}Saved as <span class="hk-mono">{renameSavedAs}</span>. {/if}Agents see
				this name.
			</p>
			{#if renameError}<p id="cn-rename-error" class="hk-field-error" role="alert">
					{renameError}
				</p>{/if}
		</div>
	</Dialog>

	<Dialog
		bind:open={replacing}
		title="Replace token"
		size="sm"
		onsubmit={replace}
		submitLabel="Replace"
		busy={replaceSaving}
		busyLabel="Checking…"
		testid="replace-form"
		onclose={() => (replacing = false)}
	>
		<div>
			<label for="cn-token" class="hk-field-label">New token</label>
			<input
				id="cn-token"
				class="hk-input mono"
				type="password"
				placeholder="Paste the new token"
				bind:value={newToken}
				autocomplete="off"
				data-autofocus
				spellcheck="false"
				data-bwignore
				data-1p-ignore
				data-lpignore="true"
				data-form-type="other"
			/>
			{#if replaceError}<p class="hk-field-error" role="alert">{replaceError}</p>{/if}
		</div>
	</Dialog>

	<Dialog
		bind:open={editing}
		title="Change details"
		size="md"
		onsubmit={saveDetails}
		submitLabel="Save and check"
		busy={editSaving}
		busyLabel="Checking…"
		testid="details-form"
		onclose={() => (editing = false)}
	>
		<div class="hk-fields">
			{#each detailKeys as k (k)}
				<div>
					<label class="hk-field-label" for={`d-${k}`}>{labelOf(k)}</label>
					<input
						id={`d-${k}`}
						class="hk-input mono"
						bind:value={draft[k]}
						autocomplete="off"
						spellcheck="false"
						disabled={k === 'url' && c.has_token}
						data-bwignore
						data-1p-ignore
						data-lpignore="true"
						data-form-type="other"
					/>
				</div>
			{/each}
			{#if editError}<p class="hk-field-error" role="alert">{editError}</p>{/if}
		</div>
	</Dialog>

	<Dialog
		bind:open={changingProjects}
		title="Change allowed projects"
		size="md"
		onsubmit={saveProjects}
		submitLabel={narrowing ? 'Save and end grants' : 'Save'}
		busy={projectsSaving}
		busyLabel="Saving…"
		onclose={() => {
			changingProjects = false;
			narrowing = undefined;
		}}
	>
		<div class="hk-fields">
			<label class="hk-check">
				<input type="checkbox" bind:checked={narrow} onchange={() => (narrowing = undefined)} />
				<span>Only the projects you tick may use {c.name}</span>
			</label>
			{#if narrow}
				{#if (projectsStore.list?.length ?? 0) > 8}
					<div>
						<label class="hk-sr" for="project-filter">Filter projects</label>
						<input
							id="project-filter"
							class="hk-input"
							placeholder="Filter projects"
							bind:value={projectFilter}
							autocomplete="off"
						/>
					</div>
				{/if}
				<ul class="pick" data-testid="project-list">
					{#each (projectsStore.list ?? []).filter((p) => p.name
							.toLowerCase()
							.includes(projectFilter.trim().toLowerCase())) as p (p.id)}
						<li>
							<label class="hk-check">
								<input
									type="checkbox"
									checked={chosen.includes(p.id)}
									onchange={(e) => {
										narrowing = undefined;
										chosen = e.currentTarget.checked
											? [...chosen, p.id]
											: chosen.filter((x) => x !== p.id);
									}}
								/>
								<span>{p.name}</span>
							</label>
						</li>
					{/each}
				</ul>
			{/if}
			{#if projectsError}<p class="hk-field-error" role="alert">{projectsError}</p>{/if}
			{#if narrowing}
				<div class="hk-banner hk-banner--warn" role="alert" data-testid="confirm-narrow">
					<p>
						{#if narrowing.grants.length > 0}You end live grants now on {narrowing.grants.join(
								', '
							)}.{/if}
						{#if narrowing.standing.length > 0}Standing grants pause for {narrowing.standing.join(
								', '
							)} until you tick the project back.{/if}
					</p>
				</div>
			{/if}
		</div>
	</Dialog>

	<Dialog
		bind:open={addingStanding}
		title="Add a standing grant"
		description={`You give this project ${c.name} at every start, without a question.`}
		size="md"
		onsubmit={addStanding}
		submitLabel="Add"
		submitDisabled={!standingProject || !standingScope}
		busy={standingSaving}
		busyLabel="Adding…"
		testid="standing-form"
		onclose={() => (addingStanding = false)}
	>
		<div class="hk-fields">
			<div>
				<label class="hk-field-label" for="st-project">Project</label>
				<select id="st-project" class="hk-select" bind:value={standingProject} data-autofocus>
					<option value="">Choose…</option>
					{#each (projectsStore.list ?? []).filter((p) => c?.projects.length === 0 || c?.projects.includes(p.id)) as p (p.id)}
						<option value={p.id}>{p.name}</option>
					{/each}
				</select>
			</div>
			{@render scopePick('st', standingScope, (v) => (standingScope = v))}
			{@render hoursPick('st-hours', 'Renewed every', standingHours, (v) => (standingHours = v))}
			{#if standingError}<p class="hk-field-error" role="alert">{standingError}</p>{/if}
		</div>
	</Dialog>

	<ConfirmDialog
		bind:open={confirmDisconnect}
		title={`Disconnect ${c.name}?`}
		description="You end every live grant to this connector now."
		confirmLabel={tokensLeft ? 'Disconnect anyway' : 'Disconnect'}
		cancelLabel="Keep it"
		tone="danger"
		busy={disconnecting}
		busyLabel="Disconnecting…"
		testid="confirm-disconnect"
		onconfirm={() => disconnect(!!tokensLeft)}
		onclose={() => {
			confirmDisconnect = false;
			tokensLeft = undefined;
		}}
	>
		{#if tokensLeft}
			<p class="hk-field-error" role="alert" data-testid="tokens-left">
				{tokensLeft.message}
			</p>
		{/if}
	</ConfirmDialog>
{/if}

<style>
	/* The head's state line: the provider's mark, its name and the state word. */
	.state-line {
		display: inline-flex;
		align-items: center;
		gap: var(--hk-s2);
	}
	.state-sep {
		color: var(--hk-text-4);
	}
	.notice {
		margin-bottom: var(--hk-s8);
	}
	.notice .hk-banner {
		margin-bottom: 0;
	}
	.notice .hk-banner p {
		margin: 0;
	}
	.notice [data-testid='check-note'] {
		margin: var(--hk-s3) 0 0;
	}
	.banner-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--hk-s2);
		margin-top: var(--hk-s3);
	}

	/* A word after a project's name: a grant still being made, a paused standing grant. */
	.pending {
		margin-left: var(--hk-s2);
		font-size: 0.8125rem;
		font-weight: 400;
		color: var(--hk-text-3);
	}

	.pending--refused {
		color: var(--hk-err);
	}
	/* A narrow scope is a sentence and may wrap; a named one never does. */
	.scope-cell:has(> :global(.scope-val:not(.hk-mono))) {
		min-width: 12rem;
		max-width: 26rem;
		white-space: normal;
	}
	/* History: a day's label over its rows, inside the one table. */
	.history .day th {
		padding: var(--hk-s4) 0 var(--hk-s1);
		border: 0;
		border-top: 1px solid var(--hk-hairline);
	}
	.history tbody:first-of-type .day th {
		border-top: 0;
		padding-top: var(--hk-s3);
	}
	.history .hk-cell-name {
		font-weight: 400;
	}
	.more {
		margin-top: var(--hk-s2);
	}
	.more .hk-btn-ghost {
		margin-left: -0.625rem;
	}

	/* A fact with its one action at the row's right end. */
	.fact-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--hk-s1) var(--hk-s3);
	}
	.fact-action {
		margin-block: -0.3125rem;
		margin-right: -0.625rem;
	}
	.status-val {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--hk-s1) var(--hk-s2);
	}
	.mono {
		font-family: var(--hk-font-mono);
		font-size: 0.8125rem;
	}
	.muted {
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		font-variant-numeric: tabular-nums;
	}
	.scope {
		display: block;
	}
	.scope + .scope {
		margin-top: var(--hk-s1);
	}
	.scope-means {
		color: var(--hk-text-3);
		font-size: 0.8125rem;
	}
	.scope .scope-means {
		margin-left: var(--hk-s2);
	}
	.sub {
		overflow-wrap: anywhere;
	}
	.env-check {
		color: var(--hk-text);
	}
	.approval-checks {
		display: flex;
		flex-direction: column;
		gap: var(--hk-s2);
	}

	/* A scope choice: the name in mono on the radio's line, what it allows under it. */
	.scope-set {
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}
	.scope-set .hk-field-label {
		padding: 0;
	}
	.scope-opt {
		display: flex;
		align-items: flex-start;
		padding-block: var(--hk-s1);
	}
	.scope-opt > input {
		margin-top: 0.25rem;
	}
	.scope-opt > span {
		display: grid;
		min-width: 0;
	}
	.scope-name {
		line-height: 1.5rem;
		color: var(--hk-text);
	}
	.scope-opt .scope-means {
		line-height: 1.25rem;
	}
	.scope-one {
		display: grid;
		margin: 0;
		font-size: 0.875rem;
		color: var(--hk-text);
	}
	.scope-none {
		margin-top: 0;
	}

	.row-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--hk-s2);
	}

	/* Setup in the provider: numbered steps with a quiet vertical rail at form width. */
	.steps {
		counter-reset: step;
		display: grid;
		gap: 0;
		margin: var(--hk-s5) 0 var(--hk-s4);
		padding: 0;
		list-style: none;
		font-size: 0.875rem;
		line-height: 1.375rem;
	}
	.steps li {
		counter-increment: step;
		position: relative;
		display: grid;
		grid-template-columns: 1.375rem minmax(0, 1fr);
		column-gap: var(--hk-s3);
		padding-bottom: var(--hk-s5);
		overflow-wrap: anywhere;
	}
	.steps li:last-child {
		padding-bottom: 0;
	}
	.steps li:not(:last-child)::after {
		content: '';
		position: absolute;
		left: calc(1.375rem / 2 - 0.5px);
		top: 1.625rem;
		bottom: 0.25rem;
		width: 1px;
		background: var(--hk-hairline);
	}
	.steps li::before {
		content: counter(step);
		display: grid;
		place-items: center;
		width: 1.375rem;
		height: 1.375rem;
		border: 1px solid var(--hk-border);
		border-radius: 9999px;
		background: var(--hk-bg);
		font-family: var(--hk-font-mono);
		font-size: 0.75rem;
		font-variant-numeric: tabular-nums;
		line-height: 1;
		color: var(--hk-text-2);
	}
	.step-body {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		min-width: 0;
		gap: var(--hk-s3);
	}
	.step-lead,
	.step-label {
		display: block;
		margin: 0;
		font-size: 0.875rem;
		font-weight: 400;
		line-height: 1.375rem;
		color: var(--hk-text);
	}
	.ext-arrow {
		margin-left: -0.25rem;
		font-size: 0.75rem;
		opacity: 0.7;
	}
	.arns {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--hk-s2);
	}
	.arns .hk-input {
		width: 100%;
	}
	.ok {
		margin: var(--hk-s1) 0 0;
		font-size: 0.8125rem;
		color: var(--hk-ok, var(--hk-text));
	}
	.cmd-h {
		margin: var(--hk-s6) 0 var(--hk-s1);
	}
	.note {
		margin: 0 0 var(--hk-s3);
		font-size: 0.8125rem;
		color: var(--hk-text-3);
		text-wrap: pretty;
	}
	.pick {
		margin: 0;
		padding: 0;
		list-style: none;
		display: grid;
		gap: var(--hk-s1);
	}
	@media (forced-colors: active) {
		.fact-action,
		.more .hk-btn-ghost {
			margin-inline: 0;
		}
	}
	.step-em {
		font-weight: 500;
		color: var(--hk-text);
	}
	.azure-panel {
		padding-top: var(--hk-s4);
	}
	.azure-controls {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--hk-s2);
		margin-bottom: var(--hk-s5);
	}
	.azure-rg-field {
		padding-block: var(--hk-s1);
	}
	.azure-action-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--hk-s2);
	}
	.azure-disc {
		margin-top: var(--hk-s5);
	}
	.azure-panel + .azure-disc {
		margin-top: var(--hk-s2);
	}
	.azure-wait {
		margin-top: var(--hk-s3);
	}
	.azure-cli-note {
		margin-top: 0;
	}
	.azure-manual-form {
		margin-top: var(--hk-s4);
	}
</style>
