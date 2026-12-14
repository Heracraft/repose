import { describe, expect, it } from 'vitest';
import {
	buildMcpUpsertRequest,
	createEmptyMcpDraft,
	formatStdioArgs,
	mcpItemKey,
	mcpItemToDraft,
	parseStdioArgs,
	validateMcpName,
	validateSecretName
} from './mcpForm';
import type { MCPServerItem } from './types';

describe('mcpForm helpers', () => {
	it('validates server names and blocks reserved or managed names', () => {
		expect(validateMcpName('linear')).toBeNull();
		expect(validateMcpName('my_server-2')).toBeNull();
		expect(validateMcpName('')).toContain('Enter a server name');
		expect(validateMcpName('bad name!')).toContain('letters');
		expect(validateMcpName('sync')).toContain('reserved');
		expect(validateMcpName('github', new Set(['github']))).toContain('managed by Repose');
	});

	it('rejects raw tokens in secret name inputs and accepts ${SECRET_NAME} or SECRET_NAME', () => {
		expect(validateSecretName('LINEAR_API_KEY')).toBeNull();
		expect(validateSecretName('${LINEAR_API_KEY}')).toBeNull();
		expect(validateSecretName('Bearer rawtoken123')).toContain('never a raw token');
		expect(validateSecretName('sk-proj-1234567890abcdef')).toContain('never a raw token');
		expect(validateSecretName('ghp_1234567890abcdef')).toContain('never a raw token');
		expect(validateSecretName('123BAD')).toContain('Secret names');
	});

	it('parses and formats stdio arguments with quotes', () => {
		const args = parseStdioArgs('-y @modelcontextprotocol/server-filesystem "/tmp/my dir"');
		expect(args).toEqual(['-y', '@modelcontextprotocol/server-filesystem', '/tmp/my dir']);
		expect(formatStdioArgs(args)).toBe('-y @modelcontextprotocol/server-filesystem "/tmp/my dir"');
	});

	it('builds a remote HTTP request with Bearer secret reference', () => {
		const draft = createEmptyMcpDraft('remote');
		draft.name = 'linear';
		draft.url = 'https://mcp.linear.app/mcp';
		draft.bearerSecret = 'LINEAR_API_KEY';

		const res = buildMcpUpsertRequest(draft);
		expect(res.ok).toBe(true);
		if (res.ok) {
			expect(res.request).toEqual({
				name: 'linear',
				transport: 'http',
				url: 'https://mcp.linear.app/mcp',
				headers: { Authorization: 'Bearer ${LINEAR_API_KEY}' },
				enabled: true
			});
		}
	});

	it('rejects URL credentials, query secrets, :-default refs, and mixed raw tokens', () => {
		const withUrlCreds = createEmptyMcpDraft('remote');
		withUrlCreds.name = 'linear';
		withUrlCreds.url = 'https://user:pass@mcp.linear.app/mcp';
		expect(buildMcpUpsertRequest(withUrlCreds).ok).toBe(false);

		const withQuerySecret = createEmptyMcpDraft('remote');
		withQuerySecret.name = 'linear';
		withQuerySecret.url = 'https://mcp.linear.app/mcp?api_key=rawsecret';
		expect(buildMcpUpsertRequest(withQuerySecret).ok).toBe(false);

		const withDefaultRef = createEmptyMcpDraft('remote');
		withDefaultRef.name = 'linear';
		withDefaultRef.url = 'https://mcp.linear.app/mcp';
		withDefaultRef.headers = [{ id: '1', key: 'Authorization', value: 'Bearer ${FOO:-raw}' }];
		expect(buildMcpUpsertRequest(withDefaultRef).ok).toBe(false);

		const withMixedRawAuth = createEmptyMcpDraft('remote');
		withMixedRawAuth.name = 'linear';
		withMixedRawAuth.url = 'https://mcp.linear.app/mcp';
		withMixedRawAuth.headers = [
			{ id: '1', key: 'Authorization', value: 'Bearer sk-1234567890 ${FOO}' }
		];
		expect(buildMcpUpsertRequest(withMixedRawAuth).ok).toBe(false);
	});

	it('builds a stdio request with both secret refs and plain non-secret env vars', () => {
		const draft = createEmptyMcpDraft('stdio');
		draft.name = 'postgres';
		draft.command = 'npx';
		draft.argsText = '-y @modelcontextprotocol/server-postgres';
		draft.envRows = [
			{ id: '1', key: 'DATABASE_URL', kind: 'secret', value: 'PROD_DB_URL' },
			{ id: '2', key: 'NODE_ENV', kind: 'literal', value: 'production' },
			{ id: '3', key: 'BASE_URL', kind: 'literal', value: 'https://example.com' }
		];

		const res = buildMcpUpsertRequest(draft);
		expect(res.ok).toBe(true);
		if (res.ok) {
			expect(res.request).toEqual({
				name: 'postgres',
				transport: 'stdio',
				command: 'npx',
				args: ['-y', '@modelcontextprotocol/server-postgres'],
				env: {
					DATABASE_URL: '${PROD_DB_URL}',
					NODE_ENV: 'production',
					BASE_URL: 'https://example.com'
				},
				enabled: true
			});
		}

		// Plain literal on a secret-looking key is rejected.
		const badLiteralSecret = createEmptyMcpDraft('stdio');
		badLiteralSecret.name = 'bad';
		badLiteralSecret.command = 'npx';
		badLiteralSecret.envRows = [{ id: '1', key: 'API_TOKEN', kind: 'literal', value: 'raw-val' }];
		expect(buildMcpUpsertRequest(badLiteralSecret).ok).toBe(false);
	});

	it('round-trips CLI-created stdio MCPServerItem preserving both secret refs and plain non-secret env vars', () => {
		const remoteItem: MCPServerItem = {
			name: 'linear',
			source: 'user',
			transport: 'http',
			status: 'ready',
			enabled: true,
			managed: false,
			editable: true,
			url: 'https://mcp.linear.app/mcp',
			headers: {
				Authorization: 'Bearer ${LINEAR_API_KEY}',
				'X-Workspace': 'acme'
			},
			agents: ['claude', 'codex', 'gemini', 'opencode', 'pi']
		};
		const remoteDraft = mcpItemToDraft(remoteItem);
		expect(remoteDraft.mode).toBe('remote');
		expect(remoteDraft.bearerSecret).toBe('LINEAR_API_KEY');
		expect(remoteDraft.headers).toHaveLength(1);
		expect(remoteDraft.headers[0]).toMatchObject({ key: 'X-Workspace', value: 'acme' });

		const stdioItem: MCPServerItem = {
			name: 'postgres',
			source: 'user',
			transport: 'stdio',
			status: 'ready',
			enabled: false,
			managed: false,
			editable: true,
			command: 'npx',
			args: ['-y', '@modelcontextprotocol/server-postgres'],
			env: {
				DATABASE_URL: '${DB_URL}',
				NODE_ENV: 'production',
				BASE_URL: 'https://example.com'
			},
			agents: []
		};
		const stdioDraft = mcpItemToDraft(stdioItem);
		expect(stdioDraft.mode).toBe('stdio');
		expect(stdioDraft.enabled).toBe(false);
		expect(stdioDraft.command).toBe('npx');
		expect(stdioDraft.argsText).toBe('-y @modelcontextprotocol/server-postgres');
		expect(stdioDraft.envRows).toHaveLength(3);
		expect(stdioDraft.envRows[0]).toMatchObject({
			key: 'DATABASE_URL',
			kind: 'secret',
			value: 'DB_URL'
		});
		expect(stdioDraft.envRows[1]).toMatchObject({
			key: 'NODE_ENV',
			kind: 'literal',
			value: 'production'
		});
		expect(stdioDraft.envRows[2]).toMatchObject({
			key: 'BASE_URL',
			kind: 'literal',
			value: 'https://example.com'
		});

		// Re-submitting the round-tripped draft preserves plain values verbatim without wrapping in ${...}.
		const rebuilt = buildMcpUpsertRequest(stdioDraft);
		expect(rebuilt.ok).toBe(true);
		if (rebuilt.ok) {
			expect(rebuilt.request.env).toEqual({
				DATABASE_URL: '${DB_URL}',
				NODE_ENV: 'production',
				BASE_URL: 'https://example.com'
			});
		}
	});

	it('generates distinct #each keys for multi-checkout servers sharing name and source', () => {
		const a = mcpItemKey({ name: 'shared-db', source: 'project', checkout: '/home/dev/app-a' });
		const b = mcpItemKey({ name: 'shared-db', source: 'project', checkout: '/home/dev/app-b' });
		expect(a).not.toBe(b);
	});
});
