import type { ITheme, Terminal } from '@xterm/xterm';

/** xterm's colour names and the tokens of workspace.css they come from. */
const TOKENS: Record<string, string> = {
	background: 'bg',
	foreground: 'fg',
	cursor: 'fg',
	cursorAccent: 'bg',
	selectionBackground: 'selection',
	selectionInactiveBackground: 'selection',
	overviewRulerBorder: 'bg', // the line beside the scrollbar
	scrollbarSliderBackground: 'scroll',
	scrollbarSliderHoverBackground: 'scroll-on',
	scrollbarSliderActiveBackground: 'scroll-on',
	black: 'black',
	red: 'red',
	green: 'green',
	yellow: 'yellow',
	blue: 'blue',
	magenta: 'magenta',
	cyan: 'cyan',
	white: 'white',
	brightBlack: 'bright-black',
	brightRed: 'bright-red',
	brightGreen: 'bright-green',
	brightYellow: 'bright-yellow',
	brightBlue: 'bright-blue',
	brightMagenta: 'bright-magenta',
	brightCyan: 'bright-cyan',
	brightWhite: 'bright-white'
};

/** xterm draws its own cells, so it takes colours and not CSS variables. */
export function readTerminalTheme(el: Element): ITheme {
	const css = getComputedStyle(el);
	const out: Record<string, string> = {};
	for (const [name, token] of Object.entries(TOKENS)) {
		const value = css.getPropertyValue(`--ws-term-${token}`).trim();
		if (value) out[name] = value;
	}
	return out;
}

/**
 * Stops the page's terminal from answering a program that asks what terminal it is.
 * tmux, between the two, has answered already, and a second answer would arrive as
 * typed text. between() says whether it is there now: a plain tmux client asks the page.
 */
export function leaveQuestionsToTmux(term: Terminal, between: () => boolean): void {
	const swallow = between;
	const asks = (data: string) => between() && data.includes('?');
	for (const id of [
		{ final: 'c' },
		{ prefix: '>', final: 'c' },
		{ prefix: '=', final: 'c' },
		{ prefix: '>', final: 'q' },
		{ final: 'n' },
		{ prefix: '?', final: 'n' },
		{ final: 't' },
		{ prefix: '?', final: 'u' },
		{ intermediates: '$', final: 'p' },
		{ prefix: '?', intermediates: '$', final: 'p' }
	]) {
		term.parser.registerCsiHandler(id, swallow);
	}
	for (const osc of [4, 10, 11, 12]) term.parser.registerOscHandler(osc, asks);
	term.parser.registerDcsHandler({ intermediates: '$', final: 'q' }, swallow);
	term.parser.registerDcsHandler({ intermediates: '+', final: 'q' }, swallow);
}
