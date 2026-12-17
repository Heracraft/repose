package hostmgr

import (
	"context"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/store"
	"github.com/heracraft/repose/internal/db"
	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

const (
	maxHostProviderLen = 32
	maxHostRegionLen   = 64
	maxHostSKULen      = 64
	maxHostCPUModelLen = 96
)

func init() {
	onRegisterHostFacts = persistRegisterHostFacts
	onRotateHostFacts = persistRotateHostFacts
	onHelloHostFacts = persistHelloHostFacts
}

func persistRegisterHostFacts(ctx context.Context, tx db.Tx, hostID uuid.UUID, info *hostdv1.HostInfo) error {
	if info == nil {
		return nil
	}
	return persistHostFacts(ctx, tx, hostID, info.Provider, info.Region, info.Sku, info.CpuModel)
}

func persistRotateHostFacts(ctx context.Context, pool *db.Pool, h *store.Host, info *hostdv1.HostInfo, resp *hostdv1.RegisterResponse) error {
	if info != nil {
		if err := persistHostFacts(ctx, pool, h.ID, info.Provider, info.Region, info.Sku, info.CpuModel); err != nil {
			return err
		}
	}
	if resp == nil {
		return nil
	}
	// Populate resp.Edge from current edge settings so rotationLoop picks up
	// edge endpoint or pubkey updates without re-registering (BF-2, DECISIONS
	// I-2592, I-2596). resp.WgPrivateKey stays empty; hostd keeps its own key.
	edgePub, err := store.Setting(ctx, pool, SettingEdgeWGPubkey)
	if err != nil {
		return err
	}
	edgeEndpoint, err := store.Setting(ctx, pool, SettingEdgeWGEndpoint)
	if err != nil {
		return err
	}
	if edgePub != "" && edgeEndpoint != "" {
		addr := ""
		if h.WGIP != nil {
			addr = h.WGIP.String() + "/16"
		}
		resp.Edge = &hostdv1.WireguardPeer{
			Endpoint:   edgeEndpoint,
			PublicKey:  edgePub,
			Address:    addr,
			AllowedIps: []string{"10.255.0.0/16"},
		}
	}
	return nil
}

func persistHelloHostFacts(ctx context.Context, pool *db.Pool, hostID uuid.UUID, h *hostdv1.Hello) error {
	if h == nil {
		return nil
	}
	return persistHostFacts(ctx, pool, hostID, h.Provider, h.Region, h.Sku, h.CpuModel)
}

// persistHostFacts records non-empty provider, region, sku, and cpu_model on
// hosts while preserving operator-supplied columns when the host sends empty
// values and preserving the owned-Mac provider rule from I-1746.
func persistHostFacts(ctx context.Context, q store.Querier, hostID uuid.UUID, rawProvider, rawRegion, rawSKU, rawCPUModel string) error {
	provider := cleanHostProvider(rawProvider)
	region := cleanHostRegion(rawRegion)
	sku := cleanHostText(rawSKU, maxHostSKULen)
	cpuModel := cleanHostText(rawCPUModel, maxHostCPUModelLen)
	if provider == "" && region == "" && sku == "" && cpuModel == "" {
		return nil
	}
	_, err := q.Exec(ctx, `update hosts set
		provider = case
			when $2 = '' then provider
			when owner_account_id is not null and provider = 'mac' then 'mac'
			when $2 = 'metal' and coalesce(provider, '') <> '' and owner_account_id is null then provider
			else $2
		end,
		region = case when $3 <> '' then $3 else region end,
		sku = case when $4 <> '' then $4 else sku end,
		cpu_model = case when $5 <> '' then $5 else cpu_model end
		where id = $1`,
		hostID, provider, region, sku, cpuModel)
	return err
}

func cleanHostProvider(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > maxHostProviderLen {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return ""
		}
	}
	return s
}

func cleanHostRegion(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return ""
		}
		if b.Len() >= maxHostRegionLen {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func cleanHostText(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if s == "" || maxLen <= 0 {
		return ""
	}
	var b strings.Builder
	lastSpace := false
	for _, r := range s {
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		lastSpace = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxLen {
		out = strings.TrimSpace(out[:maxLen])
	}
	return out
}
