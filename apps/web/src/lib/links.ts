// The links every header and footer carries, named once so the header,
// the footer and the landing cannot point at two different places
// (DECISIONS I-655).
import { resolve } from '$app/paths';

/** The site's public origin: absolute links in the share tags and llms.txt. */
export const ORIGIN = 'https://repose.run';

/** The source, on GitHub. */
export const SOURCE_URL = 'https://github.com/Heracraft/repose';

/** The public feedback board, linked from every page (owner's ask, I-655). */
export const FEEDBACK_URL = 'https://repose.fider.io';

/**
 * The contact address: the footer on every public page, the legal pages
 * and the stuck-plan banner (I-767, I-2076). Named here so the product
 * never grows a second support address: CLAUDE.md, "Names are fixed".
 * The feedback board above is for feedback and stays where it is.
 */
export const SUPPORT_EMAIL = 'support@repose.run';
export const SUPPORT_MAILTO = `mailto:${SUPPORT_EMAIL}`;

/**
 * The one line that installs the CLI, shown on the landing, the empty
 * projects list and Settings. Named once so the three cannot drift.
 */
export const INSTALL_COMMAND = 'curl -fsSL https://repose.run/install.sh | sh';

/** Public releases repository for Repose Desktop (macOS and Linux). */
export const DESKTOP_RELEASES_URL = 'https://github.com/Heracraft/repose-desktop/releases';
export const DESKTOP_LATEST_RELEASE_URL =
	'https://github.com/Heracraft/repose-desktop/releases/latest';

/** Portable Linux installer for Repose Desktop (no root, self-updating). */
export const DESKTOP_INSTALL_COMMAND = 'curl -fsSL https://repose.run/install-desktop.sh | bash';

/** The landing's pricing section, from any page. */
export function pricingHref(): string {
	return `${resolve('/')}#pricing`;
}
