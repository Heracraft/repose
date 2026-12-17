package admin_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/admin"
	"github.com/heracraft/repose/internal/api/apitest"
	"github.com/heracraft/repose/internal/api/store"
)

func TestHostsListColumnsAndFilters(t *testing.T) {
	h := apitest.New(t, apitest.Options{})
	e := &admin.Env{KV: h.KV, Actor: "admin:test"}
	e.SetPool(h.Pool)
	ctx := h.Ctx

	// Seed hosts across providers, regions, SKUs, and CPU models, plus one host
	// with nullable columns empty to prove nothing prints blank.
	hosts := []struct {
		name, state string
		provider    any
		region      any
		sku         any
		cpuModel    any
	}{
		{"aws-east-01", "ready", "aws", "us-east-1", "m8i.8xlarge", "Intel(R) Xeon(R) Platinum 8488C"},
		{"aws-west-01", "ready", "aws", "us-west-2", "r8i.4xlarge", "AMD EPYC 9R14"},
		{"azure-03", "ready", "azure", "eastus", "Standard_D16s_v7", "AMD EPYC 9V45 96-Core Processor"},
		{"bare-unknown", "registering", nil, nil, nil, nil},
	}
	for _, x := range hosts {
		if _, err := h.Pool.Exec(ctx,
			`insert into hosts (id, name, state, provider, region, sku, cpu_model)
			 values ($1, $2, $3, $4, $5, $6, $7)`,
			store.NewID(), x.name, x.state, x.provider, x.region, x.sku, x.cpuModel); err != nil {
			t.Fatal(err)
		}
	}

	out, err := run(t, e, "hosts", "list")
	if err != nil {
		t.Fatalf("hosts list: %v (%s)", err, out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 5 {
		t.Fatalf("expected header + at least 4 hosts, got:\n%s", out)
	}
	header := lines[0]
	for _, col := range []string{"NAME", "OWNER", "STATE", "PROVIDER", "REGION", "SKU", "CPU"} {
		if !strings.Contains(header, col) {
			t.Fatalf("header missing %s: %q", col, header)
		}
	}
	if !strings.Contains(out, "aws-east-01") || !strings.Contains(out, "m8i.8xlarge") || !strings.Contains(out, "Intel(R) Xeon(R) Platinum 8488C") {
		t.Fatalf("missing aws-east-01 facts:\n%s", out)
	}
	// Verify every data row has no blank columns (unknowns render as "-").
	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "bare-unknown ") {
			fields := strings.Fields(line)
			// NAME OWNER STATE PROVIDER REGION SKU CPU MEM FREE RESERVED GUESTS POOL FREE HEARTBEAT CIDR
			// Ensure PROVIDER, REGION, SKU, CPU all rendered as "-".
			if len(fields) < 7 || fields[3] != "-" || fields[4] != "-" || fields[5] != "-" || fields[6] != "-" {
				t.Fatalf("bare-unknown row had blank/unexpected cells: %q", line)
			}
		}
	}

	// Filter by --provider.
	out, err = run(t, e, "hosts", "list", "--provider", "aws")
	if err != nil {
		t.Fatalf("hosts list --provider aws: %v", err)
	}
	if !strings.Contains(out, "aws-east-01") || !strings.Contains(out, "aws-west-01") {
		t.Fatalf("--provider aws missing aws hosts:\n%s", out)
	}
	if strings.Contains(out, "azure-03") || strings.Contains(out, "bare-unknown") {
		t.Fatalf("--provider aws leaked non-aws host:\n%s", out)
	}

	// Filter by --region.
	out, err = run(t, e, "hosts", "list", "--region", "us-east-1")
	if err != nil {
		t.Fatalf("hosts list --region us-east-1: %v", err)
	}
	if !strings.Contains(out, "aws-east-01") || strings.Contains(out, "aws-west-01") || strings.Contains(out, "azure-03") {
		t.Fatalf("--region us-east-1 unexpected output:\n%s", out)
	}

	// Filter by both --provider and --region.
	out, err = run(t, e, "hosts", "list", "--provider", "AWS", "--region", "us-west-2")
	if err != nil {
		t.Fatalf("hosts list --provider AWS --region us-west-2: %v", err)
	}
	if !strings.Contains(out, "aws-west-01") || strings.Contains(out, "aws-east-01") {
		t.Fatalf("combined filter unexpected output:\n%s", out)
	}

	// "--provider -" must not match NULL provider rows.
	out, err = run(t, e, "hosts", "list", "--provider", "-")
	if err != nil {
		t.Fatalf("hosts list --provider -: %v", err)
	}
	if strings.Contains(out, "bare-unknown") {
		t.Fatalf("--provider - matched NULL provider row:\n%s", out)
	}

	// Positional args are refused with ErrUsage.
	if _, err := run(t, e, "hosts", "list", "extra"); !errors.Is(err, admin.ErrUsage) {
		t.Fatalf("hosts list extra: got %v, want ErrUsage", err)
	}
}
