package connectors

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// Limits of docs/interfaces/vsock-guestd.md "WriteConnectors".
const (
	MaxSealedBytes = 8 << 10
	MaxFileBytes   = 16 << 10
	// MaxConnectors bounds one set; an account has far fewer.
	MaxConnectors = 64
	// MaxEnvValueBytes bounds one env value of a delivery.
	MaxEnvValueBytes = 4096
)

// The files guestd writes itself in a connector's directory, beside the
// sealed child, so a delivered file may not take their names.
const (
	EnvFile     = "env.json"
	DirectFile  = "direct.json"
	GhHostsFile = "hosts.yml"
)

var (
	deliveryFileRe   = regexp.MustCompile(`^[a-z0-9_.-]{1,64}$`)
	deliveryEnvRe    = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	deliveryHeaderRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
)

// ShellNames are env names a connector never sets: they run the BASH_ENV
// loader (DECISIONS I-475) or the shell itself.
var ShellNames = map[string]bool{"BASH_ENV": true, "ENV": true, "REPOSE_ENV_GEN": true, "PATH": true, "HOME": true, "USER": true, "SHELL": true, "LD_PRELOAD": true, "LD_LIBRARY_PATH": true}

// ValidEnvName reports whether name may be a connector's env name.
func ValidEnvName(name string) bool { return deliveryEnvRe.MatchString(name) && !ShellNames[name] }

// DeliveryError is why guestd refuses a ConnectorDelivery. Reason is a
// fixed word hostd may log; Detail may name the connector, the user's
// word, and goes only to guestd's answer, never to a log line.
type DeliveryError struct {
	Reason string
	Detail string
}

func (e *DeliveryError) Error() string { return e.Detail }

func refuse(reason, format string, args ...any) *DeliveryError {
	return &DeliveryError{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// CheckSet checks what only the whole set can break: its size and a
// name given twice. CheckDelivery checks each entry.
func CheckSet(list []*hostdv1.ConnectorDelivery) *DeliveryError {
	if len(list) > MaxConnectors {
		return refuse("too_many", "write connectors: more than %d connectors", MaxConnectors)
	}
	seen := map[string]bool{}
	for _, c := range list {
		if name := c.GetName(); ValidName(name) {
			if seen[name] {
				return refuse("name_twice", "write connectors: %s appears twice", name)
			}
			seen[name] = true
		}
	}
	return nil
}

// CheckDelivery is guestd's rule for one ConnectorDelivery (DECISIONS
// I-1860), shared so hostd can hold back an entry guestd would refuse
// rather than lose the whole set to it (DECISIONS I-1950).
func CheckDelivery(c *hostdv1.ConnectorDelivery) *DeliveryError {
	name := c.GetName()
	switch {
	case !ValidName(name):
		return refuse("name", "write connectors: a connector name does not match ^[a-z][a-z0-9-]{1,31}$")
	case c.GetConnectorId() == "" || len(c.GetConnectorId()) > 64 || strings.ContainsAny(c.GetConnectorId(), "/ \r\n"):
		return refuse("connector_id", "write connectors: %s has no valid connector id", name)
	}
	switch Transport(c.GetTransport()) {
	case TransportRelay, TransportDirect, TransportLocal:
	default:
		return refuse("transport", "write connectors: %s has an unknown transport", name)
	}
	switch c.GetGrant() {
	case GrantNone, GrantPending, GrantLive:
	default:
		return refuse("grant", "write connectors: %s has an unknown grant state", name)
	}
	switch c.GetState() {
	case StateOK, StateBroken, StateNotOnThisHost:
	default:
		return refuse("state", "write connectors: %s has an unknown state", name)
	}
	if len(c.GetSealed()) > MaxSealedBytes {
		return refuse("sealed_size", "write connectors: the sealed value of %s is larger than %d bytes", name, MaxSealedBytes)
	}
	if bytes.ContainsAny(c.GetSealed(), "\r\n\x00") {
		return refuse("sealed_lines", "write connectors: the sealed value of %s is not one line", name)
	}
	files := map[string]bool{}
	for _, f := range c.GetFiles() {
		fn := f.GetName()
		if !deliveryFileRe.MatchString(fn) || fn == "." || fn == ".." || fn == SealedFile || fn == EnvFile || fn == DirectFile || fn == GhHostsFile || strings.HasPrefix(fn, ".") {
			return refuse("file_name", "write connectors: %s has a file with a name outside [a-z0-9_.-]{1,64}", name)
		}
		if files[fn] {
			return refuse("file_twice", "write connectors: %s has the file %s twice", name, fn)
		}
		files[fn] = true
		if len(f.GetValue()) > MaxFileBytes {
			return refuse("file_size", "write connectors: a file of %s is larger than %d bytes", name, MaxFileBytes)
		}
	}
	for _, e := range c.GetEnv() {
		n := e.GetName()
		if !ValidEnvName(n) {
			return refuse("env_name", "write connectors: %s has an env name outside [A-Z][A-Z0-9_]{0,63}", name)
		}
		if strings.ContainsRune(e.GetValue(), 0) || len(e.GetValue()) > MaxEnvValueBytes {
			return refuse("env_value", "write connectors: the env value %s of %s is not valid", n, name)
		}
	}
	if len(c.GetMcpCache()) > 0 && !json.Valid(c.GetMcpCache()) {
		return refuse("mcp_cache", "write connectors: the MCP cache of %s does not parse", name)
	}
	if c.GetTransport() == string(TransportDirect) {
		if !strings.HasPrefix(c.GetDirectOrigin(), "https://") || strings.Count(strings.TrimPrefix(c.GetDirectOrigin(), "https://"), "/") > 0 {
			return refuse("direct_origin", "write connectors: %s is direct without an https origin", name)
		}
		if !deliveryHeaderRe.MatchString(c.GetDirectHeader()) || strings.Count(c.GetDirectFormat(), "%") != 1 || !strings.Contains(c.GetDirectFormat(), "%s") {
			return refuse("direct_header", "write connectors: %s is direct without a header and a format with one %%s", name)
		}
	}
	return nil
}
