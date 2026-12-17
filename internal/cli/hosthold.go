//go:build !desktopd

package cli

import (
	"context"
	"fmt"
	"net/url"
	"time"
)

// HostUpdate is a host's last hostd update as GET /hosts reports it
// (DECISIONS I-2065): outcome updated, rolled_back or selftest_failed.
type HostUpdate struct {
	Outcome string    `json:"outcome"`
	Version string    `json:"version,omitempty"`
	From    string    `json:"from,omitempty"`
	At      time.Time `json:"at"`
}

// SetHostUpdateHold is PUT /hosts/{id}/update-hold (DECISIONS I-2066).
func (c *Client) SetHostUpdateHold(ctx context.Context, id string, hours int) (time.Time, error) {
	var out struct {
		Until time.Time `json:"update_hold_until"`
	}
	err := c.put(ctx, "/hosts/"+url.PathEscape(id)+"/update-hold", map[string]int{"hours": hours}, &out)
	return out.Until, err
}

// ClearHostUpdateHold is DELETE /hosts/{id}/update-hold.
func (c *Client) ClearHostUpdateHold(ctx context.Context, id string) error {
	return c.delete(ctx, "/hosts/"+url.PathEscape(id)+"/update-hold", nil)
}

// HostHoldCmd is `repose host hold NAME [--hours N | --clear]` (DECISIONS
// I-2066): no new hostd reaches the host for N hours, a week at most,
// except a security release.
func HostHoldCmd(ctx context.Context, e *Env, name string, hours int, clear bool) error {
	if err := checkHostName(name); err != nil {
		return err
	}
	if !clear && (hours < 1 || hours > 168) {
		return exitf(ExitUsage, "--hours is 1 to 168.")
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
	if clear {
		if err := e.Client.ClearHostUpdateHold(ctx, h.ID); err != nil {
			return hostErr(err, name)
		}
		if e.JSON {
			return e.printJSON(map[string]any{"host": h.Name, "update_hold_until": nil})
		}
		_, _ = fmt.Fprintf(e.Out, "%s takes new updates again.\n", h.Name)
		if h.State == "unreachable" {
			_, _ = fmt.Fprintf(e.Out, "%s is offline; the change takes effect when it reconnects.\n", h.Name)
		}
		return nil
	}
	until, err := e.Client.SetHostUpdateHold(ctx, h.ID, hours)
	if err != nil {
		var apiErr *APIError
		if asAPIError(err, &apiErr) {
			switch apiErr.Detail["reason"] {
			case "update_hold_unsupported":
				return exitf(ExitGeneric, "%s runs an older hostd that cannot hold updates; it can after its next update.", h.Name)
			case "host_not_registered":
				return exitf(ExitGeneric, "%s has not joined yet.", h.Name)
			}
		}
		return hostErr(err, name)
	}
	if e.JSON {
		return e.printJSON(map[string]any{"host": h.Name, "update_hold_until": until})
	}
	_, _ = fmt.Fprintf(e.Out, "%s holds updates until %s, except security releases.\n", h.Name, until.Local().Format("Mon 2 Jan 15:04 MST"))
	if h.State == "unreachable" {
		_, _ = fmt.Fprintf(e.Out, "%s is offline; the hold takes effect when it reconnects.\n", h.Name)
	}
	return nil
}
