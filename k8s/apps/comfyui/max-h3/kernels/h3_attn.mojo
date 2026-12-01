# INT8 attention for MiniMax H3 on MAX 26.7 (head_dim 128, no mask).
#
# MAX's flash attention is BF16 with FP32 accumulation, ~89 TFLOPS on the RTX
# 5070 Ti: 6.1 ms a block at 2048^2, where ComfyUI's comfy_kitchen INT8
# attention takes 2.7 ms. This is the same idea (SageAttention-style), not
# the same kernel:
#
# h3_attn_prep
#   - K minus its per-head mean over the sequence. q.(k - m) = q.k - q.m is
#     constant along a query's row, so the softmax is unchanged, and the
#     shared offset no longer eats the INT8 range.
#   - Q and K: rotated by the same orthonormal 128-point Hadamard (dot
#     products unchanged, outlier channels spread), then per-token, per-head
#     symmetric INT8 (amax / 127). Q's scale
#     also carries softmax_scale * log2(e), so scores come out in exp2 units.
#   - V: per-channel INT8 over the sequence, stored transposed [H, D, SP]
#     with the keys of every 32-key group permuted (PERM below), so that the
#     P.V MMA takes P straight from the score accumulators' registers.
#   SP is the key count padded to the 64-key tile; padded keys are masked.
#
# h3_int8_attention
#   - Flash-attention loop: a block owns 128 queries of one head (8 warps x
#     16 rows), 64-key K and V tiles arrive by cp.async, double buffered.
#   - S = Q.K^T on signed INT8 m16n8k32 MMA, scaled to FP32; online softmax
#     in FP32 (exp2); P quantized to unsigned INT8 against the *tile's* row
#     maximum (scale per row and tile), so tiles far below the running max
#     keep their resolution; P.V on u8 x s8 MMA, merged into FP32 O.
#   - The row sums use the quantized P, consistent with the numerator.

from std.math import sqrt
from std.math.uutils import udivmod
from std.memory import bitcast
from std.sys import _RegisterPackType
from std.sys._assembly import inlined_assembly

import extensibility
from extensibility import InputTensor, OutputTensor
from layout import TensorLayout, TileTensor, row_major, stack_allocation
from max.gpu import WARP_SIZE, block_idx, lane_id, thread_idx, warp_id
from max.gpu.compute.mma import ld_matrix
from max.gpu.host import DeviceContext
from max.gpu.memory import (
    async_copy,
    async_copy_commit_group,
    async_copy_wait_group,
)
from max.gpu.primitives import warp
from max.gpu.primitives.warp import shuffle_idx, shuffle_xor
from max.gpu.sync import barrier

comptime D = 128
comptime BM = 64  # queries per block
comptime BN = 64  # keys per tile
comptime WARPS = BM // 16
comptime THREADS = WARPS * WARP_SIZE
comptime CHUNK = 128  # tokens per partial in the statistics pass
comptime LOG2E = Float32(1.4426950408889634)
comptime SM_SCALE = Float32(0.08838834764831845)  # 1 / sqrt(128)


@always_inline
def perm(slot: Int) -> Int:
    """Key (within its 32-key group) stored at V^T column `slot`.

    The m16n8k32 A fragment of lane (g, t) holds k = 4t..4t+3 and
    16+4t..16+4t+3; the score accumulators of the same lane hold keys
    8n+2t, 8n+2t+1 for n = 0..3. Slot 4t+j is key [2t, 2t+1, 8+2t, 9+2t][j],
    slot 16+4t+j is that + 16.
    """
    var hi, rest = udivmod(slot, 16)
    var t, j = udivmod(rest, 4)
    return 16 * hi + 2 * t + (j & 1) + 8 * (j >> 1)


@always_inline
def ex2(x: Float32) -> Float32:
    """2^x as one MUFU instruction (ex2.approx.ftz.f32: ~2 ulp; -inf -> 0)."""
    return inlined_assembly[
        "ex2.approx.ftz.f32 $0, $1;", Float32, constraints="=f,f"
    ](x)


@always_inline
def i2f(x: Int32) -> Float32:
    """Exact int32 -> float32 for |x| < 2^22 with two full-rate adds.

    I2F is a quarter-rate instruction; this kernel converts 96 accumulators
    per thread and tile. 0x4B400000 is 1.5 * 2^23: adding it puts x in the
    mantissa of a float whose ulp is 1. Bounds here: |S| <= 127*127*128,
    one tile's P.V <= 255*127*64, both under 2^22.
    """
    return bitcast[DType.float32](x + Int32(0x4B400000)) - Float32(12582912.0)


@always_inline
def mma_s8s8(
    a0: UInt32, a1: UInt32, a2: UInt32, a3: UInt32, b0: UInt32, b1: UInt32,
    c: SIMD[DType.int32, 4],
) -> SIMD[DType.int32, 4]:
    var r = inlined_assembly[
        (
            "mma.sync.aligned.m16n8k32.row.col.s32.s8.s8.s32 "
            "{$0, $1, $2, $3}, {$4, $5, $6, $7}, {$8, $9}, "
            "{$10, $11, $12, $13};"
        ),
        _RegisterPackType[Int32, Int32, Int32, Int32],
        constraints="=r,=r,=r,=r,r,r,r,r,r,r,r,r,r,r",
    ](a0, a1, a2, a3, b0, b1, c[0], c[1], c[2], c[3])
    return SIMD[DType.int32, 4](r[0], r[1], r[2], r[3])


