// Client OS detection, query overrides, and target metadata for Repose Desktop
// downloads (/download and /download/[target]). Pure functions with no browser
// globals assumed so SSR, unit tests, and Playwright previews run one set of rules.

export const DESKTOP_OS_VALUES = ['macos-arm64', 'macos-x64', 'linux-x64', 'other'] as const;
export type DesktopOs = (typeof DESKTOP_OS_VALUES)[number];

export type DesktopPlatformTab = 'macos' | 'linux';

export const DESKTOP_TARGETS = [
	'macos-arm64',
	'macos-x64',
	'linux-deb',
	'linux-rpm',
	'linux-tarball'
] as const;
export type DesktopTarget = (typeof DESKTOP_TARGETS)[number];

export interface DesktopTargetDef {
	readonly target: DesktopTarget;
	readonly platform: DesktopPlatformTab;
	readonly label: string;
	readonly shortLabel: string;
	readonly href: `/download/${DesktopTarget}`;
}

export const DESKTOP_TARGET_DEFS: Readonly<Record<DesktopTarget, DesktopTargetDef>> = {
	'macos-arm64': {
		target: 'macos-arm64',
		platform: 'macos',
		label: 'Download for Mac (Apple Silicon)',
		shortLabel: 'Apple Silicon',
		href: '/download/macos-arm64'
	},
	'macos-x64': {
		target: 'macos-x64',
		platform: 'macos',
		label: 'Download for Intel Mac',
		shortLabel: 'Intel Mac',
		href: '/download/macos-x64'
	},
	'linux-deb': {
		target: 'linux-deb',
		platform: 'linux',
		label: 'Debian / Ubuntu (.deb)',
		shortLabel: '.deb',
		href: '/download/linux-deb'
	},
	'linux-rpm': {
		target: 'linux-rpm',
		platform: 'linux',
		label: 'Fedora / RHEL (.rpm)',
		shortLabel: '.rpm',
		href: '/download/linux-rpm'
	},
	'linux-tarball': {
		target: 'linux-tarball',
		platform: 'linux',
		label: 'Portable archive (.tar.gz)',
		shortLabel: '.tar.gz',
		href: '/download/linux-tarball'
	}
};

export interface UserAgentHighEntropyValues {
	readonly architecture?: string;
	readonly bitness?: string;
	readonly platform?: string;
	readonly mobile?: boolean;
	readonly model?: string;
	readonly formFactors?: readonly string[];
}

export interface UserAgentDataLike {
	readonly mobile?: boolean;
	readonly platform?: string;
	readonly architecture?: string;
	getHighEntropyValues?: (hints: string[]) => Promise<UserAgentHighEntropyValues>;
}

export interface ClientUaSource {
	readonly userAgent?: string;
	readonly platform?: string;
	readonly maxTouchPoints?: number;
	readonly coarsePointer?: boolean;
	readonly finePointer?: boolean;
	readonly noHover?: boolean;
	readonly userAgentData?: UserAgentDataLike;
}

const MOBILE_UA_RE =
	/\b(?:iPhone|iPad|iPod|Android|Mobile|Tablet|Windows Phone|IEMobile|Opera Mini|BlackBerry|webOS|SamsungBrowser|Silk|Kindle|PlayBook|HarmonyOS|OpenHarmony|KaiOS|Tizen)\b/i;

const MOBILE_PLATFORM_RE =
	/\b(?:Android|iOS|iPadOS|iPhone|iPad|iPod|Windows Phone|BlackBerry|webOS|HarmonyOS|OpenHarmony|KaiOS|Tizen)\b/i;

const UNSUPPORTED_DESKTOP_PLATFORM_RE = /Win(?:dows|32|64)|\b(?:CrOS|Chrome\s?OS)\b/i;

// Non-x86_64 Linux architectures (including Android's `Linux armv81` / `Linux aarch64`)
// have no native Repose Desktop build.
const NON_X64_LINUX_RE =
	/\b(?:aarch64|arm64|armv[0-9a-z]+|arm|i[3-6]86|ppc(?:64)?(?:le)?|riscv(?:32|64)?|s390x?|mips(?:64)?(?:el)?)\b/i;

const X86_ARCH_RE = /^(?:x86|x86_64|x86-64|x64|amd64)$/i;
const NON_DESKTOP_FORM_FACTOR_RE = /^(?:mobile|tablet|watch|xr|automotive|eink)$/i;

const HIGH_ENTROPY_HINTS = [
	'architecture',
	'bitness',
	'platform',
	'mobile',
	'model',
	'formFactors'
];

