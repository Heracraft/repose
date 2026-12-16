import { describe, it, expect } from 'vitest';
import {
	ApiError,
	NetworkError,
	errorText,
	isApiError,
	isOutage,
	projectLimitText
} from './errors';

describe('ApiError', () => {
	it('carries the documented envelope fields plus the transport ones', () => {
		const err = new ApiError(
			{ code: 'payment_required', message: 'card required', detail: { reason: 'card_required' } },
			402,
			'req-000123'
		);
		expect(err.code).toBe('payment_required');
		expect(err.message).toBe('card required');
		expect(err.detail).toEqual({ reason: 'card_required' });
		expect(err.status).toBe(402);
		expect(err.requestId).toBe('req-000123');
		expect(err).toBeInstanceOf(Error);
	});
});

describe('isApiError', () => {
	it('is true for any ApiError when no code is given', () => {
		const err = new ApiError({ code: 'not_found', message: 'not found' }, 404, null);
		expect(isApiError(err)).toBe(true);
	});

	it('narrows to a specific code', () => {
		const err = new ApiError({ code: 'capacity', message: 'no capacity' }, 503, null);
		expect(isApiError(err, 'capacity')).toBe(true);
		expect(isApiError(err, 'payment_required')).toBe(false);
	});

	it('is false for a plain Error or a NetworkError', () => {
		expect(isApiError(new Error('boom'))).toBe(false);
		expect(isApiError(new NetworkError(new TypeError('fetch failed')))).toBe(false);
	});
});

describe('NetworkError', () => {
	it('keeps the underlying cause and a fixed message', () => {
		const cause = new TypeError('fetch failed');
		const err = new NetworkError(cause);
		expect(err.message).toBeTruthy();
		expect(err.message).not.toBe(cause.message);
		expect(new NetworkError(new Error('other')).message).toBe(err.message);
		expect(err.cause).toBe(cause);
	});
});

describe('errorText', () => {
	it('uses the api sentence, except for internal, which says nothing to a reader', () => {
		const said = 'Name is taken.';
		const fallback = 'Could not save.';
		const refused = new ApiError({ code: 'invalid', message: said }, 400, null);
		expect(errorText(refused, fallback)).toBe(said);
		// internal: the caller's sentence, and what happened besides; never the api's words.
		const internal = new ApiError({ code: 'internal', message: 'internal error' }, 500, null);
		const failed = errorText(internal, fallback);
		expect(failed.startsWith(fallback)).toBe(true);
		expect(failed).not.toBe(fallback);
		expect(failed).not.toContain('internal error');
		// No answer at all is its own sentence, not the caller's.
		const offline = errorText(new NetworkError(new Error('x')), fallback);
		expect(offline).toBeTruthy();
		expect(offline).not.toBe(fallback);
		expect(errorText(new Error('boom'), fallback)).toBe(fallback);
	});
});

describe('isOutage', () => {
	it('counts a 5xx as an outage unless it is an answer the api chose to give', () => {
		expect(isOutage(500, 'internal')).toBe(true);
		expect(isOutage(502, undefined)).toBe(true);
		expect(isOutage(502, 'payments_down')).toBe(false);
		expect(isOutage(500, 'payments_down')).toBe(true);
		expect(isOutage(503, 'billing_disabled')).toBe(false);
		expect(isOutage(503, 'waitlisted')).toBe(false);
		// Start refused for want of a host is the capacity banner's answer.
		expect(isOutage(503, 'capacity')).toBe(false);
		expect(isOutage(503, 'host_busy')).toBe(false);
		expect(isOutage(500, 'host_busy')).toBe(true);
		// A bare 503 from a proxy, with no envelope, is an outage.
		expect(isOutage(503, undefined)).toBe(true);
		// Only a 503 is an answer: the same code on a 500 means trouble.
		expect(isOutage(500, 'capacity')).toBe(true);
		expect(isOutage(404, 'not_found')).toBe(false);
	});
});

describe('projectLimitText', () => {
	it('says the project cap with its figures (I-569)', () => {
		const one = new ApiError(
			{
				code: 'invalid',
				message:
					'you have 100 of the 100 projects an account can have, running or stopped; destroy one first',
				detail: { reason: 'project_limit', limit: 100, projects: 100 }
			},
			400,
			null
		);
		const text = projectLimitText(one);
		expect(text).toMatch(/\b100\b\D+\b100\b/);
		// One more is no sum to show.
		expect(text).not.toMatch(/\b101\b/);
		expect(errorText(one, 'Could not restore the project.')).toBe(text);
		const several = new ApiError(
			{
				code: 'invalid',
				message: '…',
				detail: { reason: 'project_limit', limit: 100, projects: 98, requested: 5 }
			},
			400,
			null
		);
		// Have, the limit, the ask and the sum.
		const more = projectLimitText(several);
		for (const figure of [/\b98\b/, /\b100\b/, /\b5\b/, /\b103\b/]) {
			expect(more).toMatch(figure);
		}
	});

	it('is undefined for any other error', () => {
		const other = new ApiError({ code: 'invalid', message: 'name must match' }, 400, null);
		expect(projectLimitText(other)).toBeUndefined();
		expect(errorText(other, 'x')).toBe('name must match');
		expect(projectLimitText(new Error('boom'))).toBeUndefined();
	});
});
