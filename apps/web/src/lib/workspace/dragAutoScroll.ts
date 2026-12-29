export type DragScrollDirection = 'up' | 'down' | null;

export interface DragScrollRect {
	top: number;
	bottom: number;
	left: number;
	right: number;
	height: number;
}

export interface DragAutoScrollInput {
	clientX: number;
	clientY: number;
	bodyRect: DragScrollRect;
	railRect: Pick<DragScrollRect, 'top' | 'bottom' | 'left' | 'right'>;
	scrollTop: number;
	scrollHeight: number;
	clientHeight: number;
	/** Space occluded at the bottom of the scroll body (for example the floating bulk bar). */
	bottomInset?: number;
}

export interface DragAutoScrollVelocity {
	direction: DragScrollDirection;
	speedPxPerSec: number;
	intensity: number;
}

const DEFAULT_EDGE_ZONE_PX = 56;
const MIN_EDGE_ZONE_PX = 24;
const MIN_SPEED_PX_PER_SEC = 140;
const MAX_SPEED_PX_PER_SEC = 760;
const HORIZONTAL_SLOP_PX = 36;
const VERTICAL_OUTER_SLOP_PX = 40;
const MAX_FRAME_DT_SEC = 0.05;

function clamp(value: number, min: number, max: number): number {
	return Math.max(min, Math.min(max, value));
}

/**
 * Computes edge auto-scroll direction and speed when dragging a thread, selection,
 * or group header toward or past the top/bottom edge of the sidebar scroll body.
 */
export function computeDragAutoScrollVelocity(
	input: DragAutoScrollInput
): DragAutoScrollVelocity {
	const {
		clientX,
		clientY,
		bodyRect,
		railRect,
		scrollTop,
		scrollHeight,
		clientHeight,
		bottomInset = 0
	} = input;

	if (bodyRect.height <= 0 || scrollHeight <= clientHeight + 1) {
		return { direction: null, speedPxPerSec: 0, intensity: 0 };
	}

	// Pause scrolling when the pointer leaves the sidebar horizontally.
	if (
		clientX < railRect.left - HORIZONTAL_SLOP_PX ||
		clientX > railRect.right + HORIZONTAL_SLOP_PX
	) {
		return { direction: null, speedPxPerSec: 0, intensity: 0 };
	}

	// Allow scooting past the scroll body into the rail header/footer, bounded near the rail.
	if (
		clientY < railRect.top - VERTICAL_OUTER_SLOP_PX ||
		clientY > railRect.bottom + VERTICAL_OUTER_SLOP_PX
	) {
		return { direction: null, speedPxPerSec: 0, intensity: 0 };
	}

	const topEdge = bodyRect.top;
	const bottomEdge = Math.max(topEdge + MIN_EDGE_ZONE_PX * 2, bodyRect.bottom - Math.max(0, bottomInset));
	const visibleHeight = Math.max(0, bottomEdge - topEdge);
	const zonePx = Math.min(DEFAULT_EDGE_ZONE_PX, Math.max(MIN_EDGE_ZONE_PX, visibleHeight * 0.25));

	const canScrollUp = scrollTop > 0.5;
	const canScrollDown = scrollTop + clientHeight < scrollHeight - 1;

	if (canScrollUp && clientY < topEdge + zonePx) {
		const intensity = clamp((topEdge + zonePx - clientY) / zonePx, 0, 1);
		const speedPxPerSec =
			MIN_SPEED_PX_PER_SEC + (MAX_SPEED_PX_PER_SEC - MIN_SPEED_PX_PER_SEC) * intensity * intensity;
		return { direction: 'up', speedPxPerSec, intensity };
	}

	if (canScrollDown && clientY > bottomEdge - zonePx) {
		const intensity = clamp((clientY - (bottomEdge - zonePx)) / zonePx, 0, 1);
		const speedPxPerSec =
			MIN_SPEED_PX_PER_SEC + (MAX_SPEED_PX_PER_SEC - MIN_SPEED_PX_PER_SEC) * intensity * intensity;
		return { direction: 'down', speedPxPerSec, intensity };
	}

	return { direction: null, speedPxPerSec: 0, intensity: 0 };
}

