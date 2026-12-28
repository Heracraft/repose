/**
 * The query of a terminal's socket. proto=pane asks for a program's own output with
 * messages beside it (docs/interfaces/workspace-terminal.md). A daemon from before it
 * ignores the word and says nothing back.
 */
export function ptyQuery(machine: string, windowId: string, cols: number, rows: number): string {
	return new URLSearchParams({
		machine,
		window: windowId,
		cols: String(Math.max(10, Math.floor(cols))),
		rows: String(Math.max(4, Math.floor(rows))),
		proto: 'pane'
	}).toString();
}
