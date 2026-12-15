import { describe, expect, it } from 'vitest';
import { scopeGroups, scopeSummary, scopeText } from './connectorScope';

const NINE_PART_AZURE =
	'acr:edit:rag-prod,containerapps:edit:rag-prod,keyvault:edit:rag-prod,logs:read:rag-prod,monitor:read:rag-prod,openai:edit:rag-prod,postgres:edit:rag-prod,resources:edit:rag-prod,storage:edit:rag-prod';

const TEN_PART_AWS =
	'cloudwatch:read,ec2:read,ecr:edit:app-api,ecs:edit:prod,logs:read:/aws/ecs/app,pricing:read,rds:read:main-db,route53:edit:Z12345,s3:edit:app-assets,sqs:edit:jobs';

describe('scopeText', () => {
	it('keeps a named scope as its identifier', () => {
		expect(scopeText('editor')).toEqual({ text: 'editor', named: true });
	});

	it('writes a narrow repository scope without the api grammar', () => {
		const s = scopeText('repo:edit:heracraft/skills');
		expect(s.named).toBe(false);
		expect(s.text).toBe('Edit heracraft/skills');
		expect(s.text).not.toContain(':');
	});

	it('joins several needs and keeps a product with no resource', () => {
		const s = scopeText('repo:read:a/b,logs:edit');
		expect(s.named).toBe(false);
		expect(s.text).toBe('Read a/b, edit logs');
		expect(s.text.split(', ')).toHaveLength(2);
	});

	it('groups products sharing access and resource in a 9-part Azure grant', () => {
		const s = scopeText(NINE_PART_AZURE);
		expect(s.named).toBe(false);
		expect(s.text).toBe(
			'Edit acr, containerapps, keyvault, openai, postgres, resources, storage in rag-prod; read logs, monitor in rag-prod'
		);
	});

	it('groups unscoped reads together in a 10-part AWS grant', () => {
		const s = scopeText(TEN_PART_AWS);
		expect(s.named).toBe(false);
		expect(s.text).toContain('Read cloudwatch, ec2, pricing');
		expect(s.text).toContain('edit ecr in app-api');
		expect(s.text).toContain('edit s3 in app-assets');
	});

	it('leaves a scope it cannot parse as it is', () => {
		expect(scopeText('thing:other')).toEqual({ text: 'thing:other', named: true });
	});
});

describe('scopeGroups', () => {
	it('returns null for named scopes', () => {
		expect(scopeGroups('viewer')).toBeNull();
		expect(scopeGroups('editor')).toBeNull();
	});

	it('returns 2 groups for a 9-part Azure grant across edit and read in rag-prod', () => {
		const groups = scopeGroups(NINE_PART_AZURE);
		expect(groups).toHaveLength(2);
		expect(groups?.[0]).toEqual({
			access: 'edit',
			verb: 'Edit',
			items: ['acr', 'containerapps', 'keyvault', 'openai', 'postgres', 'resources', 'storage'],
			resource: 'rag-prod',
			text: 'Edit acr, containerapps, keyvault, openai, postgres, resources, storage in rag-prod'
		});
		expect(groups?.[1]).toEqual({
			access: 'read',
			verb: 'Read',
			items: ['logs', 'monitor'],
			resource: 'rag-prod',
			text: 'Read logs, monitor in rag-prod'
		});
	});
});

describe('scopeSummary', () => {
	it('collapses a 9-part Azure grant past 3 products with +6 overflow', () => {
		const s = scopeSummary(NINE_PART_AZURE, 3);
		expect(s.named).toBe(false);
		expect(s.overflowCount).toBe(6);
		expect(s.summary).toBe('Edit acr, containerapps, keyvault in rag-prod');
		expect(s.full).toBe(
			'Edit acr, containerapps, keyvault, openai, postgres, resources, storage in rag-prod; read logs, monitor in rag-prod'
		);
	});

	it('collapses a 10-part AWS grant past 3 products with +7 overflow', () => {
		const s = scopeSummary(TEN_PART_AWS, 3);
		expect(s.named).toBe(false);
		expect(s.overflowCount).toBe(7);
		expect(s.summary).toBe('Read cloudwatch, ec2, pricing');
		expect(s.full).toContain('edit sqs in jobs');
	});

	it('does not report overflow when total items fit within maxItems', () => {
		const s = scopeSummary('logs:read:rag-prod,monitor:read:rag-prod', 3);
		expect(s.overflowCount).toBe(0);
		expect(s.summary).toBe('Read logs, monitor in rag-prod');
		expect(s.full).toBe(s.summary);
	});

	it('keeps named scopes untouched with zero overflow', () => {
		expect(scopeSummary('editor', 3)).toEqual({
			summary: 'editor',
			overflowCount: 0,
			full: 'editor',
			named: true
		});
	});
});
