import { describe, expect, it } from 'vitest';
import { testReport, type TestReport } from './notifyTest';

/** The report's tone, and each name or reason it has to carry. */
function expectReport(r: TestReport, tone: TestReport['tone'], says: string[]) {
	expect(r.tone).toBe(tone);
	for (const s of says) expect(r.text).toContain(s);
}

describe('testReport', () => {
	it('names every channel that got the test', () => {
		expectReport(testReport({ email: 'ok' }), 'ok', ['email']);
		expectReport(testReport({ email: 'ok', ntfy: 'ok', gchat: 'ok' }), 'ok', [
			'email',
			'ntfy',
			'Google Chat'
		]);
		expectReport(testReport({ email: 'ok', slack: 'ok' }), 'ok', ['email', 'Slack']);
	});
	it('says which channel refused it and why, once', () => {
		const r = testReport({ email: 'ok', ntfy: 'error', ntfy_error: '404 Not Found.' });
		expectReport(r, 'partly', ['email', 'ntfy', '404 Not Found']);
		expect(r.text).not.toContain('404 Not Found.');
	});
	it('says when nothing got it', () => {
		expectReport(
			testReport({ email: 'error', gchat: 'error', gchat_error: 'webhook deleted' }),
			'failed',
			['email', 'Google Chat', 'webhook deleted']
		);
		const slack = testReport({ slack: 'error', slack_error: 'channel_not_found.' });
		expectReport(slack, 'failed', ['Slack', 'channel_not_found']);
		expect(slack.text).not.toContain('channel_not_found.');
		// No channel on: a failure that names none.
		const none = testReport({});
		expectReport(none, 'failed', []);
		for (const name of ['email', 'ntfy', 'Google Chat', 'Slack']) {
			expect(none.text).not.toContain(name);
		}
	});
});
