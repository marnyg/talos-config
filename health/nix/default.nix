# health/: the health-data archive and its courier (spike
# talos-config-ujfj, task 5kpj). Pure Go, standard library only — no
# go.sum, so `vendorHash = null` and there is no dependency that can rot
# behind a stale cache (vmpower's shape).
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
      (lib.fileset.fileFilter (f: f.hasExt "go") ../.)
    ];
  };
  mk = { pkgs' }: pkgs'.buildGo126Module {
    pname = "health";
    version = "0.1.0";
    inherit src;
    vendorHash = null;
    env.CGO_ENABLED = 0;
    ldflags = [ "-s" "-w" ];
    meta.description = "append-only archive for the owner's FIT files, and the courier that fills it";
  };
in
{
  bin = mk { pkgs' = pkgs; };
  static = mk { pkgs' = pkgs.pkgsStatic; };
}
