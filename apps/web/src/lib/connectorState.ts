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

export function grantPendingWord(reason?: string): string {
	if (reason === 'provider_refused') return 'Refused by provider';
	if (reason === 'no_repositories') return 'No matching repositories';
	if (reason === 'connector_broken') return 'Connector broken';
	return 'Setting up';
}

export function isGrantRefused(reason?: string): boolean {
	return (
		reason === 'provider_refused' || reason === 'no_repositories' || reason === 'connector_broken'
	);
}
