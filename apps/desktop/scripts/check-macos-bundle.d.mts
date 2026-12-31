export interface MachOSlice {
	arch: string;
	cpuType: number;
	fileType: number;
	rpaths: string[];
	loadDylibs: string[];
	weakDylibs: string[];
}

export interface ParsedMachO {
	fat: boolean;
	arches: string[];
	slices: MachOSlice[];
}

export interface MacVerifyOptions {
	expectedArch?: string;
	expectedVersion?: string;
}

export interface MacBundleVerifyResult {
	ok: boolean;
	errors: string[];
	checkedMachO: number;
	checkedSymlinks: number;
}

export interface MacZipVerifyResult {
	ok: boolean;
	errors: string[];
	checkedSymlinks: number;
}

export function parseMachO(buf: Buffer): ParsedMachO | null;
export function verifyMacAppBundle(appDir: string, opts?: MacVerifyOptions): MacBundleVerifyResult;
export function verifyMacAppZip(zipPath: string, opts?: MacVerifyOptions): MacZipVerifyResult;
