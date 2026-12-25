// A pane's socket ends when the machine's Workspace daemon is replaced or crashes, and the
// next daemon answers within a second. The pane opens it again by itself and keeps what it
// shows; only a machine that stays away is news.

/** Waits before each try, about 15 s in all. */
export const RECONNECT_DELAYS_MS = [150, 300, 600, 1000, 1500, 2000, 3000, 3000, 3000];
