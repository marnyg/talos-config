# The excalidraw-store pod image (k8s/apps/excalidraw, bead oupr.6).
# One static binary on a scratch rootfs, like vmpower/image.nix and
# workouts/image.nix. x86_64-linux only; from a laptop:
#
#   excalidraw/store/build.sh   # HUB_BUILDER=mar@nixos: build, push ghcr.io/marnyg/excalidraw-store:<rev>
#
# What is in it:
#   /usr/local/bin/excalidraw-store   static musl (cmd-less single package)
#   /var/lib/excalidraw-store         the data mount point (scenes/ rooms/ files/)
#
# No CA bundle and no tzdata on purpose: the binary dials nothing and
# formats no local time. No /tmp either — a write is staged beside its
# destination, on the volume, so the root filesystem can be read-only.
#
# User 65534 (PSS restricted); the PVC is fsGroup'd to match.
{ pkgs, lib, self, nix2container, excalidrawStore }:
let
  root = pkgs.runCommand "excalidraw-store-root" { } ''
    mkdir -p $out/usr/local/bin $out/var/lib/excalidraw-store
    ln -s ${excalidrawStore}/bin/excalidraw-store $out/usr/local/bin/excalidraw-store
  '';
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/excalidraw-store";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  copyToRoot = [ root ];
  config = {
    Entrypoint = [ "/usr/local/bin/excalidraw-store" ];
    Cmd = [ "-data" "/var/lib/excalidraw-store" "-listen" ":8080" ];
    Env = [ "PATH=/usr/local/bin" ];
    User = "65534:65534";
    WorkingDir = "/var/lib/excalidraw-store";
    ExposedPorts = { "8080/tcp" = { }; };
  };
}
