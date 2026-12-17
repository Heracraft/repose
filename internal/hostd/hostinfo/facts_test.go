package hostinfo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/heracraft/repose/internal/hostd/shell"
)

func writeFakeDMI(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, val := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(val+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func writeFakeCPUInfo(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "cpuinfo")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDetectFactsAWSNitro(t *testing.T) {
	dmi := writeFakeDMI(t, map[string]string{
		"sys_vendor":   "Amazon EC2",
		"product_name": "m8i.8xlarge",
	})
	cpu := writeFakeCPUInfo(t, "processor\t: 0\nmodel\t\t: 143\nmodel name\t: Intel(R) Xeon(R) Platinum 8488C\n")

	var awsCalled, azureCalled bool
	f := detectFactsWith(context.Background(), FactOverrides{}, factProbe{
		goos:        "linux",
		dmiDir:      dmi,
		cpuinfoPath: cpu,
		azureSKUFn: func(context.Context) string {
			azureCalled = true
			return "Standard_D16s_v7"
		},
		awsRegionFn: func(context.Context) string {
			awsCalled = true
			return "us-east-1"
		},
	})
	if azureCalled {
		t.Fatal("Azure IMDS called on AWS Nitro host")
	}
	if !awsCalled {
		t.Fatal("expected optional AWS IMDSv2 region lookup when region override is empty")
	}
	if f.Provider != "aws" || f.Region != "us-east-1" || f.SKU != "m8i.8xlarge" || f.CPUModel != "Intel(R) Xeon(R) Platinum 8488C" {
		t.Fatalf("got %+v", f)
	}
}

func TestDetectFactsAWSIMDSDisabledAndOverrides(t *testing.T) {
	dmi := writeFakeDMI(t, map[string]string{
		"sys_vendor":   "Amazon EC2",
		"product_name": "r8i.4xlarge",
	})
	cpu := writeFakeCPUInfo(t, "model name\t: AMD EPYC 9R14\n")

	// IMDS disabled -> fails silently to empty region while keeping DMI SKU.
	f := detectFactsWith(context.Background(), FactOverrides{}, factProbe{
		goos:        "linux",
		dmiDir:      dmi,
		cpuinfoPath: cpu,
		awsRegionFn: func(context.Context) string { return "" },
	})
	if f.Provider != "aws" || f.Region != "" || f.SKU != "r8i.4xlarge" || f.CPUModel != "AMD EPYC 9R14" {
		t.Fatalf("IMDS disabled got %+v", f)
	}

	// Explicit overrides win and skip AWS IMDSv2 call.
	var awsCalled bool
	f = detectFactsWith(context.Background(), FactOverrides{
		Provider: "Latitude",
		Region:   "ashburn-1",
		SKU:      "c3.medium.x86",
	}, factProbe{
		goos:        "linux",
		dmiDir:      dmi,
		cpuinfoPath: cpu,
		awsRegionFn: func(context.Context) string {
			awsCalled = true
			return "us-east-1"
		},
	})
	if awsCalled {
		t.Fatal("AWS IMDS called despite explicit overrides")
	}
	if f.Provider != "latitude" || f.Region != "ashburn-1" || f.SKU != "c3.medium.x86" {
		t.Fatalf("overrides got %+v", f)
	}
}

func TestDetectFactsAzureFallbackAndOverrideSkip(t *testing.T) {
	dmi := writeFakeDMI(t, map[string]string{
		"sys_vendor":   "Microsoft Corporation",
		"product_name": "Virtual Machine",
	})
	cpu := writeFakeCPUInfo(t, "model name\t: AMD EPYC 9V45 96-Core Processor\n")

	var azureCalls int
	f := detectFactsWith(context.Background(), FactOverrides{}, factProbe{
		goos:        "linux",
		dmiDir:      dmi,
		cpuinfoPath: cpu,
		azureSKUFn: func(context.Context) string {
			azureCalls++
			return "Standard_D16s_v7"
		},
	})
	if azureCalls != 1 || f.Provider != "azure" || f.SKU != "Standard_D16s_v7" {
		t.Fatalf("azure fallback: calls=%d got=%+v", azureCalls, f)
	}

	// Explicit SKU override skips Azure IMDS.
	azureCalls = 0
	f = detectFactsWith(context.Background(), FactOverrides{SKU: "Custom_SKU"}, factProbe{
		goos:        "linux",
		dmiDir:      dmi,
		cpuinfoPath: cpu,
		azureSKUFn: func(context.Context) string {
			azureCalls++
			return "Standard_D16s_v7"
		},
	})
	if azureCalls != 0 || f.Provider != "azure" || f.SKU != "Custom_SKU" {
		t.Fatalf("azure sku override: calls=%d got=%+v", azureCalls, f)
	}

	// Overriding provider to metal on an Azure VM skips Azure IMDS.
	azureCalls = 0
	f = detectFactsWith(context.Background(), FactOverrides{Provider: "metal"}, factProbe{
		goos:        "linux",
		dmiDir:      dmi,
		cpuinfoPath: cpu,
		azureSKUFn: func(context.Context) string {
			azureCalls++
			return "Standard_D16s_v7"
		},
	})
	if azureCalls != 0 || f.Provider != "metal" {
		t.Fatalf("metal override on azure: calls=%d got=%+v", azureCalls, f)
	}
}

func TestDetectFactsGCPHetznerMacAndMetal(t *testing.T) {
	cases := []struct {
		name         string
		goos         string
		dmi          map[string]string
		macModel     string
		cpuModel     string
		wantProvider string
		wantSKU      string
	}{
		{
			name:         "gcp",
			goos:         "linux",
			dmi:          map[string]string{"sys_vendor": "Google", "product_name": "Google Compute Engine"},
			wantProvider: "gcp",
			wantSKU:      "Google Compute Engine",
		},
		{
			name:         "hetzner",
			goos:         "linux",
			dmi:          map[string]string{"sys_vendor": "Hetzner", "product_name": "vServer"},
			wantProvider: "hetzner",
			wantSKU:      "vServer",
		},
		{
			name:         "linux apple virtualization",
			goos:         "linux",
			dmi:          map[string]string{"sys_vendor": "Apple Inc.", "product_name": "Apple Virtualization Generic Platform"},
			wantProvider: "mac",
			wantSKU:      "Apple Virtualization Generic Platform",
		},
		{
			name:         "darwin mac",
			goos:         "darwin",
			macModel:     "Mac16,10",
			cpuModel:     "Apple M4",
			wantProvider: "mac",
			wantSKU:      "Mac16,10",
		},
		{
			name:         "dell bare metal",
			goos:         "linux",
			dmi:          map[string]string{"sys_vendor": "Dell Inc.", "product_name": "PowerEdge R650"},
			wantProvider: "metal",
			wantSKU:      "Dell Inc. PowerEdge R650",
		},
		{
			name: "oem placeholder falls back to board_name",
			goos: "linux",
			dmi: map[string]string{
				"sys_vendor":   "Supermicro",
				"product_name": "To Be Filled By O.E.M.",
				"board_name":   "X12DPi-N6",
			},
			wantProvider: "metal",
			wantSKU:      "Supermicro X12DPi-N6",
		},
		{
			name: "dedup vendor prefix",
			goos: "linux",
			dmi: map[string]string{
				"sys_vendor":   "Supermicro",
				"product_name": "Supermicro AS-1115CS-TNR",
			},
			wantProvider: "metal",
			wantSKU:      "Supermicro AS-1115CS-TNR",
		},
		{
			name: "dedup matching vendor and product ignoring punctuation",
			goos: "linux",
			dmi: map[string]string{
				"sys_vendor":   "Cloud Hypervisor",
				"product_name": "cloud-hypervisor",
			},
			wantProvider: "metal",
			wantSKU:      "Cloud Hypervisor",
		},
		{
			name: "long metal sku truncated to 64 chars",
			goos: "linux",
			dmi: map[string]string{
				"sys_vendor":   "VeryLongHardwareManufacturerName",
				"product_name": "UltraEnterpriseRackServerModelNumberWithManyExtraCharacters1234567890",
			},
			wantProvider: "metal",
			wantSKU:      "VeryLongHardwareManufacturerName UltraEnterpriseRackServerModelN",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dmiDir string
			if tc.dmi != nil {
				dmiDir = writeFakeDMI(t, tc.dmi)
			}
			f := detectFactsWith(context.Background(), FactOverrides{}, factProbe{
				goos:       tc.goos,
				dmiDir:     dmiDir,
				macModelFn: func() string { return tc.macModel },
				cpuModelFn: func() string { return tc.cpuModel },
			})
			if f.Provider != tc.wantProvider || f.SKU != tc.wantSKU {
				t.Fatalf("got provider=%q sku=%q, want provider=%q sku=%q", f.Provider, f.SKU, tc.wantProvider, tc.wantSKU)
			}
			if tc.cpuModel != "" && f.CPUModel != tc.cpuModel {
				t.Fatalf("got cpu=%q, want %q", f.CPUModel, tc.cpuModel)
			}
			if len(f.SKU) > maxSKULen {
				t.Fatalf("sku len %d exceeds %d", len(f.SKU), maxSKULen)
			}
		})
	}
}

func TestCPUModelParsing(t *testing.T) {
	// Never mistake numeric x86 "model : 2" for "model name".
	p := writeFakeCPUInfo(t, "processor\t: 0\nmodel\t\t: 2\nmodel name\t: AMD   EPYC 9V45   96-Core Processor\n")
	if got := sanitizeText(cpuModelFromFile(p), maxCPUModelLen); got != "AMD EPYC 9V45 96-Core Processor" {
		t.Fatalf("x86 cpu model = %q", got)
	}

	// ARM64 fallback to "Model" (capital M) when "model name" is absent.
	p = writeFakeCPUInfo(t, "processor\t: 0\nBogoMIPS\t: 48.00\nModel\t\t: Ampere Altra Max M128-30\n")
	if got := sanitizeText(cpuModelFromFile(p), maxCPUModelLen); got != "Ampere Altra Max M128-30" {
		t.Fatalf("arm64 cpu model = %q", got)
	}

	// Truncation to 96 chars.
	longCPU := strings.Repeat("X", 120)
	p = writeFakeCPUInfo(t, "model name\t: "+longCPU+"\n")
	if got := sanitizeText(cpuModelFromFile(p), maxCPUModelLen); len(got) != maxCPUModelLen {
		t.Fatalf("truncated cpu model len = %d, want %d", len(got), maxCPUModelLen)
	}
}

func TestAWSIMDSv2RegionHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest/api/token":
			if r.Method != http.MethodPut || r.Header.Get("X-aws-ec2-metadata-token-ttl-seconds") != "60" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte("tok-abc\n"))
		case "/latest/meta-data/placement/region":
			if r.Method != http.MethodGet || r.Header.Get("X-aws-ec2-metadata-token") != "tok-abc" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte("us-east-1\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	got := awsIMDSRegionFrom(context.Background(), srv.Client(), srv.URL+"/latest/api/token", srv.URL+"/latest/meta-data/placement/region")
	if got != "us-east-1" {
		t.Fatalf("IMDSv2 region = %q, want us-east-1", got)
	}

	// Bad endpoint fails silently.
	if got := awsIMDSRegionFrom(context.Background(), srv.Client(), srv.URL+"/missing", srv.URL+"/latest/meta-data/placement/region"); got != "" {
		t.Fatalf("missing IMDSv2 returned %q, want empty", got)
	}
}

func TestCollectWithOverrides(t *testing.T) {
	info := CollectWithOverrides(context.Background(), FactOverrides{
		Provider: "aws",
		Region:   "us-east-1",
		SKU:      "m8i.8xlarge",
	}, &shell.Fake{}, nil)
	if info.Provider != "aws" || info.Region != "us-east-1" || info.Sku != "m8i.8xlarge" {
		t.Fatalf("CollectWithOverrides facts: provider=%q region=%q sku=%q", info.Provider, info.Region, info.Sku)
	}
	if info.Vcpus == 0 || info.Cores == 0 || info.Arch == "" || info.Os == "" {
		t.Fatalf("CollectWithOverrides missing base fields: %+v", info)
	}
}
