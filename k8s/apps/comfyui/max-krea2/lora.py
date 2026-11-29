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

import json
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
        shape = tuple(int(d) for d in wd.shape)
        # an explicit shape: Buffer.view() without one fails on 0-d tensors
        # (kohya/LyCORIS store `alpha` as a bf16 scalar)
        u16 = buf.view(DType.uint16, shape or (1,)).to_numpy().reshape(shape)
        return (u16.astype(np.uint32) << 16).view(np.float32)
    return buf.to_numpy().astype(np.float32)


_KINDS = (("lokr_w1", "LoKr"), ("lokr_w2", "LoKr"), ("hada_w1_a", "LoHa"), ("lora_A.weight", "LoRA"),
          ("lora_down.weight", "LoRA"), (".diff", "full weight diff"))


def adapter_kind(path: Path) -> str:
    """'LoRA', 'LoKr', 'LoHa', 'full weight diff' or 'unknown', from the
    safetensors header alone (no tensor data is read)."""
    with open(path, "rb") as f:
        n = int.from_bytes(f.read(8), "little")
        keys = [k for k in json.loads(f.read(n)) if k != "__metadata__"]
    found = {kind for k in keys for suffix, kind in _KINDS if k.endswith(suffix)}
    for kind in ("LoKr", "LoHa", "full weight diff", "LoRA"):  # anything non-low-rank wins
        if kind in found:
            return kind
    return "unknown"


def read(path: Path) -> tuple[dict[str, dict[str, np.ndarray]], list[str]]:
    """LoRA file -> {module path: {A, B[, alpha]}} and the skipped keys."""
    kind = adapter_kind(path)
    if kind != "LoRA":
        raise ValueError(f"{Path(path).name} is a {kind} adapter, not a low-rank LoRA: its delta is not "
                         "low-rank, so the rank-limited side path cannot apply it")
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


def best_rank(A: np.ndarray, B: np.ndarray, r: int) -> tuple[np.ndarray, np.ndarray, float]:
    """B @ A ([out,K] @ [K,in]) -> its best rank-r factors (A' [r,in], B' [out,r]) and the energy share kept."""
    # Only K x K work besides four skinny GEMMs: with Gb = B^T B = Vb Db Vb^T
    # and Sb = Vb Db^1/2 Vb^T (likewise Sa from A A^T), B = Qb Sb and
    # A = Sa Qa^T with orthonormal Qb = B Sb^+, Qa^T = Sa^+ A, so B A has the
    # singular values of the core Sb Sa. Pseudo-inverses keep it exact for
    # rank-deficient stacks (the same LoRA twice).
    def sqrt_pinv(g):
        w, v = np.linalg.eigh(g)
        w = np.clip(w, 0.0, None)
        keep = w > w.max(initial=0.0) * 1e-12
        root = np.sqrt(w)
        inv = np.where(keep, 1.0 / np.where(keep, root, 1.0), 0.0)
        return (v * root) @ v.T, (v * inv) @ v.T

    B32, A32 = B.astype(np.float32), A.astype(np.float32)
    sb, sb_pinv = sqrt_pinv((B32.T @ B32).astype(np.float64))
    sa, sa_pinv = sqrt_pinv((A32 @ A32.T).astype(np.float64))
    u, s, vt = np.linalg.svd(sb @ sa)
    root = np.sqrt(s[:r])
    B2 = B32 @ (sb_pinv @ u[:, :r] * root).astype(np.float32)               # [out, r]
    A2 = (root[:, None] * vt[:r] @ sa_pinv).astype(np.float32) @ A32         # [r, in]
    share = float((s[:r] ** 2).sum() / max((s ** 2).sum(), 1e-30))
    return A2, B2, share


class Packer:
    """Packs LoRAs into the two flat inputs `install_lora`'s layout describes."""

    def __init__(self, layout: dict, rank: int, sizes: tuple[int, int]) -> None:
        self.layout, self.rank, self.sizes = layout, rank, sizes
        self._files: dict[Path, tuple[dict, list[str]]] = {}

    def load(self, path: Path):
        """Cached per (path, mtime): a file replaced on disk is read again."""
        path = Path(path)
        key = (path, path.stat().st_mtime_ns)
        if key not in self._files:
            self._files = {k: v for k, v in self._files.items() if k[0] != path}
            self._files[key] = read(path)
        return self._files[key]

    def pack(self, loras: list[tuple[Path, float]]) -> tuple[np.ndarray, np.ndarray, list[str]]:
        """[(file, strength)] -> (A, B) as bf16 bits (uint16), plus warnings.

        Any number of LoRAs. Per target the combined delta sum_i s_i B_i A_i
        has rank K = sum of the ranks touching it; within the budget R the
        factors are stacked as they are (exact). Above it, the delta is
        replaced by its best rank-R approximation (Eckart-Young), computed
        without forming the out x in matrix: QR of B and of A^T, then the
        SVD of the small K x K core. The warning reports the share of the
        delta's energy (squared Frobenius norm) that was kept.
        """
        a = np.zeros(self.sizes[0], dtype=np.float32)
        b = np.zeros(self.sizes[1], dtype=np.float32)
        warnings: list[str] = []
        factors: dict[str, list[tuple[np.ndarray, np.ndarray]]] = {}  # path -> [(A [r,in], sB [out,r])]
        for path, strength in loras:
            mods, skipped = self.load(path)
            unknown = sorted(p for p in mods if p not in self.layout)
            if unknown:
                warnings.append(f"{Path(path).name}: {len(unknown)} unknown modules, e.g. {unknown[:3]}")
            if skipped:
                warnings.append(f"{Path(path).name}: skipped {len(skipped)} keys, e.g. {skipped[:3]}")
            for p, m in mods.items():
                if p not in self.layout or "A" not in m or "B" not in m:
                    continue
                _, _, n_in, n_out = self.layout[p]
                lr = m["A"].shape[0]
                scale = strength * (float(m["alpha"].reshape(-1)[0]) / lr if "alpha" in m else 1.0)
                factors.setdefault(p, []).append((m["A"].reshape(lr, n_in), m["B"].reshape(n_out, lr) * scale))

        kept = []
        for p, fs in factors.items():
            a_off, b_off, n_in, n_out = self.layout[p]
            A = np.concatenate([f[0] for f in fs], axis=0)  # [K, in]
            B = np.concatenate([f[1] for f in fs], axis=1)  # [out, K]
            if A.shape[0] > self.rank:
                A, B, share = best_rank(A, B, self.rank)
                kept.append(share)
            k = A.shape[0]
            a[a_off:a_off + n_in * self.rank].reshape(n_in, self.rank)[:, :k] = A.T
            b[b_off:b_off + self.rank * n_out].reshape(self.rank, n_out)[:k, :] = B.T
        if kept:
            warnings.append(f"combined rank above the budget {self.rank} on {len(kept)} layers: "
                            f"best rank-{self.rank} approximation keeps {100 * min(kept):.1f}% (worst layer) / "
                            f"{100 * float(np.mean(kept)):.1f}% (mean) of the delta's energy")
        return float32_to_bfloat16_as_uint16(a), float32_to_bfloat16_as_uint16(b), warnings

    def rank_of(self, path: Path) -> int:
        mods, _ = self.load(path)
        return max((m["A"].shape[0] for m in mods.values() if "A" in m), default=0)

    @staticmethod
    def to_device(bits: np.ndarray, dev):
        from max.experimental.tensor import Tensor

        buf = Buffer.from_numpy(np.ascontiguousarray(bits)).to(dev).view(DType.bfloat16, bits.shape)
        return Tensor(storage=buf)