@always_inline
def mma_u8s8(
    a0: UInt32, a1: UInt32, a2: UInt32, a3: UInt32, b0: UInt32, b1: UInt32,
    c: SIMD[DType.int32, 4],
) -> SIMD[DType.int32, 4]:
    var r = inlined_assembly[
        (
            "mma.sync.aligned.m16n8k32.row.col.s32.u8.s8.s32 "
            "{$0, $1, $2, $3}, {$4, $5, $6, $7}, {$8, $9}, "
            "{$10, $11, $12, $13};"
        ),
        _RegisterPackType[Int32, Int32, Int32, Int32],
        constraints="=r,=r,=r,=r,r,r,r,r,r,r,r,r,r,r",
    ](a0, a1, a2, a3, b0, b1, c[0], c[1], c[2], c[3])
    return SIMD[DType.int32, 4](r[0], r[1], r[2], r[3])


@always_inline
def hadamard128(x: SIMD[DType.float32, 4], lane: Int) -> SIMD[DType.float32, 4]:
    """Orthonormal 128-point Walsh-Hadamard transform of a row held as four
    consecutive values per lane (d = 4 lane + i). Two stages in registers,
    five across lanes."""
    var y = x
    var a = y[0] + y[1]
    var b = y[0] - y[1]
    var c = y[2] + y[3]
    var e = y[2] - y[3]
    y = SIMD[DType.float32, 4](a + c, b + e, a - c, b - e)
    comptime for m in range(5):
        comptime bit = 1 << m
        var high = (lane & bit) != 0
        comptime for i in range(4):
            var other = shuffle_xor(y[i], UInt32(bit))
            y[i] = other - y[i] if high else y[i] + other
    return y * Float32(0.08838834764831845)


@always_inline
def q8(x: Float32, inv: Float32) -> UInt32:
    """Symmetric INT8 code of x * inv (round half away from zero), as a byte."""
    var v = x * inv
    var r = (v + Float32(0.5)).cast[DType.int32]() if v >= 0 else -(
        (-v + Float32(0.5)).cast[DType.int32]()
    )
    r = min(max(r, Int32(-127)), Int32(127))
    return r.cast[DType.uint8]().cast[DType.uint32]()


# ---- prep -----------------------------------------------------------------

def stats_partial_kernel[
    k_layout: TensorLayout, v_layout: TensorLayout, p_layout: TensorLayout,
](
    k: TileTensor[DType.bfloat16, k_layout, MutAnyOrigin],
    v: TileTensor[DType.bfloat16, v_layout, MutAnyOrigin],
    part: TileTensor[mut=True, DType.float32, p_layout, MutAnyOrigin],
    S_arg: Int32, H_arg: Int32,
):
    """Block (chunk, head), thread d: K sum and |V| max over CHUNK tokens.
    part[(h * chunks + chunk) * 2D + d] = sum, [... + D + d] = max."""
    var S, H = Int(S_arg), Int(H_arg)
    var chunk, h = Int(block_idx.x), Int(block_idx.y)
    var chunks = (S + CHUNK - 1) // CHUNK
    var d = Int(thread_idx.x)
    var ksum = Float32(0)
    var vmax = Float32(0)
    for s in range(chunk * CHUNK, min(S, chunk * CHUNK + CHUNK)):
        var at = (s * H + h) * D + d
        ksum += k.raw_load[width=1](at)[0].cast[DType.float32]()
        vmax = max(vmax, abs(v.raw_load[width=1](at)[0].cast[DType.float32]()))
    var base = (h * chunks + chunk) * 2 * D
    part.raw_store[width=1](base + d, SIMD[DType.float32, 1](ksum))
    part.raw_store[width=1](base + D + d, SIMD[DType.float32, 1](vmax))


def stats_final_kernel[
    p_layout: TensorLayout, km_layout: TensorLayout, vs_layout: TensorLayout,
](
    part: TileTensor[DType.float32, p_layout, MutAnyOrigin],
    km: TileTensor[mut=True, DType.float32, km_layout, MutAnyOrigin],
    vs: TileTensor[mut=True, DType.float32, vs_layout, MutAnyOrigin],
    S_arg: Int32,
):
    var S = Int(S_arg)
    var h, d = Int(block_idx.x), Int(thread_idx.x)
    var chunks = (S + CHUNK - 1) // CHUNK
    var ksum = Float32(0)
    var vmax = Float32(0)
    for c in range(chunks):
        var base = (h * chunks + c) * 2 * D
        ksum += part.raw_load[width=1](base + d)[0]
        vmax = max(vmax, part.raw_load[width=1](base + D + d)[0])
    km.raw_store[width=1](h * D + d, SIMD[DType.float32, 1](ksum / Float32(S)))
    vs.raw_store[width=1](h * D + d, SIMD[DType.float32, 1](vmax / Float32(127)))


