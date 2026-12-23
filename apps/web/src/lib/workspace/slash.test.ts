import { describe, expect, it } from 'vitest';
import {
	extractActiveDollarSkills,
	findExactSlashCommand,
	formatSlashSourceLabel,
	getArmedAsideDraft,
	insertDollarSkillToken,
	isAsideCommandToken,
	matchDollarSkills,
	matchSlashCommands,
	parseDollarSkillTrigger,
	parseSlashInput,
	removeDollarSkillToken,
	SLASH_CATEGORY_LABELS,
	type SlashCommandMeta
} from './slash';
import type { SlashCommandOption } from './types';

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

const SAMPLE_SKILLS: SlashCommandOption[] = [
	{
		name: 'ui-council',
		description: 'Run a design council on a web app UI',
		category: 'skill',
		source: 'user'
	},
	{
		name: 'security-audit',
		description: 'Audit auth boundaries and input validation',
		category: 'skill',
		source: 'repo'
	},
	{
		name: 'audit',
		description: 'Quick code quality check',
		category: 'skill',
		source: 'repo'
	},
	{
		name: 'audit-deps',
		description: 'Review dependency tree for CVEs',
		category: 'skill',
		source: 'user'
	},
	{
		name: 'repose-pitch',
		description: 'Pitch deck review and narrative guardrails',
		category: 'skill',
		source: 'user'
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

	it('formats command sources and category labels', () => {
		expect(formatSlashSourceLabel('repo')).toBe('repo');
		expect(formatSlashSourceLabel('user')).toBe('personal');
		expect(formatSlashSourceLabel('claude')).toBe('claude');
		expect(formatSlashSourceLabel(undefined)).toBe('');
		expect(SLASH_CATEGORY_LABELS.command).toBe('Custom commands');
	});
});

describe('parseDollarSkillTrigger', () => {
	it('triggers at start of draft and mid-sentence after allowed delimiters', () => {
		expect(parseDollarSkillTrigger('$', 1)).toEqual({ start: 0, end: 1, query: '' });
		expect(parseDollarSkillTrigger('$UI', 3)).toEqual({ start: 0, end: 3, query: 'ui' });
		expect(parseDollarSkillTrigger('Audit this with $', 17)).toEqual({
			start: 16,
			end: 17,
			query: ''
		});
		expect(parseDollarSkillTrigger('Audit this with $sec', 20)).toEqual({
			start: 16,
			end: 20,
			query: 'sec'
		});
		expect(parseDollarSkillTrigger('Run ($ui-c', 10)).toEqual({
			start: 5,
			end: 10,
			query: 'ui-c'
		});
		expect(parseDollarSkillTrigger('Combine [$a,$b', 14)).toEqual({
			start: 12,
			end: 14,
			query: 'b'
		});
		expect(parseDollarSkillTrigger('First line\n$aud', 15)).toEqual({
			start: 11,
			end: 15,
			query: 'aud'
		});
	});

	it('extends end across full token when caret is mid-token', () => {
		expect(parseDollarSkillTrigger('Audit $rev_old now', 10)).toEqual({
			start: 6,
			end: 14,
			query: 'rev'
		});
	});

	it('never triggers for currency, numbers, or punctuation', () => {
		for (const sample of [
			'Cost is $5',
			'Budget is $10k',
			'Price $19.99',
			'Range $5-10',
			'Plan $20/mo',
			'Total $1,000',
			'Double $$',
			'Dot $.env',
			'Under $_var',
			'Dash $-flag',
			'Midword foo$bar',
			'Member $foo.bar',
			'Path $foo/bar'
		]) {
			expect(parseDollarSkillTrigger(sample, sample.length)).toBeNull();
		}
		// Typing `$` right before a number like `$50`
		expect(parseDollarSkillTrigger('Spend $50', 7)).toBeNull();
	});

	it('never triggers in inline shell mode (!cmd)', () => {
		expect(parseDollarSkillTrigger('!echo $HOME', 11)).toBeNull();
		expect(parseDollarSkillTrigger('   !printf $', 12)).toBeNull();
	});

	it('never triggers inside inline backticks or fenced code blocks, but resumes outside', () => {
		const inlineInside = 'Check `$HOME';
		expect(parseDollarSkillTrigger(inlineInside, inlineInside.length)).toBeNull();

		const inlineAfter = 'Check `echo $HOME` then $aud';
		expect(parseDollarSkillTrigger(inlineAfter, inlineAfter.length)).toEqual({
			start: 24,
			end: 28,
			query: 'aud'
		});

		const fenceInside = 'Look:\n```bash\necho $PATH';
		expect(parseDollarSkillTrigger(fenceInside, fenceInside.length)).toBeNull();

		const fenceAfter = 'Look:\n```bash\necho $PATH\n```\nNow $ui';
		expect(parseDollarSkillTrigger(fenceAfter, fenceAfter.length)).toEqual({
			start: 33,
			end: 36,
			query: 'ui'
		});
	});
});

