// Command hostd runs on every repose host: it is the only program that
// touches tenants. See docs/workstreams/03-hostd.md for the design and
// docs/interfaces/grpc-hostd.md for the contract it implements.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/heracraft/repose/internal/basefetch"
	"github.com/heracraft/repose/internal/hostd/app"
	"github.com/heracraft/repose/internal/hostd/basedisk"
	"github.com/heracraft/repose/internal/hostd/baseimg"
	"github.com/heracraft/repose/internal/hostd/control"
	"github.com/heracraft/repose/internal/hostd/guest"
	"github.com/heracraft/repose/internal/hostd/localedge"
	"github.com/heracraft/repose/internal/hostd/lvm"
	"github.com/heracraft/repose/internal/hostd/register"
	"github.com/heracraft/repose/internal/hostd/selftest"
	"github.com/heracraft/repose/internal/hostd/shell"
	"github.com/heracraft/repose/internal/hostd/state"
	"github.com/heracraft/repose/internal/hostd/storeview"
	"github.com/heracraft/repose/internal/localaddr"
)

var version = "dev" // set by -ldflags at release

const usage = `usage: hostd [flags] [command]

commands:
  run            run the daemon (default)
  register       register with the join token and exit
  status         daemon status
  guests         list guests with unit states (--json for every field)
  snapshot-all   snapshot every running guest locally (--reason scheduled|manual)
  snapshot       alias: snapshot --all --reason <reason>
  drain          stop accepting placements
  undrain        accept placements again
  reconcile      re-read units and volumes; --rebuild rebuilds a lost state.db
  park           park every running guest to its encrypted image (--shutdown: from the shutdown unit)
  unpark         restore every parked guest now
  pause          stop one guest's vCPUs, its memory left resident (hostd pause <guest_id>)
  wake           resume one paused guest (hostd wake <guest_id>)
  state export   print the state as JSON (daemon running or not)
  state import   load a JSON export into an empty state.db (daemon stopped)
  audit-login    PAM hook: record an operator login
  selftest       check what this binary needs from the machine (the updater runs it first)
  version        print the version
`

