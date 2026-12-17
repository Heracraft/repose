package httpapi

import (
	"encoding/json"
	"net/http"
)

// sdTargetGroup matches Prometheus's HTTP SD JSON target-group schema.
// Targets hold bare WireGuard IPs; each Prometheus job (hosts :9100, hostd
// :9101, fluent-bit :2021) relabels its own exporter port onto __address__
// (ops/prometheus/prometheus.yml, DECISIONS I-2596).
type sdTargetGroup struct {
	Targets []string          `json:"targets"`
	Labels  map[string]string `json:"labels"`
}

// sdHosts serves GET /sd/hosts on the internal WireGuard-bound metrics
// listener (10.255.255.1:9104). It lists active fleet hosts (excluding
// owned, registering, retired, and lost hosts) with host_id set to h.Name
// to match repose_api_host_state{host_id}.
func (s *Server) sdHosts(w http.ResponseWriter, r *http.Request) {
	if s.d.Pool == nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	rows, err := s.d.Pool.Query(r.Context(), `
		select name, host(wg_ip), coalesce(provider, ''), coalesce(region, ''), coalesce(sku, '')
		from hosts
		where owner_account_id is null
		  and wg_ip is not null
		  and state in ('ready', 'draining', 'unreachable')
		order by name`)
	if err != nil {
		if s.d.Log != nil {
			s.d.Log.Error("http sd hosts query failed", "event", "sd_hosts", "err", err.Error())
		}
		// Return 500 rather than 200 [] so Prometheus retains its previous
		// target set across transient database errors.
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	groups := make([]sdTargetGroup, 0)
	for rows.Next() {
		var name, wgIP, provider, region, sku string
		if err := rows.Scan(&name, &wgIP, &provider, &region, &sku); err != nil {
			if s.d.Log != nil {
				s.d.Log.Error("http sd hosts scan failed", "event", "sd_hosts", "err", err.Error())
			}
			http.Error(w, "scan failed", http.StatusInternalServerError)
			return
		}
		labels := map[string]string{
			"host_id": name,
		}
		if provider != "" {
			labels["provider"] = provider
		}
		if region != "" {
			labels["region"] = region
		}
		if sku != "" {
			labels["sku"] = sku
		}
		groups = append(groups, sdTargetGroup{
			Targets: []string{wgIP},
			Labels:  labels,
		})
	}
	if err := rows.Err(); err != nil {
		if s.d.Log != nil {
			s.d.Log.Error("http sd hosts rows failed", "event", "sd_hosts", "err", err.Error())
		}
		http.Error(w, "query failed", http.StatusInternalServerError)
		return
	}

	body, err := json.Marshal(groups)
	if err != nil {
		http.Error(w, "encode failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
