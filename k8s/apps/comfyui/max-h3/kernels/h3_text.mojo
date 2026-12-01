# NVFP4 weight dequantization for the streamed H3 text tower (text.py).
#
# max-krea2's krea2_nvfp4_dequant_rt wants the checkpoint rewritten on the
# host first (low nibble first, row-major scales). For a tower that is
# streamed from the host on every prompt that rewrite is 12.8 GiB of
# anonymous memory; this kernel reads ComfyUI's stored layout instead, so
# the weights go from the checkpoint's page cache to the GPU untouched:
#
#   weight        uint8 [N, K/2], the code of column 2i in the high nibble
#   weight_scale  E4M3 [N, K/16] bytes in cuBLAS tile order
#                 [N/128, K/64, 32, 4, 4]: the scale of (row n, group g) is
#                 at [n / 128, g / 4, n % 32, (n % 128) / 32, g % 4]
#
# Same arithmetic as krea2's: BF16(E2M1[code] * BF16(BF16(block scale) *
# BF16(weight_scale_2))), tabulated per block for all 256 scale bytes.

from std.math import ceildiv
from std.memory import bitcast
from std.utils import StaticTuple

import extensibility
from extensibility import InputTensor, OutputTensor
from layout import TensorLayout, TileTensor, row_major, stack_allocation
from max.gpu import block_idx, thread_idx
from max.gpu.host import DeviceContext
from max.gpu.sync import barrier


def nvfp4_dequant_native_kernel[
    w_layout: TensorLayout,
    s_layout: TensorLayout,
    g_layout: TensorLayout,
    c_layout: TensorLayout,
    NUM_THREADS: Int,
    ITERS: Int,
](
    W: TileTensor[DType.uint8, w_layout, MutAnyOrigin],
    S: TileTensor[DType.float8_e4m3fn, s_layout, MutAnyOrigin],
    G: TileTensor[DType.float32, g_layout, MutAnyOrigin],
    C: TileTensor[mut=True, DType.bfloat16, c_layout, MutAnyOrigin],
):
    """One thread per 16-value scale group: 8 packed bytes -> 16 BF16."""
    var tid = Int(thread_idx.x)
    var per_row = Int(S.dim[1]())  # scale groups in a row
    var groups = Int(S.dim[0]()) * per_row
    var lut = stack_allocation[DType.bfloat16, address_space=.SHARED](
        row_major[256 * 16]()
    )
    var global_scale = G.raw_load[width=1](0)[0].cast[DType.bfloat16]()
    for scale_bits in range(tid, 256, NUM_THREADS):
        var half_scale = (
            bitcast[DType.float8_e4m3fn, 1](
                SIMD[DType.uint8, 1](UInt8(scale_bits))
            )[0].cast[DType.bfloat16]()
            * global_scale
        ).cast[DType.float32]() * Float32(0.5)
        # Twice the E2M1 magnitudes 0, .5, 1, 1.5, 2, 3, 4, 6; codes 8-15
        # are their negatives, including -0.
        comptime TWICE = StaticTuple[Float32, 8](
            0.0, 1.0, 2.0, 3.0, 4.0, 6.0, 8.0, 12.0
        )
        comptime for code in range(8):
            var value = TWICE[code] * half_scale
            lut[scale_bits * 16 + code] = value.cast[DType.bfloat16]()
            lut[scale_bits * 16 + 8 + code] = (-value).cast[DType.bfloat16]()
    barrier()

    var lut_bits = lut.bitcast[DType.uint16]()
    var W_words = W.bitcast[DType.uint64]()
    var S_bytes = S.bitcast[DType.uint8]()
    var C_words = C.bitcast[DType.uint64]()
    var first = Int(block_idx.x) * (NUM_THREADS * ITERS) + tid
    for group in range(first, min(first + NUM_THREADS * ITERS, groups), NUM_THREADS):
        var row = group // per_row
        var col = group % per_row
        var tile = (
            (((row // 128) * (per_row // 4) + col // 4) * 32 + row % 32) * 4
            + (row % 128) // 32
        ) * 4 + col % 4
        var packed = W_words.raw_load[width=1](group)[0]
        var table = Int(S_bytes.raw_load[width=1](tile)[0]) * 16
        comptime for word in range(4):
            var out = UInt64(0)
            comptime for i in range(4):
                # Column word * 4 + i: byte (column / 2), high nibble first.
                var code = Int(
                    (packed >> UInt64(4 * ((word * 4 + i) ^ 1))) & 0xF
                )
                out |= lut_bits[table + code].cast[DType.uint64]() << UInt64(
                    16 * i
                )
            C_words.raw_store[width=1](group * 4 + word, SIMD[DType.uint64, 1](out))


@extensibility.register("h3_nvfp4_dequant_native")
struct H3NVFP4DequantNative:
    """ComfyUI-layout NVFP4 [N, K/2] + scales -> BF16 [N, K]. `anchor` is
    never read: it orders this op after whatever produced it, so a weight
    is dequantized when its projection runs and not before."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        weight: InputTensor[dtype=DType.uint8, rank=2, ...],
        scales: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
        global_scale: InputTensor[dtype=DType.float32, rank=1, ...],
        anchor: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var w_tt = weight.to_tile_tensor().as_unsafe_any_origin()
        var s_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var g_tt = global_scale.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var N = Int(s_tt.dim[0]())
        var per_row = Int(s_tt.dim[1]())
        if (
            Int(w_tt.dim[1]()) != per_row * 8
            or Int(out_tt.dim[1]()) != per_row * 16
            or Int(w_tt.dim[0]()) != N
            or Int(out_tt.dim[0]()) != N
            or N % 128 != 0
            or per_row % 4 != 0
        ):
            raise Error("h3_nvfp4_dequant_native got inconsistent packed shapes")
        comptime NUM_THREADS = 256
        comptime ITERS = 64
        comptime kernel = nvfp4_dequant_native_kernel[
            type_of(w_tt).LayoutType,
            type_of(s_tt).LayoutType,
            type_of(g_tt).LayoutType,
            type_of(out_tt).LayoutType,
            NUM_THREADS,
            ITERS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            w_tt, s_tt, g_tt, out_tt,
            grid_dim=ceildiv(N * per_row, NUM_THREADS * ITERS),
            block_dim=NUM_THREADS,
        )
