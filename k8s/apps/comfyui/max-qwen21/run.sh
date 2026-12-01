#!/usr/bin/env bash
# Run a Python script with MAX's explicitly pinned CUDA libraries visible:
# cuBLAS (matmul on sm_120) and cuDNN (the VAE's convolutions).
set -euo pipefail

VENV=${MAX_VENV:-"$HOME/disks/1TB-2024/ai/max-venv"}
NV="$VENV/lib/python3.13/site-packages/nvidia"
export LD_LIBRARY_PATH="$NV/cu13/lib:$NV/cudnn/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
exec "$VENV/bin/python" "$@"
