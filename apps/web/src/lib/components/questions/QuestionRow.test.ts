import { describe, expect, it, vi } from 'vitest';
import { flushSync, mount, unmount } from 'svelte';

import QuestionRow from './QuestionRow.svelte';
import type { Question } from '$lib/api/types';

// jsdom draws no layout: the row's measuring needs these two to exist.
vi.stubGlobal('matchMedia', () => ({ matches: false }));
vi.stubGlobal(
	'ResizeObserver',
	class {
		observe() {}
		disconnect() {}
	}
);

const NOW = new Date(2026, 10, 16, 12, 0, 0).getTime();

function question(over: Partial<Question> = {}): Question {
	return {
		id: 'q1',
		project_id: 'p1',
		project: 'mailflare',
		agent: 'claude',
		window: 'claude',
		text: 'What should the table be called?',
		options: [],
		state: 'pending',
		answer: null,
		answered_via: null,
		created_at: new Date(NOW - 60_000).toISOString(),
		expires_at: new Date(NOW + 30 * 60_000).toISOString(),
		answered_at: null,
		...over
	};
}

function draw(q: Question) {
	const target = document.createElement('div');
	document.body.appendChild(target);
	const onhold = vi.fn();
	const row = mount(QuestionRow, {
		target,
		props: { question: q, now: NOW, onanswer: () => {}, ondismiss: () => {}, onhold }
	});
	flushSync();
	const field = target.querySelector<HTMLTextAreaElement>('textarea');
	return {
		onhold,
		field,
		type(v: string) {
			field!.value = v;
			field!.dispatchEvent(new Event('input', { bubbles: true }));
			flushSync();
		},
		done() {
			unmount(row);
			target.remove();
		}
	};
}

// The row says the owner is at its field, once per change, so the card
// keeps the question open while they type (I-1242).
describe('QuestionRow holding', () => {
	it('holds while the field has focus, and lets go on blur with nothing typed', () => {
		const r = draw(question());
		expect(r.field).not.toBeNull();
		expect(r.onhold).not.toHaveBeenCalled();
		r.field!.focus();
		flushSync();
		expect(r.onhold).toHaveBeenCalledTimes(1);
		expect(r.onhold).toHaveBeenLastCalledWith(true);
		r.field!.blur();
		flushSync();
		expect(r.onhold).toHaveBeenCalledTimes(2);
		expect(r.onhold).toHaveBeenLastCalledWith(false);
		r.done();
	});

	it('keeps holding after blur while a draft is in the field', () => {
		const r = draw(question());
		r.field!.focus();
		flushSync();
		r.type('sessions');
		r.field!.blur();
		flushSync();
		expect(r.onhold).toHaveBeenCalledTimes(1);
		expect(r.onhold).toHaveBeenLastCalledWith(true);
		r.type('   ');
		expect(r.onhold).toHaveBeenCalledTimes(2);
		expect(r.onhold).toHaveBeenLastCalledWith(false);
		r.done();
	});

	it('lets go when the row leaves while held', () => {
		const r = draw(question());
		r.field!.focus();
		flushSync();
		expect(r.onhold).toHaveBeenLastCalledWith(true);
		r.done();
		expect(r.onhold).toHaveBeenCalledTimes(2);
		expect(r.onhold).toHaveBeenLastCalledWith(false);
	});

	it('shows the expiry the question carries, in its last ten minutes', () => {
		const r = draw(question({ expires_at: new Date(NOW + 4 * 60_000).toISOString() }));
		expect(document.body.textContent).toContain('expires in 4m');
		r.done();
	});
});

describe('QuestionRow pending state', () => {
	it('shows Granting… and blocks duplicate clicks while a grant answer is in flight', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const onanswer = vi.fn();
		const ondismiss = vi.fn();
		const q = question({
			grant: {
				connector_id: 'c1',
				connector: 'github',
				kind: 'github',
				scope: 'push',
				duration_s: 3600,
				repeat: false,
				recent_grants: 0
			}
		});
		const row = mount(QuestionRow, {
			target,
			props: {
				question: q,
				now: NOW,
				busy: true,
				busyAction: 'Grant',
				onanswer,
				ondismiss
			}
		});
		flushSync();

		const li = target.querySelector('li');
		expect(li?.getAttribute('aria-busy')).toBe('true');

		const grantBtn = target.querySelector<HTMLButtonElement>('[data-testid="question-grant-yes"]');
		expect(grantBtn?.textContent?.trim()).toBe('Granting…');
		expect(grantBtn?.getAttribute('aria-disabled')).toBe('true');
		grantBtn?.click();
		expect(onanswer).not.toHaveBeenCalled();

		const buttons = [...target.querySelectorAll('button')];
		for (const btn of buttons) {
			expect(btn.getAttribute('aria-disabled')).toBe('true');
			btn.click();
		}
		expect(onanswer).not.toHaveBeenCalled();
		expect(ondismiss).not.toHaveBeenCalled();

		unmount(row);
		target.remove();
	});

	it('renders every product of a 9-part narrow grant grouped cleanly without truncation', () => {
		const target = document.createElement('div');
		document.body.appendChild(target);
		const ninePart =
			'acr:edit:rag-prod,containerapps:edit:rag-prod,keyvault:edit:rag-prod,logs:read:rag-prod,monitor:read:rag-prod,openai:edit:rag-prod,postgres:edit:rag-prod,resources:edit:rag-prod,storage:edit:rag-prod';
		const q = question({
			text: 'Deploy the RAG stack to rag-prod',
			grant: {
				connector_id: 'c-az',
				connector: 'azure',
				kind: 'azure',
				scope: ninePart,
				duration_s: 14400,
				repeat: false,
				recent_grants: 2,
				live_scope: 'logs:read:rag-prod,monitor:read:rag-prod,resources:read:rag-prod,storage:read:rag-prod'
			}
		});
		const row = mount(QuestionRow, {
			target,
			props: { question: q, now: NOW, onanswer: () => {}, ondismiss: () => {} }
		});
		flushSync();

		const scopeEl = target.querySelector('[data-testid="question-grant-scope"]');
		const text = scopeEl?.textContent ?? '';
		for (const prod of [
			'acr',
			'containerapps',
			'keyvault',
			'logs',
			'monitor',
			'openai',
			'postgres',
			'resources',
			'storage',
			'rag-prod'
		]) {
			expect(text).toContain(prod);
		}
		expect(text).not.toContain(':');
		expect(text).not.toContain('more');
		expect(target.querySelectorAll('[data-testid="question-scope-groups"] li')).toHaveLength(2);
		const replacesEl = target.querySelector('[data-testid="question-grant-replaces"]');
		expect(replacesEl?.textContent).toContain('+1 more');

		unmount(row);
		target.remove();
	});
});