const MACHINE_SLUG_RE = /^[a-z0-9][a-z0-9-]{0,62}$/;

/** True when `raw` names one of the five supported download targets. */
export function isDesktopTarget(raw: string | null | undefined): raw is DesktopTarget {
	return typeof raw === 'string' && (DESKTOP_TARGETS as readonly string[]).includes(raw);
}

/** Parses `?os=` override (`macos-arm64`, `macos-x64`, `linux-x64`, `other`). */
export function parseDesktopOs(raw: string | null | undefined): DesktopOs | undefined {
	if (!raw) return undefined;
	return DESKTOP_OS_VALUES.find((v) => v === raw);
}

/** Validates an optional `?machine=<slug>` return parameter. */
export function parseMachineSlug(raw: string | null | undefined): string | undefined {
	if (typeof raw !== 'string') return undefined;
	const trimmed = raw.trim();
	return MACHINE_SLUG_RE.test(trimmed) ? trimmed : undefined;
}

/** Detects phone and tablet User-Agent strings (`iPhone`, `iPad`, `Android`, etc.). */
export function isMobileUserAgent(ua: string | null | undefined): boolean {
	if (!ua) return false;
	return MOBILE_UA_RE.test(ua);
}

function normalizeSource(source?: ClientUaSource | string | null): ClientUaSource {
	if (!source) return {};
	if (typeof source === 'string') return { userAgent: source };
	return source;
}

/**
 * Collects browser UA strings, client hints, touch points, and primary pointer
 * capabilities safely (returns `{}` outside a browser).
 */
export function readClientUaSource(
	nav: ClientUaSource | undefined = typeof navigator !== 'undefined'
		? (navigator as unknown as ClientUaSource)
		: undefined,
	matchMediaFn: ((query: string) => { readonly matches: boolean }) | undefined = typeof window !==
		'undefined' && typeof window.matchMedia === 'function'
		? (query) => window.matchMedia(query)
		: undefined
): ClientUaSource {
	if (!nav) return {};
	let coarsePointer: boolean | undefined;
	let finePointer: boolean | undefined;
	let noHover: boolean | undefined;
	if (matchMediaFn) {
		try {
			coarsePointer = matchMediaFn('(pointer: coarse)').matches;
			finePointer = matchMediaFn('(pointer: fine)').matches;
			noHover = matchMediaFn('(hover: none)').matches;
		} catch {
			// Restricted or stubbed media query environment: leave pointer flags undefined.
		}
	}
	return {
		userAgent: nav.userAgent,
		platform: nav.platform,
		maxTouchPoints: nav.maxTouchPoints,
		coarsePointer,
		finePointer,
		noHover,
		userAgentData: nav.userAgentData
	};
}

/**
 * True when client hints, UA, platform, or primary touch pointer indicate a
 * phone or tablet (including iPadOS Safari desktop mode and Android tablets in
 * Chrome's automatic "Desktop site" mode).
 */
export function isMobileClient(source?: ClientUaSource | string | null): boolean {
	const src = normalizeSource(source);
	if (src.userAgentData?.mobile === true) return true;
	const ua = src.userAgent ?? '';
	const uaDataPlatform = src.userAgentData?.platform ?? '';
	const navPlatform = src.platform ?? '';
	if (MOBILE_PLATFORM_RE.test(uaDataPlatform) || MOBILE_PLATFORM_RE.test(navPlatform)) return true;
	if (isMobileUserAgent(ua)) return true;
	if (/Macintosh/i.test(ua) && (src.maxTouchPoints ?? 0) > 1) return true;
	if (src.coarsePointer === true && src.finePointer !== true) return true;
	if (src.noHover === true && (src.maxTouchPoints ?? 0) > 0) return true;
	return false;
}

function detectMacArch(ua: string, explicitArch?: string): 'macos-arm64' | 'macos-x64' {
	if (explicitArch) {
		if (/^(?:x86|x86_64|x86-64|x64|amd64|ia32)$/i.test(explicitArch.trim())) {
			return 'macos-x64';
		}
		if (/^(?:arm|arm64|aarch64)$/i.test(explicitArch.trim())) {
			return 'macos-arm64';
		}
	}
	// Modern macOS browsers freeze "Intel Mac OS X" in the User-Agent on Apple
	// Silicon too, so strip that frozen token before checking explicit arch markers.
	const stripped = ua.replace(/Intel Mac OS X/gi, 'Mac OS X');
	if (/\b(?:arm64|aarch64)\b/i.test(stripped)) return 'macos-arm64';
	if (/\b(?:x86_64|x86-64|x64|amd64|intel)\b/i.test(stripped)) return 'macos-x64';
	return 'macos-arm64';
}

