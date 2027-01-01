//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"net/url"
)

// SetHostFreeze is PUT /hosts/{id}/freeze (DECISIONS I-2722).
func (c *Client) SetHostFreeze(ctx context.Context, id, freeze string) (*HostFreeze, error) {
	var out struct {
		Freeze *HostFreeze `json:"freeze"`
	}
	err := c.put(ctx, "/hosts/"+url.PathEscape(id)+"/freeze", map[string]string{"freeze": freeze}, &out)
	return out.Freeze, err
}

// SetHostVoice is PUT /hosts/{id}/voice (DECISIONS I-2819).
func (c *Client) SetHostVoice(ctx context.Context, id, voice string) (*HostVoice, error) {
	var out struct {
		Voice *HostVoice `json:"voice"`
	}
	err := c.put(ctx, "/hosts/"+url.PathEscape(id)+"/voice", map[string]string{"voice": voice}, &out)
	return out.Voice, err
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

// HostSetVoiceCmd is `repose host set NAME --voice on|off` (DECISIONS I-2819, I-2822).
// Neither choice destroys user data, so no confirmation prompt is shown (-y stays accepted).
func HostSetVoiceCmd(ctx context.Context, e *Env, name, voice string, _ bool) error {
	if err := checkHostName(name); err != nil {
		return err
	}
	if voice != "on" && voice != "off" {
		return exitf(ExitUsage, "--voice is on or off.")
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
	v, err := e.Client.SetHostVoice(ctx, h.ID, voice)
	if err != nil {
		return hostErr(err, name)
	}
	if e.JSON {
		return e.printJSON(map[string]any{"host": h.Name, "voice": v})
	}
	if voice == "off" {
		_, _ = fmt.Fprintf(e.Out, "You turned off voice dictation on %s.\n", h.Name)
	} else {
		switch {
		case v != nil && v.State == "on":
			_, _ = fmt.Fprintf(e.Out, "You can dictate in Workspace.\n")
		case v != nil && v.State == "no_room":
			_, _ = fmt.Fprintf(e.Out, "To dictate, you need 5 GB free on %s and its disk under 70%% full.\n", h.Name)
		default:
			_, _ = fmt.Fprintf(e.Out, "Downloading the speech model to %s (about 830 MB).\n", h.Name)
		}
	}
	if h.State == "unreachable" {
		_, _ = fmt.Fprintf(e.Out, "You'll see the change when %s reconnects.\n", h.Name)
	}
	return nil
}
