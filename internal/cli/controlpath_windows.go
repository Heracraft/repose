package cli

// privateDir: Windows OpenSSH has no multiplexing, so no socket
// directory is ever looked for.
func privateDir(string) bool { return false }
