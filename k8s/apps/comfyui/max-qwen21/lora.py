"""Host side of the LoRA side path: read Qwen-Image 2.1 LoRA files.

Packing (rank budget, stacking, best rank-R approximation above it) is
max-krea2's `lora.Packer`, loaded from there; only the module names are
this model's. Reads diffusers/PEFT (`transformer.transformer_blocks.N.
attn.to_q.lora_A.weight`), ComfyUI (`diffusion_model.` prefix) and
kohya-style `lora_down`/`lora_up` (+ `.alpha`) names. The math is ComfyUI's:
W' = W + strength * (alpha / rank) * B @ A, alpha defaulting to rank.
`img_mlp.gate_layer` and `img_mlp.proj` are the halves of the fused
`gate_up` (qwen21.install_lora).
"""
from __future__ import annotations

import importlib.util
from pathlib import Path

import numpy as np
from max.graph.weights import load_weights

import qwen21  # also puts ../max-common on sys.path
from adapters import adapter_kind, rank  # noqa: E402,F401  the header-only half

_spec = importlib.util.spec_from_file_location("krea2_lora", Path(qwen21.krea2.__file__).with_name("lora.py"))
krea2_lora = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(krea2_lora)


def module_path(name: str) -> str:
    for prefix in ("diffusion_model.", "transformer."):
        if name.startswith(prefix):
            name = name[len(prefix):]
            break
    return name.replace(".attn.to_out.0", ".attn.to_out")


def read(path: Path) -> tuple[dict[str, dict[str, np.ndarray]], list[str]]:
    """LoRA file -> {module path: {A, B[, alpha]}} and the skipped keys."""
    kind = adapter_kind(path)
    if kind != "LoRA":
        raise ValueError(f"{Path(path).name} is a {kind} adapter, not a low-rank LoRA")
    mods: dict[str, dict] = {}
    skipped = []
    for key, w in load_weights([Path(path)]).items():
        for suffix, part in krea2_lora._KIND:
            if key.endswith("." + suffix):
                mods.setdefault(module_path(key[:-len(suffix) - 1]), {})[part] = krea2_lora._numpy(w.data())
                break
        else:
            skipped.append(key)
    return mods, skipped


class Packer(krea2_lora.Packer):
    def load(self, path: Path):
        return self._cached(path, read)


def budget(paths: list[Path], step: int = 64) -> int:
    """A rank budget that stacks these LoRAs exactly: the sum of their
    ranks, rounded up to a multiple of `step` (each budget is its own
    compiled graph, so few distinct values)."""
    total = sum(rank(p) for p in paths)
    return max(step, -(-total // step) * step)
