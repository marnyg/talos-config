# The finance pod image (k8s/apps/finance): the capturer and the read
# side (two containers of one Deployment) run it. One static binary on a
# scratch rootfs, like health/image.nix. x86_64-linux only; from a
# laptop:
#
#   finance/build.sh      # HUB_BUILDER=mar@nixos: build, push ghcr.io/marnyg/finance:<rev>
#
# What is in it:
#   /usr/local/bin/finance   static musl
#   /etc/ssl/certs           cacert: the capturer's peer is the bank,
#                            over web PKI. (The kube API is verified
#                            against the mounted ServiceAccount ca.crt,
#                            and the read side dials nothing.)
#   /var/lib/finance         the log's mount point
#
# No zoneinfo: the binary embeds it (time/tzdata).
#
# User 65534 (PSS restricted), matching the manifests.
{ pkgs, lib, self, nix2container, finance }:
let
  root = pkgs.runCommand "finance-root" { } ''
    mkdir -p $out/usr/local/bin $out/var/lib/finance $out/tmp $out/etc/ssl/certs
    ln -s ${finance}/bin/finance $out/usr/local/bin/finance
    ln -s ${pkgs.cacert}/etc/ssl/certs/ca-bundle.crt $out/etc/ssl/certs/ca-certificates.crt
  '';
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/finance";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  copyToRoot = [ root ];
  config = {
    Entrypoint = [ "/usr/local/bin/finance" ];
    Env = [ "PATH=/usr/local/bin" "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt" ];
    User = "65534:65534";
    WorkingDir = "/var/lib/finance";
    ExposedPorts = { "8081/tcp" = { }; };
  };
}
