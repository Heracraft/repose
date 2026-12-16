import { describe, expect, it } from 'vitest';
import {
	buildAzureCLICommand,
	customizeAzureCloudShellScript,
	parseAzureConfigBlob
} from './azureSetup';

describe('parseAzureConfigBlob', () => {
	it('parses a valid reposeConfig output and lowercases GUIDs', () => {
		const res = parseAzureConfigBlob(
			'{"tenant_id":"AAAAAAAA-0000-0000-0000-000000000000","viewer_client_id":"11111111-1111-1111-1111-111111111111","editor_client_id":"22222222-2222-2222-2222-222222222222"}'
		);
		expect(res).toEqual({
			ok: true,
			value: {
				tenant_id: 'aaaaaaaa-0000-0000-0000-000000000000',
				viewer_client_id: '11111111-1111-1111-1111-111111111111',
				editor_client_id: '22222222-2222-2222-2222-222222222222'
			}
		});
	});

	it('rejects malformed JSON and invalid GUIDs', () => {
		expect(parseAzureConfigBlob('not json').ok).toBe(false);
		expect(parseAzureConfigBlob('{"tenant_id":"bad"}').ok).toBe(false);
		expect(
			parseAzureConfigBlob('{"tenant_id":"aaaaaaaa-0000-0000-0000-000000000000"}').ok
		).toBe(false);
	});
});

describe('customizeAzureCloudShellScript', () => {
	const sample = [
		'set -euo pipefail',
		'SUB=$(az account show --query id -o tsv)',
		'TENANT=$(az account show --query tenantId -o tsv)',
		'RG="${REPOSE_RG:-repose-azure}"',
		'LOC="${REPOSE_LOCATION:-eastus}"',
		'SCOPE="/subscriptions/$SUB"',
		'az group create -n "$RG" -l "$LOC" -o none',
		'assign "$V_OBJ" \'acdd72a7-3385-48ef-bd42-f606fba81ae7\'',
		'assign "$E_OBJ" \'b24988ac-6180-42a0-ab88-20f7382dd24c\'',
		'assign "$V_OBJ" \'2a2b9908-6ea1-4ae2-8e65-a410df84e7d1\'',
		'assign "$E_OBJ" \'5e0bd9bd-7b93-4f28-af87-19fc36ad61bd\''
	].join('\n');

	it('strips data-plane roles when disabled while keeping ARM roles', () => {
		const out = customizeAzureCloudShellScript(sample, {
			includeDataPlanes: false,
			scope: 'subscription',
			resourceGroup: ''
		});
		expect(out).toContain('acdd72a7-3385-48ef-bd42-f606fba81ae7');
		expect(out).toContain('b24988ac-6180-42a0-ab88-20f7382dd24c');
		expect(out).not.toContain('2a2b9908-6ea1-4ae2-8e65-a410df84e7d1');
		expect(out).not.toContain('5e0bd9bd-7b93-4f28-af87-19fc36ad61bd');
	});

	it('rewrites scope and single-quotes resource group safely', () => {
		const out = customizeAzureCloudShellScript(sample, {
			includeDataPlanes: true,
			scope: 'rg',
			resourceGroup: "dev's-rg"
		});
		expect(out).toContain(`RG='dev'"'"'s-rg'`);
		expect(out).toContain('SCOPE="/subscriptions/$SUB/resourceGroups/$RG"');
		expect(out).not.toContain('az group create ');
	});
});

describe('buildAzureCLICommand', () => {
	it('builds flags cleanly for RG scope and ARM-only mode', () => {
		expect(
			buildAzureCLICommand('repose connectors setup azure', {
				includeDataPlanes: true,
				scope: 'subscription',
				resourceGroup: ''
			})
		).toBe('repose connectors setup azure');
		expect(
			buildAzureCLICommand('repose connectors setup azure', {
				includeDataPlanes: false,
				scope: 'rg',
				resourceGroup: 'sandbox-rg'
			})
		).toBe("repose connectors setup azure --resource-group 'sandbox-rg' --no-data-planes");
	});
});
