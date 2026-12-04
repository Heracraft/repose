//go:build !linux

package main

// harden has nothing to do off Linux: the proxy runs on the control VM.
func harden() {}
