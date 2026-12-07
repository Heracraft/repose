// Package ntfyurl judges an ntfy URL: the api refuses a bad one when it
// is saved, the sender sends to ntfy.sh over https, and `repose notify`
// names the fault of one saved before the api refused it (DECISIONS
// I-2040). It imports nothing of repose's, so the CLI and the api
// share it.
package ntfyurl

import (
	"net/url"
	"strings"
)

// MinTopic is the shortest topic accepted on ntfy.sh, where anyone who
// knows a topic's name reads it. The dashboard's own tests use
// 11-character topics.
const MinTopic = 10

// Fault is what is wrong with an ntfy URL.
type Fault string

const (
	// OK is a URL with no fault.
	OK Fault = ""
	// Plain is an http:// URL: notifications, and any login in the URL,
	// cross the network unencrypted.
	Plain Fault = "http"
	// ShortTopic is an ntfy.sh topic under MinTopic characters, or one
	// with a slash in it: a name someone can guess and read.
	ShortTopic Fault = "short_topic"
)

// Check is the fault of u, a parsed ntfy URL; Plain wins over
// ShortTopic.
func Check(u *url.URL) Fault {
	if !strings.EqualFold(u.Scheme, "https") {
		return Plain
	}
	if isNtfySh(u) {
		topic := strings.Trim(u.Path, "/")
		if len(topic) < MinTopic || strings.Contains(topic, "/") {
			return ShortTopic
		}
	}
	return OK
}

// CheckString is Check of raw; a URL that does not parse has no fault
// this package names.
func CheckString(raw string) Fault {
	u, err := url.Parse(raw)
	if err != nil {
		return OK
	}
	return Check(u)
}

// Sendable is raw as the sender posts it: an http://ntfy.sh URL goes over
// https, which ntfy.sh serves on the same path, so a URL saved before the
// api refused http stops crossing the network in the clear without
// losing a notice. Any other URL is raw unchanged: a self-hosted server
// may serve http only, and moving it would drop every notice.
func Sendable(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "http") || !isNtfySh(u) {
		return raw
	}
	u.Scheme = "https"
	return u.String()
}

func isNtfySh(u *url.URL) bool {
	return strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")) == "ntfy.sh"
}
