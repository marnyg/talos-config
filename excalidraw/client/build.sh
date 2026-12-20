#!/usr/bin/env bash
# Build the Excalidraw client image (excalidraw/client/image.nix,
# x86_64-linux) and push it to ghcr.io/marnyg/excalidraw-client:<rev> —
# scripts/ghcr-push.sh does the work.
#
#   HUB_BUILDER=mar@nixos excalidraw/client/build.sh   # build + push on the box
#   excalidraw/client/build.sh                          # on a linux host
#
# Pin the printed image@digest in k8s/apps/excalidraw.
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.excalidraw-client-image marnyg/excalidraw-client
