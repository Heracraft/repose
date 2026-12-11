package sysdep

import (
	"errors"
	"fmt"
)

// Error codes guestd puts in a Response.error. They are a subset of the set in
// docs/interfaces/grpc-hostd.md; guestd never adds one that is not listed
// there, because hostd maps them straight through to the api.
const (
	CodeInvalidArgument = "invalid_argument"
	CodeNotFound        = "not_found"
	CodeInternal        = "internal"
	// CodeStorePathHidden: a Switch whose closure, or a path of it, an
	// overlayfs whiteout in the guest's own store hides (DECISIONS I-589).
	CodeStorePathHidden = "store_path_hidden"
	// CodeUnimplemented: a request this guest's runtime does not have
	// (Switch and RegisterPaths on an erofs guest, ApplyMenu on a Nix
	// one; DECISIONS I-1460).
	CodeUnimplemented = "unimplemented"
	// CodeMenuFailed: an ApplyMenu item did not install or start
	// (DECISIONS I-1460).
	CodeMenuFailed = "menu_failed"
	// CodeNoSpace: insufficient free disk space on the guest volume
	// (DECISIONS I-2096).
	CodeNoSpace = "no_space"
	// CodeChecksumMismatch: staged binary size or SHA-256 did not match
	// (DECISIONS I-2096).
	CodeChecksumMismatch = "checksum_mismatch"
	// CodeSelftestFailed: staged binary failed --selfcheck (DECISIONS I-2096).
	CodeSelftestFailed = "selftest_failed"
	// CodeFailedPrecondition: SwapWorkspaceBinary called without a matching
	// verified staged binary (DECISIONS I-2096).
	CodeFailedPrecondition = "failed_precondition"
)

// Unimplemented is a request the guest's runtime does not serve.
func Unimplemented(format string, args ...any) error {
	return Errf(CodeUnimplemented, format, args...)
}

// CodedError carries one of those codes alongside the message hostd surfaces.
type CodedError struct {
	Code string
	Err  error
}

func (e *CodedError) Error() string { return e.Err.Error() }
func (e *CodedError) Unwrap() error { return e.Err }

// Errf builds a CodedError.
func Errf(code, format string, args ...any) error {
	return &CodedError{Code: code, Err: fmt.Errorf(format, args...)}
}

// Invalid is the common case: the request cannot be served as written.
func Invalid(format string, args ...any) error { return Errf(CodeInvalidArgument, format, args...) }

// NotFound is for a path or unit the request names that does not exist.
func NotFound(format string, args ...any) error { return Errf(CodeNotFound, format, args...) }

// CodeOf returns the code of err, or internal when it carries none.
func CodeOf(err error) string {
	var ce *CodedError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return CodeInternal
}