func options(fs *flag.FlagSet) *app.Options {
	o := &app.Options{Version: version}
	fs.StringVar(&o.StateDir, "state", "/var/lib/repose/hostd", "state directory (cert, key, host.json, state.db)")
	fs.StringVar(&o.GuestsDir, "guests-dir", "/var/lib/repose/guests", "per-guest directories")
	fs.StringVar(&o.BuildsDir, "builds-dir", "/var/lib/repose/builds", "fragment build directories")
	fs.StringVar(&o.BaseDir, "base-dir", "/var/lib/repose/base", "platform checkouts by base_ref")
	fs.StringVar(&o.BaseRepoURL, "base-repo-url", "", "git URL to clone a missing base checkout from")
	fs.StringVar(&o.BaseSSHKey, "base-repo-ssh-key", "", "private key file for cloning --base-repo-url over SSH")
	fs.StringVar(&o.BuildUser, "build-user", "nixbuild", "unprivileged user fragment evaluation and builds run as (empty: hostd's own)")
	fs.StringVar(&o.GCRootsDir, "gcroots", "/nix/var/nix/gcroots/repose", "GC roots directory")
	fs.StringVar(&o.ImagesDir, "images-dir", baseimg.DefaultDir, "erofs base image cache, one <version>-<arch> directory per base; empty boots no erofs guests (DECISIONS I-1478)")
	fs.StringVar(&o.NixMode, "nix-mode", "on", "on: build and boot Nix guests when nix is on PATH; off: none, and a Nix guest's command answers nix_unsupported (DECISIONS I-1484)")
	// The herakraft.co name stays after the move to repose.run: this is the
	// internal host-to-api address and the name on the api's own CA-issued
	// certificate (DECISIONS I-1156).
	fs.StringVar(&o.APIAddr, "api-addr", "api.repose.herakraft.co:443", "api gRPC address")
	fs.StringVar(&o.APIServerName, "api-server-name", "", "TLS server name when it differs from the address")
	fs.StringVar(&o.APICA, "api-ca", "", "PEM bundle to trust instead of system roots (hostdev)")
	fs.StringVar(&o.PublicAPI, "public-api", basefetch.PublicAPI, "with --owned-host, the api over the ordinary internet, which names the first base image before the host has joined (DECISIONS I-2676); empty waits for the join")
	fs.StringVar(&o.TokenPath, "join-token", "/run/repose/join-token", "one-shot join token")
	fs.StringVar(&o.MetricsAddr, "metrics-addr", "", "Prometheus listen address (default: WireGuard address:9101)")
	fs.StringVar(&o.ControlSock, "control-sock", "/run/repose/hostd.sock", "operator control socket")
	fs.StringVar(&o.UpdateStateDir, "update-state", "", "repose-hostd-update's state directory on an owned host (default: /var/lib/repose/hostd-update, or <install>/update on a Mac; DECISIONS I-2063)")
	fs.BoolVar(&o.GuestdUnix, "guestd-unix", false, "reach guestd over <guest dir>/guestd.sock instead of vsock (dev)")
	fs.StringVar(&o.SnapshotDir, "snapshot-dir", "", "store snapshots under a directory instead of Blob")
	fs.BoolVar(&o.BlobAPI, "blob-api", false, "upload and download snapshots via api-grpc PresignSnapshot presigned URLs instead of Azure Blob or --snapshot-dir (DECISIONS I-2592)")
	fs.StringVar(&o.BlobURL, "blob-url", "", "Azure Blob service URL")
	fs.StringVar(&o.BlobContainer, "blob-container", "repose-snapshots", "Azure Blob container")
	fs.StringVar(&o.BlobIdentity, "blob-identity", "", "managed identity client id (empty: default credential)")
	fs.StringVar(&o.Provider, "provider", os.Getenv("HOSTD_PROVIDER"), "host provider override (aws, azure, gcp, hetzner, mac, metal); overrides DMI/SMBIOS detection (DECISIONS I-2592)")
	fs.StringVar(&o.Region, "region", os.Getenv("HOSTD_REGION"), "host region override (e.g. us-east-1); overrides optional IMDSv2 detection (DECISIONS I-2592)")
	fs.StringVar(&o.SKU, "sku", os.Getenv("HOSTD_SKU"), "host SKU override (e.g. m8i.8xlarge); overrides DMI/SMBIOS detection (DECISIONS I-2592)")
	fs.StringVar(&o.StoreExport, "store-export", storeview.Dir, "what each guest's virtiofsd shares: "+storeview.Dir+" is a per-guest view of its own closure (DECISIONS I-463); /run/repose/store-export shares the whole store as before")
	fs.StringVar(&o.VirtiofsUser, "virtiofsd-user", "virtiofsd", "user virtiofsd runs as")
	fs.StringVar(&o.GuestUser, "guest-user", "hostd", "unprivileged user the guest@ (Cloud Hypervisor) units run as")
	fs.BoolVar(&o.ClaudeLoginShare, "claude-login-share", true, "share each user's Claude Code login into all their guests (DECISIONS I-278)")
	fs.StringVar(&o.VG, "vg", "vg-guests", "volume group")
	fs.StringVar(&o.Pool, "pool", "thin", "thin pool")
	fs.IntVar(&o.MaxOps, "max-ops", 8, "concurrent guest operations")
	fs.IntVar(&o.MaxBuilds, "max-builds", 2, "concurrent builds")
	fs.IntVar(&o.FailAtStep, "fail-at-step", 0, "inject a CreateGuest failure at this step (REPOSE_HOSTD_TESTING=1 only)")
	fs.BoolVar(&o.NoWG, "no-wg", false, "accepted for one release and ignored: hostd writes host.json only and the host renders wg0.conf from it (DECISIONS I-137)")
	fs.StringVar(&o.Substituters, "substituters", "", "nix substituters for builds, space separated (default cache.nixos.org; the host module adds the overlay cache)")
	fs.StringVar(&o.LogLevel, "log-level", "info", "log level: debug, info, notice, warn, error")
	fs.DurationVar(&o.FreezeAfter, "freeze-after", time.Hour, "the freeze line: a machine resting paused this long is frozen, its memory saved to disk encrypted and its RAM given back, where the park has a key to wrap the save's key with (DECISIONS I-1818); 0 keeps every rest a pause")
	fs.StringVar(&o.ConnectorProxy, "connector-proxy", "", "the connector proxy, host:port (10.200.3.4:8446): bind each running guest's vsock port 5300 and forward its connector requests there over mutual TLS, verified against --api-ca; empty binds nothing and Hello names no connector_forward (DECISIONS I-1844)")
	fs.StringVar(&o.ConnectorProxyServerName, "connector-proxy-server-name", "", "TLS server name of the connector proxy when it differs from the address")
	fs.BoolVar(&o.PauseIdle, "pause-idle", false, "rest a guest nobody is using: its vCPUs stop and its memory stays resident, and anything that reaches the machine wakes it (DECISIONS I-818). Off until a host is measured: a plain vm.pause and vm.resume of a guest with two vhost-user devices has not been")
	fs.BoolVar(&o.Burst, "burst", false, "let a guest use cores above the base its class sells whenever the host has them: guests boot at their class ceiling and run uncapped, a busy host is shared by class weight, and a guest past its account's allowance or resting is held at its base (DECISIONS I-1126, I-1798)")
	fs.Float64Var(&o.BurstGate, "burst-gate", 0, "unused since I-1798, which shares the CPU by the guests' weights; accepted so an older host configuration still starts")
	fs.BoolVar(&o.Park.Enabled, "park", false, "park running guests to an encrypted image when the host shuts down, and restore them at the next start (DECISIONS I-652)")
	fs.StringVar(&o.Park.KeyVaultURL, "park-key-vault", "", "Key Vault URL holding the RSA key that wraps image keys")
	fs.StringVar(&o.Park.KeyName, "park-key-name", "", "name of that key")
	fs.StringVar(&o.Park.KeyFile, "park-key-file", "", "RSA private key (PEM) to wrap image keys with instead of Key Vault (staging, tests)")
	fs.UintVar(&o.Park.KeyVsockPort, "park-key-vsock", 0, "vsock port on the hypervisor's host where the launcher that holds this VM wraps and unwraps image keys, instead of Key Vault (a host the customer owns, DECISIONS I-1386)")
	fs.BoolVar(&o.Park.KeyAPI, "park-key-api", false, "wrap and unwrap guest park/freeze image keys through api-grpc over mTLS instead of Key Vault (DECISIONS I-2592)")
	fs.DurationVar(&o.ReadyTimeout, "ready-timeout", 0, "how long a starting guest has to say Ready before the start fails; 0 is 60s, the Azure hosts' figure, and the Mac appliance sets minutes (DECISIONS I-1376: a guest's first boot there said Ready at 70s)")
	fs.DurationVar(&o.PathsTimeout, "paths-timeout", 0, "how long the registration of a guest's store paths has before the start fails; 0 is 3m (DECISIONS I-1408)")
	fs.DurationVar(&o.SetupTimeout, "setup-timeout", 0, "how long a guest's project set-up has before the start fails; 0 is 3m (DECISIONS I-1408)")
	fs.DurationVar(&o.Park.Deadline, "park-deadline", 240*time.Second, "longest a park of all guests may take; with the write rate it is how much guest memory a host restart can save")
	fs.Uint64Var(&o.Park.WriteRateMBs, "park-write-rate", 100, "MB/s the snapshots are assumed to write guest memory at, until this park's first finished one shows the real rate; measure the disk the guest thin pool is on (a scratch thin volume, dd oflag=direct)")
	fs.DurationVar(&o.Park.RestoreTimeout, "park-restore-timeout", 180*time.Second, "longest one restore's surroundings may take at the next start; the image's own read is added from the write rate")
	fs.StringVar(&o.CPUReset, "cpu-reset", "auto", "take each CPU offline and back after a guest's hypervisor exits: auto (on under Apple's Virtualization framework, where a powered-off guest leaves CPUs busy on the Mac; DECISIONS I-1578), on or off")
	fs.BoolVar(&o.OwnedHost, "owned-host", false, "this host is its user's own (the Mac appliance, an x86 machine from ops/install-host-x86.sh): every guest boots with the host's placeable memory and its vCPUs (I-1640) whatever class the api sends, guests share the host, free page reporting is on, and guests.slice keeps only the owned reserve back (DECISIONS I-1626, I-1628)")
	fs.BoolVar(&o.OwnedGuestTHP, "owned-guest-thp", true, "with --owned-host, keep 2 MiB pages for guest RAM (I-1574); false boots it as 4 KiB pages that can be swapped to zram, unusably slow on the Mac appliance and not measured on x86 (DECISIONS I-1650)")
	fs.UintVar(&o.OwnedMaxVCPUs, "owned-max-vcpus", 0, "with --owned-host, the most vCPUs the running guests may hold together; 0 is no bound, and free memory decides how many run (DECISIONS I-2821)")
	fs.UintVar(&o.OwnedVCPUs, "owned-vcpus", 0, "with --owned-host, the vCPUs every guest boots with; 0 is the rule: under a hypervisor one per physical core, from two to four; every vCPU on bare metal; more than the host has is taken as the host's (DECISIONS I-2821)")
	fs.IntVar(&o.LocalEdgePort, "local-edge-port", localaddr.DefaultPort, "with --owned-host, TCP port to bind on private LAN/VPN interfaces for direct SSH (0 disables; DECISIONS I-3041)")
	fs.DurationVar(&o.LocalEdgeOfflineGrace, "local-edge-offline-grace", localedge.DefaultOfflineGrace, "with --owned-host, how long direct LAN/VPN SSH keeps accepting unexpired certs while api is unreachable before failing closed (DECISIONS I-3041)")
	fs.BoolVar(&o.Park.FreePageReporting, "free-page-reporting", false, "start guests with a balloon that returns freed pages to the host")
	fs.BoolVar(&o.Park.ScheduledEvents, "scheduled-events", false, "park guests on Azure Scheduled Events reboot notices and approve them")
	fs.StringVar(&o.Park.VMName, "vm-name", "", "this VM's name in Scheduled Events (default: hostname)")
	platformFlags(fs, o)
	return o
}

