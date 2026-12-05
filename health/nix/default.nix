# health/: the health-data archive, its courier and its read side (spike
# talos-config-ujfj, tasks 5kpj, psv6). Pure Go, static, no cgo.
#
# One dependency since psv6: github.com/muktihari/fit, the FIT decoder
# the read side uses (fit.go). The archive and the courier still import
# the standard library only. So there is a go.sum and a vendorHash now —
# bump the hash with the dependency (canonical note on
# config-server/nix/default.nix; .githooks/pre-push checks it).
#
#   nix build .#health-bin     — host build: bin/health + go test
#   nix build .#health-static  — pkgsStatic (musl) for the image. Linux only.
#   nix build .#health-image   — the pod image (../image.nix)
{ pkgs, lib, self }:
let
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      (lib.fileset.fileFilter (f: f.hasExt "go") ../.)
    ];
  };
  mk = { pkgs' }: pkgs'.buildGo126Module {
    pname = "health";
    version = "0.1.0";
    inherit src;
    vendorHash = "sha256-jfj4AsPnUCQNPK007XQ/Yfl9BMTifOj3q9UKms5VrwY=";
    env.CGO_ENABLED = 0;
    ldflags = [ "-s" "-w" ];
    meta.description = "append-only archive for the owner's FIT files, the courier that fills it, and the read side over it";
  };
in
{
  bin = mk { pkgs' = pkgs; };
  static = mk { pkgs' = pkgs.pkgsStatic; };
}
