import { describe, expect, it } from 'vitest';
import {
	findExactSlashCommand,
	getArmedAsideDraft,
	isAsideCommandToken,
	matchSlashCommands,
	parseSlashInput,
	type SlashCommandMeta
} from './slash';

const SAMPLE_COMMANDS: SlashCommandMeta[] = [
	{
		name: '/btw',
		aliases: ['/aside', '/side'],
		description: 'Ask a read-only side question without changing thread history',
		category: 'thread',
		argHint: '<question>',
		insertOnPick: true
	},
	{
		name: '/model',
		description: 'Switch agent, model, or effort',
		category: 'thread',
		argHint: '[filter]'
	},
	{
		name: '/compact',
		description: 'Compact conversation context',
		category: 'thread',
		argHint: '[focus]'
	},
	{
		name: '/plan',
		description: 'Switch to Plan mode (optionally with a prompt)',
		category: 'mode',
		argHint: '[prompt]'
	},
	{
		name: '/done',
		aliases: ['/settle'],
		description: 'Mark current thread done',
		category: 'workspace'
	}
];

describe('parseSlashInput', () => {
	it('parses bare slash and single-token commands', () => {
		expect(parseSlashInput('/')).toEqual({
			cmdToken: '/',
			bare: '',
			arg: '',
			hasSpace: false
		});
		expect(parseSlashInput('/btw')).toEqual({
			cmdToken: '/btw',
			bare: 'btw',
			arg: '',
			hasSpace: false
		});
		expect(parseSlashInput('/ASIDE')).toEqual({
			cmdToken: '/aside',
			bare: 'aside',
			arg: '',
			hasSpace: false
		});
	});

	it('trims leading whitespace and preserves multiline arguments', () => {
		expect(parseSlashInput('   /btw line 1\nline 2')).toEqual({
			cmdToken: '/btw',
			bare: 'btw',
			arg: 'line 1\nline 2',
			hasSpace: true
		});
		expect(parseSlashInput('\n  /aside\nfirst line\nsecond line')).toEqual({
			cmdToken: '/aside',
			bare: 'aside',
			arg: 'first line\nsecond line',
			hasSpace: true
		});
		expect(parseSlashInput('/side what changed?\nwhy?')).toEqual({
			cmdToken: '/side',
			bare: 'side',
			arg: 'what changed?\nwhy?',
			hasSpace: true
		});
	});

	it('ignores plain text and pasted filesystem or URL paths', () => {
		expect(parseSlashInput('hello world')).toBeNull();
		expect(parseSlashInput('/home/dev/kanali/server.go')).toBeNull();
		expect(parseSlashInput('/api/v1/threads is returning 500')).toBeNull();
		expect(parseSlashInput('  /etc/hosts check this')).toBeNull();
	});
});

describe('aside command helpers', () => {
	it('recognizes /btw, /aside, and /side identically', () => {
		expect(isAsideCommandToken('/btw')).toBe(true);
		expect(isAsideCommandToken('/aside')).toBe(true);
		expect(isAsideCommandToken('/side')).toBe(true);
		expect(isAsideCommandToken('/SIDE')).toBe(true);
		expect(isAsideCommandToken('/compact')).toBe(false);
	});

	it('detects armed side-question drafts including multiline mobile text', () => {
		expect(getArmedAsideDraft('/btw ')).toEqual({ token: '/btw', question: '' });
		expect(getArmedAsideDraft('/aside why is this failing?\nline 2')).toEqual({
			token: '/aside',
			question: 'why is this failing?\nline 2'
		});
		expect(getArmedAsideDraft(' /side\nexplain the diff')).toEqual({
			token: '/side',
			question: 'explain the diff'
		});
		expect(getArmedAsideDraft('/btw')).toBeNull();
		expect(getArmedAsideDraft('/plan refactor')).toBeNull();
	});
});

describe('slash command lookup and matching', () => {
	it('resolves /btw, /aside, and /side to the same built-in command', () => {
		expect(findExactSlashCommand(SAMPLE_COMMANDS, '/btw')?.name).toBe('/btw');
		expect(findExactSlashCommand(SAMPLE_COMMANDS, '/aside')?.name).toBe('/btw');
		expect(findExactSlashCommand(SAMPLE_COMMANDS, '/side')?.name).toBe('/btw');
		expect(findExactSlashCommand(SAMPLE_COMMANDS, '/unknown')).toBeUndefined();
		expect(findExactSlashCommand(SAMPLE_COMMANDS, '/')).toBeUndefined();
	});

	it('ranks /btw first when typing /btw, /aside, /side, or prefixes', () => {
		for (const draft of ['/btw', '/bt', '/aside', '/as', '/side', '/si']) {
			const matches = matchSlashCommands(SAMPLE_COMMANDS, draft);
			expect(matches.length).toBeGreaterThan(0);
			expect(matches[0]?.name).toBe('/btw');
		}
	});

	it('returns all commands for bare slash and closes once arguments begin', () => {
		expect(matchSlashCommands(SAMPLE_COMMANDS, '/').map((c) => c.name)).toEqual(
			SAMPLE_COMMANDS.map((c) => c.name)
		);
		expect(matchSlashCommands(SAMPLE_COMMANDS, '/btw hello')).toEqual([]);
		expect(matchSlashCommands(SAMPLE_COMMANDS, '/aside\nquestion')).toEqual([]);
	});
});
