//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"net/url"
)

// HostFreeze is OwnedHost.freeze: on, or why the host saves no machine's
// memory (off, no_tpm, no_tools, no_key), the owner's choice, and whether its
// wrapping key is sealed to a TPM 2.0.
type HostFreeze struct {
	State  string `json:"state"`
	Choice string `json:"choice,omitempty"`
	TPM    bool   `json:"tpm"`
}

// SetHostFreeze is PUT /hosts/{id}/freeze (DECISIONS I-2722).
func (c *Client) SetHostFreeze(ctx context.Context, id, freeze string) (*HostFreeze, error) {
	var out struct {
		Freeze *HostFreeze `json:"freeze"`
	}
	err := c.put(ctx, "/hosts/"+url.PathEscape(id)+"/freeze", map[string]string{"freeze": freeze}, &out)
	return out.Freeze, err
}

// noTPMLine is what freezing means on a host without a TPM chip. The
// dashboard says it in the same words.
const noTPMLine = "%s has no TPM chip, so anyone with its disk can read what a frozen machine had in memory, secrets included."

// HostSetCmd is `repose host set NAME --freeze on|off`.
func HostSetCmd(ctx context.Context, e *Env, name, freeze string, yes bool) error {
	if err := checkHostName(name); err != nil {
		return err
	}
	if freeze != "on" && freeze != "off" {
		return exitf(ExitUsage, "--freeze is on or off.")
	}
	hosts, err := e.Client.ListHosts(ctx)
	if err != nil {
		return hostErr(err, name)
	}
	var h *Host
	for i := range hosts {
		if hosts[i].State != "retired" && hosts[i].State != "lost" && hosts[i].Name == name {
			h = &hosts[i]
		}
	}
	if h == nil {
		return exitf(ExitGeneric, "You have no host named %s.", name)
	}
	if freeze == "on" && h.Freeze != nil && !h.Freeze.TPM && !yes {
		ok, err := askYesNo(ctx, fmt.Sprintf(noTPMLine, h.Name)+" Freeze machines there? [y/N] ", false, "turning freezing on")
		if err != nil {
			return err
		}
		if !ok {
			return exitf(ExitGeneric, "Nothing changed.")
		}
	}
	f, err := e.Client.SetHostFreeze(ctx, h.ID, freeze)
	if err != nil {
		return hostErr(err, name)
	}
	if e.JSON {
		return e.printJSON(map[string]any{"host": h.Name, "freeze": f})
	}
	if freeze == "off" {
		_, _ = fmt.Fprintf(e.Out, "%s keeps idle machines paused in memory. Machines frozen there still thaw.\n", h.Name)
	} else {
		_, _ = fmt.Fprintf(e.Out, "%s freezes idle machines after an hour.\n", h.Name)
		if f != nil && f.State == "no_tools" {
			_, _ = fmt.Fprintf(e.Out, "First run repose's installer on it again: it lacks a package freezing needs.\n")
		}
	}
	if h.State == "unreachable" {
		_, _ = fmt.Fprintf(e.Out, "%s is offline; the change takes effect when it reconnects.\n", h.Name)
	}
	return nil
}
