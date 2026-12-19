/**
 * Sanitizes raw backend/transport errors into plain, user-facing copy without
 * leaking internal HTTP routes, UUIDs, or multipart field internals.
 */

const UUID_RE = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i;
const ENDPOINT_NOT_FOUND_RE =
	/workspace endpoint not found(?::\s*(?:GET|POST|PUT|PATCH|DELETE)\s+\S+)?/i;
const RAW_HTTP_ROUTE_RE =
	/\b(?:GET|POST|PUT|PATCH|DELETE)\s+\/?(?:api\/v\d+\/|v\d+\/|desktop\/v\d+\/)?(?:machines|projects|threads|turns|attachments|fs)\S*/i;
const MULTIPART_FILE_REQUIRED_RE = /multipart\s+file\s+field\s+is\s+required/i;

export function sanitizeWorkspaceErrorMessage(raw: string, fallback: string): string {
	const trimmed = raw.trim();
	if (!trimmed) return fallback;

	if (MULTIPART_FILE_REQUIRED_RE.test(trimmed)) {
		return 'File is empty.';
	}

	if (ENDPOINT_NOT_FOUND_RE.test(trimmed)) {
		if (/\/fork\b/i.test(trimmed)) {
			return 'Branching is unavailable on this machine.';
		}
		return fallback || 'This action is unavailable on this machine.';
	}

	if (RAW_HTTP_ROUTE_RE.test(trimmed) || UUID_RE.test(trimmed)) {
		return fallback;
	}

	return trimmed;
}

export function formatWorkspaceError(err: unknown, fallback: string): string {
	if (err instanceof Error && typeof err.message === 'string') {
		return sanitizeWorkspaceErrorMessage(err.message, fallback);
	}
	if (typeof err === 'string') {
		return sanitizeWorkspaceErrorMessage(err, fallback);
	}
	return fallback;
}
