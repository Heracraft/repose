package admin

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/heracraft/repose/internal/api/store"
)

func init() {
	hostsListHandler = (*Env).hostsList
}

func (e *Env) hostsList(ctx context.Context, args []string) error {
	fs, err := flagsFor("hosts list", args, func(fs *flag.FlagSet) {
		fs.String("provider", "", "filter by provider (e.g. aws, azure, gcp, hetzner, mac, metal)")
		fs.String("region", "", "filter by region (e.g. us-east-1, eastus)")
	})
	if err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%w: hosts list takes no positional arguments", ErrUsage)
	}
	providerFilter := strings.TrimSpace(fs.Lookup("provider").Value.String())
	regionFilter := strings.TrimSpace(fs.Lookup("region").Value.String())

	hosts, err := store.ListHosts(ctx, e.pool)
	if err != nil {
		return err
	}
	rows := [][]string{{"NAME", "OWNER", "STATE", "PROVIDER", "REGION", "SKU", "CPU", "MEM", "FREE", "RESERVED", "GUESTS", "POOL FREE", "HEARTBEAT", "GUEST CIDR"}}
	for _, h := range hosts {
		rawProvider := trimPtr(h.Provider)
		rawRegion := trimPtr(h.Region)
		if providerFilter != "" && !strings.EqualFold(rawProvider, providerFilter) {
			continue
		}
		if regionFilter != "" && !strings.EqualFold(rawRegion, regionFilter) {
			continue
		}
		provider := dashIfBlank(rawProvider)
		region := dashIfBlank(rawRegion)
		var reserved int64
		var guests int
		_ = e.pool.QueryRow(ctx, "select reserved_bytes, guests from host_reservations where host_id = $1", h.ID).Scan(&reserved, &guests)
		sku := dashIfEmpty(h.SKU)
		cpu := dashIfEmpty(h.CPUModel)
		cidr := "-"
		if h.GuestCIDR != nil {
			cidr = h.GuestCIDR.String()
		}
		state := h.State
		if h.Draining && state == "ready" {
			state = "draining"
		}
		owner := "-"
		if h.OwnerAccountID != nil {
			owner = h.OwnerAccountID.String()
			if u, err := store.GetUser(ctx, e.pool, *h.OwnerAccountID); err == nil && u.Handle != "" {
				owner = u.Handle
			}
		}
		rows = append(rows, []string{
			h.Name,
			owner,
			state,
			provider,
			region,
			sku,
			cpu,
			gb(h.MemBytes),
			gb(h.FreeMemBytes),
			gb(reserved),
			strconv.Itoa(guests),
			gb(h.PoolFreeBytes),
			fmtTime(h.LastHeartbeatAt),
			cidr,
		})
	}
	e.table(rows)
	return nil
}

func trimPtr(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func dashIfBlank(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

func dashIfEmpty(s *string) string {
	return dashIfBlank(trimPtr(s))
}
