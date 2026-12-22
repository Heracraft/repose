import { build } from 'esbuild';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const desktopRoot = path.resolve(__dirname, '..');

const minify = process.env.REPOSE_DESKTOP_UNMINIFIED !== '1';

await Promise.all([
	build({
		entryPoints: [path.join(desktopRoot, 'src/main/index.ts')],
		outfile: path.join(desktopRoot, 'dist/main/index.js'),
		bundle: true,
		platform: 'node',
		format: 'cjs',
		target: 'node22',
		// `original-fs` exists only inside Electron: src/main/ota/originalFs.ts.
		external: ['electron', 'original-fs'],
		sourcemap: false,
		treeShaking: true,
		minify
	}),
	build({
		entryPoints: [path.join(desktopRoot, 'src/preload/index.ts')],
		outfile: path.join(desktopRoot, 'dist/preload/index.js'),
		bundle: true,
		platform: 'node',
		format: 'cjs',
		target: 'node22',
		external: ['electron'],
		sourcemap: false,
		treeShaking: true,
		minify
	})
]);

console.log('Built apps/desktop/dist/main/index.js and dist/preload/index.js');