describe('matchDollarSkills', () => {
	it('ranks exact, prefix, substring, then description matches', () => {
		expect(matchDollarSkills(SAMPLE_SKILLS, 'audit').map((s) => s.name)).toEqual([
			'audit',
			'audit-deps',
			'security-audit'
		]);
		expect(matchDollarSkills(SAMPLE_SKILLS, 'narrative').map((s) => s.name)).toEqual([
			'repose-pitch'
		]);
		expect(matchDollarSkills(SAMPLE_SKILLS, '').map((s) => s.name)).toEqual(
			SAMPLE_SKILLS.map((s) => s.name)
		);
	});
});

describe('extractActiveDollarSkills', () => {
	it('extracts unique matched skills in first-seen order and ignores code/shell/currency', () => {
		const draft = [
			'Audit this for $20/mo with $security-audit and $ui-council.',
			'Ignore `$audit` and ```sh\n$repose-pitch\n``` and $unknown.',
			'Repeat $security-audit.'
		].join('\n');
		expect(extractActiveDollarSkills(draft, SAMPLE_SKILLS).map((s) => s.name)).toEqual([
			'security-audit',
			'ui-council'
		]);
		expect(extractActiveDollarSkills('!echo $audit', SAMPLE_SKILLS)).toEqual([]);
	});
});

describe('insertDollarSkillToken and removeDollarSkillToken', () => {
	it('replaces trigger range with $skillName and a trailing space without doubling spaces', () => {
		const t1 = parseDollarSkillTrigger('Audit with $sec', 15)!;
		expect(insertDollarSkillToken('Audit with $sec', t1, 'security-audit')).toEqual({
			nextDraft: 'Audit with $security-audit ',
			nextCaret: 27
		});

		const t2 = parseDollarSkillTrigger('Use $au right now', 7)!;
		expect(insertDollarSkillToken('Use $au right now', t2, 'audit')).toEqual({
			nextDraft: 'Use $audit right now',
			nextCaret: 11
		});
	});

	it('removes referenced $skill tokens cleanly while preserving code spans', () => {
		expect(removeDollarSkillToken('$ui-council check this', 'ui-council')).toBe('check this');
		expect(
			removeDollarSkillToken('Audit with $security-audit and $ui-council', 'security-audit')
		).toBe('Audit with and $ui-council');
		expect(removeDollarSkillToken('Keep `$audit` and remove $audit', 'audit')).toBe(
			'Keep `$audit` and remove'
		);
	});

	it('finds a command by a token it only answers in the menu, and leaves that token to the agent once sent', () => {
		const cmds: SlashCommandMeta[] = [
			{ name: '/new-goal', matches: ['/goal'], description: 'x', category: 'workspace' },
			{ name: '/goal', description: 'x', category: 'agent' }
		];
		expect(matchSlashCommands(cmds, '/goal').map((c) => c.name)).toEqual(['/new-goal', '/goal']);
		expect(findExactSlashCommand(cmds, '/goal')?.category).toBe('agent');
		expect(findExactSlashCommand(cmds.slice(0, 1), '/goal')).toBeUndefined();
	});
});
