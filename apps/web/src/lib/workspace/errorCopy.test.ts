import { describe, expect, it } from 'vitest';
import { formatWorkspaceError, sanitizeWorkspaceErrorMessage } from './errorCopy';

describe('errorCopy', () => {
	it('maps raw thread fork 404 routes to plain copy without UUIDs', () => {
		const msg = sanitizeWorkspaceErrorMessage(
			'Workspace endpoint not found: POST threads/0194e100-0000-7000-8000-000000000001/fork',
			'Could not branch thread'
		);
		expect(msg).toBe('Branching is unavailable on this machine.');
		expect(msg).not.toMatch(/POST|threads\/|0194e100/);
	});

	it('maps generic endpoint-not-found messages to fallback', () => {
		expect(
			sanitizeWorkspaceErrorMessage(
				'Workspace endpoint not found: POST machines/demo/unknown',
				'Action failed'
			)
		).toBe('Action failed');
	});

	it('maps multipart file field error to plain empty-file copy', () => {
		expect(
			sanitizeWorkspaceErrorMessage('multipart file field is required', 'Upload failed')
		).toBe('File is empty.');
	});

	it('falls back when an error leaks internal HTTP routes or UUIDs', () => {
		expect(
			formatWorkspaceError(
				new Error('DELETE /api/v1/threads/0194e100-0000-7000-8000-000000000001 failed'),
				'Delete failed'
			)
		).toBe('Delete failed');
	});

	it('preserves clean user-facing error messages', () => {
		expect(formatWorkspaceError(new Error('Machine is still waking up.'), 'Action failed')).toBe(
			'Machine is still waking up.'
		);
	});
});
