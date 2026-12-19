# The edge: the one public entry point to tenant environments
# (docs/workstreams/06-gateway-edge.md §5.1, docs/DESIGN.md §7). It runs:
#
#   * the SSH gateway on :22 (public), which relays a user into their guest;
#   * the WireGuard hub on 51820/udp that every host dials outbound, so the
#     gateway can reach guests without a host having any inbound port;
#   * the public :443: webhook deliveries on hooks.repose.run,
#     whose certificate Let's Encrypt issues over TLS-ALPN-01 on that same
#     listener, and the preview-proxy stub on every other name (a static
#     page until the feature exists);
#   * the hook-ingest forwarder, the browser view's relay and the metrics
#     endpoint on the WireGuard address only. Hook ingest is reachable from
#     any guest; the view relay only from the control plane, which dials it
#     with the api's own client certificate (DECISIONS I-1216);
#   * an operator sshd on 2222, key-only, restricted to the operator address
#     list and the WireGuard network.
#
# It is NixOS rather than a Coolify container because it needs raw TCP/UDP
# ports and the kernel's WireGuard, and a Coolify port mapping would cost an
# app its rolling deploys (DECISIONS R4-13). Built here, deployed with
# nixos-anywhere / nixos-rebuild by workstream 11; never installed on the dev
# box.
#
# The secrets and certificates the units reference are placed under
# /var/lib/repose/edge/ by `repose-admin edge init` and workstream 11's
# deploy (§5.1); every unit is conditioned on its files existing, so a fresh
# edge boots and the gateway comes up as soon as they are in place.
{ config, pkgs, lib, ... }:
let
  cfg = config.repose.edge;
  stateDir = "/var/lib/repose/edge";
  tlsDir = "${stateDir}/tls";

  # Indented strings strip the common leading whitespace of their own
  # literal lines, not of interpolated ones, so a multi-line value has to
  # carry the post-strip indentation itself. nftables does not care; the
  # generated file being readable does.
  ruleSep = "\n    ";
  set = xs: "{ ${lib.concatStringsSep ", " xs} }";
  ports = xs: set (map toString xs);
  # Empty when no monitoring peer is declared, so the forward chain keeps
  # its established-only shape on an edge that nothing scrapes. The
  # monitoring peer's address sits inside the host range (10.255.0.3,
  # I-170), so these go before the host rules in both chains.
  monitoringForward =
    lib.optionals (cfg.monitoring.peerCIDRs != [ ]) [
      ''iifname "wg0" oifname "wg0" ip saddr ${set cfg.monitoring.peerCIDRs} tcp dport ${ports cfg.monitoring.scrapePorts} accept''
      ''iifname "wg0" oifname "wg0" ip daddr ${set cfg.monitoring.peerCIDRs} tcp dport ${ports cfg.monitoring.logPorts} accept''
      ''iifname "wg0" oifname "wg0" ip saddr ${cfg.controlWgAddress} ip daddr ${set cfg.monitoring.peerCIDRs} tcp dport ${ports cfg.monitoring.controlPushPorts} accept''
    ];
  monitoringInput =
    lib.optionals (cfg.monitoring.peerCIDRs != [ ]) [
      ''iifname "wg0" ip saddr ${set cfg.monitoring.peerCIDRs} tcp dport { 9100, 9102 } accept''
    ];
  hostSources = set [ cfg.hostCIDR cfg.guestCIDR ];