def qk_quant_kernel[
    q_layout: TensorLayout, k_layout: TensorLayout, km_layout: TensorLayout,
    q8_layout: TensorLayout, qs_layout: TensorLayout,
    k8_layout: TensorLayout, ks_layout: TensorLayout,
](
    q: TileTensor[DType.bfloat16, q_layout, MutAnyOrigin],
    k: TileTensor[DType.bfloat16, k_layout, MutAnyOrigin],
    km: TileTensor[DType.float32, km_layout, MutAnyOrigin],
    Q8: TileTensor[mut=True, DType.int8, q8_layout, MutAnyOrigin],
    QS: TileTensor[mut=True, DType.float32, qs_layout, MutAnyOrigin],
    K8: TileTensor[mut=True, DType.int8, k8_layout, MutAnyOrigin],
    KS: TileTensor[mut=True, DType.float32, ks_layout, MutAnyOrigin],
    S_arg: Int32, SP_arg: Int32, H_arg: Int32,
):
    """One warp per (token, head), lane owns d = 4 lane .. 4 lane + 3.
    Covers SP tokens: padded keys get zero codes and scale."""
    var S, SP, H = Int(S_arg), Int(SP_arg), Int(H_arg)
    var item = Int(block_idx.x) * (THREADS // WARP_SIZE) + Int(warp_id())
    if item >= SP * H:
        return
    var s, h = udivmod(item, H)
    var lane = Int(lane_id())
    var d0 = lane * 4
    var Q8w = Q8.bitcast[DType.uint32]()
    var K8w = K8.bitcast[DType.uint32]()
    if s >= S:
        K8w.raw_store[width=1](((h * SP + s) * D + d0) // 4, SIMD[DType.uint32, 1](0))
        if lane == 0:
            KS.raw_store[width=1](h * SP + s, SIMD[DType.float32, 1](0))
        return
    var at = (s * H + h) * D + d0
    var qv = q.raw_load[width=4](at).cast[DType.float32]()
    var kv = k.raw_load[width=4](at).cast[DType.float32]()
    kv = kv - km.raw_load[width=4](h * D + d0)
    # The same orthonormal rotation of q and k keeps every dot product and
    # spreads outlier channels over all 128 before per-token quantization.
    qv = hadamard128(qv, lane)
    kv = hadamard128(kv, lane)
    var qa = warp.max(SIMD[DType.float32, 1](max(max(abs(qv[0]), abs(qv[1])), max(abs(qv[2]), abs(qv[3])))))
    var ka = warp.max(SIMD[DType.float32, 1](max(max(abs(kv[0]), abs(kv[1])), max(abs(kv[2]), abs(kv[3])))))
    var qinv = Float32(127) / qa if qa > 0 else Float32(0)
    var kinv = Float32(127) / ka if ka > 0 else Float32(0)
    var qw = UInt32(0)
    var kw = UInt32(0)
    comptime for i in range(4):
        qw |= q8(qv[i], qinv) << UInt32(8 * i)
        kw |= q8(kv[i], kinv) << UInt32(8 * i)
    Q8w.raw_store[width=1](((h * S + s) * D + d0) // 4, SIMD[DType.uint32, 1](qw))
    K8w.raw_store[width=1](((h * SP + s) * D + d0) // 4, SIMD[DType.uint32, 1](kw))
    if lane == 0:
        QS.raw_store[width=1](h * S + s, SIMD[DType.float32, 1](qa / Float32(127) * SM_SCALE * LOG2E))
        KS.raw_store[width=1](h * SP + s, SIMD[DType.float32, 1](ka / Float32(127)))


def v_quant_kernel[
    v_layout: TensorLayout, vs_layout: TensorLayout, vt_layout: TensorLayout,
](
    v: TileTensor[DType.bfloat16, v_layout, MutAnyOrigin],
    vs: TileTensor[DType.float32, vs_layout, MutAnyOrigin],
    VT: TileTensor[mut=True, DType.int8, vt_layout, MutAnyOrigin],
    S_arg: Int32, SP_arg: Int32, H_arg: Int32,
):
    """Block (32-key group, head), thread d: 32 permuted codes of V^T row d."""
    var S, SP, H = Int(S_arg), Int(SP_arg), Int(H_arg)
    var group, h = Int(block_idx.x), Int(block_idx.y)
    var d = Int(thread_idx.x)
    var scale = vs.raw_load[width=1](h * D + d)[0]
    var inv = Float32(1) / scale if scale > 0 else Float32(0)
    var VTw = VT.bitcast[DType.uint32]()
    var base = ((h * D + d) * SP + group * 32) // 4
    comptime for word in range(8):
        var packed = UInt32(0)
        comptime for j in range(4):
            var key = group * 32 + perm(word * 4 + j)
            var x = Float32(0)
            if key < S:
                x = v.raw_load[width=1]((key * H + h) * D + d)[0].cast[DType.float32]()
            packed |= q8(x, inv) << UInt32(8 * j)
        VTw.raw_store[width=1](base + word, SIMD[DType.uint32, 1](packed))


@extensibility.register("h3_attn_prep")
struct H3AttnPrep:
    """q, k, v [1, S, H, 128] BF16 -> INT8 operands for h3_int8_attention.

    Outputs: Q8 [H, S, D], QS [H, S], K8 [H, SP, D], KS [H, SP],
    VT [H, D, SP] (permuted), VS [H, D], plus scratch: KM [H, D] (K mean)
    and PART [H, chunks, 2, D] (per-chunk statistics).
    """

    @staticmethod
    def execute[target: StaticString](
        Q8: OutputTensor[dtype=DType.int8, rank=3, ...],
        QS: OutputTensor[dtype=DType.float32, rank=2, ...],
        K8: OutputTensor[dtype=DType.int8, rank=3, ...],
        KS: OutputTensor[dtype=DType.float32, rank=2, ...],
        VT: OutputTensor[dtype=DType.int8, rank=3, ...],
        VS: OutputTensor[dtype=DType.float32, rank=2, ...],
        KM: OutputTensor[dtype=DType.float32, rank=2, ...],
        PART: OutputTensor[dtype=DType.float32, rank=4, ...],
        q: InputTensor[dtype=DType.bfloat16, rank=4, ...],
        k: InputTensor[dtype=DType.bfloat16, rank=4, ...],
        v: InputTensor[dtype=DType.bfloat16, rank=4, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var q_tt = q.to_tile_tensor().as_unsafe_any_origin()
        var k_tt = k.to_tile_tensor().as_unsafe_any_origin()
        var v_tt = v.to_tile_tensor().as_unsafe_any_origin()
        var q8_tt = Q8.to_tile_tensor().as_unsafe_any_origin()
        var qs_tt = QS.to_tile_tensor().as_unsafe_any_origin()
        var k8_tt = K8.to_tile_tensor().as_unsafe_any_origin()
        var ks_tt = KS.to_tile_tensor().as_unsafe_any_origin()
        var vt_tt = VT.to_tile_tensor().as_unsafe_any_origin()
        var vs_tt = VS.to_tile_tensor().as_unsafe_any_origin()
        var km_tt = KM.to_tile_tensor().as_unsafe_any_origin()
        var part_tt = PART.to_tile_tensor().as_unsafe_any_origin()
        var S = Int(q_tt.dim[1]())
        var H = Int(q_tt.dim[2]())
        if Int(q_tt.dim[3]()) != D:
            raise Error("h3_attn_prep: head_dim must be 128")
        var SP = Int(k8_tt.dim[1]())
        if SP % BN != 0 or SP < S or SP - S >= BN:
            raise Error("h3_attn_prep: K8 rows must be S padded to 64")
        var chunks = (S + CHUNK - 1) // CHUNK
        if Int(part_tt.dim[1]()) != chunks:
            raise Error("h3_attn_prep: PART must have ceil(S / 128) chunks")
        var c = ctx
        comptime stats = stats_partial_kernel[
            type_of(k_tt).LayoutType, type_of(v_tt).LayoutType, type_of(part_tt).LayoutType
        ]
        c.enqueue_function[stats](k_tt, v_tt, part_tt, Int32(S), Int32(H),
                                  grid_dim=(chunks, H), block_dim=D)
        comptime final = stats_final_kernel[
            type_of(part_tt).LayoutType, type_of(km_tt).LayoutType, type_of(vs_tt).LayoutType
        ]
        c.enqueue_function[final](part_tt, km_tt, vs_tt, Int32(S), grid_dim=H, block_dim=D)
        comptime qk = qk_quant_kernel[
            type_of(q_tt).LayoutType, type_of(k_tt).LayoutType, type_of(km_tt).LayoutType,
            type_of(q8_tt).LayoutType, type_of(qs_tt).LayoutType,
            type_of(k8_tt).LayoutType, type_of(ks_tt).LayoutType,
        ]
        var warps_per_block = THREADS // WARP_SIZE
        c.enqueue_function[qk](
            q_tt, k_tt, km_tt, q8_tt, qs_tt, k8_tt, ks_tt, Int32(S), Int32(SP), Int32(H),
            grid_dim=(SP * H + warps_per_block - 1) // warps_per_block, block_dim=THREADS,
        )
        comptime vq = v_quant_kernel[
            type_of(v_tt).LayoutType, type_of(vs_tt).LayoutType, type_of(vt_tt).LayoutType
        ]
        c.enqueue_function[vq](v_tt, vs_tt, vt_tt, Int32(S), Int32(SP), Int32(H),
                               grid_dim=(SP // 32, H), block_dim=D)


# ---- attention --------------------------------------------------------------

def int8_attention_kernel[
    q8_layout: TensorLayout, qs_layout: TensorLayout,
    k8_layout: TensorLayout, ks_layout: TensorLayout,
    vt_layout: TensorLayout, vs_layout: TensorLayout,
    o_layout: TensorLayout,
    MODE: Int,  # profiling: 0 full, 1 QK only, 2 QK + softmax, 3/4 P.V split
](
    Q8: TileTensor[DType.int8, q8_layout, MutAnyOrigin],
    QS: TileTensor[DType.float32, qs_layout, MutAnyOrigin],
    K8: TileTensor[DType.int8, k8_layout, MutAnyOrigin],
    KS: TileTensor[DType.float32, ks_layout, MutAnyOrigin],
    VT: TileTensor[DType.int8, vt_layout, MutAnyOrigin],
    VS: TileTensor[DType.float32, vs_layout, MutAnyOrigin],
    O: TileTensor[mut=True, DType.bfloat16, o_layout, MutAnyOrigin],
    S_arg: Int32, SP_arg: Int32, H_arg: Int32,
):
    """Block (query tile, head); warp w owns queries 16 w .. 16 w + 15.

    Shared memory: two stages of [K tile 64 x 128 | V^T tile 128 x 64 | 64
    key scales]. The Q tile (128 x 128) is staged once through the K/V^T
    area before the loop and then lives in registers. Rows of 128 bytes
    store chunk c at c ^ (row & 7), rows of 64 bytes at c ^ ((row >> 1) & 3),
    so each ldmatrix's eight rows hit distinct banks.
    """
    var S, SP, H = Int(S_arg), Int(SP_arg), Int(H_arg)
    var tile_m, h = Int(block_idx.x), Int(block_idx.y)
    var tid = Int(thread_idx.x)
    var lane = Int(lane_id())
    var w = Int(warp_id())
    var g = lane // 4
    var t = lane % 4
    var row0 = tile_m * BM + w * 16  # this warp's first query

    comptime K_TILE = BN * D  # bytes
    comptime V_TILE = D * BN
    comptime STAGE = K_TILE + V_TILE + BN * 4
    var smem = stack_allocation[DType.int8, address_space=.SHARED, alignment=16](
        row_major[2 * STAGE]()
    )
    var sp = smem.ptr
    var Q_src = Q8.ptr.unsafe_address_space_cast[.GLOBAL]()
    var K_src = K8.ptr.unsafe_address_space_cast[.GLOBAL]()
    var V_src = VT.ptr.unsafe_address_space_cast[.GLOBAL]()
    var KS_src = KS.ptr.unsafe_address_space_cast[.GLOBAL]().bitcast[Int8]()

    # -- Q tile -> registers (16 regs: 4 k-steps x a0..a3) ------------------
    for chunk in range(tid, BM * D // 16, THREADS):
        var r, c = udivmod(chunk, D // 16)
        var row = tile_m * BM + r
        var valid = row < S
        async_copy[16, fill=Int8(0)](
            Q_src.unsafe_offset((h * S + (row if valid else S - 1)) * D + c * 16),
            sp.unsafe_offset(r * D + (c ^ (r & 7)) * 16),
            Int32(16) if valid else Int32(0),
        )
    async_copy_commit_group()
    async_copy_wait_group(0)
    barrier()
    var qa = SIMD[DType.uint32, 16](0)
    var a_row = w * 16 + (lane & 15)
    comptime for ks in range(4):
        var a = bitcast[DType.uint32, 4](
            ld_matrix[simd_width=16](
                sp.unsafe_offset(a_row * D + ((ks * 2 + (lane >> 4)) ^ (a_row & 7)) * 16)
            )
        )
        comptime for i in range(4):
            qa[ks * 4 + i] = a[i]
    # Per-row Q scales (exp2 units) for rows g and g + 8.
    var qs0 = QS.raw_load[width=1](h * S + min(row0 + g, S - 1))[0]
    var qs1 = QS.raw_load[width=1](h * S + min(row0 + g + 8, S - 1))[0]
    barrier()  # everyone has its Q before the area is reused

    @always_inline
    def load_tile(j: Int) {imm}:
        var stage = j & 1
        var base = stage * STAGE
        var key0 = j * BN
        for chunk in range(tid, K_TILE // 16, THREADS):
            var r, c = udivmod(chunk, D // 16)
            async_copy[16](
                K_src.unsafe_offset((h * SP + key0 + r) * D + c * 16),
                sp.unsafe_offset(base + r * D + (c ^ (r & 7)) * 16),
            )
        for chunk in range(tid, V_TILE // 16, THREADS):
            var r, c = udivmod(chunk, BN // 16)
            async_copy[16](
                V_src.unsafe_offset((h * D + r) * SP + key0 + c * 16),
                sp.unsafe_offset(base + K_TILE + r * BN + (c ^ ((r >> 1) & 3)) * 16),
            )
        if tid < BN * 4 // 16:
            async_copy[16](
                KS_src.unsafe_offset((h * SP + key0) * 4 + tid * 16),
                sp.unsafe_offset(base + K_TILE + V_TILE + tid * 16),
            )
        async_copy_commit_group()

    var o = SIMD[DType.float32, 64](0)
    var s = SIMD[DType.float32, 32](0)
    var pa = SIMD[DType.uint32, 8](0)
    var m0 = Float32(-1e30)
    var m1 = Float32(-1e30)
    var l0 = Float32(0)
    var l1 = Float32(0)
    var b_row = lane & 7
    var tiles = SP // BN

    load_tile(0)
    for j in range(tiles):
        async_copy_wait_group(0)
        barrier()  # tile j landed; tile j-1's stage is free for j+1
        if j + 1 < tiles:
            load_tile(j + 1)
        var base = (j & 1) * STAGE
        var ks_smem = sp.unsafe_offset(base + K_TILE + V_TILE).bitcast[Float32]()

        # S = Q.K^T: 8 key frags x 4 k-steps, two k-steps per ldmatrix.x4.
        comptime for nf in range(8):
            var acc = SIMD[DType.int32, 4](0)
            var krow = nf * 8 + b_row
            comptime for kp in range(2):
                var b = bitcast[DType.uint32, 4](
                    ld_matrix[simd_width=16](
                        sp.unsafe_offset(base + krow * D + ((kp * 4 + (lane >> 3)) ^ (krow & 7)) * 16)
                    )
                )
                comptime for half in range(2):
                    comptime ks = kp * 2 + half
                    acc = mma_s8s8(qa[ks * 4], qa[ks * 4 + 1], qa[ks * 4 + 2], qa[ks * 4 + 3],
                                   b[half * 2], b[half * 2 + 1], acc)
            var k0 = ks_smem[nf * 8 + 2 * t]
            var k1 = ks_smem[nf * 8 + 2 * t + 1]
            s[nf * 4 + 0] = i2f(acc[0]) * (qs0 * k0)
            s[nf * 4 + 1] = i2f(acc[1]) * (qs0 * k1)
            s[nf * 4 + 2] = i2f(acc[2]) * (qs1 * k0)
            s[nf * 4 + 3] = i2f(acc[3]) * (qs1 * k1)
        if j * BN + BN > S:  # only the last tile has padded keys
            comptime for nf in range(8):
                var key = j * BN + nf * 8 + 2 * t
                if key >= S:
                    s[nf * 4 + 0] = Float32(-1e30)
                    s[nf * 4 + 2] = Float32(-1e30)
                if key + 1 >= S:
                    s[nf * 4 + 1] = Float32(-1e30)
                    s[nf * 4 + 3] = Float32(-1e30)

        comptime if MODE == 1:
            comptime for i in range(32):
                o[i] += s[i]
            continue
        # Online softmax for rows g (values 0, 1) and g + 8 (values 2, 3).
        var t0 = Float32(-1e30)
        var t1 = Float32(-1e30)
        comptime for nf in range(8):
            t0 = max(t0, max(s[nf * 4], s[nf * 4 + 1]))
            t1 = max(t1, max(s[nf * 4 + 2], s[nf * 4 + 3]))
        t0 = max(t0, shuffle_xor(t0, 1))
        t0 = max(t0, shuffle_xor(t0, 2))
        t1 = max(t1, shuffle_xor(t1, 1))
        t1 = max(t1, shuffle_xor(t1, 2))
        var n0 = max(m0, t0)
        var n1 = max(m1, t1)
        var alpha0 = ex2(m0 - n0)
        var alpha1 = ex2(m1 - n1)
        m0 = n0
        m1 = n1
        # P against the tile's own row max: codes 0..255 with scale pmax / 255.
        var pmax0 = ex2(t0 - n0)
        var pmax1 = ex2(t1 - n1)
        var inv0 = Float32(255)
        var inv1 = Float32(255)
        var sum0 = UInt32(0)
        var sum1 = UInt32(0)
        comptime for nf in range(8):
            comptime for e in range(4):
                var row1 = e >= 2
                var p = ex2(s[nf * 4 + e] - (t1 if row1 else t0))
                # round(p * 255) as the low byte of p * 255 + 1.5 * 2^23 (FFMA + AND,
                # no quarter-rate F2I; p <= 1 so the code fits a byte).
                var code = bitcast[DType.uint32](
                    p * (inv1 if row1 else inv0) + Float32(12582912.0)
                ) & UInt32(0xFF)
                if row1:
                    sum1 += code
                else:
                    sum0 += code
                # pa: [kc][a0 row g, a1 row g+8, a2 row g, a3 row g+8]
                comptime kc = nf // 4
                comptime pair = (nf % 4) // 2  # a0/a1 vs a2/a3
                comptime half = nf % 2  # bytes 0-1 vs 2-3
                comptime reg = kc * 4 + pair * 2 + (1 if e >= 2 else 0)
                comptime shift = 8 * (half * 2 + (e % 2))
                if nf % 2 == 0 and e % 2 == 0:
                    pa[reg] = code << UInt32(shift)
                else:
                    pa[reg] = pa[reg] | (code << UInt32(shift))
        var ps0 = pmax0 / Float32(255)
        var ps1 = pmax1 / Float32(255)
        l0 = l0 * alpha0 + sum0.cast[DType.float32]() * ps0
        l1 = l1 * alpha1 + sum1.cast[DType.float32]() * ps1

        comptime if MODE == 2:
            comptime for i in range(8):
                o[i] += pa[i].cast[DType.float32]() * ps0
            continue
        # O = O * alpha + P.V (16 d-frags x 2 key chunks).
        comptime for df in range(16):
            var acc = SIMD[DType.int32, 4](0)
            var vrow = df * 8 + b_row
            comptime if MODE == 4:  # profiling: O update without the MMAs
                acc = SIMD[DType.int32, 4](Int32(pa[df % 8]))
                o[df * 4 + 0] = o[df * 4 + 0] * alpha0 + i2f(acc[0]) * ps0
                o[df * 4 + 1] = o[df * 4 + 1] * alpha0 + i2f(acc[1]) * ps0
                o[df * 4 + 2] = o[df * 4 + 2] * alpha1 + i2f(acc[2]) * ps1
                o[df * 4 + 3] = o[df * 4 + 3] * alpha1 + i2f(acc[3]) * ps1
                continue
            var b = bitcast[DType.uint32, 4](
                ld_matrix[simd_width=16](
                    sp.unsafe_offset(base + K_TILE + vrow * BN + ((lane >> 3) ^ ((vrow >> 1) & 3)) * 16)
                )
            )
            comptime for kc in range(2):
                acc = mma_u8s8(pa[kc * 4], pa[kc * 4 + 1], pa[kc * 4 + 2], pa[kc * 4 + 3],
                               b[kc * 2], b[kc * 2 + 1], acc)
            o[df * 4 + 0] = o[df * 4 + 0] * alpha0 + i2f(acc[0]) * ps0
            o[df * 4 + 1] = o[df * 4 + 1] * alpha0 + i2f(acc[1]) * ps0
            o[df * 4 + 2] = o[df * 4 + 2] * alpha1 + i2f(acc[2]) * ps1
            o[df * 4 + 3] = o[df * 4 + 3] * alpha1 + i2f(acc[3]) * ps1

    # Row sums over the four lanes of a row, then O / l * v_scale.
    l0 += shuffle_xor(l0, 1)
    l0 += shuffle_xor(l0, 2)
    l1 += shuffle_xor(l1, 1)
    l1 += shuffle_xor(l1, 2)
    var r0 = row0 + g
    var r1 = row0 + g + 8
    var inv_l0 = Float32(1) / l0
    var inv_l1 = Float32(1) / l1
    comptime for df in range(16):
        var d = df * 8 + 2 * t
        var v0 = VS.raw_load[width=1](h * D + d)[0]
        var v1 = VS.raw_load[width=1](h * D + d + 1)[0]
        if r0 < S:
            O.raw_store[width=2, alignment=4](
                (r0 * H + h) * D + d,
                SIMD[DType.float32, 2](o[df * 4] * inv_l0 * v0, o[df * 4 + 1] * inv_l0 * v1).cast[DType.bfloat16](),
            )
        if r1 < S:
            O.raw_store[width=2, alignment=4](
                (r1 * H + h) * D + d,
                SIMD[DType.float32, 2](o[df * 4 + 2] * inv_l1 * v0, o[df * 4 + 3] * inv_l1 * v1).cast[DType.bfloat16](),
            )


@extensibility.register("h3_int8_attention")
struct H3Int8Attention:
    """h3_attn_prep's operands -> attention output [S, H * 128] BF16."""

    @staticmethod
    def execute[target: StaticString, mode: Int](
        O: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        Q8: InputTensor[dtype=DType.int8, rank=3, ...],
        QS: InputTensor[dtype=DType.float32, rank=2, ...],
        K8: InputTensor[dtype=DType.int8, rank=3, ...],
        KS: InputTensor[dtype=DType.float32, rank=2, ...],
        VT: InputTensor[dtype=DType.int8, rank=3, ...],
        VS: InputTensor[dtype=DType.float32, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var q8_tt = Q8.to_tile_tensor().as_unsafe_any_origin()
        var qs_tt = QS.to_tile_tensor().as_unsafe_any_origin()
        var k8_tt = K8.to_tile_tensor().as_unsafe_any_origin()
        var ks_tt = KS.to_tile_tensor().as_unsafe_any_origin()
        var vt_tt = VT.to_tile_tensor().as_unsafe_any_origin()
        var vs_tt = VS.to_tile_tensor().as_unsafe_any_origin()
        var o_tt = O.to_tile_tensor().as_unsafe_any_origin()
        var H = Int(q8_tt.dim[0]())
        var S = Int(q8_tt.dim[1]())
        var SP = Int(k8_tt.dim[1]())
        comptime kernel = int8_attention_kernel[
            type_of(q8_tt).LayoutType, type_of(qs_tt).LayoutType,
            type_of(k8_tt).LayoutType, type_of(ks_tt).LayoutType,
            type_of(vt_tt).LayoutType, type_of(vs_tt).LayoutType,
            type_of(o_tt).LayoutType,
            mode,
        ]
        var c = ctx
        c.enqueue_function[kernel](
            q8_tt, qs_tt, k8_tt, ks_tt, vt_tt, vs_tt, o_tt, Int32(S), Int32(SP), Int32(H),
            grid_dim=((S + BM - 1) // BM, H), block_dim=THREADS,
        )


# ---- fused q/k RMSNorm + RoPE -----------------------------------------------

comptime ROPE_HALF = 48  # pairs (i, i + 48) for i < 48; channels 96..127 pass


@always_inline
def bf16r(x: Float32) -> Float32:
    """Round to BF16 and back: the graph rounds after every BF16 op."""
    return x.cast[DType.bfloat16]().cast[DType.float32]()


def qk_norm_rope_kernel[
    x_layout: TensorLayout, w_layout: TensorLayout, c_layout: TensorLayout,
    o_layout: TensorLayout,
](
    qkv: TileTensor[DType.bfloat16, x_layout, MutAnyOrigin],
    qw: TileTensor[DType.bfloat16, w_layout, MutAnyOrigin],
    kw: TileTensor[DType.bfloat16, w_layout, MutAnyOrigin],
    cos: TileTensor[DType.float32, c_layout, MutAnyOrigin],
    sin: TileTensor[DType.float32, c_layout, MutAnyOrigin],
    qo: TileTensor[mut=True, DType.bfloat16, o_layout, MutAnyOrigin],
    ko: TileTensor[mut=True, DType.bfloat16, o_layout, MutAnyOrigin],
    S_arg: Int32, H_arg: Int32,
):
    """One warp per (token, head), lane owns d = 4 lane .. 4 lane + 3.

    The graph's RMSNorm (Llama-style: x * rsqrt(mean(x^2) + eps) in FP32,
    rounded to BF16, times the BF16 weight) and split-half partial RoPE in
    BF16 ops (h3.apply_rope), for q and k in one pass. The partner of d < 48
    is d + 48: twelve lanes over.
    """
    var S, H = Int(S_arg), Int(H_arg)
    var item = Int(block_idx.x) * (THREADS // WARP_SIZE) + Int(warp_id())
    if item >= S * H:
        return
    var s, h = udivmod(item, H)
    var lane = Int(lane_id())
    var d0 = lane * 4
    var first = lane < 12
    var rotated = lane < 24
    var partner = UInt32(lane + 12 if first else (lane - 12 if rotated else lane))
    var c = SIMD[DType.float32, 4](0)
    var sn = SIMD[DType.float32, 4](0)
    if rotated:
        comptime for i in range(4):
            var j = (d0 + i) % ROPE_HALF
            c[i] = bf16r(cos.raw_load[width=1](s * ROPE_HALF + j)[0])
            sn[i] = bf16r(sin.raw_load[width=1](s * ROPE_HALF + j)[0])
    comptime for which in range(2):
        var base = s * 3 * H * D + which * H * D + h * D + d0
        var x = qkv.raw_load[width=4](base).cast[DType.float32]()
        var w = (qw if which == 0 else kw).raw_load[width=4](d0).cast[DType.float32]()
        var ss = warp.sum(SIMD[DType.float32, 1](x[0] * x[0] + x[1] * x[1] + x[2] * x[2] + x[3] * x[3]))
        var r = Float32(1) / sqrt(ss / Float32(D) + Float32(1e-5))
        var y = SIMD[DType.float32, 4](0)
        comptime for i in range(4):
            y[i] = bf16r(bf16r(x[i] * r) * w[i])
        var out = y
        comptime for i in range(4):
            var p = shuffle_idx(y[i], partner)
            if first:  # first * cos - second * sin
                out[i] = bf16r(y[i] * c[i] - p * sn[i])
            elif rotated:  # first * sin + second * cos
                out[i] = bf16r(p * sn[i] + y[i] * c[i])
        (qo if which == 0 else ko).raw_store[width=4]((s * H + h) * D + d0, out.cast[DType.bfloat16]())


@extensibility.register("h3_qk_norm_rope")
struct H3QKNormRoPE:
    """Fused qkv [S, 3 H 128] -> normalized, rotated q, k [1, S, H, 128]."""

    @staticmethod
    def execute[target: StaticString](
        qo: OutputTensor[dtype=DType.bfloat16, rank=4, ...],
        ko: OutputTensor[dtype=DType.bfloat16, rank=4, ...],
        qkv: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        qw: InputTensor[dtype=DType.bfloat16, rank=1, ...],
        kw: InputTensor[dtype=DType.bfloat16, rank=1, ...],
        cos: InputTensor[dtype=DType.float32, rank=2, ...],
        sin: InputTensor[dtype=DType.float32, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = qkv.to_tile_tensor().as_unsafe_any_origin()
        var qw_tt = qw.to_tile_tensor().as_unsafe_any_origin()
        var kw_tt = kw.to_tile_tensor().as_unsafe_any_origin()
        var c_tt = cos.to_tile_tensor().as_unsafe_any_origin()
        var s_tt = sin.to_tile_tensor().as_unsafe_any_origin()
        var qo_tt = qo.to_tile_tensor().as_unsafe_any_origin()
        var ko_tt = ko.to_tile_tensor().as_unsafe_any_origin()
        var S = Int(x_tt.dim[0]())
        var H = Int(qo_tt.dim[2]())
        if Int(x_tt.dim[1]()) != 3 * H * D or Int(c_tt.dim[1]()) != ROPE_HALF:
            raise Error("h3_qk_norm_rope: qkv must be [S, 3 H 128], cos/sin [S, 48]")
        comptime kernel = qk_norm_rope_kernel[
            type_of(x_tt).LayoutType, type_of(qw_tt).LayoutType,
            type_of(c_tt).LayoutType, type_of(qo_tt).LayoutType,
        ]
        var warps_per_block = THREADS // WARP_SIZE
        var c = ctx
        c.enqueue_function[kernel](
            x_tt, qw_tt, kw_tt, c_tt, s_tt, qo_tt, ko_tt, Int32(S), Int32(H),
            grid_dim=(S * H + warps_per_block - 1) // warps_per_block, block_dim=THREADS,
        )
