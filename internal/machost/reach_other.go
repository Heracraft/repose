//go:build !unix

package machost

import "os"

// CanPass reports whether uid (group gid) may search or execute st.
func CanPass(os.FileInfo, int, int) bool { return true }

// Unreachable reports the first directory blocking uid (group gid) on the way to path.
func Unreachable(string, int, int) string { return "" }

// UnreachableExecutable reports the first path blocking uid (group gid) from running path.
func UnreachableExecutable(string, int, int) string { return "" }
