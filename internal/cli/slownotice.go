package cli

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// slowNoticeAfter is how long a network wait stays silent before
// slowNotice says what it waits for. A blocked network or a proxy that
// drops packets otherwise left the terminal blank for the whole 30 s
// timeout (DECISIONS I-2074).
var slowNoticeAfter = 2 * time.Second

// slowNotice prints line on w once the wait has lasted slowNoticeAfter,
// unless the returned func, which ends the wait, ran first. The func may
// be called more than once.
func slowNotice(w io.Writer, line string) func() {
	var mu sync.Mutex
	done := false
	t := time.AfterFunc(slowNoticeAfter, func() {
		mu.Lock()
		defer mu.Unlock()
		if !done {
			_, _ = fmt.Fprintln(w, line)
		}
	})
	return func() {
		t.Stop()
		mu.Lock()
		done = true
		mu.Unlock()
	}
}
