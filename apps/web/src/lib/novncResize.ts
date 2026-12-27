/**
 * Guards `@novnc/novnc` 1.7.0 against infinite `SetDesktopSize` resize loops.
 *
 * In noVNC 1.7.0, `RFB._screenSize()` returns raw fractional CSS pixels from
 * `getBoundingClientRect()`, while `RFB._requestRemoteResize()` checks
 * `size.w === this._fbWidth && size.h === this._fbHeight` before sending
 * `Math.floor(size.w)` and `Math.floor(size.h)`. On fractional display scaling
 * (e.g. 125%/150%/175%) or split panes with non-integer widths, the equality
 * check never matches the server's integer framebuffer size, so every
 * `ExtendedDesktopSize` reply re-triggers `_requestRemoteResize()` every 100 ms
 * forever. The same loop also occurs if the server clamps or aligns a requested
 * size to different integer dimensions.
 *
 * When two viewers of different sizes connect to the same Xvnc server (for
 * example, inline Workspace browser + Desktop pop-out window), both spam
 * `SetDesktopSize` at 10 Hz with conflicting sizes, causing violent white/black
 * resize flickering.
 */

interface NoVncInternals {
	_requestRemoteResize?: () => void;
	_screenSize?: () => { w: number; h: number };
	_fbWidth?: number;
	_fbHeight?: number;
	_resizeSession?: boolean;
	_viewOnly?: boolean;
	_supportsSetDesktopSize?: boolean;
	_pendingRemoteResize?: boolean;
}

export function stabilizeNoVncRemoteResize(rfb: unknown): void {
	const r = rfb as NoVncInternals | null | undefined;
	if (!r || typeof r._requestRemoteResize !== 'function' || typeof r._screenSize !== 'function') {
		return;
	}

	const origRequest = r._requestRemoteResize.bind(r);
	const origScreenSize = r._screenSize.bind(r);
	let lastRequestedW = -1;
	let lastRequestedH = -1;

	// Reset the dedup memory when resizeSession transitions from off to on
	// (e.g. toggling Fit / 1:1 pan mode) so the viewer re-syncs once.
	const proto = Object.getPrototypeOf(r);
	const resizeDesc = proto ? Object.getOwnPropertyDescriptor(proto, 'resizeSession') : undefined;
	if (resizeDesc?.get && resizeDesc?.set) {
		const origGet = resizeDesc.get;
		const origSet = resizeDesc.set;
		Object.defineProperty(r, 'resizeSession', {
			configurable: true,
			enumerable: resizeDesc.enumerable ?? false,
			get() {
				return origGet.call(r);
			},
			set(next: boolean) {
				const prev = Boolean(origGet.call(r));
				if (next && !prev) {
					lastRequestedW = -1;
					lastRequestedH = -1;
				}
				origSet.call(r, next);
			}
		});
	}

	r._requestRemoteResize = function stabilizedRequestRemoteResize() {
		if (!r._resizeSession || r._viewOnly || !r._supportsSetDesktopSize || r._pendingRemoteResize) {
			return;
		}
		const raw = origScreenSize();
		const w = Math.floor(raw.w);
		const h = Math.floor(raw.h);
		if (!Number.isFinite(w) || !Number.isFinite(h) || w <= 0 || h <= 0) {
			return;
		}
		if (w === r._fbWidth && h === r._fbHeight) {
			lastRequestedW = w;
			lastRequestedH = h;
			return;
		}
		if (w === lastRequestedW && h === lastRequestedH) {
			return;
		}

		r._screenSize = () => ({ w, h });
		try {
			origRequest();
		} finally {
			r._screenSize = origScreenSize;
		}
		if (r._pendingRemoteResize) {
			lastRequestedW = w;
			lastRequestedH = h;
		}
	};
}
