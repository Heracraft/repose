package admin

import (
	"context"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/heracraft/repose/internal/api/hostmgr"
	"github.com/heracraft/repose/internal/db"
)

const defaultFleetInstallerURL = "https://repose.run/install-host.sh"

func init() {
	hostsAddHandler = (*Env).hostsAddBundle
}

// hostsAddBundle extends `repose-admin hosts add` for provider-agnostic Ubuntu
// --fleet hosts (DECISIONS I-2595):
//   - --bundle emits a JoinBundle (PrepareHub + token), defaulting to true when
//     --owner is set or fleet --provider is not "azure" (unless --bare-token).
//   - --bare-token preserves the legacy NixOS single-token output.
//   - --install-cmd emits a copy-pasteable `install-host-x86.sh --fleet` line
//     carrying the join bundle, provider, region, SKU, and optional device /
//     park write rate.
func (e *Env) hostsAddBundle(ctx context.Context, args []string) error {
	var (
		name          string
		provider      string
		sku           string
		region        string
		reissue       bool
		owner         string
		bundleFlag    bool
		bareToken     bool
		installCmd    bool
		device        string
		parkWriteRate int
		installerURL  string
	)
	fs, err := flagsFor("hosts add", args, func(fs *flag.FlagSet) {
		fs.StringVar(&name, "name", "", "host name, e.g. aws-host-01")
		fs.StringVar(&provider, "provider", "", "provider: azure (default for fleet), aws, gcp, hetzner, metal, or mac (with --owner)")
		fs.StringVar(&sku, "sku", "", "instance or hardware SKU")
		fs.StringVar(&region, "region", "", "provider region, e.g. us-east-1")
		fs.BoolVar(&reissue, "reissue", false, "mint a new token for a re-imaged host")
		fs.StringVar(&owner, "owner", "", "handle of the account that owns the machine (I-1366); empty is a fleet host")
		fs.BoolVar(&bundleFlag, "bundle", false, "emit a JoinBundle with hub WireGuard material (default true when fleet --provider != azure)")
		fs.BoolVar(&bareToken, "bare-token", false, "emit a legacy bare join token for NixOS hosts instead of a JoinBundle")
		fs.BoolVar(&installCmd, "install-cmd", false, "emit a copy-pasteable install-host-x86.sh --fleet command carrying the join bundle")
		fs.StringVar(&device, "device", "", "with --install-cmd, block device for the guest thin pool (e.g. /dev/nvme1n1)")
		fs.IntVar(&parkWriteRate, "park-write-rate", 0, "with --install-cmd, measured disk write rate in MB/s (10..5000)")
		fs.StringVar(&installerURL, "installer-url", defaultFleetInstallerURL, "with --install-cmd, URL of install-host-x86.sh")
	})
	if err != nil {
		return err
	}
	bundleExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "bundle" {
			bundleExplicit = true
		}
	})
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}
	if name == "" {
		return fmt.Errorf("%w: hosts add needs --name", ErrUsage)
	}
	if bareToken && (bundleExplicit && bundleFlag) {
		return fmt.Errorf("%w: pass --bundle or --bare-token, not both", ErrUsage)
	}
	if bareToken && installCmd {
		return fmt.Errorf("%w: --install-cmd requires a JoinBundle and cannot be combined with --bare-token", ErrUsage)
	}
	if parkWriteRate != 0 && (parkWriteRate < 10 || parkWriteRate > 5000) {
		return fmt.Errorf("%w: --park-write-rate must be between 10 and 5000", ErrUsage)
	}

	req := hostmgr.JoinTokenRequest{
		Name:    name,
		SKU:     sku,
		Region:  region,
		Reissue: reissue,
	}
	if owner != "" {
		if bareToken || installCmd {
			return fmt.Errorf("%w: --bare-token and --install-cmd are for fleet hosts, not --owner", ErrUsage)
		}
		switch provider {
		case "":
			provider = "metal"
		case "mac", "metal":
		default:
			return fmt.Errorf("%w: a host an account owns is --provider mac or metal", ErrUsage)
		}
		u, err := e.findUser(ctx, owner)
		if err != nil {
			return err
		}
		req.Owner = &u.ID
	} else if provider == "" {
		provider = "azure"
	}
	req.Provider = provider

	useBundle := false
	switch {
	case req.Owner != nil:
		useBundle = true
	case installCmd:
		useBundle = true
	case bundleExplicit:
		useBundle = bundleFlag
	case bareToken:
		useBundle = false
	default:
		useBundle = provider != "azure"
	}

	var token string
	var hub *hostmgr.HubBootstrap
	if err := db.InTx(ctx, e.pool, func(tx db.Tx) error {
		var err error
		var id uuid.UUID
		token, id, err = hostmgr.MintJoinTokenIn(ctx, tx, req)
		if err != nil || !useBundle {
			return err
		}
		hub, err = hostmgr.PrepareHub(ctx, tx, id)
		return err
	}); err != nil {
		return err
	}
	if _, err := e.audited(ctx, "host_add", name, map[string]any{
		"reissue":     reissue,
		"owned":       req.Owner != nil,
		"bundle":      useBundle,
		"install_cmd": installCmd,
		"provider":    provider,
	}); err != nil {
		return err
	}

	if !useBundle {
		_, _ = fmt.Fprintf(e.Stderr, "join token for %s (valid %s, single use; put it in infra/azure/prod/prod.local.tfvars or /run/repose/join-token):\n", name, hostmgr.JoinTokenValidity)
		_, _ = fmt.Fprintln(e.Stdout, token)
		return nil
	}

	bundle, err := hostmgr.EncodeJoinBundle(hostmgr.JoinBundle{Token: token, WG: hub})
	if err != nil {
		return err
	}
	if req.Owner != nil {
		_, _ = fmt.Fprintf(e.Stderr, "join bundle for %s (valid %s, single use; it carries a WireGuard key): save it to a file on the machine and run `repose host add --join-file FILE` there\n", name, hostmgr.JoinTokenValidity)
		_, _ = fmt.Fprintln(e.Stdout, bundle)
		return nil
	}
	if installCmd {
		cmd := formatFleetInstallCmd(installerURL, bundle, provider, region, sku, device, parkWriteRate)
		_, _ = fmt.Fprintf(e.Stderr, "fleet install command for %s (valid %s, single use; carries a WireGuard key):\n", name, hostmgr.JoinTokenValidity)
		_, _ = fmt.Fprintln(e.Stdout, cmd)
		return nil
	}
	_, _ = fmt.Fprintf(e.Stderr, "join bundle for fleet host %s (valid %s, single use; carries a WireGuard key): save it to a file on the host and run install-host-x86.sh --fleet --join-file FILE --provider %s%s%s\n",
		name, hostmgr.JoinTokenValidity, provider, optArg(" --region ", region), optArg(" --sku ", sku))
	_, _ = fmt.Fprintln(e.Stdout, bundle)
	return nil
}

func formatFleetInstallCmd(installerURL, bundle, provider, region, sku, device string, parkWriteRate int) string {
	if installerURL == "" {
		installerURL = defaultFleetInstallerURL
	}
	args := []string{
		"--fleet",
		"--join-file", "/tmp/repose-join-bundle",
	}
	if provider != "" {
		args = append(args, "--provider", shellQuote(provider))
	}
	if region != "" {
		args = append(args, "--region", shellQuote(region))
	}
	if sku != "" {
		args = append(args, "--sku", shellQuote(sku))
	}
	if device != "" {
		args = append(args, "--device", shellQuote(device))
	}
	if parkWriteRate > 0 {
		args = append(args, "--park-write-rate", strconv.Itoa(parkWriteRate))
	}
	return fmt.Sprintf("printf '%%s\\n' %s > /tmp/repose-join-bundle && chmod 600 /tmp/repose-join-bundle && curl -fsSL %s | sudo bash -s -- %s",
		shellQuote(bundle), shellQuote(installerURL), strings.Join(args, " "))
}

func optArg(flagName, val string) string {
	if val == "" {
		return ""
	}
	return flagName + val
}

// shellQuote wraps s in POSIX single quotes, escaping embedded single quotes.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