export interface RailDragAutoScrollerOptions {
	getBodyEl: () => HTMLElement | null;
	getRailEl: () => HTMLElement | null;
	getBottomInset?: () => number;
	isDragActive: () => boolean;
	onDirectionChange?: (dir: DragScrollDirection) => void;
	requestFrame?: (cb: FrameRequestCallback) => number;
	cancelFrame?: (id: number) => void;
	now?: () => number;
}

export interface RailDragAutoScroller {
	updatePointer: (clientX: number, clientY: number) => DragScrollDirection;
	stop: () => void;
	destroy: () => void;
}

/**
 * Drives frame-rate-independent edge auto-scrolling for the sidebar scroll body
 * while an HTML5 drag is in progress, even when the pointer is held still in the
 * top/bottom edge zone or over the header/footer.
 */
export function createRailDragAutoScroller(
	options: RailDragAutoScrollerOptions
): RailDragAutoScroller {
	const requestFrame =
		options.requestFrame ??
		((cb: FrameRequestCallback) => window.requestAnimationFrame(cb));
	const cancelFrame =
		options.cancelFrame ?? ((id: number) => window.cancelAnimationFrame(id));
	const now = options.now ?? (() => performance.now());

	let rafId: number | null = null;
	let lastTs: number | null = null;
	let pointer: { x: number; y: number } | null = null;
	let currentDir: DragScrollDirection = null;
	let destroyed = false;

	function setDir(next: DragScrollDirection): void {
		if (currentDir === next) return;
		currentDir = next;
		options.onDirectionChange?.(next);
	}

	function stopLoop(): void {
		if (rafId !== null) {
			cancelFrame(rafId);
			rafId = null;
		}
		lastTs = null;
	}

	function evaluate(): { body: HTMLElement; vel: DragAutoScrollVelocity } | null {
		if (destroyed || !pointer || !options.isDragActive()) return null;
		const body = options.getBodyEl();
		const rail = options.getRailEl();
		if (!body || !rail) return null;
		const bodyRect = body.getBoundingClientRect();
		const railRect = rail.getBoundingClientRect();
		const vel = computeDragAutoScrollVelocity({
			clientX: pointer.x,
			clientY: pointer.y,
			bodyRect,
			railRect,
			scrollTop: body.scrollTop,
			scrollHeight: body.scrollHeight,
			clientHeight: body.clientHeight,
			bottomInset: options.getBottomInset?.() ?? 0
		});
		return { body, vel };
	}

	function step(ts: number): void {
		rafId = null;
		const res = evaluate();
		if (!res || !res.vel.direction) {
			stopLoop();
			setDir(null);
			return;
		}

		const dtSec = lastTs === null ? 1 / 60 : Math.min(Math.max(0, (ts - lastTs) / 1000), MAX_FRAME_DT_SEC);
		lastTs = ts;

		const { body, vel } = res;
		const delta = vel.speedPxPerSec * dtSec * (vel.direction === 'up' ? -1 : 1);
		const maxScroll = Math.max(0, body.scrollHeight - body.clientHeight);
		const nextScrollTop = clamp(body.scrollTop + delta, 0, maxScroll);
		const moved = Math.abs(nextScrollTop - body.scrollTop) > 0.01;
		body.scrollTop = nextScrollTop;

		const stillCanScroll =
			vel.direction === 'up' ? body.scrollTop > 0.5 : body.scrollTop < maxScroll - 1;
		if (!moved && !stillCanScroll) {
			stopLoop();
			setDir(null);
			return;
		}

		setDir(vel.direction);
		rafId = requestFrame(step);
	}

	function updatePointer(clientX: number, clientY: number): DragScrollDirection {
		if (destroyed || !options.isDragActive()) {
			stop();
			return null;
		}
		// Some browsers emit (0, 0) on synthetic or exiting dragover events; ignore if unpositioned.
		if (clientX === 0 && clientY === 0) {
			return currentDir;
		}
		pointer = { x: clientX, y: clientY };
		const res = evaluate();
		if (!res || !res.vel.direction) {
			stopLoop();
			setDir(null);
			return null;
		}
		setDir(res.vel.direction);
		if (rafId === null) {
			lastTs = now();
			rafId = requestFrame(step);
		}
		return res.vel.direction;
	}

	function stop(): void {
		pointer = null;
		stopLoop();
		setDir(null);
	}

	function destroy(): void {
		destroyed = true;
		stop();
	}

	return { updatePointer, stop, destroy };
}
