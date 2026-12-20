# excalidraw/store/: the blob store behind Excalidraw's share links and
# collaboration rooms (epic talos-config-oupr, bead oupr.3). Pure Go,
# standard library only — no go.sum, so `vendorHash = null` and there is
# no dependency that can rot behind a stale cache. `go test ./...` in
# the module is the whole gate and runs here as checkPhase.
#
#   nix build .#excalidraw-store-bin     — host build + tests: bin/excalidraw-store
#   nix build .#excalidraw-store-static  — pkgsStatic (musl) for the image. Linux only.
#   nix build .#excalidraw-store-image   — the pod image (../image.nix)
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
    pname = "excalidraw-store";
    version = "0.1.0";
    inherit src;
    vendorHash = null;
    env.CGO_ENABLED = 0;
    ldflags = [ "-s" "-w" ];
    checkFlags = [ "-count=1" ];
    # A cmd-less single package is named after its directory, and
    # `store` says nothing in a process list.
    postInstall = ''
      mv $out/bin/store $out/bin/excalidraw-store
    '';
    meta = {
      description = "opaque blob store for Excalidraw share links, rooms and files";
      mainProgram = "excalidraw-store";
    };
  };
in
{
  bin = mk { pkgs' = pkgs; };
  static = mk { pkgs' = pkgs.pkgsStatic; };
}
