#!/usr/bin/env bash
# Build the finance image (finance/image.nix, x86_64-linux) and push it
# to ghcr.io/marnyg/finance:<rev> — scripts/ghcr-push.sh does the work.
#
#   HUB_BUILDER=mar@nixos finance/build.sh   # build + push on the box
#   finance/build.sh                          # on a linux host
#
# Pin the printed image@digest in k8s/apps/finance/deployment.yaml (both
# containers).
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.finance-image marnyg/finance
