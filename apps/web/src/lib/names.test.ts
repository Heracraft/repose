import { describe, expect, it } from 'vitest';
import {
	checkConnectorName,
	checkProjectName,
	checkSlugName,
	checkTokenName,
	normalizeProjectName,
	normalizeSecretName,
	normalizeSlugName,
	savedAsPreview
} from './names';

describe('names helpers', () => {
	it('normalizes uppercase, spaces, underscores, and punctuation to lowercase slugs', () => {
		expect(normalizeSlugName('NEON-FOUNDER')).toBe('neon-founder');
		expect(normalizeSlugName('  Neon Founder  ')).toBe('neon-founder');
		expect(normalizeSlugName('NEON_FOUNDER')).toBe('neon-founder');
		expect(normalizeSlugName('my.ci/token')).toBe('my-ci-token');
		expect(normalizeSlugName('--foo--bar--')).toBe('foo-bar');
		expect(normalizeSlugName('   ')).toBe('');
		expect(normalizeSlugName('---')).toBe('');
	});

	it('validates slug names for tokens, hosts, triggers, and webhooks', () => {
		expect(checkSlugName('NEON-FOUNDER')).toEqual({ value: 'neon-founder' });
		expect(checkSlugName('Home Server')).toEqual({ value: 'home-server' });
		expect(checkSlugName('01-box')).toEqual({ value: '01-box' });
		expect(checkSlugName('')).toEqual({ value: '', error: 'Enter a name.' });
		expect(checkSlugName('   ', { optional: true })).toEqual({ value: '' });
		expect(checkSlugName('!!!').error).toContain('letters or digits');
		expect(checkSlugName('a'.repeat(33)).error).toContain('at most 32');
	});

	it('validates API token names preserving case and underscores while normalizing spaces', () => {
		expect(checkTokenName('NEON-FOUNDER')).toEqual({ value: 'NEON-FOUNDER' });
		expect(checkTokenName('NEON_FOUNDER')).toEqual({ value: 'NEON_FOUNDER' });
		expect(checkTokenName('ci_deploy-1')).toEqual({ value: 'ci_deploy-1' });
		expect(checkTokenName('Neon Founder')).toEqual({ value: 'Neon-Founder' });
		expect(savedAsPreview('NEON-FOUNDER', checkTokenName('NEON-FOUNDER'))).toBeUndefined();
		expect(savedAsPreview('NEON_FOUNDER', checkTokenName('NEON_FOUNDER'))).toBeUndefined();
		expect(savedAsPreview('Neon Founder', checkTokenName('Neon Founder'))).toBe('Neon-Founder');
		expect(checkTokenName('')).toEqual({ value: '', error: 'Enter a name.' });
		expect(checkTokenName('_bad').error).toContain('starting with a letter or digit');
		expect(checkTokenName('bad/name').error).toContain('letters, digits, hyphens, or underscores');
		expect(checkTokenName('A'.repeat(33)).error).toContain('at most 32');
	});

	it('validates connector names requiring a leading letter and 2..32 chars', () => {
		expect(checkConnectorName('AWS-Prod')).toEqual({ value: 'aws-prod' });
		expect(checkConnectorName('My Coolify')).toEqual({ value: 'my-coolify' });
		expect(checkConnectorName('123-aws').error).toContain('Start the name with a letter');
		expect(checkConnectorName('a').error).toContain('at least 2');
		expect(checkConnectorName('a'.repeat(33)).error).toContain('at most 32');
		expect(checkConnectorName('').error).toBe('Enter a name.');
	});

	it('normalizes secret names with lowercase, hyphens, and spaces', () => {
		expect(normalizeSecretName('api_key')).toBe('API_KEY');
		expect(normalizeSecretName('neon-founder')).toBe('NEON_FOUNDER');
		expect(normalizeSecretName('  my api key  ')).toBe('MY_API_KEY');
		expect(normalizeSecretName('MY__VAR')).toBe('MY__VAR');
	});

	it('normalizes and validates project names', () => {
		expect(normalizeProjectName('NEON-FOUNDER')).toBe('NEON-FOUNDER');
		expect(normalizeProjectName('My Project')).toBe('My-Project');
		expect(checkProjectName('My Project')).toEqual({ value: 'My-Project' });
		expect(checkProjectName('my.app_2')).toEqual({ value: 'my.app_2' });
		expect(checkProjectName('---').error).toContain('at least one letter or digit');
		expect(checkProjectName('bad/name').error).toContain('letters, digits');
		expect(checkProjectName('a'.repeat(65)).error).toContain('at most 64');
		expect(checkProjectName('').error).toBe('Name is required.');
	});

	it('only shows Saved as preview when valid and changed from typed input', () => {
		expect(savedAsPreview('neon-founder', checkSlugName('neon-founder'))).toBeUndefined();
		expect(savedAsPreview('NEON-FOUNDER', checkSlugName('NEON-FOUNDER'))).toBe('neon-founder');
		expect(savedAsPreview('   ', checkSlugName('   ', { optional: true }))).toBeUndefined();
		expect(savedAsPreview('a'.repeat(40), checkSlugName('a'.repeat(40)))).toBeUndefined();
	});
});
