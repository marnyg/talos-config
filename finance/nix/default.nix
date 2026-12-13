# finance/: the owner's bank record — the capturer that reads SpareBank 1's
# personal API into an append-only log, and the read side over it (spike
# talos-config-z7jp). Pure Go, standard library only — no go.sum, so
# `vendorHash = null` and there is no dependency that can rot behind a
# stale cache.
#
#   nix build .#finance-bin     — host build: bin/finance + go test
#   nix build .#finance-static  — pkgsStatic (musl) for the image. Linux only.
#   nix build .#finance-image   — the pod image (../image.nix)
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
    pname = "finance";
    version = "0.1.0";
    inherit src;
    vendorHash = null;
    env.CGO_ENABLED = 0;
    ldflags = [ "-s" "-w" ];
    meta.description = "append-only record of what the owner's bank reports, and the ledger read from it";
  };
in
{
  bin = mk { pkgs' = pkgs; };
  static = mk { pkgs' = pkgs.pkgsStatic; };
}
