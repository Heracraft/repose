// A box that scrolls sideways (a command block on a phone) is one a
// keyboard user cannot read to its end unless it takes focus (axe
// scrollable-region-focusable; only Chromium focuses one on its own).
// DocPage marks the docs' blocks the same way.

/**
 * A Svelte action: the box takes a tab stop while it is wider than its
 * content box and gives it up when it fits, checked again on resize of
 * the box or its first child, so where the text fits Tab skips it. With
 * a `label`, the box is also a named region while it scrolls (a focusable
 * box needs a name), and a plain box when it fits.
 */
export function tabStopWhenScrolls(node: HTMLElement, label?: string) {
	let name = label;
	const mark = () => {
		const scrolls = node.scrollWidth > node.clientWidth;
		node.dataset.scrolls = scrolls ? 'true' : 'false';
		if (scrolls) node.tabIndex = 0;
		else node.removeAttribute('tabindex');
		if (name && scrolls) {
			node.setAttribute('role', 'region');
			node.setAttribute('aria-label', name);
		} else if (name) {
			node.removeAttribute('role');
			node.removeAttribute('aria-label');
		}
	};
	mark();
	const ro = new ResizeObserver(mark);
	ro.observe(node);
	if (node.firstElementChild) ro.observe(node.firstElementChild);
	return {
		update(next?: string) {
			name = next;
			mark();
		},
		destroy() {
			ro.disconnect();
		}
	};
}

/**
 * A Svelte action for a row of tabs that may scroll sideways (council r1):
 * the current item (aria-current) is scrolled to the row's middle, so a
 * phone never opens a page with its own tab off the edge, and the row is
 * marked data-fade-start / data-fade-end while tabs lie past that edge
 * (repose.css draws the fade). The node is the row, or holds it as its
 * first `.hk-tabs`. scrollLeft moves the row only; scrollIntoView would
 * move the page too.
 */
export function scrollRow(node: HTMLElement) {
	const row = (): HTMLElement =>
		node.classList.contains('hk-tabs')
			? node
			: (node.querySelector<HTMLElement>('.hk-tabs') ?? node);
	let el = row();
	const mark = () => {
		const max = el.scrollWidth - el.clientWidth;
		el.toggleAttribute('data-fade-start', max > 1 && el.scrollLeft > 1);
		el.toggleAttribute('data-fade-end', max > 1 && el.scrollLeft < max - 1);
	};
	const centre = () => {
		const cur = el.querySelector<HTMLElement>('[aria-current="page"]');
		if (cur && el.scrollWidth > el.clientWidth) {
			const r = cur.getBoundingClientRect();
			const box = el.getBoundingClientRect();
			el.scrollLeft = Math.max(
				0,
				el.scrollLeft + r.left - box.left - (el.clientWidth - r.width) / 2
			);
		}
		mark();
	};
	const ro = new ResizeObserver(centre);
	const watch = () => {
		el.addEventListener('scroll', mark, { passive: true });
		ro.observe(el);
	};
	// A navigation moves aria-current, or a layout swaps the row.
	const mo = new MutationObserver(() => {
		const next = row();
		if (next !== el) {
			el.removeEventListener('scroll', mark);
			ro.unobserve(el);
			el = next;
			watch();
		}
		centre();
	});
	mo.observe(node, { subtree: true, childList: true, attributeFilter: ['aria-current'] });
	watch();
	centre();
	void document.fonts?.ready.then(centre);
	return {
		destroy() {
			el.removeEventListener('scroll', mark);
			ro.disconnect();
			mo.disconnect();
		}
	};
}
