{
  description = "repose: hosts, edge, guest base, agent overlay, dev shell";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
    # The host kernel alone, pinned away from `nixpkgs` until that channel
    # carries the CVE-2026-99999 fix (DECISIONS I-778). A guest reaches the
    # host kernel's IPv4 output path through its own tap, so an unpatched
    # host kernel is a guest-to-host escape; `nixos-unstable` is at 6.18.56
    # and the backport (6785011f8b16) is in 6.18.57. This is
    # `nixos-unstable-small` at 2026-10-17, by rev so it cannot drift, and
    # it is a Hydra channel so the kernel comes from the cache.
    #
    # Delete this input, and `repose.host.kernelPackages` with it, once
    # `nixpkgs` is at 6.18.57 or later. `nix/hosts/kernel.nix` asserts the
    # version, so removing it early fails the build rather than quietly
    # shipping the vulnerable kernel.
    nixpkgs-host-kernel.url = "github:NixOS/nixpkgs/f0b687e10c0c5b2f199ca57127071ef922c0f92d";
    # The Go toolchain alone, pinned away from `nixpkgs` (DECISIONS I-1922):
    # `nixpkgs` has go 1.26.7, and 1.26.9 to 1.26.11 fix 13 standard-library
    # vulnerabilities govulncheck finds in the code (net/http, crypto/tls,
    # crypto/x509, html/template, net/textproto). The gateway faces the
    # internet. This is `nixos-unstable` at 2026-12-01, by rev, so Go comes
    # from the cache and nothing else moves. Every Go binary and the dev
    # shell build with it; `nix/packages.nix` asserts the version.
    #
    # Delete this input once `nixpkgs` carries go 1.26.11 or later.
    nixpkgs-go.url = "github:NixOS/nixpkgs/c555305170f8bdcc9d420912c04cdf3d6d61d08c";
    # The kexec installer image's modules. nixos-anywhere with no
    # `--kexec` makes the *target* download a fixed upstream tarball from
    # this project's nixos-25.05 release, so the image that installs every
    # repose machine was neither built nor pinned by us. `nix/installer`
    # builds it here instead, on the host kernel pin and without the
    # MAC-matching network restore that hung host-02's install for 17
    # hours. Only `nixosModules.kexec-installer` is used, so this input's
    # own nixpkgs pins follow ours and nothing is built from theirs.
    nixos-images = {
      url = "github:nix-community/nixos-images";
      inputs.nixos-unstable.follows = "nixpkgs";
      inputs.nixos-stable.follows = "nixpkgs";
    };
    home-manager = {
      url = "github:nix-community/home-manager";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    microvm = {
      url = "github:microvm-nix/microvm.nix";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    # At 2026-11-10 or later: the Mac appliance image is disko's image
    # builder (I-1376), and before disko's 2026-10-19 fix it handed
    # nixpkgs's vmTools a module tree as the kernel, which this nixpkgs
    # refuses ("the `kernel` argument has no `target` attribute"). The
    # bump was shown inert for every host and the edge by evaluating one
    # tree with `--override-input disko <old rev>` and walking the
    # derivations to the leaves that differ (only the version stamps);
    # I-1376 has the method, which is the one to repeat for the next bump.
    disko = {
      url = "github:nix-community/disko";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    # The prebuilt nix-index database the guest's command-not-found and
    # nix-locate read (DECISIONS I-219): the index is a fixed-output fetch,
    # so a lookup in the guest never touches the network.
    nix-index-database = {
      url = "github:nix-community/nix-index-database";
      inputs.nixpkgs.follows = "nixpkgs";
    };
    # The user fragment for `guestSystem`. The placeholder keeps the lock
    # file valid; hostd overrides it per Build with
    # `--override-input fragment path:/var/lib/repose/builds/<rev>`
    # (docs/interfaces/nix-build-contract.md, DECISIONS I-28).
    fragment = {
      url = "path:./guest/fragment-placeholder";
      flake = false;
    };
  };

  outputs = { self, nixpkgs, nixpkgs-host-kernel, nixpkgs-go, home-manager, microvm, disko, nix-index-database, nixos-images, fragment }:
    let
      lib = nixpkgs.lib;
      overlay = import ./overlay/agents;

      # The platform base version: the revision of this repository. The api's
      # base_versions row and /etc/repose/base-version carry the same string.
      baseVersion = self.shortRev or self.dirtyShortRev or "dirty";

      # The two architectures a repose host runs on (DECISIONS I-1374):
      # x86_64 for the Azure hosts and any x86 box a user brings, aarch64
      # for an arm64 Linux host (it was design 1's Mac appliance). Every
      # per-architecture value below is a function of the system, built
      # once per entry here, so a guest base, a runner, a host system and
      # an installer exist for both and nothing is spelled twice. The
      # VM tests stay x86_64: they need KVM of the builder's own
      # architecture, and woker-1 is an x86 box with no binfmt.
      systems = [ "x86_64-linux" "aarch64-linux" ];

      perSystem = system: rec {
        pkgs = import nixpkgs {
          inherit system;
          overlays = [ overlay ];
          config.allowUnfreePredicate = pkg: builtins.elem (lib.getName pkg) (import ./guest/unfree-allowlist.nix);
        };

        # Every Go binary in the repository (guestd, repose-hook, hostd,
        # hostdev), built from the repository root one level above this flake.
        # From `./nix` alone the parent is not in the flake source, so build with
        # `nix build '.?dir=nix#hostd'` from the repository root.
        go = (import nixpkgs-go { inherit system; }).go_1_26;
        goPkgs = import ./packages.nix { inherit pkgs lib go; version = baseVersion; };
        guestd = goPkgs.guestd;
        reposeHook = goPkgs.repose-hook;

        mkGuestRunner = import ./guest/microvm.nix {
          inherit nixpkgs home-manager microvm system overlay self;
        };
        composeGuest = import ./guest/compose.nix { inherit mkGuestRunner; };

        # The host kernel from its own pin (I-778), not from `nixpkgs`. Shared
        # by the hosts and by the kexec installer they are installed through,
        # so a driver behaves the same way during the install as it does on
        # the installed machine. One pin, read per architecture: the rev is
        # the same for both, so the 6.18.57 assertion in nix/hosts/kernel.nix
        # holds on aarch64 as on x86 (I-1374).
        #
        # nix/hosts/kernel.nix's note on aarch64 is design 1's: nested
        # guests on its Apple silicon appliance hung on 7.0.0-43. The
        # appliance is gone (I-1776), so the note no longer holds the pin.
        hostKernelPackages = (import nixpkgs-host-kernel { inherit system; }).linuxPackages;

        hostModules = [
          disko.nixosModules.disko
          ./hosts
          { repose.host.hostdPackage = goPkgs.hostd; }
          # In hostModules so the host VM tests boot the kernel the hosts run.
          { repose.host.kernelPackages = hostKernelPackages; }
        ];
        mkHost = { hostName, provider ? "azure", modules ? [ ] }:
          lib.nixosSystem {
            inherit system;
            specialArgs = { inherit self; };
            modules = hostModules ++ [ { repose.host = { inherit hostName provider; }; } ] ++ modules;
          };

        # The kexec installer every machine is installed through
        # (`nix/installer`). Not a target of nixos-anywhere: it is the
        # system nixos-anywhere kexecs *into*, handed to it as `--kexec
        # packages.kexec-installer`'s tarball (infra/azure/modules/
        # nixos_anywhere). One image per architecture for every machine,
        # because the defect it exists to fix is in the provider's NIC
        # shape and not in anything a particular host does.
        installer = lib.nixosSystem {
          inherit system;
          modules = [
            nixos-images.nixosModules.kexec-installer
            ./installer
            { repose.installer.kernelPackages = hostKernelPackages; }
          ];
        };

        # What hostd evaluates for a Build (docs/interfaces/nix-build-contract.md):
        # the base plus the fragment at "${fragment}/fragment.nix" (and the
        # personal layer at "${fragment}/personal.nix" when present) applied to
        # dev. `config.system.build.toplevel` is the system closure; the class
        # is not baked in (DECISIONS I-34, I-43).
        guestSystem = (composeGuest {
          fragmentPath = "${fragment}/fragment.nix";
          # The account's personal layer, when hostd wrote one beside the
          # fragment (Build.personal, DECISIONS I-490). hostd looks for the
          # string personal.nix in this file to know a base reads it.
          personalPath =
            if builtins.pathExists "${fragment}/personal.nix"
            then "${fragment}/personal.nix"
            else null;
          inherit guestd;
          # The label hostd writes next to the fragment (Build.base_version,
          # DECISIONS I-118): under `--override-input fragment` this flake
          # has no shortRev, so the stamp would read "dirty" for every guest.
          baseVersion =
            if builtins.pathExists "${fragment}/base-version"
            then lib.removeSuffix "\n" (builtins.readFile "${fragment}/base-version")
            else baseVersion;
          hook = reposeHook;
        }).guestSystem;

        # A runner with an empty fragment: what `nix build .#guest-runner`
        # produces and what the local Cloud Hypervisor boot test uses.
        guestRunner = mkGuestRunner {
          inherit guestd;
          hook = reposeHook;
          baseVersion = baseVersion;
          class = "large";
        };

        packages = {
          inherit (goPkgs) guestd repose-hook hostd hostdev api repose-admin repose gateway;
          # Workstream 01's stand-in, kept for the host VM tests.
          hostd-stub = pkgs.callPackage ./hosts/hostd-stub.nix { };
          # The kexec installer's tarball: a directory holding
          # repose-kexec-installer-<system>.tar.gz (the name is ours, set
          # by `system.kexec-installer.name` in nix/installer, so a path on
          # an operator's disk says whose image it is). nixos-anywhere's
          # `--kexec` wants the file, not the directory, and picks its
          # decompression from the name's extension, so the path infra
          # passes ends in that filename.
          kexec-installer = installer.config.system.build.kexecInstallerTarball;
          guest-runner = guestRunner;
          guest-system = guestRunner.toplevel;
          claude-code = pkgs.reposeAgents.claude-code;
          opencode = pkgs.reposeAgents.opencode;
          codex = pkgs.reposeAgents.codex;
          gemini-cli = pkgs.reposeAgents.gemini-cli;
          pi-coding-agent = pkgs.reposeAgents.pi-coding-agent;
          herdr = pkgs.reposeHerdr;
          playwright-mcp = pkgs.reposeMcp.playwright-mcp;
          chrome-devtools-mcp = pkgs.reposeMcp.chrome-devtools-mcp;
          default = guestRunner;
        };


        # The base closure must stay under 7 GiB (02 §7, raised from 6 by
        # DECISIONS I-1056): every host's store grows by it, and every
        # first boot registers its metadata. The margin is the point --
        # `main` sat 4 MiB under the old number, where any agent bump
        # failed the base build. The same limit on both architectures
        # (I-1374): an aarch64 host's store is the Mac's own disk.
        guestClosureSize = pkgs.runCommand "guest-closure-size" {
          closureInfo = pkgs.closureInfo { rootPaths = [ packages.guest-system ]; };
        } ''
          size=$(cut -f2 $closureInfo/total-nar-size 2>/dev/null || true)
          [ -n "$size" ] || size=$(cat $closureInfo/total-nar-size)
          limit=$((7 * 1024 * 1024 * 1024))
          echo "guest system closure (${system}): $size bytes (limit $limit)"
          if [ "$size" -gt "$limit" ]; then
            echo "over the limit printed above; largest paths:" >&2
            # closureInfo's registration is one record per path: the path,
            # its hash, its NAR size, its deriver, then the number of
            # references and that many lines. The sizes add up to
            # total-nar-size, so the largest records are the paths to cut.
            # It used to print the heading and exit, which named the
            # problem and nothing to do about it (2026-10-15).
            awk '{ p = $0; getline h; getline s; getline d; getline n; for (i = 0; i < n; i++) getline r; print s "\t" p }' \
              "$closureInfo/registration" | sort -rn | head -20 |
              awk -F'\t' '{ printf "  %8.1f MB  %s\n", $1 / 1048576, $2 }' >&2
            exit 1
          fi
          echo "$size" > $out
        '';

        devShells = {
          default = pkgs.mkShell {
            packages = (import ./guest/base/tool-list.nix pkgs) ++ (with pkgs; [
              reposeAgents.claude-code reposeAgents.opencode
              go gopls golangci-lint buf protoc-gen-go protoc-gen-go-grpc
              opentofu azure-cli just nixos-anywhere nixos-rebuild
              postgresql_16 sqlc wireguard-tools
              # Observability (docs/workstreams/10-observability.md): promtool
              # checks and tests ops/alerts.yaml, python3 generates and
              # validates the dashboards, docker compose runs the local stack.
              prometheus.cli python3 docker-compose
            ]);
          };

          # `nix develop ./nix#infra`. tfsec runs the policies in
          # infra/policy/tfsec; it is here rather than in the default shell
          # because only workstream 11 needs it.
          # docs/workstreams/11-infra-opentofu.md §7.
          infra = pkgs.mkShell {
            packages = with pkgs; [
              opentofu azure-cli tfsec just jq nixos-anywhere wireguard-tools
              scaleway-cli # ops/dev/macmini, docs/research/mac-mini-nested-kvm.md
            ];
          };
        };
      };

      forAllSystems = f: lib.genAttrs systems (system: f (perSystem system));

      # The x86_64 bindings, by their old names: the hosts, the edge and
      # every VM test below are x86_64 and read them as before.
      system = "x86_64-linux";
      x86 = perSystem system;
      aarch64 = perSystem "aarch64-linux";
      inherit (x86) pkgs goPkgs guestd reposeHook mkGuestRunner composeGuest hostModules mkHost hostKernelPackages;

      # The fragment pipeline's checks: every example fragment composes and
      # builds, and the contract's refusals refuse (nix/guest/checks.nix).
      fragmentChecks = import ./guest/checks.nix {
        inherit pkgs lib composeGuest guestd baseVersion;
        hook = reposeHook;
        examplesDir = ../docs/features/config-examples;
      };

      guestTests = import ./guest/tests {
        inherit pkgs lib baseVersion;
        guestBase = self.nixosModules.guestBase;
        inherit guestd reposeHook;
        nixpkgsSource = nixpkgs.outPath;
        homeManagerModule = home-manager.nixosModules.home-manager;
      };

      hostChecks = import ./hosts/tests {
        inherit pkgs nixpkgs disko hostModules;
        # host-services registers against a real hostdev (DECISIONS I-17).
        hostdev = goPkgs.hostdev;
      };
      # The edge's hub rules with real packets: two host peers, the
      # control plane and the monitoring peer on a real WireGuard hub
      # (nix/edge/tests, DECISIONS I-1368, I-1382).
      edgeChecks = import ./edge/tests {
        inherit pkgs disko;
        edgeModule = ./edge;
        gateway = goPkgs.gateway;
      };
    in {
      overlays.agents = overlay;

      # Hosts: nixos-anywhere targets. docs/workstreams/01-host-nixos.md.
      # `host` is the generic configuration; named hosts are instances of
      # lib.mkHost with their own hostName.
      nixosConfigurations.host = mkHost { hostName = "repose-host"; };
      nixosConfigurations.host-bench = mkHost { hostName = "host-bench"; };
      # Production hosts by name (infra `host_flake_attrs`); each names what
      # differs from `host`: today the api address, its CA and the Blob
      # account (DECISIONS I-40).
      nixosConfigurations.host-01 = mkHost { hostName = "host-01"; modules = [ ./hosts/host-01.nix ]; };
      nixosConfigurations.host-02 = mkHost { hostName = "host-02"; modules = [ ./hosts/host-02.nix ]; };
      # The first AMD host (DECISIONS I-1894), not yet created: the owner's
      # apply adds it (docs/ops/RUNBOOK.md, "Adding an AMD host").
      nixosConfigurations.host-03 = mkHost { hostName = "host-03"; modules = [ ./hosts/host-03.nix ]; };
      # The staging host (infra/README.md, "Staging"): the same configuration
      # pointed at `hostdev` instead of the api, because staging has no
      # control plane (DECISIONS I-642).
      nixosConfigurations.host-stg-01 = mkHost { hostName = "host-stg-01"; modules = [ ./hosts/host-stg-01.nix ]; };

      # The generic host on aarch64 (DECISIONS I-1374): the same modules
      # as `host`, with no provider, because Azure has no aarch64 size a
      # repose host may run on (DESIGN §4). Design 1's Mac appliance, the
      # one aarch64 host built on this, is gone (I-1776).
      # `nix build ./nix#nixosConfigurations.host-aarch64.config.system.build.toplevel`
      # on an aarch64 builder is the host half of the item's evidence.
      nixosConfigurations.host-aarch64 = aarch64.mkHost { hostName = "repose-host"; provider = "none"; };

      # The kexec installer every machine above is installed through
      # (`nix/installer`), and the edge with them; one per architecture
      # (perSystem.installer says why it exists at all).
      nixosConfigurations.installer = x86.installer;
      nixosConfigurations.installer-aarch64 = aarch64.installer;

      # Edge: gateway + WireGuard hub. docs/workstreams/06-gateway-edge.md
      # The production values (operator addresses, the control plane's
      # WireGuard peer) are ./edge/edge-01.nix; the attribute keeps the name
      # `edge` because infra's installer keys its re-install trigger on it
      # (DECISIONS I-92).
      nixosConfigurations.edge = lib.nixosSystem {
        inherit system;
        specialArgs = { inherit self; };
        modules = [ disko.nixosModules.disko ./edge ./edge/azure.nix ./edge/edge-01.nix { repose.edge.gatewayPackage = goPkgs.gateway; } ];
      };

      # AWS Nitro edge (DECISIONS I-2593): same gateway, WireGuard hub, and
      # nftables ruleset as `edge`, with AWS ENA/NVMe initrd modules and UEFI
      # systemd-boot.
      nixosConfigurations.edge-aws = lib.nixosSystem {
        inherit system;
        specialArgs = { inherit self; };
        modules = [ disko.nixosModules.disko ./edge ./edge/aws.nix ./edge/edge-aws-01.nix { repose.edge.gatewayPackage = goPkgs.gateway; } ];
      };

      # Guest base as a module, and the function hostd's build step calls with
      # a user fragment to produce a runner. docs/workstreams/02-guest-base.md
      # and docs/workstreams/12-nix-config-pipeline.md
      nixosModules.guestBase = { pkgs, ... }: {
        imports = [ ./guest/base ];
        # What lib.nixosSystem sets for the runner, for users of the module
        # outside it (the VM tests): `nixpkgs` in the guest's registry is
        # this flake's nixpkgs (DECISIONS I-218).
        nixpkgs.flake.source = lib.mkDefault nixpkgs.outPath;
        # The same nixpkgs as a locked github: input for the global
        # registry (DECISIONS I-531).
        repose.nixpkgsLocked = lib.mkDefault { inherit (nixpkgs) rev narHash lastModified; };
        # The index for the architecture the module is evaluated on, so
        # one module serves both (I-1374).
        repose.nixIndexPackage = lib.mkDefault nix-index-database.packages.${pkgs.stdenv.hostPlatform.system}.nix-index-with-small-db;
        repose.baseVersion = lib.mkDefault baseVersion;
        repose.guestd.package = lib.mkDefault (perSystem pkgs.stdenv.hostPlatform.system).guestd;
        repose.hookPackage = lib.mkDefault (perSystem pkgs.stdenv.hostPlatform.system).reposeHook;
      };

      lib = {
        # The x86_64 functions under their old names; `forSystem
        # "<system>"` has the same set for the other architecture.
        inherit mkGuestRunner mkHost baseVersion composeGuest;
        # Name used by the scaffold; same function.
        mkGuest = mkGuestRunner;
        forSystem = perSystem;
        inherit systems;
      };

      # What hostd evaluates for a Build (docs/interfaces/nix-build-contract.md),
      # per architecture (I-1374): hostd on an aarch64 host evaluates
      # `guestSystems.aarch64-linux`, since a flake cannot read the
      # builder's own system and the one baked into `guestSystem` is x86_64.
      # `guestSystem` stays the x86_64 one, byte for byte: every base
      # revision an x86 host may still build names it, and so does every
      # hostd release before this one.
      guestSystems = lib.genAttrs systems (system: (perSystem system).guestSystem);
      guestSystem = self.guestSystems.x86_64-linux;

      packages = forAllSystems (s: s.packages);

      # NixOS VM tests for the host (nix/hosts/tests) and the guest
      # (nix/guest/tests). They need KVM on the builder: `system-features =
      # kvm` in nix.conf.
      checks.${system} = hostChecks // guestTests // fragmentChecks // edgeChecks // {
        # An owned host keeps its snapshots on its own disk and carries no
        # bucket credentials (DECISIONS I-1372). Reads the two configurations'
        # assertions and the hostd unit's argv, so it builds no system.
        owned-host-keeps-snapshots-local =
          let
            owned = (mkHost {
              hostName = "mac-check";
              provider = "none";
              modules = [{ repose.host.owned = true; }];
            }).config;
            withBucket = (mkHost {
              hostName = "mac-check";
              provider = "none";
              modules = [{
                repose.host.owned = true;
                repose.host.snapshots.blobUrl = "https://example.blob.core.windows.net";
              }];
            }).config;
            failed = cfg: lib.filter (a: !a.assertion) cfg.assertions;
            argv = owned.systemd.services.hostd.serviceConfig.ExecStart;
          in
          pkgs.runCommand "owned-host-keeps-snapshots-local"
            {
              ownedFailures = toString (lib.length (failed owned));
              bucketFailures = builtins.concatStringsSep "\n" (map (a: a.message) (failed withBucket));
              hostdArgv = builtins.unsafeDiscardStringContext argv;
            } ''
            fail() { echo "$1" >&2; exit 1; }
            [ "$ownedFailures" = 0 ] || fail "an owned host with no bucket should evaluate, got $ownedFailures failed assertions"
            echo "$bucketFailures" | grep -q 'I-1372' || fail "an owned host given a blobUrl is accepted: $bucketFailures"
            case "$hostdArgv" in
              *--snapshot-dir\ /var/lib/repose/snapshots*) ;;
              *) fail "hostd on an owned host does not write snapshots to its own disk: $hostdArgv" ;;
            esac
            echo ok > $out
          '';
        # The edge ruleset's snapshot (DECISIONS I-1368): the production
        # edge's rendered nftables rules, comments and blank lines out,
        # against nix/edge/tests/ruleset.golden. A change to nix/edge is
        # a change to this file, made on purpose with
        # `just edge-ruleset-golden`; a change nobody meant fails here
        # with the diff.
        edge-ruleset-snapshot =
          let
            edgeRules = builtins.unsafeDiscardStringContext
              self.nixosConfigurations.edge.config.networking.nftables.ruleset;
          in
          pkgs.runCommand "edge-ruleset-snapshot"
            {
              rendered = pkgs.writeText "edge-nftables.conf" edgeRules;
              golden = ./edge/tests/ruleset.golden;
            } ''
            grep -v '^[[:space:]]*#' "$rendered" | sed '/^[[:space:]]*$/d' > rendered.rules
            if ! diff -u "$golden" rendered.rules; then
              echo "the edge ruleset differs from nix/edge/tests/ruleset.golden; if the change is meant, run: just edge-ruleset-golden" >&2
              exit 1
            fi
            echo ok > $out
          '';
        # AWS edge parity check (DECISIONS I-2593): edge-aws matches Azure
        # edge's nftables ruleset line-for-line except that public :2222 IP
        # filtering is delegated to AWS sg-edge (excluding wg0, with SSH kept
        # strictly key-only for root), uses UEFI systemd-boot and AWS Nitro
        # initrd modules (ena, nvme), and carries zero Azure Hyper-V/mana
        # drivers.
        edge-aws-ruleset-snapshot =
          let
            edgeAwsCfg = self.nixosConfigurations.edge-aws.config;
            edgeAwsRules = builtins.unsafeDiscardStringContext edgeAwsCfg.networking.nftables.ruleset;
            initrdMods = lib.concatStringsSep " " edgeAwsCfg.boot.initrd.kernelModules;
            availMods = lib.concatStringsSep " " edgeAwsCfg.boot.initrd.availableKernelModules;
            blacklisted = lib.concatStringsSep " " edgeAwsCfg.boot.blacklistedKernelModules;
            systemdBoot = if edgeAwsCfg.boot.loader.systemd-boot.enable then "1" else "0";
            permitRootLogin = edgeAwsCfg.services.openssh.settings.PermitRootLogin;
            passwordAuth = if edgeAwsCfg.services.openssh.settings.PasswordAuthentication then "1" else "0";
            allowUsers = lib.concatStringsSep " " edgeAwsCfg.services.openssh.settings.AllowUsers;
          in
          pkgs.runCommand "edge-aws-ruleset-snapshot"
            {
              rendered = pkgs.writeText "edge-aws-nftables.conf" edgeAwsRules;
              golden = ./edge/tests/ruleset.golden;
              inherit initrdMods availMods blacklisted systemdBoot permitRootLogin passwordAuth allowUsers;
            } ''
            fail() { echo "$1" >&2; exit 1; }
            grep -v '^[[:space:]]*#' "$rendered" | sed '/^[[:space:]]*$/d' > rendered.rules
            sed -E 's|ip saddr [0-9.]+/32 tcp dport 2222 accept|iifname != "wg0" meta nfproto ipv4 tcp dport 2222 accept|' "$golden" > expected.rules
            if ! diff -u expected.rules rendered.rules; then
              fail "edge-aws ruleset differs from expected AWS ruleset (ruleset.golden with sg-edge :2222 delegation)"
            fi
            if grep -qE 'ip saddr [0-9]+\.[0-9]+\.[0-9]+\.[0-9]+/32 tcp dport 2222 accept' rendered.rules; then
              fail "edge-aws ruleset must not pin a static /32 operator IP"
            fi
            grep -q 'iifname != "wg0" meta nfproto ipv4 tcp dport 2222 accept' rendered.rules || fail "edge-aws missing non-wg0 :2222 delegation rule"
            [ "$permitRootLogin" = "prohibit-password" ] || fail "edge-aws PermitRootLogin must be prohibit-password, got $permitRootLogin"
            [ "$passwordAuth" = "0" ] || fail "edge-aws PasswordAuthentication must be false"
            [ "$allowUsers" = "root" ] || fail "edge-aws AllowUsers must be root only, got $allowUsers"
            [ "$systemdBoot" = "1" ] || fail "edge-aws must enable systemd-boot for UEFI Nitro boot"
            for mod in ena nvme; do
              case " $initrdMods " in *" $mod "*) ;; *) fail "edge-aws boot.initrd.kernelModules missing $mod: $initrdMods" ;; esac
              case " $availMods " in *" $mod "*) ;; *) fail "edge-aws boot.initrd.availableKernelModules missing $mod: $availMods" ;; esac
            done
            for bad in hv_vmbus hv_netvsc pci-hyperv; do
              case " $initrdMods $availMods " in *" $bad "*) fail "edge-aws still carries Azure module $bad" ;; esac
            done
            case " $blacklisted " in *" mana_ib "*) fail "edge-aws should not carry Azure mana_ib blacklist" ;; esac
            echo ok > $out
          '';
        # The browser view's port (DECISIONS I-1216). 6081 carries the
        # view relay, which the api dials; it was admitted from every
        # source on wg0 before, for a listener that did not exist, and a
        # release that opened the listener without narrowing the rule
        # would hand every tenant guest a fresh relay. Reads the rendered
        # rulesets' text, so it builds no system.
        edge-view-firewall =
          let
            edgeRules = builtins.unsafeDiscardStringContext
              self.nixosConfigurations.edge.config.networking.nftables.ruleset;
            hostRules = builtins.unsafeDiscardStringContext
              self.nixosConfigurations.host-02.config.networking.nftables.ruleset;
          in
          pkgs.runCommand "edge-view-firewall"
            {
              edge = pkgs.writeText "edge-nftables.conf" edgeRules;
              host = pkgs.writeText "host-nftables.conf" hostRules;
            } ''
            fail() { echo "$1" >&2; exit 1; }
            # Rules only: a comment that names the port is not one.
            grep -v '^[[:space:]]*#' "$edge" > edge.rules
            grep -v '^[[:space:]]*#' "$host" > host.rules
            # The edge admits 6081 from the control plane's address and
            # from nothing else.
            grep -q 'iifname "wg0" ip saddr 10.255.255.1 tcp dport 6081 accept' edge.rules || fail "the edge has no control-plane-only rule for 6081"
            if grep -n '6081' edge.rules | grep -v 'ip saddr'; then fail "the edge admits 6081 without a source restriction"; fi
            # Hook ingest keeps its own rule, from any guest and from a
            # guest only (I-1368).
            grep -q 'iifname "wg0" ip saddr 10.64.0.0/12 tcp dport 8443 accept' edge.rules || fail "the edge lost the hook-ingest rule for 8443"
            # A host lets a guest reach the edge's 8443 and nothing else:
            # the relay dials the guest now.
            grep -q 'tcp dport 8443 accept' host.rules || fail "the host lost the guest's hook-ingest rule"
            if grep -n '6081' host.rules; then fail "a guest may still reach the edge on 6081"; fi
            echo ok > $out
          '';
        # The base closure limit, on this architecture (perSystem.guestClosureSize).
        guest-closure-size = x86.guestClosureSize;
        # A base switch must never restart a session unit: the tmux or
        # herdr unit's cgroup holds every pane, so a restart ends every
        # agent on a running guest (DECISIONS I-496, I-503). It reads the
        # unit files' text, so it builds no part of the guest system. No
        # path unit may start a session before SetupProject writes this
        # boot's project.json (I-503); the tmux unit restarts its server
        # on a running machine instead (I-551).
        guest-session-survives-switch =
          let
            units = self.guestSystem.config.systemd.user.units;
            unitFile = name: pkgs.writeText name (builtins.unsafeDiscardStringContext units.${name}.text);
          in
          pkgs.runCommand "guest-session-survives-switch" {
            tmuxUnit = unitFile "repose-tmux-session.service";
            herdrUnit = unitFile "repose-herdr-server.service";
            userUnits = lib.concatStringsSep "\n" (builtins.attrNames units);
          } ''
            fail=0
            for pair in "tmux:$tmuxUnit" "herdr:$herdrUnit"; do
              m=''${pair%%:*} unit=''${pair#*:}
              grep -qx 'X-RestartIfChanged=false' "$unit" || { echo "the $m session unit lacks X-RestartIfChanged=false" >&2; fail=1; }
              grep -q "^ExecCondition=.*/bin/repose-multiplexer-is $m\$" "$unit" || { echo "the $m session unit lacks ExecCondition=repose-multiplexer-is $m" >&2; fail=1; }
              if grep -q '^WantedBy=' "$unit"; then echo "the $m session unit is wanted by a target" >&2; fail=1; fi
            done
            if printf '%s\n' "$userUnits" | grep -q '^repose-tmux-session\.path$\|^repose-herdr-server\.path$'; then
              echo "a path unit starts a session unit" >&2; fail=1
            fi
            # The tmux server exits with its last session; the unit brings
            # it back, after the wait I-352's temporary-machine check needs
            # (I-551), and a crashed or OOM-killed one too; a failed start
            # is never restarted, so a start that leaves no server cannot
            # loop (I-560).
            grep -qx 'Restart=on-success' "$tmuxUnit" || { echo "the tmux session unit lacks Restart=on-success" >&2; fail=1; }
            grep -qx 'RestartForceExitStatus=SIGKILL SIGSEGV SIGABRT SIGBUS' "$tmuxUnit" || { echo "the tmux session unit lacks RestartForceExitStatus for SIGKILL and crashes" >&2; fail=1; }
            for unit in "$tmuxUnit" "$herdrUnit"; do
              grep -qx 'RestartSec=5s' "$unit" || { echo "$unit lacks RestartSec=5s" >&2; fail=1; }
            done
            # herdr's panes share its unit: an OOM kill in a pane must not
            # stop it, a live handoff must not end it, and a watcher ends it
            # when no server is left, which Restart=always brings back,
            # at most five times a minute (I-560).
            grep -qx 'OOMPolicy=continue' "$herdrUnit" || { echo "the herdr session unit lacks OOMPolicy=continue" >&2; fail=1; }
            grep -qx 'ExitType=cgroup' "$herdrUnit" || { echo "the herdr session unit lacks ExitType=cgroup" >&2; fail=1; }
            grep -q '^ExecStartPost=.*/bin/repose-herdr-watch &' "$herdrUnit" || { echo "the herdr session unit does not start repose-herdr-watch" >&2; fail=1; }
            grep -qx 'Restart=always' "$herdrUnit" || { echo "the herdr session unit lacks Restart=always" >&2; fail=1; }
            grep -qx 'StartLimitBurst=5' "$herdrUnit" || { echo "the herdr session unit lacks StartLimitBurst=5" >&2; fail=1; }
            [ "$fail" = 0 ] || exit 1
            echo "both session units: X-RestartIfChanged=false, ExecCondition, no WantedBy, back after 5s; no path unit; tmux Restart=on-success; herdr OOMPolicy=continue, ExitType=cgroup, watcher, Restart=always"
            touch $out
          '';
        # The keystroke path (DECISIONS I-576, I-494): the unit settings
        # that keep SSH, the tmux server and dev's user manager alive and
        # resident when memory runs out, and MGLRU's thrash prevention.
        # Reads the unit texts, so it builds no part of the guest system.
        # It also runs bash-env.sh's command-not-found handler with a PATH
        # that lacks repose-command-not-found, under a process limit: the
        # handler must not call itself (DECISIONS I-577).
        guest-keystroke-path =
          let
            cfg = self.guestSystem.config;
            text = units: name: pkgs.writeText (lib.replaceStrings [ "@" ] [ "-at-" ] name)
              (builtins.unsafeDiscardStringContext units.${name}.text);
            sys = text cfg.systemd.units;
            usr = text cfg.systemd.user.units;
          in
          pkgs.runCommand "guest-keystroke-path" {
            userManager = sys "user@.service";
            sshd = sys "sshd.service";
            session = sys "session-.scope";
            systemSlice = sys "system.slice";
            userSlice = sys "user.slice";
            userUidSlice = sys "user-.slice";
            guestd = sys "guestd.service";
            journald = sys "systemd-journald.service";
            logind = sys "systemd-logind.service";
            dbus = sys "dbus-broker.service";
            tmux = usr "repose-tmux-session.service";
            herdr = usr "repose-herdr-server.service";
            appSlice = usr "app.slice";
            userConf = pkgs.writeText "user.conf" (builtins.unsafeDiscardStringContext cfg.environment.etc."systemd/user.conf".text);
            tmpfiles = pkgs.writeText "tmpfiles" (lib.concatStringsSep "\n" cfg.systemd.tmpfiles.rules);
            bashrc = pkgs.writeText "bashrc" (builtins.unsafeDiscardStringContext cfg.programs.bash.interactiveShellInit);
            zshrc = pkgs.writeText "zshrc" (builtins.unsafeDiscardStringContext cfg.programs.zsh.interactiveShellInit);
            fishrc = pkgs.writeText "fishrc" (builtins.unsafeDiscardStringContext cfg.programs.fish.interactiveShellInit);
            bashEnv = ./guest/base/bash-env.sh;
            # Stands in for the helper at the store path the interactive
            # handlers name, so the check needs no nix-index database.
            stub = pkgs.writeShellScriptBin "repose-command-not-found" ''
              printf '%s: stub\n' "$1" >&2
              exit 127
            '';
          } ''
            fail=0
            need() { grep -qx "$2" "$1" || { echo "$1 lacks $2" >&2; fail=1; }; }
            need "$userManager" 'OOMScoreAdjust=-900'
            need "$userManager" 'OOMPolicy=continue'
            need "$userManager" 'MemoryLow=64M'
            need "$userConf" 'DefaultOOMScoreAdjust=0'
            # The kernel's ranking is undone if systemd stops the cgroup
            # the kill happened in: every unit and scope of dev's, and
            # each session scope, holds an agent beside the work it
            # started (I-733).
            need "$userConf" 'DefaultOOMPolicy=continue'
            need "$sshd" 'OOMScoreAdjust=-800'
            need "$sshd" 'MemoryLow=16M'
            need "$session" 'CPUWeight=1000'
            need "$session" 'MemoryLow=32M'
            need "$session" 'OOMPolicy=continue'
            need "$systemSlice" 'MemoryLow=176M'
            need "$userSlice" 'MemoryLow=128M'
            need "$userUidSlice" 'MemoryLow=128M'
            need "$guestd" 'MemoryLow=64M'
            need "$guestd" 'OOMScoreAdjust=-900'
            need "$journald" 'MemoryLow=64M'
            need "$logind" 'MemoryLow=16M'
            need "$dbus" 'MemoryLow=16M'
            need "$tmux" 'CPUWeight=1000'
            need "$tmux" 'MemoryLow=48M'
            need "$tmux" 'OOMPolicy=continue'
            # herdr's panes share this unit's cgroup, so the policy is
            # what keeps its agents (I-560, I-733).
            need "$herdr" 'OOMPolicy=continue'
            need "$appSlice" 'MemoryLow=48M'
            need "$tmpfiles" 'w- /sys/kernel/mm/lru_gen/min_ttl_ms - - - - 1000'
            # Every not-found handler, with a PATH that lacks the helper and
            # under a process limit (DECISIONS I-577): it answers once and
            # the command's status is 127, not a fork per level until the
            # limit. bash-env.sh's runs as an agent's bash -c does; the
            # interactive bash, zsh and fish ones are cut from their init
            # text, with the helper's store path pointed at the stub. A
            # handler that called the helper by name would not reach it.
            handler() {
              sed -n "/$2/,/$3/p" "$1" \
                | sed "s#${builtins.storeDir}/[^ ]*/bin/repose-command-not-found#$stub/bin/repose-command-not-found#"
            }
            bashFn=$(handler "$bashrc" '^command_not_found_handle() {$' '^}$')
            zshFn=$(handler "$zshrc" '^command_not_found_handler() {$' '^}$')
            fishFn=$(handler "$fishrc" '^function fish_command_not_found$' '^end$')
            for fn in "bash:$bashFn" "zsh:$zshFn" "fish:$fishFn"; do
              case "$fn" in
                *"$stub/bin/repose-command-not-found"*) ;;
                *) echo "the interactive ''${fn%%:*} handler does not call repose-command-not-found by its store path" >&2; fail=1 ;;
              esac
            done
            try() {
              ( ulimit -u 128; HOME=$TMPDIR timeout 20 env PATH=${pkgs.coreutils}/bin "$@" 2>&1 ) || true
            }
            expect() {
              if [ "$2" != "$3" ]; then
                echo "the $1 handler with no helper on PATH printed:" >&2
                printf '%s\n' "$2" | head -5 >&2
                fail=1
              fi
            }
            expect bash-env.sh "$(try BASH_ENV="$bashEnv" ${pkgs.bash}/bin/bash -c 'cowsayzz hi; echo status=$?')" "$(printf 'cowsayzz: command not found\nstatus=127')"
            expect bash "$(try ${pkgs.bash}/bin/bash -c "$bashFn; cowsayzz hi; echo status=\$?")" "$(printf 'cowsayzz: stub\nstatus=127')"
            expect zsh "$(try ${pkgs.zsh}/bin/zsh -f -c "$zshFn; cowsayzz hi; echo status=\$?")" "$(printf 'cowsayzz: stub\nstatus=127')"
            # fish may add its own error lines after the handler's; the
            # status is 127 whatever the handler returns.
            got=$(try ${pkgs.fish}/bin/fish --no-config -c "$fishFn; cowsayzz hi; echo status=\$status")
            if [ "$(printf '%s\n' "$got" | grep -c '^cowsayzz: stub$')" != 1 ] || [ "$(printf '%s\n' "$got" | tail -1)" != status=127 ]; then
              expect fish "$got" "cowsayzz: stub, once, and status=127"
            fi
            [ "$fail" = 0 ] || exit 1
            echo "keystroke path: user manager -900, user units 0, sshd -800, MemoryLow on every slice and unit of it, OOMPolicy=continue for dev's units and each session scope, tmux and herdr OOMPolicy=continue, min_ttl_ms 1000; bash-env.sh, bash, zsh and fish not-found handlers answer once with 127"
            touch $out
          '';
        # The session units start their servers outside a login shell and
        # read the login PATH through repose-login-path, so a profile that
        # prints text or replaces the shell (machine.nix's
        # programs.bash.profileExtra) cannot break them; the herdr server's
        # environment lets each pane's shell load the current one; and a
        # running herdr rereads a config.toml a switch changed (DECISIONS
        # I-563). Runs the scripts against a scratch HOME and a fake herdr.
        guest-session-environment =
          let
            loginPath = import ./guest/base/login-path.nix { inherit pkgs; };
            names = pkgs.writeText "session-vars.names" "DROPPED_VAR\n";
            fakeHerdr = pkgs.writeShellScriptBin "herdr" ''
              echo "$*" >> "$HOME/herdr.log"
              if [ "$1" = server ] && [ $# = 1 ]; then ${pkgs.coreutils}/bin/env > "$HOME/server.env"; fi
            '';
            start = import ./guest/base/herdr-start.nix { inherit pkgs; herdr = fakeHerdr; namesFile = names; };
            herdrConfig = import ./guest/base/herdr-config.nix { inherit pkgs; herdr = fakeHerdr; };
            unit = pkgs.writeText "herdr-unit" (builtins.unsafeDiscardStringContext
              self.guestSystem.config.systemd.user.units."repose-herdr-server.service".text);
          in
          pkgs.runCommand "guest-session-environment" { nativeBuildInputs = [ pkgs.python3 ]; } ''
            fail() { echo "$*" >&2; exit 1; }
            export HOME=$PWD/home USER=dev
            mkdir -p "$HOME/bin"
            # A profile that prints text: the PATH comes back without it.
            printf 'echo hello from the profile\nexport PATH=$HOME/bin:$PATH\n' > "$HOME/.bash_profile"
            got=$(${loginPath}/bin/repose-login-path)
            case "$got" in
              "$HOME/bin:"*) ;;
              *) fail "repose-login-path printed '$got' for a profile that prints text" ;;
            esac
            # A profile that replaces the shell: nothing, exit 0.
            printf 'exec sh\n' > "$HOME/.bash_profile"
            got=$(${loginPath}/bin/repose-login-path) || fail "repose-login-path failed for a profile that runs exec"
            [ -z "$got" ] || fail "repose-login-path printed '$got' for a profile that runs exec"

            # The herdr server starts from the login PATH's herdr, without
            # the profile guards or a dropped session variable.
            ln -s ${fakeHerdr}/bin/herdr "$HOME/bin/herdr"
            printf 'echo noise\nexport PATH=$HOME/bin:$PATH\n' > "$HOME/.bash_profile"
            __NIXOS_SET_ENVIRONMENT_DONE=1 __ETC_PROFILE_DONE=1 __HM_SESS_VARS_SOURCED=1 DROPPED_VAR=old KEPT_VAR=yes \
              ${start}/bin/repose-herdr-start
            [ -s "$HOME/server.env" ] || fail "repose-herdr-start did not run herdr server"
            for v in __NIXOS_SET_ENVIRONMENT_DONE __ETC_PROFILE_DONE __HM_SESS_VARS_SOURCED DROPPED_VAR; do
              if grep -q "^$v=" "$HOME/server.env"; then fail "the herdr server kept $v"; fi
            done
            grep -qx 'KEPT_VAR=yes' "$HOME/server.env" || fail "the herdr server lost a variable outside the session list"
            grep -q "^PATH=$HOME/bin:" "$HOME/server.env" || fail "the herdr server did not get the login PATH"
            # The same with a profile that replaces the shell: the server
            # still starts, from the unit's PATH.
            printf 'exec sh\n' > "$HOME/.bash_profile"
            rm "$HOME/server.env"
            PATH=${fakeHerdr}/bin:$PATH ${start}/bin/repose-herdr-start
            [ -s "$HOME/server.env" ] || fail "repose-herdr-start did not start herdr when the profile runs exec"
            grep -q '^ExecStart=.*/bin/repose-herdr-start$' ${unit} || fail "the herdr unit does not start through repose-herdr-start"
            if grep -q 'bash -lc' ${unit}; then fail "the herdr unit starts a login shell"; fi

            # The reload: digest only with no server; a reload when the
            # file changed while one runs; none when it did not; the seed
            # back when the file went away.
            rm -f "$HOME/herdr.log" "$HOME/.bash_profile"
            reload=${herdrConfig.reload}/bin/repose-herdr-reload
            mkdir -p "$HOME/.config/herdr"
            echo 'theme = "a"' > "$HOME/.config/herdr/config.toml"
            $reload
            [ ! -e "$HOME/herdr.log" ] || fail "reloaded with no server"
            python3 -c 'import socket,sys; socket.socket(socket.AF_UNIX).bind(sys.argv[1])' "$HOME/.config/herdr/herdr.sock"
            $reload
            [ ! -e "$HOME/herdr.log" ] || fail "reloaded an unchanged config"
            echo 'theme = "b"' > "$HOME/.config/herdr/config.toml"
            $reload
            [ "$(grep -c 'server reload-config' "$HOME/herdr.log")" = 1 ] || fail "no reload after a change"
            rm "$HOME/.config/herdr/config.toml"
            $reload
            grep -q 'shell_mode = "login"' "$HOME/.config/herdr/config.toml" || fail "the seed did not come back"
            python3 -c 'import sys,tomllib; c=tomllib.load(open(sys.argv[1],"rb")); sys.exit(c.get("ui",{}).get("toast",{}).get("delivery")!="herdr")' "$HOME/.config/herdr/config.toml" \
              || fail "the seed does not turn on herdr's toast delivery (I-564)"
            [ "$(grep -c 'server reload-config' "$HOME/herdr.log")" = 2 ] || fail "no reload after the file went away"
            # home-manager took the file over (moved it to .repose-bak) and
            # then let it go: the backup comes back and no backup is left to
            # make the next activation refuse.
            cfg="$HOME/.config/herdr/config.toml"
            echo 'theme = "mine"' > "$cfg"
            mv "$cfg" "$cfg.repose-bak"
            ln -s /dev/null "$cfg"
            $reload
            [ -L "$cfg" ] || fail "the seed replaced a file home-manager manages"
            rm "$cfg"
            $reload
            grep -qx 'theme = "mine"' "$cfg" || fail "the file home-manager moved aside did not come back"
            [ ! -e "$cfg.repose-bak" ] || fail "a .repose-bak is left to block the next activation"
            echo "login PATH guarded; herdr starts without guards or dropped names; reload on change only, seed restored with toasts on"
            touch $out
          '';
        # The herdr package's install check refuses a release whose socket
        # protocol guestd and a laptop herdr cannot speak (DECISIONS I-501):
        # generation 2, protocol 21, and unreadable output each fail it,
        # and generation 1 at protocol 22 passes.
        herdr-protocol-check =
          let
            check = pkgs.reposeHerdr.protocolCheck;
            fake = name: out: pkgs.writeShellScript "herdr-${name}" ''
              if [ "$*" = "status client --json" ]; then echo '${out}'; else exit 64; fi
            '';
          in
          pkgs.runCommand "herdr-protocol-check" { } ''
            ok() { "${check}" "$1" || { echo "refused $2, which it must accept" >&2; exit 1; }; }
            refused() {
              if "${check}" "$1"; then echo "accepted $2, which it must refuse" >&2; exit 1; fi
            }
            ok ${fake "good" ''{"version":"0.9.3","protocol":22,"endpoint_protocol_generation":1}''} "generation 1, protocol 22"
            ok ${fake "newer" ''{"version":"0.10.0","protocol":23,"endpoint_protocol_generation":1}''} "generation 1, protocol 23"
            refused ${fake "gen2" ''{"version":"1.0.0","protocol":22,"endpoint_protocol_generation":2}''} "generation 2"
            refused ${fake "old" ''{"version":"0.8.0","protocol":21,"endpoint_protocol_generation":1}''} "protocol 21"
            refused ${fake "nogen" ''{"version":"0.7.0","protocol":22}''} "no generation"
            refused ${fake "junk" "not json"} "unreadable output"
            touch $out
          '';

        # A base switch must never restart dockerd, the desktop or the
        # agents' browser (I-536); the session units are checked above. A unit nixpkgs ships
        # carries the line in its overrides.conf drop-in.
        guest-services-survive-switch = pkgs.runCommand "guest-services-survive-switch" { } ''
          etc=${self.guestSystem.config.system.build.etc}/etc/systemd
          check() {
            local files=("$1") f
            for f in "$1.d"/*.conf; do [ -e "$f" ] && files+=("$f"); done
            if ! cat "''${files[@]}" | grep -x 'X-RestartIfChanged=false' >/dev/null; then
              echo "$1 lacks X-RestartIfChanged=false" >&2; exit 1
            fi
          }
          for u in docker repose-xvnc repose-openbox repose-vncconfig repose-novnc \
            repose-novnc-proxy repose-browser repose-browser-proxy repose-browser-bridge-proxy; do
            check $etc/system/$u.service
          done
          touch $out
        '';
        # The agents' browser starts after a kill left its profile locked,
        # and no desktop stamp can end up root's (DECISIONS I-727): the
        # unlock helper against stale and live locks, and the unit texts
        # that run it and write every stamp through repose-desktop-stamp.
        # Reads the unit texts, so it builds no part of the guest system.
        guest-browser-starts-after-a-kill =
          let
            cfg = self.guestSystem.config;
            unit = name: pkgs.writeText name (builtins.unsafeDiscardStringContext cfg.systemd.units.${name}.text);
          in
          pkgs.runCommand "guest-browser-starts-after-a-kill" {
            browserUnit = unit "repose-browser.service";
            xvncUnit = unit "repose-xvnc.service";
            novncUnit = unit "repose-novnc.service";
            proxyUnit = unit "repose-browser-proxy.service";
            startScript = cfg.systemd.services.repose-browser.serviceConfig.ExecStart;
            # The idle check's script itself (coreutils, iproute2, systemd).
            idleScript = cfg.systemd.services.repose-desktop-idle-check.serviceConfig.ExecStart;
            unlock = "${pkgs.callPackage ./guest/base/browser-unlock.nix { }}/bin/repose-browser-unlock";
            stamp = "${pkgs.callPackage ./guest/base/desktop-stamp.nix { }}/bin/repose-desktop-stamp";
          } ''
            fail() { echo "$*" >&2; exit 1; }
            p=$TMPDIR/profile
            mkdir -p $p
            locks() { ln -sfn "$1" $p/SingletonLock; ln -sfn /tmp/org.chromium.Chromium.x/SingletonSocket $p/SingletonSocket; ln -sfn 1234 $p/SingletonCookie; }
            gone() { for f in SingletonLock SingletonSocket SingletonCookie; do [ ! -L $p/$f ] || fail "$1: $f is still there"; done; }
            kept() { [ "$(readlink $p/SingletonLock)" = "$2" ] || fail "$1: the lock was removed"; }

            $unlock $p || fail "no lock: exit $?"

            # A fork or a restore under a new name: another host's lock.
            locks other-machine-4242
            $unlock $p | grep -q 'removed a stale profile lock (other-machine-4242)' || fail "another host's lock: no message"
            gone "another host's lock"

            # The same host, a PID that is now some other process.
            locks "$(cat /proc/sys/kernel/hostname)-$$"
            $unlock $p >/dev/null
            gone "a reused PID"

            # A process using a different profile does not hold this one.
            sh -c 'sleep 300; :' x --user-data-dir=$p-other &
            other=$!
            locks "host-$other"
            $unlock $p >/dev/null
            gone "a PID with another profile"
            kill $other

            # A live browser on this profile keeps its lock.
            sh -c 'sleep 300; :' x --user-data-dir=$p &
            live=$!
            locks "host-$live"
            said=$($unlock $p)
            [ -z "$said" ] || fail "a live lock: printed '$said'"
            kept "a live lock" "host-$live"
            kill $live

            # Chromium rewrites its title: the arguments in one string.
            sh -c 'sleep 300; :' "chromium --headless=new --user-data-dir=$p --remote-debugging-port=0" &
            live=$!
            locks "host-$live"
            said=$($unlock $p)
            [ -z "$said" ] || fail "a live lock in a rewritten title: printed '$said'"
            kept "a live lock in a rewritten title" "host-$live"
            kill $live

            # A real Chromium on this profile keeps its lock.
            rm -f $p/Singleton*
            HOME=$TMPDIR/home ${pkgs.chromium}/bin/chromium --headless=new --no-sandbox --disable-gpu \
              --no-first-run --user-data-dir=$p --remote-debugging-port=0 about:blank >$TMPDIR/chromium.log 2>&1 &
            chrome=$!
            for _ in $(seq 300); do [ -L $p/SingletonLock ] && break; sleep 0.1; done
            real=$(readlink $p/SingletonLock) || { cat $TMPDIR/chromium.log >&2; fail "Chromium made no lock"; }
            said=$($unlock $p)
            [ -z "$said" ] || fail "a running Chromium: printed '$said'"
            kept "a running Chromium" "$real"
            kill $chrome
            wait $chrome 2>/dev/null || true

            # A dead PID.
            locks "host-999999999"
            $unlock $p >/dev/null
            gone "a dead PID"

            # The stamp helper makes and touches stamps with the owner given.
            d=$TMPDIR/desktop
            mkdir -p $d
            REPOSE_DESKTOP_DIR=$d REPOSE_DESKTOP_OWNER="$(id -u):$(id -g)" $stamp last-cdp last-client
            [ -e $d/last-cdp ] && [ -e $d/last-client ] || fail "the stamp helper made no stamps"

            # The browser runs the unlock helper on its profile before
            # Chromium, and writes its stamp as root through the helper.
            grep -q '^ExecStartPre=.*/bin/repose-browser-unlock /home/dev/.local/share/repose/browser$' $browserUnit || fail "repose-browser does not unlock its profile before it starts"
            grep -q '^ExecStartPost=+.*/bin/repose-desktop-stamp last-cdp$' $browserUnit || fail "repose-browser does not write last-cdp through repose-desktop-stamp as root"
            for u in $xvncUnit $novncUnit; do
              grep -q '^ExecStartPost=+.*/bin/repose-desktop-stamp last-client$' $u || fail "$u does not write last-client through repose-desktop-stamp as root"
            done
            for u in $browserUnit $xvncUnit $novncUnit; do
              if grep -q '^ExecStartPost=.*/bin/touch ' $u; then fail "$u still touches a stamp itself"; fi
            done
            idle=$idleScript
            if grep -q 'touch ' "$idle"; then fail "the idle check still touches a stamp itself"; fi
            grep -q 'repose-desktop-stamp' "$idle" || fail "the idle check does not use repose-desktop-stamp"

            # DECISIONS I-1122: a DevTools COMMAND is use. bytes_sent on
            # the 9225 side is the browser's replies and its events, and a
            # page that polls gives an event per request to a tool that
            # enabled the Network or Runtime domain, with no tool call at
            # all.
            grep -q 'bytes_received:' "$idle" || fail "the idle check does not count the bytes the browser received"
            if grep -q 'bytes_sent:' "$idle"; then fail "the idle check still counts the bytes the browser sent"; fi
            # The browser's two thresholds, and the stamp that picks one.
            grep -q 'last-agent-working' "$idle" || fail "the idle check does not read last-agent-working"
            for n in 600 1800; do
              grep -q "$n" "$idle" || fail "the idle check has no $n-second threshold"
            done
            # The proxy stamps when it starts and exits once its last
            # connection closes, which is what sees a short request that
            # opens and closes between two checks (I-948, closed).
            grep -q '^ExecStartPre=+.*/bin/repose-desktop-stamp last-cdp$' $proxyUnit \
              || fail "the browser proxy does not stamp last-cdp when it starts"
            grep -q '^ExecStart=.*systemd-socket-proxyd --exit-idle-time=' $proxyUnit \
              || fail "the browser proxy never exits, so only its first connection would stamp"
            # The browser comes back with its tabs.
            grep -q 'restore_on_startup' $startScript \
              || fail "the browser's start script does not ask Chromium to restore its tabs"
            echo "stale locks removed, a live one kept, every stamp through repose-desktop-stamp,"
            echo "commands counted and not events, two thresholds, a stamping proxy, tabs restored"
            touch $out
          '';
        # A switch that adds, changes or removes a tmux config reaches the
        # running server, and removing one leaves tmux's defaults: the
        # option, the binding and the array option the file touched
        # (DECISIONS I-552).
        guest-tmux-follows-config = pkgs.runCommand "guest-tmux-follows-config" {
          nativeBuildInputs = [ pkgs.tmux pkgs.gnugrep ];
        } ''
          unit=${self.guestSystem.config.system.build.etc}/etc/systemd/system/home-manager-dev.service
          grep -q '^ExecStartPost=-.*/bin/repose-tmux-reload$' "$unit" || { echo "$unit lacks the tmux reload" >&2; exit 1; }
          reload=${pkgs.callPackage ./guest/base/tmux-reload.nix { }}/bin/repose-tmux-reload
          export HOME=$TMPDIR/h TMUX_TMPDIR=$TMPDIR/t
          mkdir -p $HOME/.config/tmux $TMUX_TMPDIR
          conf=$HOME/.config/tmux/tmux.conf
          printf 'set -g status-position top\nbind M-z display-message reposecheck\nset -as terminal-features ",x:RGB"\n' > $conf
          tmux new-session -d -s w -x 80 -y 24
          tmux set-option -t =w: status-right forward
          features=$(tmux show -s terminal-features | wc -l)
          $reload
          [ "$(tmux show -gv status-position)" = top ] || { echo "first run lost the file's option" >&2; exit 1; }
          defaults=$(tmux -L probe -f /dev/null start-server \; list-keys | wc -l)
          keys_ok() { tmux list-keys -T prefix d >/dev/null && [ "$(tmux list-keys | wc -l)" -ge "$defaults" ]; }
          keys_ok || { echo "default bindings missing after the first run" >&2; exit 1; }
          [ "$(tmux show -s terminal-features | wc -l)" -eq "$features" ] || { echo "first run appended to terminal-features" >&2; exit 1; }
          rm $conf
          $reload
          [ "$(tmux show -gv status-position)" = bottom ] || { echo "status-position survived removal" >&2; exit 1; }
          ! tmux list-keys -T prefix | grep -q reposecheck || { echo "binding survived removal" >&2; exit 1; }
          [ "$(tmux show -s terminal-features | wc -l)" -lt "$features" ] || { echo "terminal-features kept the file's entry" >&2; exit 1; }
          [ "$(tmux show -v -t =w: status-right)" = forward ] || { echo "session option lost" >&2; exit 1; }
          [ "$(tmux list-keys | wc -l)" -eq "$defaults" ] && keys_ok || { echo "key tables are not tmux's defaults after removal" >&2; exit 1; }
          printf 'set -g status-position top\n' > $conf
          $reload
          [ "$(tmux show -gv status-position)" = top ] || { echo "added file not loaded" >&2; exit 1; }
          tmux kill-server
          touch $out
        '';
        # The installer image's networking, asserted rather than observed.
        # Every property here was a cause or a symptom of host-02's 17-hour
        # install, and each is one upstream change away from coming back: a
        # renamed restore-network would unmask itself, a new catch-all unit
        # could sort below 05, a kernelPackages default could drift off the
        # host pin. Reads the rendered unit files and the config, so it
        # builds no kernel and no initrd.
        installer-leaves-the-vf-alone =
          let
            cfg = self.nixosConfigurations.installer.config;
          in
          pkgs.runCommand "installer-leaves-the-vf-alone" {
            etc = cfg.system.build.etc;
            kernelVersion = cfg.boot.kernelPackages.kernel.version;
            hostKernelVersion = hostKernelPackages.kernel.version;
            cmdline = lib.concatStringsSep " " cfg.boot.kernelParams;
          } ''
            fail=0
            say() { echo "$*" >&2; fail=1; }
            net=$etc/etc/systemd/network

            # The installer must boot the kernel the hosts boot: a NIC that
            # behaves one way during the install and another afterwards is
            # the hardest kind of fault to see, because there is no host to
            # log in to while the installer is running.
            [ "$kernelVersion" = "$hostKernelVersion" ] \
              || say "installer kernel $kernelVersion is not the host pin $hostKernelVersion"

            # Load order is the whole mechanism: networkd takes the first
            # matching unit, so the VF's unit must sort below every unit
            # that could otherwise claim it.
            got=$(cd $net && echo *.network)
            want="05-vf-unmanaged.network 10-uplink.network 99-ethernet-default-dhcp.network 99-wireless-client-dhcp.network"
            [ "$got" = "$want" ] || say "networkd units are [$got], expected [$want]"

            # No unit shipped in the image may match on MACAddress. On Azure
            # accelerated networking the synthetic NIC and the VF share one,
            # so a MAC-matched unit matches both links and DHCPs the VF as a
            # second NIC. What this catches is someone reaching for the
            # upstream approach again in a unit written here; it cannot
            # catch restore-network's own units, which that service writes
            # into /etc/systemd/network at boot and so never appear in the
            # built etc. The mask assertion below is what stops those.
            if grep -rl 'MACAddress' $net; then
              say "a networkd unit in the installer matches on MACAddress"
            fi

            grep -qx 'Driver=mana mlx5_core mlx4_core' $net/05-vf-unmanaged.network \
              || say "05-vf-unmanaged does not match the VF drivers"
            grep -qx 'Unmanaged=true' $net/05-vf-unmanaged.network \
              || say "05-vf-unmanaged does not leave the VF unmanaged"
            grep -qx 'Driver=hv_netvsc' $net/10-uplink.network \
              || say "10-uplink does not match the synthetic NIC by driver"
            grep -qx 'DHCP=ipv4' $net/10-uplink.network \
              || say "10-uplink does not take DHCP"

            # Masked, not merely not-wanted: multi-user.target.wants still
            # names it, and a symlink to /dev/null is what stops it.
            unit=$etc/etc/systemd/system/restore-network.service
            [ "$(readlink -f $unit)" = /dev/null ] \
              || say "restore-network.service is not masked (resolves to $(readlink -f $unit))"

            # At the stock loglevel 4 neither netvsc, mana nor DHCP reaches
            # the console, which is why a failed install and a successful
            # one looked identical.
            case " $cmdline " in
              *" loglevel=7 "*) ;;
              *) say "the installer cmdline is [$cmdline], with no loglevel=7" ;;
            esac

            [ "$fail" = 0 ] || exit 1
            echo "installer on $kernelVersion: VF unmanaged by driver at 05, DHCP on hv_netvsc at 10, no MACAddress match, restore-network masked, loglevel=7"
            touch $out
          '';
        guest-runner-builds = self.packages.${system}.guest-runner;
        # docs/workstreams/04-guestd.md §7: the real binary exercised inside a
        # real guest.
        guestd = import ./guest/tests/guestd.nix {
          inherit pkgs;
          guestdPackage = guestd;
          # The hook subtest runs repose-hook; without the package the node
          # has no such command and the test fails on PATH rather than on
          # anything it is checking.
          hookPackage = reposeHook;
        };
      };

      # The aarch64 checks (I-1374): the ones that need no KVM of their
      # own architecture, so an aarch64 builder with no nested KVM (the
      # Mac appliance VM while it is only a builder) runs them, and an x86
      # box with an aarch64 remote builder does too. The VM tests above
      # are x86_64 only. `nix build ./nix#checks.aarch64-linux.guest-closure-size`
      # prints the aarch64 closure's size against the same 7 GiB limit.
      checks.aarch64-linux = {
        guest-closure-size = aarch64.guestClosureSize;
        guest-runner-builds = self.packages.aarch64-linux.guest-runner;
        host-aarch64-builds = self.nixosConfigurations.host-aarch64.config.system.build.toplevel;
        installer-aarch64-builds = self.packages.aarch64-linux.kexec-installer;
      };

      devShells = forAllSystems (s: s.devShells);
      formatter = forAllSystems (s: s.pkgs.nixfmt);
    };
}
