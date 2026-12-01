#!/usr/bin/env python3
"""h3_nvfp4_quant against Comfy's quantize_nvfp4 (ref_nvfp4_quant.py) and,
at unit scale, against MAX's own quantize_dynamic_block_scaled.

Block scales must be byte-identical. Decoded values: exact at K=5376 and
7168; at K=14336 Comfy rounds exact 0.25 ties up (its other K paths and
this kernel round them to even, i.e. to 0), ~1e-4 of the codes. Where an
E4M3 scale underflows to 0, Comfy writes +-6 codes and this kernel 0:
both decode to 0, so codes are compared through their values.
"""
import numpy as np
from max.driver import CPU, Accelerator, Buffer
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.nn.common_layers.quant_ops import quantize_dynamic_block_scaled
from max.experimental.tensor import Tensor, TensorType
from max.pipelines.lib.bfloat16_utils import float32_to_bfloat16_as_uint16

import h3

E2M1 = np.array([0, .5, 1, 1.5, 2, 3, 4, 6, -0., -.5, -1, -1.5, -2, -3, -4, -6], dtype=np.float32)
dev = Accelerator()
ref = np.load("/tmp/h3-nvfp4-quant-ref.npz")


def bf16(x):
    bits = float32_to_bfloat16_as_uint16(np.ascontiguousarray(x, dtype=np.float32))
    return Tensor(storage=Buffer.from_numpy(bits).to(dev).view(DType.bfloat16, bits.shape))


def fp8_to_f32(u8):
    """E4M3FN bytes -> float32 (no NaN in these tests)."""
    u8 = u8.astype(np.int32)
    sign = np.where(u8 & 0x80, -1.0, 1.0)
    e, m = (u8 >> 3) & 0xF, u8 & 7
    return (sign * np.where(e == 0, m / 8 * 2.0 ** -6, (1 + m / 8) * 2.0 ** (e - 7))).astype(np.float32)


def decode(q, s5, m, k):
    """Packed low-nibble-first codes + rank-5 scales -> [m, k] (without g)."""
    codes = np.stack([q & 0xF, q >> 4], axis=-1).reshape(q.shape[0], -1)
    flat = s5.reshape(-1, 32, 4, 4)  # [tiles, 32, 4, 4] with tiles = (m/128)*(k/64)
    s = flat.reshape(-1, k // 64, 32, 4, 4).transpose(0, 3, 2, 1, 4).reshape(-1, k // 16)[:m]
    return E2M1[codes[:m]] * np.repeat(fp8_to_f32(s), 16, axis=1)


class Mine(Module[..., tuple[Tensor, Tensor]]):
    def __init__(self, m, k):
        self.m, self.k = m, k

    def forward(self, x, g):
        rows = (self.m + 127) // 128
        return F.custom("h3_nvfp4_quant", device=x.device, values=[x, g], out_types=[
            TensorType(DType.uint8, [self.m, self.k // 2], x.device),
            TensorType(DType.float8_e4m3fn, [rows, self.k // 64, 32, 4, 4], x.device)])


class Scale(Module[[Tensor], Tensor]):
    def forward(self, x):
        return F.custom("h3_nvfp4_scale", device=x.device, values=[x],
                        out_types=[TensorType(DType.float32, [1 + 1024], x.device)])[0][:1]


class Theirs(Module[[Tensor], tuple[Tensor, Tensor]]):
    def forward(self, x):
        return quantize_dynamic_block_scaled(x, tensor_sf=1.0, sf_vector_size=16,
                                             scales_type=DType.float8_e4m3fn, out_type=DType.uint8)


def u8(t):
    """Device tensor of any 1-byte dtype -> host uint8 array."""
    return t.driver_tensor.to(CPU()).view(DType.uint8, tuple(int(d) for d in t.shape)).to_numpy()


ok = True
for name in ("a", "b", "c"):
    x, g = ref[f"{name}_x"], ref[f"{name}_g"]
    m, k = x.shape
    with F.lazy():
        mine = Mine(m, k)
    run = mine.compile(TensorType(DType.bfloat16, [m, k], dev), TensorType(DType.float32, [1], dev),
                       custom_extensions=[h3.KERNELS])
    q, s = run(bf16(x), Tensor.from_dlpack(g).to(dev))
    q, s_bytes = u8(q), u8(s)
    with F.lazy():
        scale = Scale()
    g_max = scale.compile(TensorType(DType.bfloat16, [m, k], dev), custom_extensions=[h3.KERNELS])(bf16(x)).to_numpy()
    print(f"{name}: h3_nvfp4_scale g {g_max[0]!r} vs Comfy {g[0]!r}")
    ok &= g_max[0] == g[0]
    cq = ref[f"{name}_q"][:m]  # Comfy pads rows to 16
    cq_lo = ((cq << 4) | (cq >> 4)).astype(np.uint8)  # Comfy is high-nibble-first
    cs = ref[f"{name}_s"].reshape(-1)
    q_eq = np.mean(q == cq_lo)
    s_eq = np.mean(s_bytes.reshape(-1) == cs)
    dm, dc = decode(q, s_bytes, m, k), decode(cq_lo, cs, m, k)
    v_eq = np.mean(dm == dc)
    print(f"{name} [{m},{k}] g={g[0]:.4g}: vs Comfy codes {q_eq:.6f}, scales {s_eq:.6f}, decoded values {v_eq:.6f}")
    ok &= v_eq >= 0.9999 and s_eq == 1.0
    if v_eq < 1.0:
        r, c = np.nonzero(dm != dc)
        sc = decode(np.full_like(q, 0x22), s_bytes, m, k)  # 1.0 codes -> block scale
        for i in range(min(6, len(r))):
            t = sc[r[i], c[i]] * g[0]
            print(f"    x={x[r[i], c[i]]:.9g} x/total={x[r[i], c[i]] / t:.9g} mine={dm[r[i], c[i]] / sc[r[i], c[i]]} comfy={dc[r[i], c[i]] / sc[r[i], c[i]]}")
    if name == "a":
        # unit scale: MAX's own quantizer
        with F.lazy():
            theirs = Theirs()
        run2 = theirs.compile(TensorType(DType.bfloat16, [m, k], dev))
        tq, ts = run2(bf16(x))
        q1, s1 = run(bf16(x), Tensor.from_dlpack(np.ones(1, np.float32)).to(dev))
        tq, q1, ts_b, s1_b = u8(tq), u8(q1), u8(ts), u8(s1)
        d1, dt = decode(q1, s1_b, m, k), decode(tq, ts_b, m, k)
        print(f"  unit scale vs MAX quantize_dynamic_block_scaled: codes {np.mean(q1 == tq):.6f}, "
              f"scales {np.mean(s1_b == ts_b):.6f}, decoded values {np.mean(d1 == dt):.6f}")
print("PASS" if ok else "FAIL")
