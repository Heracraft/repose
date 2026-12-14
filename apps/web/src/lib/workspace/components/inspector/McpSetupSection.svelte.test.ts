import { flushSync, mount, unmount } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import type { MCPListResponse } from '$lib/workspace/types';
import * as workspaceApi from '$lib/workspace/api';
import McpSetupSection from './McpSetupSection.svelte';

vi.mock('$lib/workspace/api', () => ({
	getMachineMCPs: vi.fn(),
	upsertMachineMCP: vi.fn(),
	deleteMachineMCP: vi.fn()
}));

async function settle(): Promise<void> {
	await Promise.resolve();
	await Promise.resolve();
	flushSync();
}

describe('McpSetupSection', () => {
	afterEach(() => {
		vi.clearAllMocks();
		document.body.innerHTML = '';
	});

	it('renders duplicate name+source servers across distinct checkouts without each_key_duplicate', async () => {
		const resp: MCPListResponse = {
			machine: 'kanali',
			agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi'],
			available_secrets: [],
			servers: [
				{
					name: 'shared-db',
					source: 'project',
					transport: 'stdio',
					status: 'ready',
					enabled: true,
					managed: false,
					editable: false,
					checkout: '/home/dev/app-a',
					agents: ['claude']
				},
				{
					name: 'shared-db',
					source: 'project',
					transport: 'stdio',
					status: 'ready',
					enabled: true,
					managed: false,
					editable: false,
					checkout: '/home/dev/app-b',
					agents: ['claude']
				}
			]
		};
		vi.mocked(workspaceApi.getMachineMCPs).mockResolvedValue(resp);

		const target = document.createElement('div');
		document.body.appendChild(target);
		const instance = mount(McpSetupSection, {
			target,
			props: { machineSlug: 'kanali', isAwake: true, refreshKey: 0 }
		});
		await settle();

		expect(target.textContent).toContain('/home/dev/app-a');
		expect(target.textContent).toContain('/home/dev/app-b');
		unmount(instance);
	});

	it('keeps the Add MCP form open and preserves unsaved input when refreshKey changes', async () => {
		const resp: MCPListResponse = {
			machine: 'kanali',
			agents: ['claude', 'codex', 'gemini', 'agy', 'opencode', 'pi'],
			available_secrets: ['LINEAR_API_KEY'],
			servers: []
		};
		vi.mocked(workspaceApi.getMachineMCPs).mockResolvedValue(resp);

		const props = $state({ machineSlug: 'kanali', isAwake: true, refreshKey: 0 });
		const target = document.createElement('div');
		document.body.appendChild(target);
		const instance = mount(McpSetupSection, { target, props });
		await settle();

		const addBtn = target.querySelector<HTMLButtonElement>('.mcp-add-btn');
		expect(addBtn).not.toBeNull();
		addBtn!.click();
		flushSync();

		const nameInput = target.querySelector<HTMLInputElement>('#mcp-name');
		expect(nameInput).not.toBeNull();
		nameInput!.value = 'unsaved-linear';
		nameInput!.dispatchEvent(new Event('input', { bubbles: true }));
		flushSync();

		// Trigger background refreshKey bump (simulating governance SSE update).
		props.refreshKey = 1;
		flushSync();
		await settle();

		// Form must remain open with unsaved draft preserved, while loadMcps refreshed.
		const stillOpenInput = target.querySelector<HTMLInputElement>('#mcp-name');
		expect(stillOpenInput).not.toBeNull();
		expect(stillOpenInput!.value).toBe('unsaved-linear');
		expect(vi.mocked(workspaceApi.getMachineMCPs)).toHaveBeenCalledTimes(2);

		unmount(instance);
	});
});
