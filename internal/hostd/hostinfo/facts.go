package hostinfo

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/shell"
)

const (
	// AWSIMDSTokenURL and AWSIMDSRegionURL are AWS EC2 IMDSv2 endpoints used
	// only as a best-effort region fallback when provider is "aws" and no
	// explicit region override was configured (DECISIONS I-2592, I-2596).
	AWSIMDSTokenURL  = "http://169.254.169.254/latest/api/token"
	AWSIMDSRegionURL = "http://169.254.169.254/latest/meta-data/placement/region"

	awsIMDSTimeout = 500 * time.Millisecond

	maxProviderLen = 32
	maxRegionLen   = 64
	maxSKULen      = 64
	maxCPUModelLen = 96
)

// FactOverrides carries explicit operator-configured host fact overrides
// (--provider, --region, --sku / HOSTD_PROVIDER, HOSTD_REGION, HOSTD_SKU).
type FactOverrides struct {
	Provider string
	Region   string
	SKU      string
}

// Facts holds the IMDS-free host facts reported on Register, Rotate, Hello,
// and `hostd info`.
type Facts struct {
	Provider string
	Region   string
	SKU      string
	CPUModel string
}

type factProbe struct {
	goos        string
	dmiDir      string
	cpuinfoPath string
	cpuModelFn  func() string
	macModelFn  func() string
	azureSKUFn  func(ctx context.Context) string
	awsRegionFn func(ctx context.Context) string
}

func defaultFactProbe() factProbe {
	return factProbe{
		goos:        runtime.GOOS,
		dmiDir:      filepath.Join(sysRoot, "class", "dmi", "id"),
		cpuinfoPath: filepath.Join(procRoot, "cpuinfo"),
		cpuModelFn:  platformCPUModel,
		macModelFn:  platformMacModel,
		azureSKUFn:  SKU,
		awsRegionFn: awsIMDSRegion,
	}
}

// DetectFacts resolves provider, region, SKU, and CPU model using explicit
// overrides first, then local DMI/SMBIOS and CPU inspection without requiring
// any cloud metadata service. Azure IMDS is consulted only when the host is
// detected (or overridden) as Azure and SKU is empty; AWS IMDSv2 is consulted
// with a 500ms timeout only when provider is "aws" and region is empty.
func DetectFacts(ctx context.Context, overrides FactOverrides) Facts {
	return detectFactsWith(ctx, overrides, defaultFactProbe())
}

func detectFactsWith(ctx context.Context, overrides FactOverrides, p factProbe) Facts {
	var f Facts

	sysVendor := readDMIFile(p.dmiDir, "sys_vendor")
	productName := readDMIFile(p.dmiDir, "product_name")
	boardName := readDMIFile(p.dmiDir, "board_name")
	biosVendor := readDMIFile(p.dmiDir, "bios_vendor")

	detectedProvider, detectedSKU := classifyHardware(p.goos, sysVendor, productName, boardName, biosVendor, p.macModelFn)

	f.Provider = sanitizeProvider(overrides.Provider)
	if f.Provider == "" {
		f.Provider = detectedProvider
	}

	f.SKU = sanitizeText(overrides.SKU, maxSKULen)
	if f.SKU == "" {
		if f.Provider == "azure" {
			if p.azureSKUFn != nil {
				f.SKU = sanitizeText(p.azureSKUFn(ctx), maxSKULen)
			}
			if f.SKU == "" {
				f.SKU = detectedSKU
			}
		} else {
			f.SKU = detectedSKU
		}
	}

	f.Region = sanitizeRegion(overrides.Region)
	if f.Region == "" && f.Provider == "aws" && p.awsRegionFn != nil {
		f.Region = sanitizeRegion(p.awsRegionFn(ctx))
	}

	if p.cpuModelFn != nil && p.goos == "darwin" {
		f.CPUModel = sanitizeText(p.cpuModelFn(), maxCPUModelLen)
	} else if p.cpuinfoPath != "" {
		f.CPUModel = sanitizeText(cpuModelFromFile(p.cpuinfoPath), maxCPUModelLen)
	}
	if f.CPUModel == "" && p.cpuModelFn != nil {
		f.CPUModel = sanitizeText(p.cpuModelFn(), maxCPUModelLen)
	}

	return f
}

func classifyHardware(goos, sysVendor, productName, boardName, biosVendor string, macModelFn func() string) (provider, sku string) {
	if goos == "darwin" {
		model := ""
		if macModelFn != nil {
			model = sanitizeText(macModelFn(), maxSKULen)
		}
		return "mac", model
	}
	if strings.HasPrefix(productName, "Apple Virtualization") {
		return "mac", sanitizeText(productName, maxSKULen)
	}

	vendor := sysVendor
	if isDMIPlaceholder(vendor) && !isDMIPlaceholder(biosVendor) {
		vendor = biosVendor
	}

	switch {
	case strings.EqualFold(vendor, "Amazon EC2"):
		return "aws", sanitizeText(firstRealDMI(productName, boardName), maxSKULen)
	case strings.EqualFold(vendor, "Microsoft Corporation"):
		// Azure VMs expose "Virtual Machine" as product_name; return "" so
		// DetectFacts falls back to Azure IMDS vmSize when available.
		return "azure", ""
	case strings.EqualFold(vendor, "Google"):
		return "gcp", sanitizeText(firstRealDMI(productName, boardName), maxSKULen)
	case strings.EqualFold(vendor, "Hetzner"):
		return "hetzner", sanitizeText(firstRealDMI(productName, boardName), maxSKULen)
	default:
		return "metal", formatMetalSKU(sysVendor, productName, boardName)
	}
}

