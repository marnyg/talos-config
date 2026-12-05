#!/usr/bin/env bash
# Build the health image (health/image.nix, x86_64-linux) and push it to
# ghcr.io/marnyg/health:<rev> — scripts/ghcr-push.sh does the work.
#
#   HUB_BUILDER=mar@nixos health/build.sh   # build + push on the box
#   health/build.sh                          # on a linux host
#
# Pin the printed image@digest in k8s/apps/health/deployment.yaml and
# k8s/apps/health/ingest.yaml (same image, two modes).
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.health-image marnyg/health
