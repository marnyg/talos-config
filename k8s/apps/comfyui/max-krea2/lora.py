"""Host side of krea2's LoRA side path: read LoRA files, pack them.

Reads the three layouts seen for Krea 2: diffusers / ai-toolkit
(`transformer.transformer_blocks.N.attn.to_q.lora_A.weight`), ComfyUI
(`diffusion_model.blocks.N.attn.wq.lora_A.weight`) and kohya-style
`lora_down`/`lora_up` (+ `.alpha`). The math is ComfyUI's:
W' = W + strength * (alpha / rank) * B @ A, alpha defaulting to rank.
Bias deltas (`diff_b`) and full-weight diffs are not supported: they are
reported and skipped.
"""
from __future__ import annotations

import re
from pathlib import Path

import numpy as np
from max.driver import Buffer
from max.dtype import DType
from max.graph.weights import load_weights
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

import krea2

# comfy/utils.py krea2_to_diffusers, inverted, onto this port's names
_BLOCK = {"attn.to_q": "attn.wq", "attn.to_k": "attn.wk", "attn.to_v": "attn.wv", "attn.to_gate": "attn.gate",
          "attn.to_out.0": "attn.wo", "attn.to_out": "attn.wo",
          "ff.gate": "mlp.gate", "ff.up": "mlp.up", "ff.down": "mlp.down"}
_BASIC = {"img_in": "first", "time_embed.linear_1": "tmlp_in", "time_embed.linear_2": "tmlp_out",
          "time_mod_proj": "tproj", "txt_in.linear_1": "txtmlp_in", "txt_in.linear_2": "txtmlp_out",
          "text_fusion.projector": "txtfusion.projector", "final_layer.linear": "last.linear",
          # ComfyUI's nn.Sequential indices
          "tmlp.0": "tmlp_in", "tmlp.2": "tmlp_out", "tproj.1": "tproj", "txtmlp.1": "txtmlp_in",
          "txtmlp.3": "txtmlp_out"}
_KIND = (("lora_A.weight", "A"), ("lora_down.weight", "A"), ("lora_B.weight", "B"), ("lora_up.weight", "B"),
         ("alpha", "alpha"))


def module_path(name: str) -> str:
    for prefix in ("diffusion_model.", "transformer."):
        if name.startswith(prefix):
            name = name[len(prefix):]
            break
    if name in _BASIC:
        return _BASIC[name]
    m = re.fullmatch(r"(transformer_blocks|text_fusion\.(?:layerwise|refiner)_blocks)\.(\d+)\.(.+)", name)
    if m:
        where = "blocks" if m[1] == "transformer_blocks" else m[1].replace("text_fusion.", "txtfusion.")
        return f"{where}.{m[2]}.{_BLOCK.get(m[3], m[3])}"
    return name  # already this port's naming (blocks.N.attn.wq, txtfusion..., first, last.linear)


def _numpy(wd) -> np.ndarray:
    buf = wd.to_buffer()
    if wd.dtype == DType.bfloat16:
        u16 = buf.view(DType.uint16).to_numpy()
        return (u16.astype(np.uint32) << 16).view(np.float32)
    return buf.to_numpy().astype(np.float32)


def read(path: Path) -> tuple[dict[str, dict[str, np.ndarray]], list[str]]:
    """LoRA file -> {module path: {A, B[, alpha]}} and the skipped keys."""
    mods: dict[str, dict] = {}
    skipped = []
    for key, w in load_weights([Path(path)]).items():
        for suffix, kind in _KIND:
            if key.endswith("." + suffix):
                mods.setdefault(module_path(key[:-len(suffix) - 1]), {})[kind] = _numpy(w.data())
                break
        else:
            skipped.append(key)
    return mods, skipped


class Packer:
    """Packs LoRAs into the two flat inputs `install_lora`'s layout describes."""

    def __init__(self, layout: dict, rank: int, sizes: tuple[int, int]) -> None:
        self.layout, self.rank, self.sizes = layout, rank, sizes
        self._files: dict[Path, tuple[dict, list[str]]] = {}

    def load(self, path: Path):
        path = Path(path)
        if path not in self._files:
            self._files[path] = read(path)
        return self._files[path]

    def pack(self, loras: list[tuple[Path, float]]) -> tuple[np.ndarray, np.ndarray, list[str]]:
        """[(file, strength)] -> (A, B) as bf16 bits (uint16), plus warnings."""
        a = np.zeros(self.sizes[0], dtype=np.float32)
        b = np.zeros(self.sizes[1], dtype=np.float32)
        warnings, row = [], 0
        for path, strength in loras:
            mods, skipped = self.load(path)
            ranks = {m["A"].shape[0] for m in mods.values() if "A" in m}
            r = max(ranks, default=0)
            if row + r > self.rank:
                raise ValueError(f"{Path(path).name}: rank {r} does not fit; {self.rank - row} of the "
                                 f"rank budget {self.rank} left")
            unknown = sorted(p for p in mods if p not in self.layout)
            if unknown:
                warnings.append(f"{Path(path).name}: {len(unknown)} unknown modules, e.g. {unknown[:3]}")
            if skipped:
                warnings.append(f"{Path(path).name}: skipped {len(skipped)} keys, e.g. {skipped[:3]}")
            for p, m in mods.items():
                if p not in self.layout or "A" not in m or "B" not in m:
                    continue
                a_off, b_off, n_in, n_out = self.layout[p]
                lr = m["A"].shape[0]
                scale = strength * (float(m["alpha"].reshape(-1)[0]) / lr if "alpha" in m else 1.0)
                av = a[a_off:a_off + n_in * self.rank].reshape(n_in, self.rank)
                bv = b[b_off:b_off + self.rank * n_out].reshape(self.rank, n_out)
                av[:, row:row + lr] = m["A"].reshape(lr, n_in).T
                bv[row:row + lr, :] = m["B"].reshape(n_out, lr).T * scale
            row += r
        return float32_to_bfloat16_as_uint16(a), float32_to_bfloat16_as_uint16(b), warnings

    @staticmethod
    def to_device(bits: np.ndarray, dev):
        from max.experimental.tensor import Tensor

        buf = Buffer.from_numpy(np.ascontiguousarray(bits)).to(dev).view(DType.bfloat16, bits.shape)
        return Tensor(storage=buf)
