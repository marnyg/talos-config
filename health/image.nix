# The health pod image (k8s/apps/health): the archive and the read side
# (two containers of one Deployment) and the ingest CronJob all run it. One static binary on a scratch rootfs,
# like vmpower/image.nix. x86_64-linux only; from a laptop:
#
#   health/build.sh      # HUB_BUILDER=mar@nixos: build, push ghcr.io/marnyg/health:<rev>
#
# What is in it:
#   /usr/local/bin/health   static musl
#   /var/lib/health         the archive's mount point
#
# No CA bundle on purpose: the only peer is the in-cluster Service over
# plain HTTP — there is no web PKI in this binary's path. No zoneinfo
# either: the read side embeds it (time/tzdata).
#
# User 65534 (PSS restricted). The ingest CronJob overrides the uid to
# Syncthing's, whose files it reads.
{ pkgs, lib, self, nix2container, health }:
let
  root = pkgs.runCommand "health-root" { } ''
    mkdir -p $out/usr/local/bin $out/var/lib/health $out/tmp
    ln -s ${health}/bin/health $out/usr/local/bin/health
  '';
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/health";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  copyToRoot = [ root ];
  config = {
    Entrypoint = [ "/usr/local/bin/health" ];
    Cmd = [ "serve" "-data" "/var/lib/health" "-listen" ":8080" ];
    Env = [ "PATH=/usr/local/bin" ];
    User = "65534:65534";
    WorkingDir = "/var/lib/health";
    ExposedPorts = { "8080/tcp" = { }; };
  };
}