/**
 * Synchronous OS classification from browser `navigator` or a User-Agent string.
 * On macOS, defaults to `macos-arm64` (Apple Silicon) unless x86/Intel is
 * explicitly reported via `userAgentData` or UA.
 */
export function detectDesktopOs(source?: ClientUaSource | string | null): DesktopOs {
	const src = normalizeSource(source);
	if (isMobileClient(src)) return 'other';

	const ua = src.userAgent ?? '';
	const uaDataPlatform = src.userAgentData?.platform ?? '';
	const navPlatform = src.platform ?? '';
	const arch = src.userAgentData?.architecture;

	// Windows and ChromeOS have no native Repose Desktop package.
	if (
		UNSUPPORTED_DESKTOP_PLATFORM_RE.test(uaDataPlatform) ||
		UNSUPPORTED_DESKTOP_PLATFORM_RE.test(navPlatform) ||
		/Windows NT/i.test(ua) ||
		/\bCrOS\b/i.test(ua)
	) {
		return 'other';
	}

	if (
		/^(?:macOS|MacIntel|Macintosh|MacPPC)$/i.test(uaDataPlatform) ||
		/^Mac/i.test(navPlatform) ||
		/(?:Macintosh|Mac OS X|darwin)/i.test(ua)
	) {
		return detectMacArch(ua, arch);
	}

	if (
		/Linux/i.test(uaDataPlatform) ||
		/Linux/i.test(navPlatform) ||
		/\b(?:Linux|X11)\b/i.test(ua)
	) {
		if (
			(arch && !X86_ARCH_RE.test(arch.trim())) ||
			NON_X64_LINUX_RE.test(navPlatform) ||
			NON_X64_LINUX_RE.test(ua)
		) {
			return 'other';
		}
		return 'linux-x64';
	}

	return 'other';
}

/** True when the client supports asynchronous User-Agent Client Hints refinement. */
export function canRefineDesktopOs(source?: ClientUaSource | null): boolean {
	return typeof source?.userAgentData?.getHighEntropyValues === 'function';
}

function hasNonDesktopFormFactor(formFactors?: readonly string[]): boolean {
	if (!Array.isArray(formFactors) || formFactors.length === 0) return false;
	if (formFactors.some((f) => NON_DESKTOP_FORM_FACTOR_RE.test(f.trim()))) return true;
	return !formFactors.some((f) => f.trim().toLowerCase() === 'desktop');
}

/**
 * Refines OS and architecture asynchronously using Chromium
 * `userAgentData.getHighEntropyValues` when available:
 * - switches Intel Macs on Chrome/Edge/Arc cleanly to `macos-x64`
 * - classifies Android phones/tablets in desktop-site mode and non-x86_64 Linux
 *   as `other` via `mobile`, `platform`, `model`, `formFactors`, `architecture`,
 *   and `bitness`.
 */
export async function refineDesktopOs(source?: ClientUaSource | null): Promise<DesktopOs> {
	const base = detectDesktopOs(source);
	if (!source || base === 'other') return base;
	const getHighEntropy = source.userAgentData?.getHighEntropyValues;
	if (typeof getHighEntropy !== 'function') return base;
	try {
		const hints = await getHighEntropy.call(source.userAgentData, HIGH_ENTROPY_HINTS);
		if (!hints) return base;
		if (hints.mobile === true) return 'other';
		if (hints.platform) {
			if (
				MOBILE_PLATFORM_RE.test(hints.platform) ||
				UNSUPPORTED_DESKTOP_PLATFORM_RE.test(hints.platform)
			) {
				return 'other';
			}
		}
		if (typeof hints.model === 'string' && hints.model.trim().length > 0) {
			return 'other';
		}
		if (hasNonDesktopFormFactor(hints.formFactors)) {
			return 'other';
		}
		if (base === 'macos-arm64' || base === 'macos-x64') {
			if (hints.architecture) {
				return detectMacArch(source.userAgent ?? '', hints.architecture);
			}
			return base;
		}
		if (base === 'linux-x64') {
			const arch = hints.architecture?.trim();
			if (arch && !X86_ARCH_RE.test(arch)) return 'other';
			if (hints.bitness?.trim() === '32') return 'other';
			return base;
		}
	} catch {
		// Permission policy or unsupported browser: keep the synchronous result.
	}
	return base;
}

/** Platform tab (`macos` | `linux`) to select first for a detected OS. */
export function platformTabForOs(os: DesktopOs): DesktopPlatformTab {
	return os === 'linux-x64' ? 'linux' : 'macos';
}
