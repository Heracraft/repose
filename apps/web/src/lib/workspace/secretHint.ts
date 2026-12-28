/** NAME=value, where the name says that the value is a credential. */
const ASSIGNED_RE =
	/[\w-]*(?:token|secret|passwd|password|api[_-]?key|access[_-]?key|private[_-]?key)[\w-]*["']?\s*[=:]\s*["']?([^\s"';|&]+)/gi;
/** Values with a known credential's shape, wherever they stand. */
const SHAPED_RE = /\b(?:sk-[\w-]{3,}|gh[opsu]_\w{8,}|github_pat_\w{8,}|xox[abprs]-[\w-]{6,}|AKIA[0-9A-Z]{12,}|glpat-[\w-]{8,})/;
const PLAIN_RE = /^(?:\d+|true|false|null|none|yes|no|on|off)$/i;

/** Whether a command has a credential written into it, in place of its $NAME. */
export function holdsSecret(command: string): boolean {
	if (SHAPED_RE.test(command)) return true;
	for (const [, value] of command.matchAll(ASSIGNED_RE)) {
		if (!value.includes('$') && !PLAIN_RE.test(value) && value.length >= 3) return true;
	}
	return false;
}
