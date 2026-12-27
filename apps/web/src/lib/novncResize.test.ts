import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import RFB from '@novnc/novnc';
import { stabilizeNoVncRemoteResize } from './novncResize';

/**
 * Minimal replica of `@novnc/novnc` 1.7.0's resize protocol loop in `core/rfb.js`:
 * - `_screenSize()` returns raw fractional floats from `getBoundingClientRect()`
 * - `_requestRemoteResize()` compares raw `size.w === _fbWidth` before sending
 *   `Math.floor(size.w)` and rate-limiting at 100 ms
 * - `_handleExtendedDesktopSize(1, 0, w, h)` clears `_pendingRemoteResize` and
 *   calls `this._requestRemoteResize()` again
 */
class SimulatedNoVncRFB {
	_resizeSession = false;
	_viewOnly = false;
	_supportsSetDesktopSize = true;
	_pendingRemoteResize = false;
	_lastResize = 0;
	_resizeTimeout: ReturnType<typeof setTimeout> | null = null;
	_fbWidth = 1280;
	_fbHeight = 800;
	rect = { w: 735.33, h: 901.67 };
	sentSizes: Array<{ w: number; h: number }> = [];

	get resizeSession(): boolean {
		return this._resizeSession;
	}
	set resizeSession(resize: boolean) {
		this._resizeSession = resize;
		if (resize) {
			this._requestRemoteResize();
		}
	}

	_screenSize(): { w: number; h: number } {
		return { w: this.rect.w, h: this.rect.h };
	}

	_requestRemoteResize(): void {
		if (!this._resizeSession) return;
		if (this._viewOnly) return;
		if (!this._supportsSetDesktopSize) return;
		if (this._pendingRemoteResize) return;

		if (Date.now() - this._lastResize < 100) {
			if (this._resizeTimeout) clearTimeout(this._resizeTimeout);
			this._resizeTimeout = setTimeout(
				this._requestRemoteResize.bind(this),
				100 - (Date.now() - this._lastResize)
			);
			return;
		}
		this._resizeTimeout = null;

		const size = this._screenSize();
		if (size.w === this._fbWidth && size.h === this._fbHeight) {
			return;
		}

		this._pendingRemoteResize = true;
		this._lastResize = Date.now();
		this.sentSizes.push({ w: Math.floor(size.w), h: Math.floor(size.h) });
	}

	receiveExtendedDesktopSize(reason: 0 | 1 | 2, status: number, w: number, h: number): void {
		if (reason === 1) {
			this._pendingRemoteResize = false;
		}
		if (!(reason === 1 && status !== 0)) {
			this._fbWidth = w;
			this._fbHeight = h;
		}
		if (reason === 1 && status === 0) {
			this._requestRemoteResize();
		}
	}
}

