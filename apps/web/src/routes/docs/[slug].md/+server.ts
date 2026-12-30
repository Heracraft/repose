import { error, redirect } from '@sveltejs/kit';
import { docBySlug, movedDoc } from '$lib/docs';
import { docMarkdown } from '$lib/llms';
import type { RequestHandler } from './$types';

// Not prerendered so adapter-node preserves X-Robots-Tag: noindex on raw
// markdown alternates while still serving them directly from the bundled DOCS
// module (DECISIONS I-2076, I-2601). A renamed page's .md redirects as its HTML
// page does: agents and crawlers keep the old address (I-2780).
export const prerender = false;

export const GET: RequestHandler = ({ params }) => {
	const moved = movedDoc(params.slug);
	if (moved) redirect(301, `/docs/${moved}.md`);
	const doc = docBySlug(params.slug);
	if (!doc) error(404, 'No such page');
	return new Response(docMarkdown(doc), {
		headers: {
			'content-type': 'text/markdown; charset=utf-8',
			'cache-control': 'public, max-age=300',
			'x-robots-tag': 'noindex'
		}
	});
};