func formatMetalSKU(sysVendor, productName, boardName string) string {
	v := firstRealDMI(sysVendor)
	m := firstRealDMI(productName, boardName)
	switch {
	case v == "" && m == "":
		return ""
	case v == "":
		return sanitizeText(m, maxSKULen)
	case m == "":
		return sanitizeText(v, maxSKULen)
	case strings.HasPrefix(strings.ToLower(m), strings.ToLower(v)):
		return sanitizeText(m, maxSKULen)
	case normalizeAlnum(v) == normalizeAlnum(m):
		return sanitizeText(v, maxSKULen)
	default:
		return sanitizeText(v+" "+m, maxSKULen)
	}
}

func normalizeAlnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func firstRealDMI(vals ...string) string {
	for _, v := range vals {
		if !isDMIPlaceholder(v) {
			return v
		}
	}
	return ""
}

func isDMIPlaceholder(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	switch strings.ToLower(s) {
	case "to be filled by o.e.m.",
		"to be filled by o.e.m",
		"default string",
		"system manufacturer",
		"system product name",
		"system version",
		"not specified",
		"none",
		"unknown",
		"empty",
		"n/a",
		"o.e.m.":
		return true
	}
	return false
}

func readDMIFile(dir, name string) string {
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func cpuModelFromFile(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }() // read only
	var fallback string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if val == "" {
			continue
		}
		if key == "model name" {
			return val
		}
		// ARM64 Linux /proc/cpuinfo may expose "Model" (capital M) or
		// "Hardware" instead of x86's "model name". Never match lowercase
		// "model" (which is a numeric stepping ID on x86_64).
		if fallback == "" && (key == "Model" || key == "Hardware") {
			fallback = val
		}
	}
	return fallback
}

// awsIMDSRegion fetches the EC2 region via IMDSv2 with a tight 500ms timeout.
// Returns "" on any failure (non-AWS host, IMDS disabled, hop limit reached).
func awsIMDSRegion(ctx context.Context) string {
	return awsIMDSRegionFrom(ctx, http.DefaultClient, AWSIMDSTokenURL, AWSIMDSRegionURL)
}

func awsIMDSRegionFrom(ctx context.Context, client *http.Client, tokenURL, regionURL string) string {
	if client == nil {
		client = http.DefaultClient
	}
	tctx, cancel := context.WithTimeout(ctx, awsIMDSTimeout)
	defer cancel()

	treq, err := http.NewRequestWithContext(tctx, http.MethodPut, tokenURL, nil)
	if err != nil {
		return ""
	}
	treq.Header.Set("X-aws-ec2-metadata-token-ttl-seconds", "60")
	tresp, err := client.Do(treq)
	if err != nil {
		return ""
	}
	tokBytes, readErr := io.ReadAll(io.LimitReader(tresp.Body, 512))
	_ = tresp.Body.Close()
	if readErr != nil || tresp.StatusCode != http.StatusOK {
		return ""
	}
	token := strings.TrimSpace(string(tokBytes))
	if token == "" {
		return ""
	}

	rctx, rcancel := context.WithTimeout(ctx, awsIMDSTimeout)
	defer rcancel()
	rreq, err := http.NewRequestWithContext(rctx, http.MethodGet, regionURL, nil)
	if err != nil {
		return ""
	}
	rreq.Header.Set("X-aws-ec2-metadata-token", token)
	rresp, err := client.Do(rreq)
	if err != nil {
		return ""
	}
	regBytes, readErr := io.ReadAll(io.LimitReader(rresp.Body, 128))
	_ = rresp.Body.Close()
	if readErr != nil || rresp.StatusCode != http.StatusOK {
		return ""
	}
	return strings.TrimSpace(string(regBytes))
}

func sanitizeProvider(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > maxProviderLen {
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

func sanitizeRegion(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x21 || r > 0x7e {
			return ""
		}
		if b.Len() >= maxRegionLen {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeText(s string, maxLen int) string {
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

// CollectWithOverrides builds the HostInfo message using IMDS-free fact
// detection plus any explicit --provider / --region / --sku overrides
// (DECISIONS I-2592, I-2596).
func CollectWithOverrides(ctx context.Context, overrides FactOverrides, r shell.Runner, l lvm.LVM) *hostdv1.HostInfo {
	facts := DetectFacts(ctx, overrides)
	info := &hostdv1.HostInfo{
		Vcpus:    uint32(runtime.NumCPU()),
		Cores:    PhysicalCores(),
		Arch:     Arch(),
		Os:       OS(),
		Provider: facts.Provider,
		Region:   facts.Region,
		Sku:      facts.SKU,
		CpuModel: facts.CPUModel,
	}
	info.Hostname, _ = os.Hostname() // an unreadable hostname is reported as empty
	info.MemBytes, _, _ = MemInfo()  // same
	if sys, err := os.Readlink("/run/current-system"); err == nil {
		info.NixosSystem = sys
	}
	if r != nil {
		if res, err := r.Run(ctx, "cloud-hypervisor", "--version"); err == nil {
			info.ChVersion = strings.TrimSpace(string(res.Stdout))
		}
	}
	if l != nil {
		if size, _, err := l.PoolStats(ctx); err == nil {
			info.PoolBytes = size
		}
	}
	return info
}