in
{
  imports = [ ./disko.nix ];

  options.repose.edge = {
    osDevice = lib.mkOption {
      type = lib.types.str;
      default = "/dev/nvme0n1";
      description = "OS disk for the disko layout: /dev/nvme0n1 on the NVMe-only v7 sizes (DECISIONS I-39); /dev/sda on a SCSI size.";
    };

    gatewayPackage = lib.mkOption {
      type = lib.types.package;
      description = "The gateway binary (flake packages.gateway). Provides `gateway serve` and `gateway wgsync`.";
    };

    controlWgAddress = lib.mkOption {
      type = lib.types.str;
      default = "10.255.255.1";
      description = "The control plane's address on this hub (infra/azure/modules/coolify `wireguard_address`); the api's gRPC and /internal listeners are reached there, never on its public IP (ops/coolify/README.md).";
    };

    webhookHost = lib.mkOption {
      type = lib.types.str;
      default = "hooks.repose.run";
      description = "The one public name webhook routes answer on (docs/features/webhooks.md, DECISIONS I-1110). Its certificate is issued by Let's Encrypt over TLS-ALPN-01 on the gateway's own :443, so it needs one A record and no DNS token. Empty switches the webhook path off and leaves :443 to the preview stub.";
    };

    webhookAcmeEmail = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "The address Let's Encrypt sends expiry warnings to for the webhook certificate. Empty asks for none.";
    };

    previewHost = lib.mkOption {
      type = lib.types.str;
      default = "preview.repose.run";
      description = "The public hostname for Option A1 isolated app previews (DECISIONS I-2087). Its certificate is issued by Let's Encrypt over TLS-ALPN-01 alongside webhookHost on :443. Empty switches isolated previews off.";
    };

    previewSigningKeyFile = lib.mkOption {
      type = lib.types.str;
      default = "${stateDir}/preview.key";
      description = "Path to the shared HMAC-SHA256 key file (mode 0640 root:repose-edge) used to verify preview tokens. When absent the gateway starts cleanly and serves 503 on previewHost.";
    };

    previewFrameAncestors = lib.mkOption {
      type = lib.types.str;
      default = "https://repose.run https://www.repose.run";
      description = "Space-separated CSP frame-ancestors origins allowed to embed isolated app previews.";
    };

    apiUrl = lib.mkOption {
      type = lib.types.str;
      default = "https://${cfg.controlWgAddress}:8444";
      defaultText = "https://<controlWgAddress>:8444";
      description = "Base URL of the api's /internal listener the gateway resolves routes and issues certificates through (docs/interfaces/api.md /internal; the `api-grpc` app on 8444, DECISIONS I-42). Not the public name: Coolify's proxy terminates TLS there and cannot present the gateway's client certificate.";
    };

    staticPeers = lib.mkOption {
      type = lib.types.listOf (lib.types.submodule {
        options = {
          publicKey = lib.mkOption { type = lib.types.singleLineStr; description = "The peer's WireGuard public key."; };
          allowedIPs = lib.mkOption { type = lib.types.listOf lib.types.str; description = "Addresses reached through this peer, e.g. the control plane's /32."; };
        };
      });
      default = [ ];
      description = ''
        Peers declared on wg0 that are not hosts: the control plane
        (DECISIONS I-92). Hosts are added at run time by wgsync from
        /internal/hosts; these are configured at boot and wgsync never
        removes them (WG_STATIC_PEERS). The peer dials this hub, so no
        endpoint is needed here.
      '';
    };

    wgAddress = lib.mkOption {
      type = lib.types.str;
      default = "10.255.0.1";
      description = "The edge's WireGuard address; the hub of the 10.255.0.0/16 plan this workstream owns (§5.1). Hosts get 10.255.0.x; the gateway binds its metrics and hook-ingest listeners here.";
    };

    hostCIDR = lib.mkOption {
      type = lib.types.str;
      default = "10.255.0.0/22";
      description = ''
        The hub addresses the api's allocator hands hosts
        (internal/api/hostmgr `allocate`: 10.255.0.2 upwards, a thousand
        hosts at most, stepping over the monitoring peer's 10.255.0.3).
        A packet from this range is a host's, and the hub treats a host
        as hostile (DECISIONS I-1368): hosts the operator does not own
        join the same hub (I-647, I-1366). The control plane
        (10.255.255.1) and the operator peers (10.255.254.0/24) are
        outside it on purpose.
      '';
    };

    guestCIDR = lib.mkOption {
      type = lib.types.str;
      default = "10.64.0.0/12";
      description = "Every host's guest range (host-conventions.md). A guest's packet reaches the hub with its own address, through its host's peer, and is bounded like its host's.";
    };

    controlGrpcPort = lib.mkOption {
      type = lib.types.port;
      default = 8443;
      description = ''
        The api's gRPC port for hosts at the control plane's hub address
        (`API_GRPC_LISTEN`, the `api-grpc` app). The one path a host
        peer is forwarded through this hub (DECISIONS I-1382): a host
        the operator does not own has no VNet and reaches the api over
        WireGuard or not at all. Azure hosts keep dialling the VNet
        address (I-92) and never use it.
      '';
    };

    controlConnectorProxyPort = lib.mkOption {
      type = lib.types.port;
      default = 8446;
      description = ''
        The connector proxy's port at the control plane's hub address
        (DECISIONS I-1836): the second path a host peer is forwarded
        through this hub, for a host the customer owns, whose hostd
        reaches the proxy over WireGuard. The hub routes that mutual TLS
        and cannot read it. Only from a host's own address: a guest's
        packet (the guest range) is dropped, so guests get no route to
        the control plane (I-1844). Azure hosts dial the VNet address.
      '';
    };

    wgPort = lib.mkOption {
      type = lib.types.port;
      default = 51820;
      description = "WireGuard listen port every host dials.";
    };

    operatorSSHPort = lib.mkOption {
      type = lib.types.port;
      default = 2222;
      description = "Operator sshd port; 22 belongs to the user gateway. Every host provisioner jumps through it (DECISIONS I-23).";
    };

    operatorCIDRs = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      description = "Source ranges allowed to reach the operator sshd on ${toString cfg.operatorSSHPort}, in addition to the WireGuard network. Use \"0.0.0.0/0\" to delegate the public IPv4 allowlist to an external cloud firewall (such as AWS sg-edge) on non-wg0 interfaces; otherwise the Azure NSG or AWS SG is the outer gate and this is defence in depth.";
    };

    lokiUrl = lib.mkOption {
      type = lib.types.str;
      default = "";
      description = "Loki push URL Fluent Bit ships the edge journal to, over WireGuard (docs/ops/OBSERVABILITY.md). Empty disables shipping.";
    };

    monitoring = {
      peerCIDRs = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [ ];
        example = [ "10.255.0.3/32" ];
        description = ''
          The monitoring server's address on this hub. It is the one peer
          that is neither a host nor the control plane, and the only one
          allowed to route *through* the edge to another peer: Prometheus
          lives outside Azure, hosts have no inbound, and the control
          plane's metrics are on its WireGuard address, so every scrape is
          a forwarded packet (ops/prometheus/wireguard-peer.conf).

          Empty leaves the forward chain as it was — established and
          related only — which is the right state for an edge with no
          monitoring peer.
        '';
      };

      scrapePorts = lib.mkOption {
        type = lib.types.listOf lib.types.port;
        default = [ 9100 9101 2021 9104 12345 443 ];
        description = ''
          Ports the monitoring peer may reach on other peers:
          node_exporter (9100), hostd (9101) and Fluent Bit (2021) on a
          host; `api-grpc`'s published metrics port (9104) and the
          control plane's Traefik (443) on the control VM, because the
          `api` application publishes no port of its own and its
          /metrics is served by a router behind an IP allow-list
          (DECISIONS I-133, ops/coolify/README.md "The api's metrics").
          12345 is Alloy's own HTTP server on the control VM, scraped for
          the collector's liveness because it pushes the api's series and
          a collector that dies is silence rather than a failed scrape
          (DECISIONS I-960). Omitting it was the bug that made Prometheus
          time out on that target: a port this list does not carry is
          dropped rather than refused, so it looks like a dead Alloy
          instead of a closed edge.
          Not 9103: nothing listens on it outside the container.
          Nothing else is forwarded, so the monitoring peer cannot reach
          a host's sshd or a guest.
        '';
      };

      logPorts = lib.mkOption {
        type = lib.types.listOf lib.types.port;
        default = [ 3100 ];
        description = ''
          Ports every peer, hosts included, may push to *on* the
          monitoring server. The other direction of the same tunnel from
          scrapePorts, and the reason a host that cannot reach Loki
          buffers for ever instead of failing (alert FluentBitStuck).

          3100 is Loki's push endpoint, which every host's Fluent Bit
          writes to. It is the one port on another peer a host may
          reach beside the api's gRPC (DECISIONS I-1368), so nothing
          goes in this list that the monitoring server would mind a
          stranger's host writing to.
        '';
      };

      controlPushPorts = lib.mkOption {
        type = lib.types.listOf lib.types.port;
        default = [ 9090 ];
        description = ''
          Ports the control plane alone may push to on the monitoring
          server. 9090 is Prometheus's remote-write receiver, which the
          control VM's Grafana Alloy writes the api processes' series to
          (DECISIONS I-952): the HTTP `api` app publishes no port and
          cannot, so a scrape from the monitoring server has never been
          able to reach it. Prometheus answers that path only with
          `--web.enable-remote-write-receiver`, so until the owner sets
          that flag the port being open reaches a closed socket. Until
          I-1368 it sat in logPorts, open to every host.
        '';
      };
    };
  };

  config = {
    # --- base / boot (provider modules in ./azure.nix and ./aws.nix) --------
    boot.loader.systemd-boot.enable = true;
    boot.loader.efi.canTouchEfiVariables = true;
    networking.usePredictableInterfaceNames = false;
    networking.hostName = lib.mkDefault "repose-edge";
    system.stateVersion = "26.11";
    time.timeZone = "UTC";

    # The edge routes guest traffic between the gateway process and the
    # WireGuard peers, so forwarding is on.
    boot.kernel.sysctl = {
      "net.ipv4.ip_forward" = 1;
      "net.ipv4.conf.all.rp_filter" = lib.mkForce 2; # loose: replies from a guest arrive via wg0, not the default route
    };

    # --- WireGuard hub -----------------------------------------------------
    # Peers are added at runtime by `gateway wgsync` from GET /internal/hosts
    # (§5.6); none are declared here. The private key is placed by workstream
    # 11 / `repose-admin edge init`.
    networking.wireguard.enable = true;
    networking.wireguard.interfaces.wg0 = {
      ips = [ "${cfg.wgAddress}/16" ];
      listenPort = cfg.wgPort;
      privateKeyFile = "${stateDir}/wg.key";
      peers = map (p: { inherit (p) publicKey allowedIPs; }) cfg.staticPeers;
    };
    # wg-quick/wireguard-wg0 must not start before its key exists, or the
    # unit fails on a fresh edge; wgsync (below) is what fills the peers.
    #
    # A switch reloads the interface in place instead of restarting it
    # (DECISIONS I-472). The unit's script names the store paths of ip and
    # wg, so any nixpkgs bump changed it, and a restart deletes wg0 with
    # every host peer wgsync added: each relay died and hosts were
    # unreachable until wgsync's next pass, up to 30 s later. The reload
    # re-applies the key, port and address to the live interface and keeps
    # its peers. A changed address is added beside the old one; removing an
    # address, like any change that must start from nothing, is a
    # deliberate `systemctl restart wireguard-wg0` (ops/RUNBOOK.md "Edge").
    systemd.services."wireguard-wg0" = {
      unitConfig.ConditionPathExists = "${stateDir}/wg.key";
      reloadIfChanged = true;
      serviceConfig.ExecReload = pkgs.writeShellScript "wireguard-wg0-reload" ''
        set -eu
        ip=${pkgs.iproute2}/bin/ip
        if ! "$ip" link show dev wg0 >/dev/null 2>&1; then
          "$ip" link add dev wg0 type wireguard
        fi
        "$ip" address replace "${cfg.wgAddress}/16" dev wg0
        ${pkgs.wireguard-tools}/bin/wg set wg0 private-key "${stateDir}/wg.key" listen-port "${toString cfg.wgPort}"
        "$ip" link set up dev wg0
      '';
    };

    # dhcpcd restarts whenever its package or config changes, and by default
    # takes eth0's address and default route down when it stops: every
    # client connection to the gateway lost its route for that moment.
    # Persistent leaves the interface configured across the restart
    # (DECISIONS I-472); the address is Azure's static private one.
    networking.dhcpcd.persistent = true;

    # --- firewall: exactly the ports of §5.1 -------------------------------
    networking.firewall.enable = false; # the nftables table below is the firewall
    networking.nftables.enable = true;
    networking.nftables.ruleset = ''
      table inet repose-edge {
        # Per-source bounds on the gateway port (DECISIONS I-435): open
        # connections from one address, and new ones a second. The
        # gateway's own pre-auth limits are the finer check; these keep a
        # flood from reaching it at all.
        set gw_conns4 { type ipv4_addr; flags dynamic; size 65535; }
        set gw_conns6 { type ipv6_addr; flags dynamic; size 65535; }
        set gw_rate4 { type ipv4_addr; flags dynamic,timeout; timeout 1m; size 65535; }
        set gw_rate6 { type ipv6_addr; flags dynamic,timeout; timeout 1m; size 65535; }
        set pub_conns4 { type ipv4_addr; flags dynamic; size 65535; }
        set pub_conns6 { type ipv6_addr; flags dynamic; size 65535; }
        set pub_rate4 { type ipv4_addr; flags dynamic,timeout; timeout 1m; size 65535; }
        set pub_rate6 { type ipv6_addr; flags dynamic,timeout; timeout 1m; size 65535; }

        # What the hub refused a host, or a guest behind one (DECISIONS
        # I-1368): a packet for another peer, and a packet for this
        # machine outside ICMP echo and the guests' hook ingest. Read
        # with `nft list counter inet repose-edge host_forward_dropped`;
        # the edge VM test (nix/edge/tests) asserts on them.
        counter host_forward_dropped { }
        counter host_input_dropped { }

        chain input {
          type filter hook input priority filter; policy drop;
          iifname "lo" accept
          ct state established,related accept
          ct state invalid drop

          # Public: the user SSH gateway, the preview stub, the WireGuard hub.
          tcp dport 22 ct state new add @gw_conns4 { ip saddr ct count over 64 } counter reject with tcp reset
          tcp dport 22 ct state new add @gw_conns6 { ip6 saddr ct count over 64 } counter reject with tcp reset
          tcp dport 22 ct state new update @gw_rate4 { ip saddr limit rate over 20/second burst 40 packets } counter drop
          tcp dport 22 ct state new update @gw_rate6 { ip6 saddr limit rate over 20/second burst 40 packets } counter drop
          tcp dport 22 accept
          # Public :443 carries webhook deliveries as well as the
          # preview stub. Providers send from a few shared addresses --
          # Stripe's fifteen carry every tenant's deliveries -- so the
          # per-source caps here are far above the gateway port's 64 and
          # 20 a second, and the real rates are per route and per
          # project inside the gateway (DECISIONS I-1110).
          tcp dport 443 ct state new add @pub_conns4 { ip saddr ct count over 256 } counter reject with tcp reset
          tcp dport 443 ct state new add @pub_conns6 { ip6 saddr ct count over 256 } counter reject with tcp reset
          tcp dport 443 ct state new update @pub_rate4 { ip saddr limit rate over 100/second burst 200 packets } counter drop
          tcp dport 443 ct state new update @pub_rate6 { ip6 saddr limit rate over 100/second burst 200 packets } counter drop
          tcp dport 443 accept
          udp dport ${toString cfg.wgPort} accept

          # A host is hostile (DECISIONS I-1368): from a host's address,
          # or a guest's behind it, this machine answers ICMP echo and
          # takes a guest's hook events on 8443, and nothing else: not
          # the operator sshd, not the scrapes, not the view relay. The
          # monitoring peer's scrapes go first because its address is
          # inside the host range (I-170). Dropped packets are counted.
          ${lib.concatStringsSep ruleSep monitoringInput}
          iifname "wg0" ip saddr ${cfg.guestCIDR} tcp dport 8443 accept
          iifname "wg0" ip saddr ${hostSources} icmp type echo-request accept
          iifname "wg0" ip saddr ${hostSources} counter name host_input_dropped drop

          # Operator sshd: the WireGuard network (hosts are dropped above,
          # so this is the control plane and the operator peers) and the
          # documented operator addresses. A "0.0.0.0/0" entry delegates the
          # public IPv4 allowlist to the external cloud firewall (such as AWS
          # sg-edge) while excluding wg0 so untrusted WireGuard peers cannot
          # match it.
          ip saddr 10.255.0.0/16 tcp dport ${toString cfg.operatorSSHPort} accept
          ${lib.concatMapStringsSep "\n          "
            (c:
              if c == "0.0.0.0/0" then
                ''iifname != "wg0" meta nfproto ipv4 tcp dport ${toString cfg.operatorSSHPort} accept''
              else
                ''ip saddr ${c} tcp dport ${toString cfg.operatorSSHPort} accept'')
            cfg.operatorCIDRs}

          # The browser view's relay: the control plane only, never a
          # guest (DECISIONS I-1216). Until then 6081 was admitted from
          # every source on wg0 -- every guest on every host, the
          # monitoring peer and kanali -- for a listener that did not
          # exist. The credential on that leg is the api's own client
          # certificate (VIEW_LISTEN below); this is the filter in front
          # of it.
          iifname "wg0" ip saddr ${cfg.controlWgAddress} tcp dport 6081 accept

          # Scrapes over WireGuard only: node_exporter and the gateway's own
          # metrics, from the peers that are not hosts (the monitoring
          # peer has its own rule above).
          iifname "wg0" tcp dport { 9100, 9102 } accept
          iifname "wg0" icmp type echo-request accept

          # ICMP that keeps TCP working on the public NIC.
          icmp type { destination-unreachable, time-exceeded, parameter-problem, echo-request } limit rate 5/second accept
          icmpv6 type { destination-unreachable, packet-too-big, time-exceeded, parameter-problem, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert } accept
          counter drop
        }

        chain forward {
          type filter hook forward priority filter; policy drop;
          # The gateway originates every connection to a guest, so its return
          # traffic is `established`. A flow a host opens to another peer
          # never becomes established: its first packet is dropped below
          # and conntrack confirms no entry for it.
          ct state established,related accept
          # Prometheus is not in Azure and hosts have no inbound, so a
          # scrape is a packet the edge forwards from the monitoring peer
          # to a host or to the control plane, and Fluent Bit's push to
          # Loki is the same packet the other way; the control plane's
          # remote-write to Prometheus is its own line. Named ports from
          # named addresses. With no monitoring peer declared these lines
          # are absent.
          ${lib.concatStringsSep ruleSep monitoringForward}
          # The one path a host is forwarded through the hub (DECISIONS
          # I-1382): the api's gRPC at the control plane's hub address. A
          # host the operator does not own has no VNet to reach the api
          # by; this is how it registers, streams and is commanded.
          iifname "wg0" oifname "wg0" ip saddr ${cfg.hostCIDR} ip daddr ${cfg.controlWgAddress} tcp dport ${toString cfg.controlGrpcPort} accept
          # And the connector proxy (DECISIONS I-1836, I-1844): an owned
          # host's hostd relays its guests' connector requests there over
          # mutual TLS. From the host's address only, never a guest's.
          iifname "wg0" oifname "wg0" ip saddr ${cfg.hostCIDR} ip daddr ${cfg.controlWgAddress} tcp dport ${toString cfg.controlConnectorProxyPort} accept
          # A host, or a guest behind one, reaches no other peer
          # (DECISIONS I-1368): not another host's wg address or guests,
          # not the control plane on any other port, not the monitoring
          # server beyond its push ports above. Counted, so a stranger's
          # host probing the hub is a number an operator can read.
          iifname "wg0" oifname "wg0" ip saddr ${hostSources} counter name host_forward_dropped drop
          counter drop
        }

        chain output {
          type filter hook output priority filter; policy accept;
        }
      }
    '';

    # --- the gateway service ------------------------------------------------
    # systemd holds the public SSH socket (DECISIONS I-470): while no
    # gateway runs (a crash, a restart) a client's connection waits in the
    # backlog and is served by the next one, where it was refused before.
    # Only :22; 443 and the WireGuard listeners are the gateway's own and
    # pass to a successor on a handover.
    systemd.sockets.gateway-ssh = {
      description = "repose SSH gateway socket";
      wantedBy = [ "sockets.target" ];
      # Like the service: on a fresh edge nothing may trigger a gateway
      # that cannot start, or connections would queue for nothing.
      unitConfig.ConditionPathExists = [
        "${stateDir}/gateway.crt"
        "${stateDir}/ssh_host_ed25519_key"
      ];
      listenStreams = [ "22" ];
      socketConfig = {
        FileDescriptorName = "ssh";
        Service = "gateway.service";
        Backlog = 4096;
      };
    };

    # A switch reloads the gateway rather than restarting it (DECISIONS
    # I-471): ExecReload is `gateway handover` from the new build, which
    # starts that build on the same sockets, makes it the main process
    # and leaves the old one serving its open sessions until they end.
    # `systemctl restart gateway` still ends every session at once, for a
    # fix that must reach open connections.
    systemd.services.gateway = {
      description = "repose SSH gateway (relay to tenant guests)";
      wantedBy = [ "multi-user.target" ];
      requires = [ "gateway-ssh.socket" ];
      after = [ "network-online.target" "wireguard-wg0.service" "gateway-ssh.socket" ];
      reloadIfChanged = true;
      wants = [ "network-online.target" ];
      # Needs the mTLS client cert, the api CA and the host key; without them
      # it cannot reach /internal or present a verifiable host certificate.
      unitConfig.ConditionPathExists = [
        "${stateDir}/gateway.crt"
        "${stateDir}/ssh_host_ed25519_key"
      ];
      environment = {
        API_URL = cfg.apiUrl;
        GATEWAY_CLIENT_CERT = "${stateDir}/gateway.crt";
        GATEWAY_CLIENT_KEY = "${stateDir}/gateway.key";
        API_CA = "${stateDir}/api-ca.pem";
        HOST_KEY = "${stateDir}/ssh_host_ed25519_key";
        HOST_CERT = "${stateDir}/ssh_host_ed25519_key-cert.pub";
        GATEWAY_SSH_KEY = "${stateDir}/gateway_ssh_key";
        GATEWAY_LISTEN = ":22"; # used only when started without the socket
        GATEWAY_CONTROL = "/run/repose-gateway/control.sock";
        METRICS_LISTEN = "${cfg.wgAddress}:9102";
        HOOK_LISTEN = "${cfg.wgAddress}:8443";
        HOOK_TLS_CERT = "${tlsDir}/edge-internal.crt";
        HOOK_TLS_KEY = "${tlsDir}/edge-internal.key";
        # The browser view's relay (DECISIONS I-1216): the api dials it
        # over WireGuard and authenticates with its own client
        # certificate from the api CA, pinned to the name `api`. The
        # nftables rule narrowing 6081 to the control plane's address is
        # a filter on top of that, never the credential.
        VIEW_LISTEN = "${cfg.wgAddress}:6081";
        VIEW_TLS_CERT = "${tlsDir}/edge-internal.crt";
        VIEW_TLS_KEY = "${tlsDir}/edge-internal.key";
        PREVIEW_LISTEN = ":443";
        PREVIEW_TLS_CERT = "${tlsDir}/wildcard.crt";
        PREVIEW_TLS_KEY = "${tlsDir}/wildcard.key";
        # Webhook deliveries and Option A1 isolated previews on the same
        # :443, by SNI and Host (DECISIONS I-1110, I-2087). The ACME cache
        # is under StateDirectory and not stateDir, which is read-only to
        # this unit. Missing preview.key leaves previews fail-closed (503)
        # without blocking gateway startup.
        WEBHOOK_HOST = cfg.webhookHost;
        WEBHOOK_ACME_CACHE = "/var/lib/repose-gateway/acme";
        WEBHOOK_ACME_EMAIL = cfg.webhookAcmeEmail;
        PREVIEW_HOST = cfg.previewHost;
        PREVIEW_SIGNING_KEY_FILE = cfg.previewSigningKeyFile;
        PREVIEW_FRAME_ANCESTORS = cfg.previewFrameAncestors;
      };
      serviceConfig = {
        ExecStart = "${cfg.gatewayPackage}/bin/gateway serve";
        ExecReload = "${cfg.gatewayPackage}/bin/gateway handover";
        # READY=1 once it serves; on a handover the old process names the
        # new one with MAINPID=, and the new one's READY=1 comes from a
        # process that is not yet the main one, hence all.
        Type = "notify";
        NotifyAccess = "all";
        RuntimeDirectory = "repose-gateway";
        RuntimeDirectoryMode = "0700";
        # The webhook name's certificate and its account key live here.
        # Without it the unit has nowhere to write one, and every
        # restart would ask Let's Encrypt again (DECISIONS I-1110).
        StateDirectory = "repose-gateway";
        StateDirectoryMode = "0700";
        # 443 is privileged, and so is 22 when the gateway runs without its
        # socket; DynamicUser needs the capability to bind them. Everything else the gateway touches is a file it reads and a
        # network dial, which need no privilege.
        DynamicUser = true;
        SupplementaryGroups = [ "repose-edge" ];
        AmbientCapabilities = [ "CAP_NET_BIND_SERVICE" ];
        CapabilityBoundingSet = [ "CAP_NET_BIND_SERVICE" ];
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        ReadOnlyPaths = [ stateDir ];
        RestrictAddressFamilies = [ "AF_INET" "AF_INET6" "AF_UNIX" ];
        Restart = "always";
        RestartSec = 1;
      };
    };

    # --- wgsync: WireGuard peer reconciler ---------------------------------
    # A separate unit so CAP_NET_ADMIN (needed to add peers and routes) is
    # not held by the relay. It loops internally every 30 s (§5.6).
    systemd.services.wgsync = {
      description = "repose WireGuard peer sync from the api host list";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" "wireguard-wg0.service" ];
      wants = [ "network-online.target" ];
      unitConfig.ConditionPathExists = "${stateDir}/gateway.crt";
      path = [ pkgs.wireguard-tools pkgs.iproute2 ];
      environment = {
        API_URL = cfg.apiUrl;
        GATEWAY_CLIENT_CERT = "${stateDir}/gateway.crt";
        GATEWAY_CLIENT_KEY = "${stateDir}/gateway.key";
        API_CA = "${stateDir}/api-ca.pem";
        WG_INTERFACE = "wg0";
        WG_STATIC_PEERS = lib.concatMapStringsSep "," (p: p.publicKey) cfg.staticPeers;
      };
      serviceConfig = {
        ExecStart = "${cfg.gatewayPackage}/bin/gateway wgsync";
        DynamicUser = true;
        SupplementaryGroups = [ "repose-edge" ];
        AmbientCapabilities = [ "CAP_NET_ADMIN" ];
        CapabilityBoundingSet = [ "CAP_NET_ADMIN" ];
        NoNewPrivileges = true;
        Restart = "always";
        RestartSec = 5;
      };
    };

    # A group the gateway and wgsync join to read the certificates and keys
    # under stateDir that repose-admin/workstream 11 place there (mode 0640
    # root:repose-edge).
    users.groups.repose-edge = { };
    systemd.tmpfiles.rules = [
      "d ${stateDir} 0750 root repose-edge -"
      "d ${tlsDir} 0750 root repose-edge -"
    ];

    # --- operator sshd on 2222 --------------------------------------------
    # Key-only; the nftables table and the NSG restrict who reaches it. Root
    # is the only account (this is an appliance), certificate or the deploy
    # key. Password auth off, and a verbose log so a probe is recorded
    # (review M-2).
    services.openssh = {
      enable = true;
      ports = [ cfg.operatorSSHPort ];
      openFirewall = false;
      settings = {
        PermitRootLogin = "prohibit-password";
        PasswordAuthentication = false;
        KbdInteractiveAuthentication = false;
        AllowUsers = [ "root" ];
        LogLevel = "VERBOSE";
        X11Forwarding = false;
      };
    };

    # --- observability -----------------------------------------------------
    services.prometheus.exporters.node = {
      enable = true;
      port = 9100;
      listenAddress = cfg.wgAddress;
      enabledCollectors = [ "systemd" "textfile" ];
    };
    systemd.services.prometheus-node-exporter = {
      after = [ "wireguard-wg0.service" ];
      unitConfig.ConditionPathExists = "${stateDir}/wg.key";
    };

    services.fluent-bit = lib.mkIf (cfg.lokiUrl != "") (
      let
        # lokiUrl is scheme://host[:port][/path]; take host and port.
        afterScheme = lib.last (lib.splitString "://" cfg.lokiUrl);
        hostPort = builtins.head (lib.splitString "/" afterScheme);
        lokiHost = builtins.head (lib.splitString ":" hostPort);
        parts = lib.splitString ":" hostPort;
        lokiPort = if lib.length parts > 1 then lib.last parts else "3100";
      in {
        enable = true;
        settings = {
          service.flush = 5;
          pipeline = {
            inputs = [{ name = "systemd"; tag = "edge.*"; read_from_tail = "on"; }];
            # The unit name as `component` and `service_name`, like a
            # host's (nix/hosts/fluent-bit.nix): Grafana groups log streams
            # by service_name and shows "unknown_service" without it.
            filters = [{
              name = "lua";
              match = "*";
              call = "unit";
              script = "${pkgs.writeText "repose-edge-labels.lua" ''
                function unit(tag, ts, record)
                  local u = record["_SYSTEMD_UNIT"] or record["SYSLOG_IDENTIFIER"] or "kernel"
                  u = string.gsub(u, "%.service$", "")
                  u = string.gsub(u, "@.*$", "")
                  u = string.gsub(u, "^session%-%d+%.scope$", "session")
                  record["component"] = u
                  record["service_name"] = u
                  return 2, ts, record
                end
              ''}";
            }];
            outputs = [{
              name = "loki";
              match = "*";
              host = lokiHost;
              port = lokiPort;
              labels = "host=edge";
              label_keys = "$component,$service_name";
              line_format = "json";
            }];
          };
        };
      });

    # --- hardening: an appliance, updated by rebuild, never auto ----------
    system.autoUpgrade.enable = false;
    services.fstrim.enable = true;
    documentation.enable = false;
    documentation.nixos.enable = false;
    users.mutableUsers = false;
    # Console-only root password from a file placed by hand, its own
    # password, not the hosts'; locked without it (DECISIONS I-654).
    users.allowNoPasswordLogin = true;
    services.journald.settings.Journal.SystemMaxUse = "2G";
    services.resolved.settings.Resolve = { LLMNR = "false"; MulticastDNS = "false"; };

    # openssl: the gateway's key pair and its certificate requests are made
    # here so the private key never leaves the edge (ops/RUNBOOK.md "Edge").
    environment.systemPackages = with pkgs; [ wireguard-tools iproute2 openssl ];
  };
}
