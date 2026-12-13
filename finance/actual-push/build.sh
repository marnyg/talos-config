#!/usr/bin/env bash
# Build the actual-push image (finance/actual-push/image.nix,
# x86_64-linux) and push it to ghcr.io/marnyg/actual-push:<rev> —
# scripts/ghcr-push.sh does the work. Pin the printed image@digest in
# k8s/apps/finance/actual-push.yaml. A new package on ghcr.io starts
# private: make it public once, or the cluster cannot pull it.
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.actual-push-image marnyg/actual-push
