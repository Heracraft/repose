package layer

import (
	"os"
	"strings"
	"sync"
)

// RunningVersion is the layer this program was started from, "" when it is
// not from a layer.
var RunningVersion = sync.OnceValue(func() string {
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return ""
	}
	_, rest, ok := strings.Cut(exe, "/.layer/versions/")
	if !ok {
		return ""
	}
	v, _, _ := strings.Cut(rest, "/")
	if strings.HasPrefix(v, BasePrefix) {
		return ""
	}
	return v
})
