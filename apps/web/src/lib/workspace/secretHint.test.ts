import { describe, expect, it } from 'vitest';
import { holdsSecret } from './secretHint';

describe('a credential written into a command', () => {
	it.each([
		'API_KEY=sk-123 echo secret',
		'TOKEN=abc123 npm run dev',
		'SECRET=x1y2z3 node .',
		'DB_PASSWORD="hunter2" ./run',
		'curl -H "Authorization: Bearer sk-ant-abc" x',
		'deploy --api-key=abcd',
		'GH=ghp_abcdefgh1234 gh pr list'
	])('is seen in %s', (cmd) => expect(holdsSecret(cmd)).toBe(true));

	it.each([
		'npm run dev',
		'API_KEY=$API_KEY npm run dev',
		'TOKEN="$TOKEN" npm run dev',
		'TOKEN=${TOKEN} npm run dev',
		'MAX_TOKENS=4096 node .',
		'SECRETS_ENABLED=true node .',
		'node --env-file=.env --watch src/index.ts',
		'./scripts/rotate-token.sh',
		'task-123 sk-'
	])('is not seen in %s', (cmd) => expect(holdsSecret(cmd)).toBe(false));
});
