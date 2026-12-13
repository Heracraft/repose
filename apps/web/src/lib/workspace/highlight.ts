import hljs from 'highlight.js/lib/core';
import bash from 'highlight.js/lib/languages/bash';
import css from 'highlight.js/lib/languages/css';
import diff from 'highlight.js/lib/languages/diff';
import dockerfile from 'highlight.js/lib/languages/dockerfile';
import go from 'highlight.js/lib/languages/go';
import ini from 'highlight.js/lib/languages/ini';
import javascript from 'highlight.js/lib/languages/javascript';
import json from 'highlight.js/lib/languages/json';
import makefile from 'highlight.js/lib/languages/makefile';
import markdown from 'highlight.js/lib/languages/markdown';
import nix from 'highlight.js/lib/languages/nix';
import python from 'highlight.js/lib/languages/python';
import rust from 'highlight.js/lib/languages/rust';
import shell from 'highlight.js/lib/languages/shell';
import sql from 'highlight.js/lib/languages/sql';
import typescript from 'highlight.js/lib/languages/typescript';
import xml from 'highlight.js/lib/languages/xml';
import yaml from 'highlight.js/lib/languages/yaml';

let registered = false;

function ensureRegistered(): void {
	if (registered) return;
	registered = true;
	hljs.registerLanguage('typescript', typescript);
	hljs.registerLanguage('javascript', javascript);
	hljs.registerLanguage('go', go);
	hljs.registerLanguage('python', python);
	hljs.registerLanguage('bash', bash);
	hljs.registerLanguage('shell', shell);
	hljs.registerLanguage('json', json);
	hljs.registerLanguage('yaml', yaml);
	hljs.registerLanguage('css', css);
	hljs.registerLanguage('xml', xml);
	hljs.registerLanguage('sql', sql);
	hljs.registerLanguage('rust', rust);
	hljs.registerLanguage('dockerfile', dockerfile);
	hljs.registerLanguage('markdown', markdown);
	hljs.registerLanguage('diff', diff);
	hljs.registerLanguage('ini', ini);
	hljs.registerLanguage('makefile', makefile);
	hljs.registerLanguage('nix', nix);
}

const LANGUAGE_ALIASES: Record<string, string> = {
	ts: 'typescript',
	tsx: 'typescript',
	mts: 'typescript',
	cts: 'typescript',
	typescript: 'typescript',
	js: 'javascript',
	jsx: 'javascript',
	mjs: 'javascript',
	cjs: 'javascript',
	javascript: 'javascript',
	go: 'go',
	golang: 'go',
	py: 'python',
	python: 'python',
	sh: 'bash',
	zsh: 'bash',
	bash: 'bash',
	shell: 'shell',
	console: 'shell',
	json: 'json',
	jsonc: 'json',
	jsonl: 'json',
	ndjson: 'json',
	yml: 'yaml',
	yaml: 'yaml',
	css: 'css',
	scss: 'css',
	postcss: 'css',
	xml: 'xml',
	html: 'xml',
	htm: 'xml',
	svg: 'xml',
	svelte: 'xml',
	vue: 'xml',
	sql: 'sql',
	rs: 'rust',
	rust: 'rust',
	docker: 'dockerfile',
	dockerfile: 'dockerfile',
	md: 'markdown',
	mdx: 'markdown',
	markdown: 'markdown',
	diff: 'diff',
	patch: 'diff',
	ini: 'ini',
	toml: 'ini',
	cfg: 'ini',
	conf: 'ini',
	service: 'ini',
	timer: 'ini',
	socket: 'ini',
	nix: 'nix',
	mk: 'makefile',
	makefile: 'makefile'
};

const MAX_HIGHLIGHT_CHARS = 120_000;
const MAX_LINE_CHARS = 8_000;

export function escapeHtml(text: string): string {
	return text
		.replace(/&/g, '&amp;')
		.replace(/</g, '&lt;')
		.replace(/>/g, '&gt;')
		.replace(/"/g, '&quot;')
		.replace(/'/g, '&#39;');
}

export function normalizeLanguage(lang?: string): string | undefined {
	if (!lang) return undefined;
	const clean = lang.trim().toLowerCase().replace(/^language-/, '');
	return LANGUAGE_ALIASES[clean];
}

export function detectLanguageFromPath(path?: string): string | undefined {
	if (!path) return undefined;
	const clean = path.trim();
	if (!clean) return undefined;
	const base = clean.split('/').pop() ?? clean;
	const lowerBase = base.toLowerCase();

	if (lowerBase === 'dockerfile' || lowerBase.startsWith('dockerfile.')) {
		return 'dockerfile';
	}
	if (lowerBase === 'makefile' || lowerBase === 'gnumakefile') {
		return 'makefile';
	}
	if (
		lowerBase === '.bashrc' ||
		lowerBase === '.zshrc' ||
		lowerBase === '.envrc' ||
		lowerBase === 'justfile'
	) {
		return 'bash';
	}

	const dot = lowerBase.lastIndexOf('.');
	if (dot <= 0 || dot === lowerBase.length - 1) {
		return undefined;
	}
	const ext = lowerBase.slice(dot + 1);
	return LANGUAGE_ALIASES[ext];
}

export function resolveLanguage(langOrPath?: string): string | undefined {
	if (!langOrPath) return undefined;
	return normalizeLanguage(langOrPath) ?? detectLanguageFromPath(langOrPath);
}

export function highlightCode(
	code: string,
	langOrPath?: string
): { html: string; language?: string } {
	if (!code) return { html: '', language: resolveLanguage(langOrPath) };
	const language = resolveLanguage(langOrPath);
	if (!language || code.length > MAX_HIGHLIGHT_CHARS) {
		return { html: escapeHtml(code), language };
	}

	ensureRegistered();
	try {
		const res = hljs.highlight(code, { language, ignoreIllegals: true });
		return { html: res.value, language };
	} catch {
		return { html: escapeHtml(code), language };
	}
}

export function highlightLine(line: string, langOrPath?: string): string {
	if (!line) return '';
	const language = resolveLanguage(langOrPath);
	if (!language || line.length > MAX_LINE_CHARS) {
		return escapeHtml(line);
	}
	ensureRegistered();
	try {
		return hljs.highlight(line, { language, ignoreIllegals: true }).value;
	} catch {
		return escapeHtml(line);
	}
}
