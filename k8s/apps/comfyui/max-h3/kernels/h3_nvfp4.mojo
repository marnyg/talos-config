# NVFP4 (W4A4) activation quantization for MiniMax H3 on MAX 26.7.
#
# MAX's own quantize_dynamic_block_scaled needs ~256-512 MiB of free pool at
# launch beyond its outputs (measured: it fails with 256 MiB left at any M),
# which the 50-block model at 2048^2 does not have, and it takes the
# per-tensor scale only as a host constant. This kernel takes the scale from
# device memory and follows Comfy's quantize_nvfp4 arithmetic.

from std.math.uutils import udivmod
from std.memory import bitcast

import extensibility
from extensibility import InputTensor, OutputTensor
from layout import TensorLayout, TileTensor
from layout import row_major, stack_allocation
from max.gpu import WARP_SIZE, block_idx, grid_dim, thread_idx
from max.gpu.host import DeviceContext
from max.gpu.primitives import warp
from max.gpu.sync import barrier

# Partial maxima written by absmax_partial_kernel before the final reduce.
comptime ABSMAX_PARTIALS = 1024
# E4M3 max * E2M1 max: Comfy's per-tensor scale is amax / this.
comptime NVFP4_RANGE = Float32(448.0 * 6.0)


@always_inline
def e2m1_code(v: Float32) -> UInt64:
    """Round-to-nearest-even onto E2M1 {0, .5, 1, 1.5, 2, 3, 4, 6}, saturating.

    Ties go to the even code: 0.25 -> 0, 0.75 -> 1, 1.25 -> 1, 1.75 -> 2,
    2.5 -> 2, 3.5 -> 4, 5 -> 4 (what cvt.rn.satfinite.e2m1x2 does).
    """
    var a = abs(v)
    var code = UInt64(0)
    if a > 0.25:
        code = 1
    if a >= 0.75:
        code = 2
    if a > 1.25:
        code = 3
    if a >= 1.75:
        code = 4
    if a > 2.5:
        code = 5
    if a >= 3.5:
        code = 6
    if a > 5.0:
        code = 7
    if v < 0:  # negative zero keeps its sign bit, as cvt does
        code |= 8
    return code