func main() {
	fs := flag.NewFlagSet("hostd", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage); fs.PrintDefaults() }
	o := options(fs)
	// Flags may come before or after the command word. Global flags after
	// the command word (`hostd register --state ...`) are still global;
	// anything the global set does not know (`reconcile --rebuild`,
	// `snapshot-all --reason`) belongs to the subcommand.
	args := os.Args[1:]
	cmd := "run"
	if len(args) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	global, sub := splitArgs(fs, args)
	if err := fs.Parse(global); err != nil {
		os.Exit(2)
	}
	if cmd == "run" && len(sub) > 0 && sub[0][0] != '-' {
		cmd, sub = sub[0], sub[1:]
	}
	os.Exit(dispatch(cmd, sub, o))
}

// splitArgs separates the flags fs defines (with their values) from
// everything else, which is the subcommand's to parse. It stops at "--".
func splitArgs(fs *flag.FlagSet, args []string) (global, sub []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			sub = append(sub, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			sub = append(sub, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		hasValue := false
		if eq := strings.Index(name, "="); eq >= 0 {
			name, hasValue = name[:eq], true
		}
		f := fs.Lookup(name)
		if f == nil {
			sub = append(sub, a)
			continue
		}
		global = append(global, a)
		if hasValue {
			continue
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			global = append(global, args[i+1])
			i++
		}
	}
	return global, sub
}

func dispatch(cmd string, args []string, o *app.Options) int {
	log := app.Logger(o.LogLevel)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cc := control.NewClient(o.ControlSock)
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "hostd:", err)
		return 1
	}
	switch cmd {
	case "version":
		fmt.Println("hostd", version)
		return 0
	case "selftest":
		// DECISIONS I-2063: the updater runs the new binary's selftest
		// before it replaces the running one; exit 1 refuses the update.
		exe, _ := os.Executable()
		cs := selftest.Run(selftest.Env{GOOS: runtime.GOOS, ExeDir: filepath.Dir(exe)})
		for _, c := range cs {
			if c.Err != nil {
				fmt.Printf("missing %s: %v\n", c.Name, c.Err)
			}
		}
		if len(selftest.Failed(cs)) > 0 {
			return 1
		}
		fmt.Printf("selftest ok: %d checks\n", len(cs))
		return 0
	case "base-disk":
		// The unit repose-base-<image> (DECISIONS I-2678), never typed.
		if len(args) != 1 {
			return fail(errors.New("base-disk <directory>"))
		}
		if err := basedisk.Serve(ctx, args[0], log); err != nil && ctx.Err() == nil {
			return fail(err)
		}
		return 0
	case "run":
		if err := app.Run(ctx, *o, log); err != nil {
			if errors.Is(err, register.ErrTokenUsed) {
				return register.ExitTokenUsed
			}
			if errors.Is(err, state.ErrLocked) {
				fmt.Fprintln(os.Stderr, "hostd already running")
				return 1
			}
			return fail(err)
		}
		return 0
	case "register":
		r := shell.Exec{}
		if _, err := app.EnsureIdentity(ctx, *o, log, r, &lvm.Real{VG: o.VG, Pool: o.Pool, R: r}); err != nil {
			if errors.Is(err, register.ErrTokenUsed) {
				return register.ExitTokenUsed
			}
			return fail(err)
		}
		return 0
	case "status":
		s, err := cc.Status(ctx)
		if err != nil {
			return fail(err)
		}
		return printJSON(s)
	case "guests":
		gfs := flag.NewFlagSet(cmd, flag.ExitOnError)
		asJSON := gfs.Bool("json", false, "print the guests as JSON, with each one's interrupted mark (DECISIONS I-645) and resting mark (I-818)")
		if err := gfs.Parse(args); err != nil {
			return 2
		}
		gs, err := cc.Guests(ctx)
		if err != nil {
			return fail(err)
		}
		if *asJSON {
			if gs == nil {
				gs = []guest.Status{}
			}
			return printJSON(gs)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 8, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "GUEST\tPROJECT\tCLASS\tSTATE\tIP\tUNIT\tVIRTIOFSD\tSTORE\tGUESTD\tREASON")
		for _, g := range gs {
			gd := "down"
			if g.GuestdOK {
				gd = "ok"
			}
			store := g.Store
			if store == "" {
				store = "-"
			}
			// Resting is a marker on a running guest, not a state of its
			// own (DECISIONS I-818, I-1818), so its tier reads in the state cell.
			st := g.State
			if g.Resting {
				if g.RestingTier != "" {
					st += " (" + g.RestingTier + ")"
				} else {
					st += " (resting)"
				}
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", g.GuestID, g.ProjectID, g.Class, st, g.IP, g.Unit, g.Virtiofsd, store, gd, g.Reason)
		}
		return failIf(tw.Flush())
	case "snapshot-all", "snapshot":
		sfs := flag.NewFlagSet(cmd, flag.ExitOnError)
		reason := sfs.String("reason", "manual", "scheduled|manual")
		all := sfs.Bool("all", cmd == "snapshot-all", "every running guest")
		if err := sfs.Parse(args); err != nil {
			return 2
		}
		if !*all {
			return fail(errors.New("snapshot needs --all; single-guest snapshots come from the api"))
		}
		ids, err := cc.SnapshotAll(ctx, *reason)
		if err != nil {
			return fail(err)
		}
		fmt.Printf("queued %d snapshot(s): %v\n", len(ids), ids)
		return 0
	case "drain":
		return failIf(cc.Drain(ctx, true))
	case "undrain":
		return failIf(cc.Drain(ctx, false))
	case "reconcile":
		rfs := flag.NewFlagSet(cmd, flag.ExitOnError)
		rebuild := rfs.Bool("rebuild", false, "rebuild a lost state.db from guest directories, volumes and units")
		fromAPI := rfs.Bool("from-api", false, "same as --rebuild; the api reconciles from the Hello that follows")
		if err := rfs.Parse(args); err != nil {
			return 2
		}
		ids, err := cc.Reconcile(ctx, *rebuild || *fromAPI)
		if err != nil {
			return fail(err)
		}
		if len(ids) > 0 {
			fmt.Printf("rebuilt %d guest(s): %v\n", len(ids), ids)
		}
		fmt.Println("reconciled")
		return 0
	case "state":
		if len(args) == 0 {
			return fail(errors.New("state export|import <file>"))
		}
		switch args[0] {
		case "export":
			if err := cc.ExportState(ctx, os.Stdout); err == nil {
				return 0
			} else if !errors.Is(err, control.ErrNotRunning) {
				return fail(err)
			}
			st, err := state.Open(filepath.Join(o.StateDir, "state.db"))
			if err != nil {
				return fail(err)
			}
			defer func() { _ = st.Close() }() // read only
			return failIf(st.Export(os.Stdout))
		case "import":
			if len(args) < 2 {
				return fail(errors.New("state import <file>"))
			}
			var r io.Reader = os.Stdin
			if args[1] != "-" {
				f, err := os.Open(args[1])
				if err != nil {
					return fail(err)
				}
				defer func() { _ = f.Close() }() // read only
				r = f
			}
			st, err := state.Open(filepath.Join(o.StateDir, "state.db"))
			if err != nil {
				return fail(err)
			}
			defer func() { _ = st.Close() }() // Import reported its own error
			return failIf(st.Import(r))
		}
		return fail(errors.New("state export|import <file>"))
	case "park", "unpark":
		var res []guest.ParkResult
		var err error
		if cmd == "park" {
			ffs := flag.NewFlagSet(cmd, flag.ExitOnError)
			shutdown := ffs.Bool("shutdown", false, "the host is shutting down (repose-guest-park.service); quiet when the park is off")
			if err := ffs.Parse(args); err != nil {
				return 2
			}
			reason := guest.ParkOperator
			if *shutdown {
				// The unit's ExecStop also runs when a switch restarts or
				// removes it; only a host on its way down parks.
				if !systemStopping(ctx) {
					fmt.Println("the system is not shutting down; nothing parked")
					return 0
				}
				reason = guest.ParkShutdown
			}
			res, err = cc.Park(ctx, reason)
		} else {
			res, err = cc.Unpark(ctx)
		}
		if err != nil {
			return fail(err)
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 8, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "GUEST\tOUTCOME\tMS\tIMAGE\tREASON")
		for _, r := range res {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\n", r.GuestID, r.Outcome, r.Ms, r.ImageBytes, r.Reason)
		}
		return failIf(tw.Flush())
	case "pause", "wake":
		if len(args) == 0 {
			return fail(errors.New("hostd " + cmd + " <guest_id>"))
		}
		if cmd == "pause" {
			res, err := cc.Pause(ctx, args[0], "operator")
			if err != nil {
				return fail(err)
			}
			if !res.GetPaused() {
				fmt.Printf("not paused: %s\n", res.GetWhyNot())
				return 0
			}
			fmt.Println("paused")
			return 0
		}
		res, err := cc.Wake(ctx, args[0], "operator")
		if err != nil {
			return fail(err)
		}
		if !res.GetWasResting() {
			fmt.Println("already running")
			return 0
		}
		fmt.Printf("woken in %d ms\n", res.GetWakeMs())
		return 0
	case "audit-login":
		hostID := ""
		if id, err := register.Load(o.StateDir); err == nil {
			hostID = id.Host.HostID
		}
		app.AuditLogin(log, hostID, o.ControlSock)
		return 0
	case "info":
		r := shell.Exec{}
		return printJSON(app.CollectHostInfo(ctx, *o, r, &lvm.Real{VG: o.VG, Pool: o.Pool, R: r}))
	}
	fmt.Fprint(os.Stderr, usage)
	return 2
}

// systemStopping reports whether systemd is taking the system down.
func systemStopping(ctx context.Context) bool {
	out, _ := exec.CommandContext(ctx, "systemctl", "is-system-running").Output() // non-zero for every state but running
	return strings.TrimSpace(string(out)) == "stopping"
}

func printJSON(v any) int {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return failIf(enc.Encode(v))
}

func failIf(err error) int {
	if err != nil {
		fmt.Fprintln(os.Stderr, "hostd:", err)
		return 1
	}
	return 0
}