describe('stabilizeNoVncRemoteResize', () => {
	beforeEach(() => {
		vi.useFakeTimers();
		vi.setSystemTime(new Date('2026-12-27T00:00:00Z'));
	});

	afterEach(() => {
		vi.useRealTimers();
	});

	it('reproduces the unpatched fractional-size 10 Hz infinite loop and stops it when stabilized', () => {
		// Control: unpatched noVNC loops forever on fractional CSS dimensions.
		const unpatched = new SimulatedNoVncRFB();
		unpatched.resizeSession = true;
		expect(unpatched.sentSizes).toEqual([{ w: 735, h: 901 }]);
		unpatched.receiveExtendedDesktopSize(1, 0, 735, 901);
		vi.advanceTimersByTime(150);
		expect(unpatched.sentSizes).toHaveLength(2);

		// Stabilized: sends SetDesktopSize once and stops when the server acks the floored size.
		const rfb = new SimulatedNoVncRFB();
		stabilizeNoVncRemoteResize(rfb);
		rfb.resizeSession = true;
		expect(rfb.sentSizes).toEqual([{ w: 735, h: 901 }]);

		rfb.receiveExtendedDesktopSize(1, 0, 735, 901);
		vi.advanceTimersByTime(1_000);
		expect(rfb.sentSizes).toEqual([{ w: 735, h: 901 }]);
	});

	it('stops looping when the server clamps or aligns the requested size', () => {
		const rfb = new SimulatedNoVncRFB();
		rfb.rect = { w: 119.8, h: 119.4 };
		stabilizeNoVncRemoteResize(rfb);
		rfb.resizeSession = true;
		expect(rfb.sentSizes).toEqual([{ w: 119, h: 119 }]);

		// Server clamps tiny window up to 160x160.
		rfb.receiveExtendedDesktopSize(1, 0, 160, 160);
		vi.advanceTimersByTime(1_000);
		expect(rfb.sentSizes).toEqual([{ w: 119, h: 119 }]);

		// Repeated redundant resizeSession = true assignments (e.g. BrowserView syncViewport)
		// do not re-trigger the clamped request.
		rfb.resizeSession = true;
		vi.advanceTimersByTime(1_000);
		expect(rfb.sentSizes).toEqual([{ w: 119, h: 119 }]);

		// Once the container actually resizes to a new floored integer size, it sends once.
		rfb.rect = { w: 1180.5, h: 732.25 };
		rfb._requestRemoteResize();
		expect(rfb.sentSizes).toEqual([
			{ w: 119, h: 119 },
			{ w: 1180, h: 732 }
		]);
		rfb.receiveExtendedDesktopSize(1, 0, 1180, 732);
		vi.advanceTimersByTime(1_000);
		expect(rfb.sentSizes).toHaveLength(2);
	});

	it('prevents two fractional-DPI viewers of different sizes from ping-ponging Xvnc', () => {
		const inlineViewer = new SimulatedNoVncRFB();
		inlineViewer.rect = { w: 735.33, h: 901.67 };
		stabilizeNoVncRemoteResize(inlineViewer);

		const popoutViewer = new SimulatedNoVncRFB();
		popoutViewer.rect = { w: 1180.5, h: 732.25 };
		stabilizeNoVncRemoteResize(popoutViewer);

		const broadcast = (sender: SimulatedNoVncRFB, w: number, h: number) => {
			inlineViewer.receiveExtendedDesktopSize(sender === inlineViewer ? 1 : 2, 0, w, h);
			popoutViewer.receiveExtendedDesktopSize(sender === popoutViewer ? 1 : 2, 0, w, h);
		};

		// Inline viewer connects and sets Xvnc to 735x901.
		inlineViewer.resizeSession = true;
		expect(inlineViewer.sentSizes).toEqual([{ w: 735, h: 901 }]);
		broadcast(inlineViewer, 735, 901);

		// Pop-out viewer connects and sets Xvnc to 1180x732.
		popoutViewer.resizeSession = true;
		expect(popoutViewer.sentSizes).toEqual([{ w: 1180, h: 732 }]);
		broadcast(popoutViewer, 1180, 732);

		// Neither viewer keeps fighting over the next 2 seconds.
		vi.advanceTimersByTime(2_000);
		expect(inlineViewer.sentSizes).toEqual([{ w: 735, h: 901 }]);
		expect(popoutViewer.sentSizes).toEqual([{ w: 1180, h: 732 }]);
	});

	it('respects the 100 ms rate limit during drags and settles on the final size', () => {
		const rfb = new SimulatedNoVncRFB();
		rfb.rect = { w: 800.4, h: 600.2 };
		stabilizeNoVncRemoteResize(rfb);
		rfb.resizeSession = true;
		expect(rfb.sentSizes).toEqual([{ w: 800, h: 600 }]);
		rfb.receiveExtendedDesktopSize(1, 0, 800, 600);

		// Mid-drag 30 ms later: deferred by noVNC's 100 ms throttle.
		vi.advanceTimersByTime(30);
		rfb.rect = { w: 950.7, h: 650.9 };
		rfb._requestRemoteResize();
		expect(rfb.sentSizes).toEqual([{ w: 800, h: 600 }]);

		// Drag settles at 1100.6 x 700.3 before the 100 ms timer fires.
		vi.advanceTimersByTime(20);
		rfb.rect = { w: 1100.6, h: 700.3 };
		rfb._requestRemoteResize();
		expect(rfb.sentSizes).toEqual([{ w: 800, h: 600 }]);

		// Timer fires at 100 ms -> sends final dragged size once.
		vi.advanceTimersByTime(60);
		expect(rfb.sentSizes).toEqual([
			{ w: 800, h: 600 },
			{ w: 1100, h: 700 }
		]);
		rfb.receiveExtendedDesktopSize(1, 0, 1100, 700);
		vi.advanceTimersByTime(500);
		expect(rfb.sentSizes).toHaveLength(2);
	});

	it('ignores zero-sized collapsed containers and re-syncs when resizeSession toggles back on', () => {
		const rfb = new SimulatedNoVncRFB();
		rfb.rect = { w: 0, h: 0 };
		stabilizeNoVncRemoteResize(rfb);
		rfb.resizeSession = true;
		expect(rfb.sentSizes).toEqual([]);

		rfb.rect = { w: 1024.5, h: 768.5 };
		rfb._requestRemoteResize();
		expect(rfb.sentSizes).toEqual([{ w: 1024, h: 768 }]);
		rfb.receiveExtendedDesktopSize(1, 0, 1024, 768);

		// Another viewer resizes the server while pan mode turns resizeSession off.
		rfb.resizeSession = false;
		rfb.receiveExtendedDesktopSize(2, 0, 800, 600);
		vi.advanceTimersByTime(150);

		// Turning resizeSession back on re-syncs once to 1024x768.
		rfb.resizeSession = true;
		expect(rfb.sentSizes).toEqual([
			{ w: 1024, h: 768 },
			{ w: 1024, h: 768 }
		]);
	});

	it('stops the real @novnc/novnc RFB._requestRemoteResize loop on fractional CSS dimensions', () => {
		// Create a real RFB prototype instance without opening a live socket.
		const realRfb = Object.create(RFB.prototype) as {
			_resizeSession: boolean;
			_viewOnly: boolean;
			_supportsSetDesktopSize: boolean;
			_pendingRemoteResize: boolean;
			_lastResize: number;
			_resizeTimeout: ReturnType<typeof setTimeout> | null;
			_fbWidth: number;
			_fbHeight: number;
			_screenID: number;
			_screenFlags: number;
			_sock: {
				sQpush8: ReturnType<typeof vi.fn>;
				sQpush16: ReturnType<typeof vi.fn>;
				sQpush32: ReturnType<typeof vi.fn>;
				flush: ReturnType<typeof vi.fn>;
			};
			_screen: { getBoundingClientRect: () => { width: number; height: number } };
			resizeSession: boolean;
			_requestRemoteResize: () => void;
		};
		realRfb._resizeSession = false;
		realRfb._viewOnly = false;
		realRfb._supportsSetDesktopSize = true;
		realRfb._pendingRemoteResize = false;
		realRfb._lastResize = 0;
		realRfb._resizeTimeout = null;
		realRfb._fbWidth = 1280;
		realRfb._fbHeight = 800;
		realRfb._screenID = 0;
		realRfb._screenFlags = 0;
		realRfb._sock = {
			sQpush8: vi.fn(),
			sQpush16: vi.fn(),
			sQpush32: vi.fn(),
			flush: vi.fn()
		};
		realRfb._screen = {
			getBoundingClientRect: () => ({ width: 1180.5, height: 732.25 })
		};

		stabilizeNoVncRemoteResize(realRfb);
		realRfb.resizeSession = true;
		expect(realRfb._sock.flush).toHaveBeenCalledTimes(1);
		expect(realRfb._pendingRemoteResize).toBe(true);

		// Simulate Xvnc answering ExtendedDesktopSize(x=1, y=0, 1180, 732).
		realRfb._pendingRemoteResize = false;
		realRfb._fbWidth = 1180;
		realRfb._fbHeight = 732;
		realRfb._requestRemoteResize();

		vi.advanceTimersByTime(1_000);
		// Must not loop at 10 Hz even though getBoundingClientRect() is fractional.
		expect(realRfb._sock.flush).toHaveBeenCalledTimes(1);
	});
});
