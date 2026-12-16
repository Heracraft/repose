/**
 * Pure helpers for the Azure UAMI onboarding surface (DECISIONS I-2357):
 * parsing the single `reposeConfig` JSON output blob and customizing the
 * Cloud Shell script and CLI command for scope / data-plane toggles.
 */

const GUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export interface AzureConfigBlob {
	tenant_id: string;
	viewer_client_id?: string;
	editor_client_id?: string;
}

export function parseAzureConfigBlob(
	raw: string
): { ok: true; value: AzureConfigBlob } | { ok: false; error: string } {
	const trimmed = raw.trim();
	if (!trimmed) {
		return { ok: false, error: 'Paste the reposeConfig output from Azure.' };
	}
	let parsed: unknown;
	try {
		parsed = JSON.parse(trimmed);
	} catch {
		return {
			ok: false,
			error: 'Paste the full JSON string from the Outputs tab (starting with {"tenant_id":...).'
		};
	}
	if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
		return { ok: false, error: 'The output must be a JSON object with tenant_id and client ids.' };
	}
	const obj = parsed as Record<string, unknown>;
	const tenant = typeof obj.tenant_id === 'string' ? obj.tenant_id.trim().toLowerCase() : '';
	const viewer =
		typeof obj.viewer_client_id === 'string' ? obj.viewer_client_id.trim().toLowerCase() : '';
	const editor =
		typeof obj.editor_client_id === 'string' ? obj.editor_client_id.trim().toLowerCase() : '';
	if (!GUID_RE.test(tenant)) {
		return { ok: false, error: 'tenant_id must be a GUID.' };
	}
	if (viewer && !GUID_RE.test(viewer)) {
		return { ok: false, error: 'viewer_client_id must be a GUID.' };
	}
	if (editor && !GUID_RE.test(editor)) {
		return { ok: false, error: 'editor_client_id must be a GUID.' };
	}
	if (!viewer && !editor) {
		return { ok: false, error: 'Include at least one of viewer_client_id or editor_client_id.' };
	}
	const out: AzureConfigBlob = { tenant_id: tenant };
	if (viewer) out.viewer_client_id = viewer;
	if (editor) out.editor_client_id = editor;
	return { ok: true, value: out };
}

/** Role GUIDs always assigned for ARM control plane (never stripped by data-plane toggle). */
const ARM_ROLE_IDS = new Set([
	'acdd72a7-3385-48ef-bd42-f606fba81ae7', // Reader
	'b24988ac-6180-42a0-ab88-20f7382dd24c' // Contributor
]);

function shQuote(s: string): string {
	return `'${s.replaceAll("'", "'\"'\"'")}'`;
}

/**
 * Customizes the server-generated Cloud Shell script for the user's scope
 * (subscription vs one existing resource group) and data-plane toggle without
 * changing the single-use callback URL or federated credential claims.
 */
export function customizeAzureCloudShellScript(
	baseScript: string,
	opts: { includeDataPlanes: boolean; scope: 'subscription' | 'rg'; resourceGroup: string }
): string {
	let lines = baseScript.split('\n');
	if (!opts.includeDataPlanes) {
		lines = lines.filter((line) => {
			if (!line.startsWith('assign ')) return true;
			for (const id of ARM_ROLE_IDS) {
				if (line.includes(id)) return true;
			}
			return false;
		});
	}
	const rg = opts.resourceGroup.trim();
	if (opts.scope === 'rg') {
		const rgVal = rg ? shQuote(rg) : "'<resource-group-name>'";
		const next: string[] = [];
		for (const line of lines) {
			if (line.startsWith('RG="')) {
				next.push(`RG=${rgVal}`);
			} else if (line.startsWith('LOC="')) {
				next.push('LOC=$(az group show -n "$RG" --query location -o tsv)');
			} else if (line.startsWith('SCOPE="/subscriptions/$SUB"')) {
				next.push('SCOPE="/subscriptions/$SUB/resourceGroups/$RG"');
			} else if (line.startsWith('az group create ')) {
				continue;
			} else {
				next.push(line);
			}
		}
		lines = next;
	}
	return lines.join('\n');
}

/** Builds the matching local CLI command for the current Azure setup options. */
export function buildAzureCLICommand(
	baseCmd: string,
	opts: { includeDataPlanes: boolean; scope: 'subscription' | 'rg'; resourceGroup: string }
): string {
	const parts = [baseCmd];
	if (opts.scope === 'rg') {
		const rg = opts.resourceGroup.trim();
		parts.push('--resource-group', rg ? shQuote(rg) : '<resource-group-name>');
	}
	if (!opts.includeDataPlanes) {
		parts.push('--no-data-planes');
	}
	return parts.join(' ');
}
