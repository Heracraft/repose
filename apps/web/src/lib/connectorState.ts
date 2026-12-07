// One word for a connector's state, the same on every page (customer
// review rv-web P2-3): a federated connector never talks about a token.

export function stateWord(status: string, reason?: string, method?: string): string {
	// Connected: "Working" is an agent's state word, and the Add a
	// connector list already said Connected for the same thing (council r1).
	if (status === 'ok') return 'Connected';
	if (status === 'expiring') return 'Token expiring';
	if (reason === 'setup') return 'Not set up yet';
	if (reason === 'signin_needed') return 'Sign-in needed';
	if (method === 'federate') return 'Roles refused';
	if (reason === 'check_failed') return 'Check failed';
	if (method === 'mint' || method === 'relay') return 'Token stopped working';
	return 'Stopped working';
}
