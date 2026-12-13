# finance/actual-push: the bank record's ledger into Actual Budget
# (task talos-config-ors6). One file of JavaScript around Actual's own
# library, @actual-app/api — which is a copy of the app, and has to be
# the SERVER'S version: bump it in package.json together with the image
# in k8s/apps/actual/deployment.yaml, then `npm install` here and renew
# npmDepsHash (`nix run nixpkgs#prefetch-npm-deps package-lock.json`).
#
# Nothing is compiled: the one native module, better-sqlite3, ships its
# binaries inside the package (prebuilds/), and node loads the glibc one.
#
#   nix build .#actual-push        — bin/actual-push + its tests (a real
#                                    copy of Actual on a scratch budget,
#                                    no server)
#   nix build .#actual-push-image  — the pod image (image.nix)
{ pkgs, lib }:
let nodejs = pkgs.nodejs_24; in
pkgs.buildNpmPackage {
  pname = "actual-push";
  version = "0.1.0";
  src = lib.fileset.toSource {
    root = ./.;
    fileset = lib.fileset.unions [ ./package.json ./package-lock.json ./push.mjs ./push.test.mjs ];
  };
  npmDepsHash = "sha256-MBYnOevs30aQdMT8OYQjg7eQSBexmDo4xI1siH1xy+0=";
  inherit nodejs;
  dontNpmBuild = true;
  nativeBuildInputs = [ pkgs.makeWrapper ];
  doCheck = true;
  checkPhase = ''
    runHook preCheck
    HOME=$TMPDIR node --test push.test.mjs
    runHook postCheck
  '';
  postInstall = ''
    makeWrapper ${nodejs}/bin/node $out/bin/actual-push \
      --add-flags $out/lib/node_modules/actual-push/push.mjs
  '';
  meta.description = "adds the bank record's booked rows to an Actual budget, once each";
}
