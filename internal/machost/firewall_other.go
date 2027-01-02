//go:build !darwin

package machost

// AllowFirewall is a no-op outside macOS.
func AllowFirewall(string) {}
