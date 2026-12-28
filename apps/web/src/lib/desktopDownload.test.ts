import { describe, expect, it } from 'vitest';
import {
	DESKTOP_TARGET_DEFS,
	DESKTOP_TARGETS,
	canRefineDesktopOs,
	detectDesktopOs,
	isDesktopTarget,
	isMobileClient,
	isMobileUserAgent,
	parseDesktopOs,
	parseMachineSlug,
	platformTabForOs,
	readClientUaSource,
	refineDesktopOs
} from './desktopDownload';

describe('desktopDownload', () => {
	it('parses valid ?os= query overrides and rejects unknown strings', () => {
		expect(parseDesktopOs('macos-arm64')).toBe('macos-arm64');
		expect(parseDesktopOs('macos-x64')).toBe('macos-x64');
		expect(parseDesktopOs('linux-x64')).toBe('linux-x64');
		expect(parseDesktopOs('other')).toBe('other');
		expect(parseDesktopOs('windows')).toBeUndefined();
		expect(parseDesktopOs('')).toBeUndefined();
		expect(parseDesktopOs(null)).toBeUndefined();
	});

	it('validates supported download targets', () => {
		for (const t of DESKTOP_TARGETS) {
			expect(isDesktopTarget(t)).toBe(true);
			expect(DESKTOP_TARGET_DEFS[t].href).toBe(`/download/${t}`);
		}
		expect(isDesktopTarget('windows-exe')).toBe(false);
		expect(isDesktopTarget('../etc/passwd')).toBe(false);
		expect(isDesktopTarget(null)).toBe(false);
	});

	it('validates optional ?machine= slugs safely', () => {
		expect(parseMachineSlug('acme-api')).toBe('acme-api');
		expect(parseMachineSlug('app1')).toBe('app1');
		expect(parseMachineSlug('-bad')).toBeUndefined();
		expect(parseMachineSlug('BadUpper')).toBeUndefined();
		expect(parseMachineSlug('acme/evil')).toBeUndefined();
		expect(parseMachineSlug('a'.repeat(64))).toBeUndefined();
		expect(parseMachineSlug('')).toBeUndefined();
	});

	it('defaults macOS UAs with frozen "Intel Mac OS X" token to Apple Silicon (macos-arm64)', () => {
		const safariMac =
			'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15';
		const chromeMac =
			'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
		expect(detectDesktopOs(safariMac)).toBe('macos-arm64');
		expect(detectDesktopOs({ userAgent: chromeMac, platform: 'MacIntel' })).toBe('macos-arm64');
	});

	it('detects Intel Mac when x86 architecture is explicitly reported via userAgentData or UA', () => {
		const chromeMac =
			'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
		expect(
			detectDesktopOs({
				userAgent: chromeMac,
				userAgentData: { platform: 'macOS', architecture: 'x86', mobile: false }
			})
		).toBe('macos-x64');
		expect(
			detectDesktopOs('curl/8.7.1 (x86_64-apple-darwin23.0) libcurl/8.7.1')
		).toBe('macos-x64');
		expect(
			detectDesktopOs('Mozilla/5.0 (Macintosh; Mac OS X 14.5; x86_64; rv:132.0) Gecko/20100101 Firefox/132.0')
		).toBe('macos-x64');
	});

	it('refines macOS architecture asynchronously via getHighEntropyValues', async () => {
		const chromeMac =
			'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
		const intelResolved = await refineDesktopOs({
			userAgent: chromeMac,
			userAgentData: {
				platform: 'macOS',
				mobile: false,
				getHighEntropyValues: async () => ({ architecture: 'x86' })
			}
		});
		expect(intelResolved).toBe('macos-x64');

		const armResolved = await refineDesktopOs({
			userAgent: chromeMac,
			userAgentData: {
				platform: 'macOS',
				mobile: false,
				getHighEntropyValues: async () => ({ architecture: 'arm' })
			}
		});
		expect(armResolved).toBe('macos-arm64');
	});

	it('detects Linux x86_64 desktops and maps them to the linux tab', () => {
		const linuxUa =
			'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
		expect(detectDesktopOs(linuxUa)).toBe('linux-x64');
		expect(platformTabForOs('linux-x64')).toBe('linux');
		expect(platformTabForOs('macos-arm64')).toBe('macos');
		expect(platformTabForOs('other')).toBe('macos');
	});

	it('detects iPhone, iPad, Android, and iPadOS desktop-mode as mobile / other', () => {
		const iphone =
			'Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1';
		const ipad =
			'Mozilla/5.0 (iPad; CPU OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1';
		const android =
			'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36';

		expect(isMobileUserAgent(iphone)).toBe(true);
		expect(isMobileUserAgent(ipad)).toBe(true);
		expect(isMobileUserAgent(android)).toBe(true);
		expect(isMobileUserAgent('Mozilla/5.0 (X11; Linux x86_64)')).toBe(false);

		expect(detectDesktopOs(iphone)).toBe('other');
		expect(detectDesktopOs(ipad)).toBe('other');
		expect(detectDesktopOs(android)).toBe('other');

		// iPadOS Safari requesting desktop website sends Macintosh + maxTouchPoints > 1.
		expect(
			isMobileClient({
				userAgent:
					'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15',
				maxTouchPoints: 5
			})
		).toBe(true);
		expect(
			detectDesktopOs({
				userAgent:
					'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15',
				maxTouchPoints: 5
			})
		).toBe('other');
	});

	it('classifies Windows, ChromeOS, and non-x64 Linux as other', () => {
		const win =
			'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
		const linuxArm = 'Mozilla/5.0 (X11; Linux aarch64; rv:132.0) Gecko/20100101 Firefox/132.0';
		const linux32 = 'Mozilla/5.0 (X11; Linux i686; rv:132.0) Gecko/20100101 Firefox/132.0';
		const chromeOs =
			'Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';
		expect(detectDesktopOs(win)).toBe('other');
		expect(detectDesktopOs(linuxArm)).toBe('other');
		expect(detectDesktopOs(linux32)).toBe('other');
		expect(detectDesktopOs(chromeOs)).toBe('other');
		expect(
			detectDesktopOs({
				userAgent:
					'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
				userAgentData: { platform: 'Chrome OS', mobile: false }
			})
		).toBe('other');
		expect(
			detectDesktopOs({
				userAgent:
					'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
				platform: 'Linux armv81'
			})
		).toBe('other');
		expect(
			detectDesktopOs({
				userAgent:
					'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
				platform: 'Linux aarch64'
			})
		).toBe('other');
	});

	it('classifies Android phones and tablets in Desktop Site mode and Samsung/Fire tablets as other', async () => {
		const desktopLinuxUa =
			'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36';

		// Android tablet with Chrome automatic Desktop Site (coarse touch pointer, spoofed Linux x86_64 UA).
		expect(
			detectDesktopOs({
				userAgent: desktopLinuxUa,
				platform: 'Linux x86_64',
				maxTouchPoints: 10,
				coarsePointer: true,
				finePointer: false,
				noHover: true,
				userAgentData: { platform: 'Linux', mobile: false }
			})
		).toBe('other');

		// Android tablet reporting userAgentData.platform = Android with mobile = false.
		expect(
			detectDesktopOs({
				userAgent: desktopLinuxUa,
				platform: 'Linux x86_64',
				userAgentData: { platform: 'Android', mobile: false }
			})
		).toBe('other');

		// Samsung Internet on Galaxy Tab in desktop mode and Amazon Fire Silk tablet.
		expect(
			detectDesktopOs(
				'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) SamsungBrowser/25.0 Chrome/121.0.0.0 Safari/537.36'
			)
		).toBe('other');
		expect(
			detectDesktopOs(
				'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Silk/120.0.0.0 like Chrome/120.0.0.0 Safari/537.36'
			)
		).toBe('other');

		// Android tablet with external mouse attached: synchronous hints spoof Linux x86_64,
		// but high-entropy hints expose tablet form factor / device model / ARM / Android platform.
		const androidTabletWithMouse = {
			userAgent: desktopLinuxUa,
			platform: 'Linux x86_64',
			maxTouchPoints: 10,
			coarsePointer: false,
			finePointer: true,
			noHover: false,
			userAgentData: {
				platform: 'Linux',
				mobile: false,
				getHighEntropyValues: async () => ({
					platform: 'Android',
					architecture: 'arm',
					model: 'SM-X910',
					formFactors: ['Tablet']
				})
			}
		};
		expect(canRefineDesktopOs(androidTabletWithMouse)).toBe(true);
		expect(await refineDesktopOs(androidTabletWithMouse)).toBe('other');

		expect(
			await refineDesktopOs({
				userAgent: desktopLinuxUa,
				platform: 'Linux x86_64',
				userAgentData: {
					platform: 'Linux',
					mobile: false,
					getHighEntropyValues: async () => ({
						platform: 'Linux',
						architecture: '',
						model: '',
						formFactors: ['Tablet']
					})
				}
			})
		).toBe('other');

		expect(
			await refineDesktopOs({
				userAgent: desktopLinuxUa,
				platform: 'Linux x86_64',
				userAgentData: {
					platform: 'Linux',
					mobile: false,
					getHighEntropyValues: async () => ({
						platform: 'Linux',
						architecture: 'arm',
						bitness: '64',
						model: '',
						formFactors: ['Desktop']
					})
				}
			})
		).toBe('other');

		expect(
			await refineDesktopOs({
				userAgent: desktopLinuxUa,
				platform: 'Linux x86_64',
				userAgentData: {
					platform: 'Linux',
					mobile: false,
					getHighEntropyValues: async () => ({
						platform: 'Linux',
						architecture: 'x86',
						bitness: '32',
						model: '',
						formFactors: ['Desktop']
					})
				}
			})
		).toBe('other');
	});

	it('keeps touchscreen Linux x64 laptops classified as linux-x64 when primary pointer is fine', async () => {
		const linuxLaptop = {
			userAgent:
				'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
			platform: 'Linux x86_64',
			maxTouchPoints: 10,
			coarsePointer: false,
			finePointer: true,
			noHover: false,
			userAgentData: {
				platform: 'Linux',
				mobile: false,
				getHighEntropyValues: async () => ({
					platform: 'Linux',
					architecture: 'x86',
					bitness: '64',
					mobile: false,
					model: '',
					formFactors: ['Desktop']
				})
			}
		};
		expect(detectDesktopOs(linuxLaptop)).toBe('linux-x64');
		expect(await refineDesktopOs(linuxLaptop)).toBe('linux-x64');
	});

	it('reads pointer media queries in readClientUaSource', () => {
		const src = readClientUaSource(
			{
				userAgent: 'Mozilla/5.0 (X11; Linux x86_64)',
				platform: 'Linux x86_64',
				maxTouchPoints: 5
			},
			(q) => ({ matches: q === '(pointer: coarse)' || q === '(hover: none)' })
		);
		expect(src.coarsePointer).toBe(true);
		expect(src.finePointer).toBe(false);
		expect(src.noHover).toBe(true);
		expect(detectDesktopOs(src)).toBe('other');
	});
});
