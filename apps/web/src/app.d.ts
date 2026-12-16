// See https://kit.svelte.dev/docs/types#app
// for information about these interfaces
declare global {
	namespace App {
		// interface Error {}
		// interface Locals {}
		// interface PageData {}
		interface PageState {
			ws?: import('$lib/workspace/shallowRouter').WorkspaceHistoryEntry;
		}
		// interface Platform {}
	}
}

export {};
