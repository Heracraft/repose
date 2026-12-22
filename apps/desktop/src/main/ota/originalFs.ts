import nodeFs from 'node:fs';

/**
 * The file system the updater reads and writes an install with.
 *
 * Electron patches `fs` so a path that names a file ending in `.asar` is read
 * as an archive: writing `resources/default_app.asar` throws `Invalid package`,
 * `lstat` calls it a directory, and a recursive `rm` of a build that holds one
 * stops with ENOTDIR. `original-fs` is Electron's unpatched copy of `fs`.
 * Plain Node (the unit tests) has no patch and no `original-fs`, so `fs` is
 * the same thing there.
 *
 * Every module under `ota/` takes `fs` from here, and `electronInstall.test.ts`
 * fails when one imports `node:fs` instead (DECISIONS I-2630).
 */
function load(): typeof nodeFs {
	if (!process.versions.electron) return nodeFs;
	// eslint-disable-next-line @typescript-eslint/no-require-imports
	return require('original-fs') as typeof nodeFs;
}

export const fs = load();
