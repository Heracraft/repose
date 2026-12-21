// The dashboard pages the New machine dialog links to. On the dashboard and
// in the hosted Workspace they are pages of this app. A host outside it
// (Repose Desktop) passes its own DashboardLink, which opens the page in the
// browser (DECISIONS I-2624).
import { resolve } from '$app/paths';

export type DashboardPath = '/hosts' | '/billing' | '/connectors' | '/connectors/connect/github';

export interface DashboardAnchor {
	href: string;
	onclick?: (e: MouseEvent) => void;
}

/** The anchor attributes for a dashboard page; `query` starts with `?`. */
export type DashboardLink = (path: DashboardPath, query?: string) => DashboardAnchor;

export const dashboardLink: DashboardLink = (path, query = '') => ({
	href: `${resolve(path)}${query}`
});
