# homeostat/: the cybernetic loop keeper (epic talos-config-geon).
# Pure Go (modernc sqlite), no cgo, no build tags — `go test ./...` in
# the module is the whole gate and runs here as checkPhase.
#
#   nix build .#homeostat-bin      — host build + tests: bin/homeostat
#   nix build .#homeostat-static   — pkgsStatic (musl) for the image. Linux only.
{ pkgs, lib, self }:
let
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      # .go, the web's embedded assets (wave 3), and the tests' JSON
      # fixtures (sensor/*/testdata, seed/testdata).
      (lib.fileset.fileFilter (f: lib.any f.hasExt [ "go" "html" "css" "js" "svg" "json" ]) ../.)
    ];
  };
  mk = { pkgs', static ? false }:
    pkgs'.buildGo126Module {
      pname = "homeostat";
      version = "0.1.0";
      inherit src;
      # vendorHash: see the canonical note on config-server/nix/default.nix
      # (git add first; the pre-push hook and CI's vendor-hash job cover
      # this module too).
      vendorHash = "sha256-7IC/p5GlD2EZkDXQzkaZ7E19S/ABKEBsg68vt8pykis=";
      env.CGO_ENABLED = 0;
      ldflags = [ "-s" "-w" ];
      checkFlags = [ "-count=1" ];
      meta.description = "Keeps declared variables of a life inside their bands";
    };
in
{
  bin = mk { pkgs' = pkgs; };
  static = mk { pkgs' = pkgs.pkgsStatic; static = true; };
}
