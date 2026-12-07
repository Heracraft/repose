// An HTTP status as its code and its standard words ("503 Service
// Unavailable"): a bare 503 told the reader nothing (council r1). A code
// this list does not know keeps the number alone.
const WORDS: Record<number, string> = {
	200: 'OK',
	201: 'Created',
	202: 'Accepted',
	204: 'No Content',
	400: 'Bad Request',
	401: 'Unauthorized',
	403: 'Forbidden',
	404: 'Not Found',
	408: 'Request Timeout',
	409: 'Conflict',
	410: 'Gone',
	413: 'Payload Too Large',
	422: 'Unprocessable Content',
	429: 'Too Many Requests',
	500: 'Internal Server Error',
	502: 'Bad Gateway',
	503: 'Service Unavailable',
	504: 'Gateway Timeout'
};

export function httpStatus(code: number): string {
	return WORDS[code] ? `${code} ${WORDS[code]}` : String(code);
}
