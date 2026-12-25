package obs

import (
	"log/slog"
	"regexp"
	"slices"
	"strings"
)

// guestCodes are the error codes guestd may answer with
// (docs/interfaces/vsock-guestd.md, internal/guestd/sysdep).
var guestCodes = []string{
	"invalid_argument", "not_found", "internal", "store_path_hidden", "unimplemented", "menu_failed", "no_space",
	"checksum_mismatch", "selftest_failed", "failed_precondition", "at_dialog",
}

// GuestCodeUnknown stands for any other word a guest answered as its code.
const GuestCodeUnknown = "unknown"

// GuestCode is code when it is one guestd uses, GuestCodeUnknown for
// anything else. guestd runs in the tenant's machine, whose root can put
// any text there.
func GuestCode(code string) string {
	if slices.Contains(guestCodes, code) {
		return code
	}
	return GuestCodeUnknown
}

// guestAnswer finds an error guestd answered, as hostd writes it: "guestd:
// CODE: MESSAGE", or "guestd CALL: CODE: MESSAGE" in a command's result.
var guestAnswer = regexp.MustCompile(`guestd(?: \w+)?: (?:` + strings.Join(append(guestCodes, GuestCodeUnknown), "|") + `)\b`)

// withoutGuestText cuts what follows guestd's code: the message is the
// machine's own text (a unit's output, a path, or whatever its root wants
// to put there), and no log line carries that (OBSERVABILITY.md section
// 5). The user still gets the message, in the command's result.
func withoutGuestText(a slog.Attr) slog.Attr {
	if a.Value.Kind() != slog.KindString {
		if err, ok := a.Value.Any().(error); ok {
			return withoutGuestText(slog.String(a.Key, err.Error()))
		}
		return a
	}
	v := a.Value.String()
	if m := guestAnswer.FindStringIndex(v); m != nil && m[1] < len(v) {
		return slog.String(a.Key, v[:m[1]])
	}
	return a
}
