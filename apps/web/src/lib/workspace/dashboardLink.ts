// Where a dashboard page opens from Workspace. In the hosted web app it is a
// page of this app. From Repose Desktop or a standalone repose-workspace it
// opens in the browser at repose.run, as the rail's Projects link does.
import { dashboardLink, type DashboardLink } from '$lib/components/projects/dashboardLink';
import { hostedDashboardUrl, workspaceHost } from './host';
import { workspaceMode } from './mode.svelte';

export const workspaceDashboardLink: DashboardLink = (path, query) => {
	if (workspaceMode.isHosted && workspaceHost.kind !== 'desktop') return dashboardLink(path, query);
	// The query names a page of the hosted app to come back to; the browser has none to return to here.
	const url = hostedDashboardUrl(path);
	return {
		href: url,
		onclick: (e) => {
			e.preventDefault();
			void workspaceHost.openExternal(url);
		}
	};
};
