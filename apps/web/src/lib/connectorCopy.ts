// The words the dashboard puts beside each connector kind: one line on how a
// machine gets the provider's access, and one hint per connect-form field
// saying where the value comes from. The setup steps themselves come from
// the api (internal/connectors, Definition.Steps), which the CLI prints too.

/** How a machine gets access, one line per kind (ENG-338). */
export const HOW: Record<string, string> = {
	// A person is the subject of each line (direction A3, council r1).
	aws: 'You store no keys and keep AWS credentials off the machine. Repose signs each call outside it.',
	azure: 'You store no keys and keep Entra tokens off the machine. Repose relays each call outside it.',
	gcp: 'You store no keys. Each grant you approve lasts an hour.',
	github: 'Your agents act as you on their own repository. You approve anything wider.',
	cloudflare: 'You keep your token off the machine. Each grant you approve is narrow and short.',
	grafana: 'You keep your token off the machine. Each grant you approve is narrow and short.',
	coolify: 'You keep your token off the machine. Your agents never see it.'
};

/** Where to find each value, keyed `kind.input` (and `kind.token`). */
export const HINT: Record<string, string> = {
	'coolify.url': 'The address you open Coolify at.',
	'coolify.token': 'You give agents what this token allows.',
	'grafana.url': 'The address you open Grafana at.',
	'grafana.viewer_service_account_id': 'The number at the end of its URL in Grafana.',
	'grafana.editor_service_account_id': 'The number at the end of its URL in Grafana.',
	'grafana.token': 'From a service account with the Admin role.',
	'cloudflare.account_id': 'On your Cloudflare account’s home page.',
	'azure.tenant_id': 'Optional. Filled when you deploy or run setup.',
	'gcp.audience': 'projects/NUMBER/locations/global/workloadIdentityPools/POOL/providers/PROVIDER',
	'gcp.viewer_service_account': 'Agents you give viewer access act as this account.',
	'gcp.editor_service_account': 'Agents you give editor access act as this account.',
	'aws.region': 'The region your agents’ AWS tools use by default.',
	'aws.audience': 'Leave as is unless your setup uses another.',
	'azure.audience': 'Leave as is unless your setup uses another.',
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
