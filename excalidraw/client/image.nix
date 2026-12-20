# The Excalidraw client's pod image (bead talos-config-oupr.2). Built by
# nix like the other in-house images: one static binary on a scratch
# rootfs, and here the files it serves. x86_64-linux only; from a laptop:
#
#   excalidraw/client/build.sh   # HUB_BUILDER=mar@nixos: build, push ghcr.io/marnyg/excalidraw-client:<rev>
#
# What is in it:
#   /usr/local/bin/excalidraw-client   static (main.go): files, CSP, cache headers, /healthz
#   /srv/excalidraw                    the web root (nix build .#excalidraw-client)
#   /tmp                               empty; nothing is written anywhere
#
# No CA bundle and no shell: the process opens files and answers on
# :8080. (tzdata, mailcap and iana-etc ride along, ~2.7 MiB: nixpkgs' Go
# names them in every binary it links, used or not.) User 65534 (PSS
# restricted), read-only root fs.
{ pkgs, lib, self, nix2container, web, server }:
let
  root = pkgs.runCommand "excalidraw-client-root" { } ''
    mkdir -p $out/usr/local/bin $out/srv $out/tmp
    ln -s ${server}/bin/excalidraw-client $out/usr/local/bin/excalidraw-client
    ln -s ${web} $out/srv/excalidraw
  '';
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/excalidraw-client";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  copyToRoot = [ root ];
  config = {
    Entrypoint = [ "/usr/local/bin/excalidraw-client" ];
    Cmd = [ "-listen" ":8080" "-root" "/srv/excalidraw" ];
    Env = [ "PATH=/usr/local/bin" ];
    User = "65534:65534";
    WorkingDir = "/tmp";
    ExposedPorts = { "8080/tcp" = { }; };
  };
}
