import { DOCS } from '$lib/docs';
import type { EntryGenerator } from './$types';

// Every live docs page is prerendered. Moved slugs and unknown slugs are
// handled at request time by +page.server.ts (HTTP 301 and 404, DECISIONS I-2601).
export const prerender = 'auto';

export const entries: EntryGenerator = () =>
	DOCS.filter((d) => d.slug !== 'index').map((d) => ({ slug: d.slug }));
