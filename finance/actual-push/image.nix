# The actual-push image (k8s/apps/finance/actual-push.yaml): node and
# the package from default.nix, nothing else. x86_64-linux only:
#
#   finance/actual-push/build.sh   # build, push ghcr.io/marnyg/actual-push:<rev>
#
# No CA bundle on purpose: both peers are in-cluster Services over
# plain HTTP (finance-read, actual). User 65534 (PSS restricted); the
# budget file it downloads goes to /tmp, an emptyDir in the manifest.
{ pkgs, lib, self, nix2container, actualPush }:
let
  root = pkgs.runCommand "actual-push-root" { } ''
    mkdir -p $out/usr/local/bin $out/tmp
    ln -s ${actualPush}/bin/actual-push $out/usr/local/bin/actual-push
  '';
in
nix2container.buildImage {
  name = "ghcr.io/marnyg/actual-push";
  tag = self.shortRev or self.dirtyShortRev or "dev";
  copyToRoot = [ root ];
  config = {
    Entrypoint = [ "/usr/local/bin/actual-push" ];
    Env = [ "PATH=/usr/local/bin" "HOME=/tmp" "DATA_DIR=/tmp/actual" ];
    User = "65534:65534";
    WorkingDir = "/tmp";
  };
}
