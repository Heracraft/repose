# The Go binaries that ship inside a guest, built from the repository root.
#
# The generated protobuf code is tracked in git, but it is regenerated here
# by `buf` with local plugins so a stale checkout cannot ship stale stubs. That keeps the build
# offline and reproducible: buf compiles the .proto files itself, so no
# network and no remote plugin is involved.
#
# Builds every Go binary in the repo: guestd and repose-hook (04), hostd and
# hostdev (03), api and repose-admin (05). Used by the flake's packages,
# nix/guest/base (02) and nix/hosts (01).
{ pkgs, lib, go, version ? "dev" }:

# go 1.26.11 fixes 13 standard-library vulnerabilities the code reaches
# (DECISIONS I-1922); refuse an older toolchain rather than ship one.
assert lib.versionAtLeast go.version "1.26.11";

let
  buildGoModule = pkgs.buildGoModule.override { inherit go; };
  root = ../.;

  # Only what the Go build reads, so an edit to docs or apps/ does not rebuild
  # the guest.
  src = lib.cleanSourceWith {
    name = "repose-go-src";
    src = root;
    filter = path: type:
      let rel = lib.removePrefix (toString root + "/") (toString path);
      # An entry names a file or a directory; a directory's ancestors are
      # kept too, or cleanSourceWith never descends to it. test/fake-logto
      # is imported by cmd/fake-logto (the dashboard's dev login), so the
      # vendor step needs it without the rest of test/.
      # images/hostd-bundle's files.go is imported by
      # internal/hostd/hostfiles (DECISIONS I-1638) and embeds the host
      # files named here; the rest of that image tree is not Go's.
      # Every path in its //go:embed line must be listed here, or the hostd
      # build fails with "no matching files found" (2026-12-11, and again
      # 2026-12-21 for the WireGuard watchdog). TestFlakeSourceKeepsEveryEmbed
      # in images/hostd-bundle holds the two lists together.
      in lib.any (p: rel == p || lib.hasPrefix (p + "/") rel || lib.hasPrefix (rel + "/") p)
        [ "go.mod" "go.sum" "cmd" "internal" "proto" "buf.yaml" "test/fake-logto"
          "images/hostd-bundle/files.go"
          "images/hostd-bundle/host/bin/repose-zram"
          "images/hostd-bundle/host/bin/repose-snapshots-volume"
          "images/hostd-bundle/host/systemd/repose-zram.service"
          "images/hostd-bundle/host/systemd/repose-snapshots-volume.service"
          "images/hostd-bundle/host/bin/repose-hostd-update"
          "images/hostd-bundle/host/systemd/repose-hostd-update.service"
          "images/hostd-bundle/host/etc/repose/channel.pub"
          "images/hostd-bundle/host/bin/repose-wg-watchdog"
          "images/hostd-bundle/host/systemd/repose-wg-watchdog.service"
          "images/hostd-bundle/host/systemd/repose-wg-watchdog.timer"
          "images/hostd-bundle/host/systemd/repose-guest-park.service"
          "images/hostd-bundle/host/systemd/guest@.service.d/10-repose.conf"
          "images/hostd-bundle/host/systemd/virtiofsd@.service.d/10-repose.conf"
          "images/hostd-bundle/host/systemd/virtiofsd-auth@.service.d/10-repose.conf" ];
  };

  bufTemplate = pkgs.writeText "buf.gen.nix.yaml" (builtins.toJSON {
    version = "v2";
    plugins = [
      {
        local = "protoc-gen-go";
        out = ".";
        opt = "module=github.com/heracraft/repose/internal/gen";
      }
      {
        local = "protoc-gen-go-grpc";
        out = ".";
        opt = "module=github.com/heracraft/repose/internal/gen";
      }
    ];
  });

  generated = pkgs.runCommand "repose-proto-go"
    {
      nativeBuildInputs = [ pkgs.buf pkgs.protoc-gen-go pkgs.protoc-gen-go-grpc ];
    } ''
    # buf writes a cache under $HOME, which the sandbox does not provide.
    export HOME="$NIX_BUILD_TOP/home"
    mkdir -p "$HOME" "$out"
    cd "$out"
    buf generate ${src} --template ${bufTemplate}
  '';

  # One derivation per binary so `${pkg}/bin/<name>` and meta.mainProgram
  # are right for each; they share src and vendorHash.
  mkBin = name: buildGoModule {
    pname = name;
    inherit version src;

    # `nix build ./nix#guestd` prints the expected value when a dependency
    # changes and this no longer matches. It is the vendored module set,
    # so a new import of a package inside a module go.mod already names
    # moves it with go.mod untouched: `acme/autocert` pulled in
    # `x/net/idna` and `x/text` (DECISIONS I-1112).
    vendorHash = "sha256-9tR51+E6aKbTdejCb7AWdeiEdq9t3wMuQJsb5SrbO7Y=";

    postPatch = ''
      mkdir -p internal/gen
      cp -r ${generated}/* internal/gen/
      chmod -R u+w internal/gen
    '';

    subPackages = [ "cmd/${name}" ];

    ldflags = [ "-s" "-w" "-X main.version=${version}" ];

    # The unit tests need a writable /proc fixture tree and fork commands; they
    # run in CI, not in the sandbox.
    doCheck = false;

    meta = {
      description = "repose ${name} (see docs/workstreams/)";
      mainProgram = name;
    };
  };
in
{
  inherit generated;
  guestd = mkBin "guestd";
  # repose-notify and repose-ask are the same binary under the names agents
  # call (DECISIONS I-244), repose-mcp the guest's MCP registry command
  # (I-555) and repose-presence the one that says whether the owner is at
  # the machine (I-1098); it picks the command from argv[0].
  repose-hook = (mkBin "repose-hook").overrideAttrs (old: {
    postInstall = (old.postInstall or "") + ''
      ln -s repose-hook $out/bin/repose-notify
      ln -s repose-hook $out/bin/repose-ask
      ln -s repose-hook $out/bin/repose-mcp
      ln -s repose-hook $out/bin/repose-presence
    '';
  });
  hostd = mkBin "hostd";
  hostdev = mkBin "hostdev";
  api = mkBin "api";
  repose-admin = mkBin "repose-admin";
  repose = mkBin "repose";
  gateway = mkBin "gateway";
}
