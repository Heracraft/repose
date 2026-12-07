package notify

import (
	"fmt"
	"net/url"

	"github.com/heracraft/repose/internal/ntfyurl"
)

// NtfyURLProblem is why u, a parsed ntfy URL, is refused when it is
// saved, or "" (DECISIONS I-2040). The api and its fake both ask it; the
// judgement is ntfyurl's, which the CLI shares.
func NtfyURLProblem(u *url.URL) string {
	switch ntfyurl.Check(u) {
	case ntfyurl.Plain:
		return "ntfy_url must start with https://; over http your notifications and any login in the URL go unencrypted"
	case ntfyurl.ShortTopic:
		return fmt.Sprintf("anyone who knows an ntfy.sh topic's name can read it; use a random topic of %d characters or more, such as https://ntfy.sh/repose-4f9c2a7e1b", ntfyurl.MinTopic)
	}
	return ""
}
