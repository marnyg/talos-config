"""What an adapter file (LoRA, LoKr, ...) is, from its safetensors header
alone: no tensor data is read and nothing of MAX is imported, so the
playground's server can list a folder of them without a GPU process. The
models' own `lora.py` (reading and packing the tensors) build on this.
"""
from __future__ import annotations

import json
from pathlib import Path

_KINDS = (("lokr_w1", "LoKr"), ("lokr_w2", "LoKr"), ("hada_w1_a", "LoHa"), ("lora_A.weight", "LoRA"),
          ("lora_down.weight", "LoRA"), (".diff", "full weight diff"))


def header(path: Path) -> dict:
    """{tensor name: {"dtype", "shape", "data_offsets"}}."""
    with open(path, "rb") as f:
        n = int.from_bytes(f.read(8), "little")
        return {k: v for k, v in json.loads(f.read(n)).items() if k != "__metadata__"}


def adapter_kind(path: Path) -> str:
    """'LoRA', 'LoKr', 'LoHa', 'full weight diff' or 'unknown'."""
    found = {kind for k in header(path) for suffix, kind in _KINDS if k.endswith(suffix)}
    for kind in ("LoKr", "LoHa", "full weight diff", "LoRA"):  # anything non-low-rank wins
        if kind in found:
            return kind
    return "unknown"


def rank(path: Path) -> int:
    """The largest LoRA rank in a file."""
    return max((v["shape"][0] for k, v in header(path).items()
                if k.endswith(("lora_A.weight", "lora_down.weight"))), default=0)


def lokr_shapes(path: Path, module_path=str) -> dict[str, tuple[int, int, int, int]]:
    """LoKr file -> {module: (a1, b1, a2, b2)}: the factor layout a graph is
    compiled for; files sharing it share the graph. `module_path` turns the
    file's module names into the model's (the file's own by default)."""
    h = header(Path(path))
    shapes = {}
    for mod in sorted({k.rsplit(".", 1)[0] for k in h if ".lokr_" in k}):
        def shape(name):
            if f"{mod}.lokr_{name}" in h:
                return h[f"{mod}.lokr_{name}"]["shape"]
            if f"{mod}.lokr_{name}_a" in h:
                return [h[f"{mod}.lokr_{name}_a"]["shape"][0], h[f"{mod}.lokr_{name}_b"]["shape"][1]]
            raise ValueError(f"{Path(path).name}: {mod} has no lokr_{name}")
        if f"{mod}.lokr_t2" in h:
            raise ValueError(f"{Path(path).name}: Tucker-decomposed LoKr (lokr_t2) is for convolutions")
        (a1, b1), (a2, b2) = shape("w1"), shape("w2")
        shapes[module_path(mod)] = (a1, b1, a2, b2)
    return shapes