def block_max[NUM_THREADS: Int](value: Float32) -> Float32:
    """Max over the block; every thread gets the result."""
    comptime WARPS = NUM_THREADS // WARP_SIZE
    var partial = stack_allocation[DType.float32, address_space=.SHARED](
        row_major[WARPS]()
    )
    var tid = Int(thread_idx.x)
    var w = warp.max(SIMD[DType.float32, 1](value))
    if tid % WARP_SIZE == 0:
        partial[tid // WARP_SIZE] = w
    barrier()
    var result = Float32(0)
    comptime for i in range(WARPS):
        result = max(result, partial[i])
    return result


def absmax_partial_kernel[
    a_layout: TensorLayout,
    g_layout: TensorLayout,
    NUM_THREADS: Int,
](
    a: TileTensor[DType.bfloat16, a_layout, MutAnyOrigin],
    g: TileTensor[mut=True, DType.float32, g_layout, MutAnyOrigin],
    M_arg: Int32,
    K_arg: Int32,
):
    """Block b takes rows b, b + grid, ...; writes its max to g[1 + b]."""
    var M, K = Int(M_arg), Int(K_arg)
    var local = Float32(0)
    for row in range(Int(block_idx.x), M, Int(grid_dim.x)):
        for k in range(Int(thread_idx.x), K, NUM_THREADS):
            local = max(local, abs(a[row, k].cast[DType.float32]()))
    var result = block_max[NUM_THREADS](local)
    if thread_idx.x == 0:
        g[1 + Int(block_idx.x)] = result


def absmax_final_kernel[
    g_layout: TensorLayout,
    NUM_THREADS: Int,
](g: TileTensor[mut=True, DType.float32, g_layout, MutAnyOrigin]):
    """g[0] = bf16(amax / (448 * 6)) widened to FP32, as Comfy computes it
    on the BF16 tensor."""
    var local = Float32(0)
    for i in range(Int(thread_idx.x), ABSMAX_PARTIALS, NUM_THREADS):
        local = max(local, g[1 + i])
    var amax = block_max[NUM_THREADS](local)
    if thread_idx.x == 0:
        g[0] = (amax / NVFP4_RANGE).cast[DType.bfloat16]().cast[DType.float32]()


@extensibility.register("h3_nvfp4_scale")
struct H3NVFP4Scale:
    """BF16 [M, K] -> [1 + 1024] FP32: g at index 0, then partial maxima."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        g: OutputTensor[dtype=DType.float32, rank=1, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var g_tt = g.to_tile_tensor().as_unsafe_any_origin()
        if Int(g_tt.dim[0]()) != 1 + ABSMAX_PARTIALS:
            raise Error("h3_nvfp4_scale output must have 1 + 1024 elements")
        var M = Int(x_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        comptime NUM_THREADS = 256
        comptime partial = absmax_partial_kernel[
            type_of(x_tt).LayoutType, type_of(g_tt).LayoutType, NUM_THREADS
        ]
        comptime final = absmax_final_kernel[type_of(g_tt).LayoutType, NUM_THREADS]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[partial](
            x_tt, g_tt, Int32(M), Int32(K),
            grid_dim=ABSMAX_PARTIALS, block_dim=NUM_THREADS,
        )
        gpu_ctx.enqueue_function[final](g_tt, grid_dim=1, block_dim=NUM_THREADS)


def nvfp4_quant_kernel[
    a_layout: TensorLayout,
    q_layout: TensorLayout,
    s_layout: TensorLayout,
    g_layout: TensorLayout,
    NUM_THREADS: Int,
](
    a: TileTensor[DType.bfloat16, a_layout, MutAnyOrigin],
    q: TileTensor[mut=True, DType.uint8, q_layout, MutAnyOrigin],
    scales: TileTensor[mut=True, DType.float8_e4m3fn, s_layout, MutAnyOrigin],
    g: TileTensor[DType.float32, g_layout, MutAnyOrigin],
    M_arg: Int32,
    K_arg: Int32,
    padded_arg: Int32,
):
    """One thread per 16-value block of one row.

    Writes 8 packed bytes (element 2i in the low nibble of byte i, MAX's
    order) and one E4M3 scale at its place in the rank-5 SF-atom layout
    [rows/128, K/64, 32, 4, 4]. Rows M..padded_rows get zero scales, as
    Comfy's zero-initialized padding.
    """
    var M, K, padded_rows = Int(M_arg), Int(K_arg), Int(padded_arg)
    var blocks_per_row = K // 16
    var tid = Int(block_idx.x) * NUM_THREADS + Int(thread_idx.x)
    if tid >= padded_rows * blocks_per_row:
        return
    var row, blk = udivmod(tid, blocks_per_row)
    var scale_bits = UInt8(0)
    if row < M:
        var x = SIMD[DType.float32, 16]()
        var amax = Float32(0)
        comptime for i in range(16):
            x[i] = a[row, blk * 16 + i].cast[DType.float32]()
            amax = max(amax, abs(x[i]))
        var gs = g[0].cast[DType.float32]()
        var packed = UInt64(0)
        if gs > 0:
            # Comfy: block_scale = amax / 6; (block_scale / g) clamped to 448
            # and rounded to E4M3; codes from x / (g * that E4M3 value).
            var scaled = min((amax / Float32(6)) / gs, Float32(448))
            var s8 = scaled.cast[DType.float8_e4m3fn]()
            scale_bits = bitcast[DType.uint8](s8)
            var total = gs * s8.cast[DType.float32]()
            if total >= Float32(1e-10):
                comptime for i in range(16):
                    packed |= e2m1_code(x[i] / total) << UInt64(4 * i)
        var q_words = q.bitcast[DType.uint64]()
        q_words.raw_store[width=1](
            row * (K // 16) + blk, SIMD[DType.uint64, 1](packed)
        )
    var index = (
        (((row // 128) * (blocks_per_row // 4) + blk // 4) * 32 + row % 32) * 4
        + (row % 128) // 32
    ) * 4 + blk % 4
    var s_bytes = scales.bitcast[DType.uint8]()
    s_bytes.raw_store[width=1](index, SIMD[DType.uint8, 1](scale_bits))


@extensibility.register("h3_nvfp4_quant")
struct H3NVFP4Quant:
    """BF16 [M, K] + device per-tensor scale g[0] -> NVFP4 codes + scales."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.uint8, rank=2, ...],
        scales: OutputTensor[dtype=DType.float8_e4m3fn, rank=5, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        g: InputTensor[dtype=DType.float32, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var s_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var g_tt = g.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if K % 64 != 0:
            raise Error("h3_nvfp4_quant requires K divisible by 64")
        var padded_rows = (M + 127) // 128 * 128
        comptime NUM_THREADS = 256
        comptime kernel = nvfp4_quant_kernel[
            type_of(x_tt).LayoutType,
            type_of(out_tt).LayoutType,
            type_of(s_tt).LayoutType,
            type_of(g_tt).LayoutType,
            NUM_THREADS,
        ]
        var threads = padded_rows * (K // 16)
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, out_tt, s_tt, g_tt, Int32(M), Int32(K), Int32(padded_rows),
            grid_dim=(threads + NUM_THREADS - 1) // NUM_THREADS,
            block_dim=NUM_THREADS,
        )
