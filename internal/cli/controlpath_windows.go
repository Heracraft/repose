package cli

import "errors"

// privateDir: Windows OpenSSH has no multiplexing, so no socket
// directory is ever looked for.
func privateDir(string) bool { return false }

func privateSockDir(string) (string, error) {
	return "", errors.New("unix socket directories are unsupported on Windows")
}

func sweepStaleSockDirs(string) {}
