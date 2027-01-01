// The part of workspaceStore that Workspace settings read, for component
// tests: which section shows, and whether settings are open.

export class SettingsStoreFake {
	settingsOpen = $state(true);
	settingsSection = $state<'shortcuts' | 'composer'>('shortcuts');
	activeMachineSlug = 'todo-app';
	activeWorktreePath = '/w';

	openSettings(section: 'shortcuts' | 'composer' = 'shortcuts'): void {
		this.settingsSection = section;
		this.settingsOpen = true;
	}

	closeSettings(): void {
		this.settingsOpen = false;
	}

	setSettingsSection(section: 'shortcuts' | 'composer'): void {
		this.settingsSection = section;
	}

	/** terminalPanel shows the window a script ran in. */
	showTerminalWindow(): void {}

	reset(): void {
		this.settingsOpen = true;
		this.settingsSection = 'shortcuts';
	}
}

export const settingsStoreFake = new SettingsStoreFake();
