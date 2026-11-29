#!/usr/bin/env bash
# Build the agent-run image (image.nix, x86_64-linux: sap's agent-child
# plus the batch/tmux modes) and push it to ghcr.io/marnyg/agent-run:<rev>
# — scripts/ghcr-push.sh does the work.
#
#   HUB_BUILDER=mar@nixos k8s/apps/sandbox/build.sh   # build + push on the box
#   k8s/apps/sandbox/build.sh                          # on a linux host
#
# Then pin the printed image@digest in agent.yaml. Only agent.yaml: the
# child pins (sap-provisioner -outfit, sap-parent -image) name sap's
# agent-child, printed by sap's agent/sandbox/build.sh. The package
# must be public for the nodes to pull it (no pull secret in the Job).
set -euo pipefail
exec "$(git rev-parse --show-toplevel)/scripts/ghcr-push.sh" .#packages.x86_64-linux.agent-run-image marnyg/agent-run
