//go:build !desktopd

package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// A failure under --json is one JSON object, on stderr where every error
// goes, with the exit code the plain sentence would have had (DECISIONS
// I-2074):
//
//	{"error": {"code": "unauthenticated", "message": "Not logged in. Run `repose login`.", "exit": 3}}
//
// code is the api's error code when the api refused, else the exit
// code's name below. A script reads code and exit; message is the
// sentence a person reads, and its words may change.
type jsonErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Exit    int    `json:"exit"`
}

// exitCodeNames name each exit code (docs/interfaces/cli-config.md "Exit
// codes") for an error the api did not name itself. Where the api has a
// code for the same thing, the name is the api's.
var exitCodeNames = map[int]string{
	ExitGeneric:         "failed",
	ExitUsage:           "usage",
	ExitNotLoggedIn:     "unauthenticated",
	ExitProjectNotFound: "not_found",
	ExitGuestNotRunning: "not_running",
	ExitDirtyRemoteTree: "dirty_tree",
	ExitPaymentRequired: "payment_required",
	ExitCapacity:        "capacity",
	ExitBuildFailed:     "build_failed",
	ExitInterrupted:     "interrupted",
}

// jsonErrorsWanted reports whether the command that failed was given
// --json. The flag's parsed value decides; when parsing itself failed
// (an unknown flag beside --json) the words on the command line do.
func jsonErrorsWanted(cmd *cobra.Command, args []string) bool {
	if cmd == nil {
		return false
	}
	f := cmd.Flags().Lookup("json")
	if f == nil || f.Value.Type() != "bool" {
		return false
	}
	if f.Changed {
		return f.Value.String() == "true"
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--json" || a == "--json=true" {
			return true
		}
	}
	return false
}

// reportErrorJSON runs report, which prints err's sentence and returns
// its exit code, and writes the sentence and the code to w as one JSON
// object instead.
func reportErrorJSON(w io.Writer, err error, report func(io.Writer) int) int {
	var msg bytes.Buffer
	code := report(&msg)
	body := jsonErrorBody{Code: errorCodeName(err, code), Message: strings.TrimSpace(msg.String()), Exit: code}
	b, mErr := json.Marshal(struct {
		Error jsonErrorBody `json:"error"`
	}{body})
	if mErr != nil {
		_, _ = w.Write(msg.Bytes())
		return code
	}
	_, _ = w.Write(append(b, '\n'))
	return code
}

// errorCodeName is the code a --json failure carries: the api's own when
// it refused, "unreachable" when it or the login server was out of
// reach, else the exit code's name.
func errorCodeName(err error, exit int) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code != "" && !apiErr.Raw {
		return apiErr.Code
	}
	var loginAway *loginUnreachableError
	var away *unreachableError
	if errors.As(err, &loginAway) || errors.As(err, &away) {
		return "unreachable"
	}
	if n, ok := exitCodeNames[exit]; ok {
		return n
	}
	return exitCodeNames[ExitGeneric]
}
