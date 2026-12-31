export interface ParsedRpmHeader {
	name: string;
	version: string;
	arch: string;
	files: string[];
}

export interface LinuxPackageVerifyOptions {
	expectedVersion?: string;
	expectedArch?: string;
}

export interface LinuxPackageVerifyResult {
	ok: boolean;
	errors: string[];
	fileCount: number;
	version?: string;
	arch?: string;
}

export function parseRpmHeader(buf: Buffer): ParsedRpmHeader;
export function verifyLinuxDeb(debPath: string, opts?: LinuxPackageVerifyOptions): LinuxPackageVerifyResult;
export function verifyLinuxRpm(rpmPath: string, opts?: LinuxPackageVerifyOptions): LinuxPackageVerifyResult;
