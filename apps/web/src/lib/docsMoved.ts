/**
 * Pages that moved, old slug to new, so links already shared keep working.
 * 'index' is the overview at /docs.
 */
export const MOVED: Record<string, string> = {
	'tutorial-your-chrome': 'your-chrome', // DECISIONS I-316
	quickstart: 'index', // the overview is the Quickstart
	pricing: 'billing', // plans and prices are on Plans and billing
	config: 'machine', // the docs trim folded Configuration into The machine
	'tutorial-conductor': 'run-and-attach', // the swarm tutorial was cut (docs trim)
	'tutorial-git-workflow': 'tutorial-git', // cut with it
	'own-hardware-mac': 'own-hardware' // the Mac sections went back into one page
};
