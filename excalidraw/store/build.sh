#!/usr/bin/env bash
# Build the excalidraw-store image (excalidraw/store/image.nix,
# x86_64-linux) and push it to ghcr.io/marnyg/excalidraw-store:<rev> —
# scripts/ghcr-push.sh does the work.
#
#   HUB_BUILDER=mar@nixos excalidraw/store/build.sh   # build + push on the box
#   excalidraw/store/build.sh                          # on a linux host
#
# Pin the printed image@digest in k8s/apps/excalidraw (bead oupr.6).
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.excalidraw-store-image marnyg/excalidraw-store
