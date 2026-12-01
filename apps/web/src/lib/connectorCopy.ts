// The words the dashboard puts beside each connector kind: one line on how a
// machine gets the provider's access, and one hint per connect-form field
// saying where the value comes from. The setup steps themselves come from
// the api (internal/connectors, Definition.Steps), which the CLI prints too.

/** How a machine gets access, one line per kind (ENG-338). */
export const HOW: Record<string, string> = {
	aws: 'Nothing stored. Your AWS account trusts repose and gives each machine credentials that last an hour.',
	azure:
		'Nothing stored. Your Azure tenant trusts repose and gives each machine credentials that last an hour.',
	gcp: 'Nothing stored. Your Google Cloud project trusts repose and gives each machine credentials that last an hour.',
	github: "Each machine gets an hour-long token for the repositories you pick, from repose's GitHub App.",
	cloudflare:
		'Each machine gets its own token, limited to its grant and deleted when the grant ends.',
	grafana:
		'Each machine gets its own token, used through repose and deleted when the grant ends.',
	coolify: 'Machines use your token through repose and never see it.'
};

/** Where to find each value, keyed `kind.input` (and `kind.token`). */
export const HINT: Record<string, string> = {
	'coolify.url': 'The address you open Coolify at.',
	'coolify.token': 'Agents can do what this token allows.',
	'grafana.url': 'The address you open Grafana at.',
	'grafana.viewer_service_account_id':
		'The number at the end of the service account’s address in Grafana.',
	'grafana.editor_service_account_id':
		'The number at the end of the service account’s address in Grafana.',
	'grafana.token': 'From a service account with the Admin role.',
	'cloudflare.account_id': 'On the account’s home page in Cloudflare, under Account ID.',
	'cloudflare.token': 'With Account API Tokens Edit and no IP filter.',
	'azure.tenant_id': 'Microsoft Entra ID, Overview, Tenant ID.',
	'gcp.audience':
		'projects/NUMBER/locations/global/workloadIdentityPools/POOL/providers/PROVIDER',
	'gcp.viewer_service_account': 'A service account the viewer scope acts as.',
	'gcp.editor_service_account': 'A service account the editor scope acts as.',
	'aws.region': 'Where AWS tools on the machine work by default.',
	'aws.audience': 'Change only if your identity provider uses another.',
	'azure.audience': 'Change only if your federated credentials use another.',
	name: 'Agents see this name.'
};

/** The provider's console, where a fixed one exists. */
export const CONSOLE: Record<string, { label: string; href: string }> = {
	aws: { label: 'AWS console', href: 'https://console.aws.amazon.com/' },
	azure: { label: 'Azure portal', href: 'https://portal.azure.com/' },
	gcp: {
		label: 'Google Cloud console',
		href: 'https://console.cloud.google.com/iam-admin/workload-identity-pools'
	},
	cloudflare: { label: 'Cloudflare dashboard', href: 'https://dash.cloudflare.com/' }
};

/** Kinds in the order a reader meets them: by how access is made. */
export const ORDER = ['github', 'aws', 'gcp', 'azure', 'cloudflare', 'grafana', 'coolify'];
