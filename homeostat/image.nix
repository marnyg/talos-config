# The homeostat pod image (k8s/apps/homeostat). Built by nix like the
# other in-house images (tasks/image.nix): one static binary on a
# scratch rootfs. x86_64-linux only; from a laptop:
#
#   homeostat/build.sh   # HUB_BUILDER=mar@nixos: build, push ghcr.io/marnyg/homeostat:<rev>
#
# What is in it:
#   /usr/local/bin/homeostat     static musl (cmd/homeostat)
#   /var/lib/homeostat           the data mount point (homeostat.db = the ledger)
#   /var/run/homeostat/secrets   the Secret's mount point: the system's reach
#   /etc/ssl/certs               cacert: OpenRouter and met.no are web PKI
#   /usr/share/zoneinfo          Go's time.LoadLocation needs it for -tz
#
# User 65534 (PSS restricted); the PVC is fsGroup'd to match.
{ pkgs, lib, self, nix2container, homeostat }:
let
  root = pkgs.runCommand "homeostat-root" { } ''
    mkdir -p $out/usr/local/bin $out/var/lib/homeostat $out/var/run/homeostat/secrets $out/tmp $out/etc/ssl/certs
    ln -s ${homeostat}/bin/homeostat $out/usr/local/bin/homeostat
    ln -s ${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt $out/etc/ssl/certs/ca-certificates.crt
  '';
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/homeostat";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  copyToRoot = [ pkgs.tzdata root ];
  config = {
    Entrypoint = [ "/usr/local/bin/homeostat" ];
    Cmd = [ "-data" "/var/lib/homeostat" "-listen" ":8080" ];
    Env = [
      "PATH=/usr/local/bin"
      "ZONEINFO=/share/zoneinfo"
      "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"
    ];
    User = "65534:65534";
    WorkingDir = "/var/lib/homeostat";
    ExposedPorts = { "8080/tcp" = { }; };
  };
}
