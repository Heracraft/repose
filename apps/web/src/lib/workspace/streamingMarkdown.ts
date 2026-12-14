/**
 * Splits a streaming markdown string at top-level blank-line boundaries
 * outside fenced code blocks (``` or ~~~).
 *
 * Completed leading blocks stay byte-identical as tokens arrive at the tail,
 * so each finished paragraph or code fence hits the markdown+highlight cache
 * in O(1) and keeps its DOM node stable (preserving text selection and
 * avoiding O(N^2) re-highlighting during long streamed replies).
 */
export function splitStableMarkdownBlocks(source: string): string[] {
	if (!source) return [];

	const lines = source.split('\n');
	const blocks: string[] = [];
	let startIdx = 0;
	let fenceChar = '';
	let fenceLen = 0;

	for (let i = 0; i < lines.length; i += 1) {
		const line = lines[i];
		const trimmed = line.trimStart();

		// Track CommonMark fenced code blocks (``` or ~~~, 3+ chars).
		const first = trimmed[0];
		if (first === '`' || first === '~') {
			let run = 0;
			while (run < trimmed.length && trimmed[run] === first) run += 1;
			if (run >= 3) {
				if (fenceChar === '') {
					// Backtick info strings cannot contain backticks.
					if (first !== '`' || !trimmed.slice(run).includes('`')) {
						fenceChar = first;
						fenceLen = run;
					}
				} else if (first === fenceChar && run >= fenceLen && trimmed.slice(run).trim() === '') {
					fenceChar = '';
					fenceLen = 0;
				}
			}
		}

		// Split on top-level blank lines outside code fences, only when there is
		// non-empty content before AND more lines after (so trailing newlines stay
		// attached to the active tail block).
		if (fenceChar === '' && trimmed === '' && i > startIdx && i + 1 < lines.length) {
			const chunk = lines.slice(startIdx, i).join('\n');
			if (chunk.trim().length > 0) {
				blocks.push(chunk);
				startIdx = i + 1;
			}
		}
	}

	const tail = lines.slice(startIdx).join('\n');
	if (tail.length > 0 || blocks.length === 0) {
		blocks.push(tail);
	}
	return blocks;
}
