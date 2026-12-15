#!/usr/bin/env bash
# Build the homeostat image (homeostat/image.nix, x86_64-linux) and push
# it to ghcr.io/marnyg/homeostat:<rev> — scripts/ghcr-push.sh does the work.
#
#   HUB_BUILDER=mar@nixos homeostat/build.sh   # build + push on the box
#   homeostat/build.sh                          # on a linux host
#
# Pin the printed image@digest in k8s/apps/homeostat/deployment.yaml.
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.homeostat-image marnyg/homeostat
