import { error, redirect } from '@sveltejs/kit';
import { docBySlug, movedDoc } from '$lib/docs';
import type { PageServerLoad } from './$types';

// Moved docs slugs answer a real HTTP 301 permanent redirect rather than a
// prerendered 200 HTML stub (DECISIONS I-2601). Browsers preserve any #fragment
// across a Location header without one.
export const load: PageServerLoad = ({ params }) => {
	const moved = movedDoc(params.slug);
	if (moved) redirect(301, moved === 'index' ? '/docs' : `/docs/${moved}`);
	if (!docBySlug(params.slug)) error(404, 'No such page');
};
