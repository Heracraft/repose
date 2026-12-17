//go:build !linux && !darwin

package workspace

func unixPeerUID(_ uintptr) (uint32, bool) {
	return 0, false
}
