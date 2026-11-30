// One word for a connector's state, the same on every page (customer
// review rv-web P2-3): a federated connector never talks about a token.

export function stateWord(status: string, reason?: string, method?: string): string {
	if (status === 'ok') return 'Working';
	if (status === 'expiring') return 'Token expiring';
	if (reason === 'setup') return 'Not set up yet';
	if (reason === 'owner_left') return 'Owner needed';
	if (reason === 'needs_members') return 'Permissions needed';
	if (method === 'federate') return 'Roles refused';
	if (reason === 'check_failed') return 'Check failed';
	if (method === 'mint' || method === 'relay') return 'Token stopped working';
	return 'Stopped working';
}
