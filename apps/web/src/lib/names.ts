// Shared normalization and validation for user-typed resource names.
// Keeps the wire contracts in docs/interfaces/api.md intact while accepting
// uppercase, spaces, and common separators the way a person types them.

const SLUG_NAME_MAX = 32;
const TOKEN_NAME_MAX = 32;
const TOKEN_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$/;
const CONNECTOR_NAME_MIN = 2;
const CONNECTOR_NAME_MAX = 32;
const PROJECT_NAME_MAX = 64;
const PROJECT_NAME_RE = /^[A-Za-z0-9._-]{1,64}$/;

export interface NameCheck {
	value: string;
	error?: string;
}

/**
 * Turns a typed label into the lowercase slug the API takes for tokens,
 * hosts, triggers, webhook routes, and connectors (a-z, 0-9, and -).
 * Does not truncate past 32 characters so long names fail cleanly instead
 * of colliding with an existing prefix.
 */
export function normalizeSlugName(raw: string): string {
	return raw
		.trim()
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, '-')
		.replace(/^-+|-+$/g, '');
}

/** Validates a slug name matching ^[a-z0-9][a-z0-9-]{0,31}$ after normalization. */
export function checkSlugName(raw: string, opts?: { optional?: boolean }): NameCheck {
	const trimmed = raw.trim();
	if (!trimmed) {
		return opts?.optional ? { value: '' } : { value: '', error: 'Enter a name.' };
	}
	const value = normalizeSlugName(trimmed);
	if (!value) {
		return { value: '', error: 'Use letters or digits, up to 32 characters.' };
	}
	if (value.length > SLUG_NAME_MAX) {
		return { value, error: 'Use at most 32 characters.' };
	}
	return { value };
}

/**
 * Normalizes an API token name by turning internal whitespace runs into
 * hyphens while preserving uppercase, lowercase, digits, hyphens, and underscores.
 */
export function normalizeTokenName(raw: string): string {
	return raw.trim().replace(/\s+/g, '-');
}

/** Validates an API token name matching ^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$ (I-2778). */
export function checkTokenName(raw: string): NameCheck {
	const trimmed = raw.trim();
	if (!trimmed) return { value: '', error: 'Enter a name.' };
	const value = normalizeTokenName(trimmed);
	if (value.length > TOKEN_NAME_MAX) {
		return { value, error: 'Use at most 32 characters.' };
	}
	if (!TOKEN_NAME_RE.test(value)) {
		return {
			value,
			error: 'Use letters, digits, hyphens, or underscores, starting with a letter or digit.'
		};
	}
	return { value };
}

/** Validates a connector name matching ^[a-z][a-z0-9-]{1,31}$ after normalization. */
export function checkConnectorName(raw: string): NameCheck {
	const trimmed = raw.trim();
	if (!trimmed) return { value: '', error: 'Enter a name.' };
	const value = normalizeSlugName(trimmed);
	if (!value) {
		return {
			value: '',
			error: 'Use 2 to 32 letters, digits, or dashes, starting with a letter.'
		};
	}
	if (!/^[a-z]/.test(value)) {
		return { value, error: 'Start the name with a letter.' };
	}
	if (value.length < CONNECTOR_NAME_MIN) {
		return { value, error: 'Use at least 2 characters.' };
	}
	if (value.length > CONNECTOR_NAME_MAX) {
		return { value, error: 'Use at most 32 characters.' };
	}
	return { value };
}

/** Normalizes a secret name to uppercase env-var form (spaces and hyphens become _). */
export function normalizeSecretName(raw: string): string {
	return raw
		.trim()
		.toUpperCase()
		.replace(/[\s-]+/g, '_');
}

/** Normalizes a project name by turning internal whitespace runs into hyphens. */
export function normalizeProjectName(raw: string): string {
	return raw.trim().replace(/\s+/g, '-');
}

/** Validates a project name matching ^[A-Za-z0-9._-]{1,64}$ with a non-empty slug. */
export function checkProjectName(raw: string): NameCheck {
	const trimmed = raw.trim();
	if (!trimmed) return { value: '', error: 'Name is required.' };
	const value = normalizeProjectName(trimmed);
	if (value.length > PROJECT_NAME_MAX) {
		return { value, error: 'Use at most 64 characters.' };
	}
	if (!PROJECT_NAME_RE.test(value) || !/[A-Za-z0-9]/.test(value)) {
		return {
			value,
			error: 'Use letters, digits, dots, underscores, or dashes, with at least one letter or digit.'
		};
	}
	return { value };
}

/**
 * Returns the normalized name when it differs from what the user typed and is
 * ready to save, so forms can show a quiet "Saved as ..." preview only when needed.
 */
export function savedAsPreview(raw: string, check: NameCheck): string | undefined {
	const trimmed = raw.trim();
	if (!trimmed || check.error || !check.value || check.value === trimmed) return undefined;
	return check.value;
}
