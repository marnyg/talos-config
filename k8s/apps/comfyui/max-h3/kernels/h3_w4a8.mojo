# MiniMax H3 W4A8 primitives for MAX 26.7.
# Canonical packed weights are low-nibble-first [N,K/2], with FP8 group scales.

from std.math import ceildiv, round
from std.math.uutils import udivmod
from std.sys import _RegisterPackType, size_of
from std.sys._assembly import inlined_assembly
from std.memory import bitcast

import extensibility
from extensibility import InputTensor, OutputTensor, foreach
from layout import TensorLayout, TileTensor, row_major, stack_allocation
from layout.tile_io import copy_dram_to_sram
from max.gpu import (
    MAX_THREADS_PER_BLOCK_METADATA,
    WARP_SIZE,
    block_idx,
    lane_id,
    thread_idx,
    warp_id,
)
from max.gpu.compute.mma import ld_matrix
from max.gpu.host import DeviceContext
from max.gpu.memory import (
    async_copy,
    async_copy_commit_group,
    async_copy_wait_group,
)
from max.gpu.primitives import warp
from max.gpu.sync import barrier, syncwarp
from std.utils import StaticTuple
from std.utils.coord import Coord


@extensibility.register("h3_w4a8_dequant")
struct H3W4A8Dequant:
    """Decode packed codes through codebook/group scales onto the INT8 grid."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.int8, rank=2, ...],
        weight: InputTensor[dtype=DType.int8, rank=2, ...],
        scales: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
        codebook: InputTensor[dtype=DType.float32, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"

        @inline(.always)
        def dequant[width: Int](idx: Coord) {var} -> SIMD[output.dtype, width]:
            var result = SIMD[output.dtype, width]()
            for lane in range(width):
                var row = Int(idx[0])
                var col = Int(idx[1]) + lane
                var packed = weight.load[1](Coord(row, col // 2))[0].cast[DType.uint8]()
                var code = (packed.cast[DType.int32]() >> Int32(4 * (col & 1))) & 0xF
                var value = codebook.load[1](Coord(code))[0]
                var group_scale = scales.load[1](Coord(row, col // 16))[0].cast[DType.float32]()
                var decoded = round(value * group_scale)
                decoded = min(max(decoded, Float32(-127)), Float32(127))
                result[lane] = decoded.cast[DType.int8]()
            return result

        foreach[target=target](dequant, output, ctx)


def convrot256_kernel[
    a_layout: TensorLayout,
    c_layout: TensorLayout,
    out_dtype: DType,
](
    a: TileTensor[DType.bfloat16, a_layout, MutAnyOrigin],
    c: TileTensor[mut=True, out_dtype, c_layout, MutAnyOrigin],
):
    """One 64-thread block per (row,256-wide group), regular H4 ConvRot."""
    var row = Int(block_idx.y)
    var base = Int(block_idx.x) * 256
    var lane = Int(thread_idx.x)
    var x = stack_allocation[DType.float32, address_space=.SHARED](row_major[256]())
    var y = stack_allocation[DType.float32, address_space=.SHARED](row_major[256]()
    )
    for i in range(lane, 256, 64):
        x[i] = a[row, base + i].cast[DType.float32]()
    barrier()

    var stride = 1
    while stride < 256:
        # 64 independent H4 butterflies at every stage.
        var index = lane
        var j = index % stride
        var start = (index // stride) * (stride * 4) + j
        var x0 = x[start]
        var x1 = x[start + stride]
        var x2 = x[start + 2 * stride]
        var x3 = x[start + 3 * stride]
        y[start] = x0 + x1 + x2 - x3
        y[start + stride] = x0 + x1 - x2 + x3
        y[start + 2 * stride] = x0 - x1 + x2 + x3
        y[start + 3 * stride] = -x0 + x1 + x2 + x3
        barrier()
        for i in range(lane, 256, 64):
            x[i] = y[i]
        barrier()
        stride *= 4

    for i in range(lane, 256, 64):
        c[row, base + i] = (x[i] / Float32(16)).cast[out_dtype]()


@extensibility.register("h3_convrot256")
struct H3ConvRot256:
    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if K % 256 != 0:
            raise Error("h3_convrot256 requires K divisible by 256")
        comptime kernel = convrot256_kernel[
            type_of(x_tt).LayoutType,
            type_of(out_tt).LayoutType,
            DType.bfloat16,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, out_tt, grid_dim=(K // 256, M), block_dim=64
        )


@extensibility.register("h3_convrot256_fp32")
struct H3ConvRot256FP32:
    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.float32, rank=2, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if K % 256 != 0:
            raise Error("h3_convrot256_fp32 requires K divisible by 256")
        comptime kernel = convrot256_kernel[
            type_of(x_tt).LayoutType,
            type_of(out_tt).LayoutType,
            DType.float32,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, out_tt, grid_dim=(K // 256, M), block_dim=64
        )


def int8_quant_kernel[
    a_layout: TensorLayout,
    q_layout: TensorLayout,
    s_layout: TensorLayout,
    in_dtype: DType,
    NUM_THREADS: Int,
](
    a: TileTensor[in_dtype, a_layout, MutAnyOrigin],
    q: TileTensor[mut=True, DType.int8, q_layout, MutAnyOrigin],
    scales: TileTensor[mut=True, DType.float32, s_layout, MutAnyOrigin],
):
    var row = Int(block_idx.x)
    var lane = Int(thread_idx.x)
    var K = Int(a.dim[1]())
    var local_max = Float32(0)
    for k in range(lane, K, NUM_THREADS):
        local_max = max(local_max, abs(a[row, k].cast[DType.float32]()))
    var partial = stack_allocation[DType.float32, address_space=.SHARED](
        row_major[NUM_THREADS]()
    )
    partial[lane] = local_max
    barrier()
    var offset = NUM_THREADS // 2
    while offset > 0:
        if lane < offset:
            partial[lane] = max(partial[lane], partial[lane + offset])
        barrier()
        offset //= 2
    var amax = max(partial[0], Float32(1e-30))
    if lane == 0:
        scales[row] = amax / Float32(127)
    # Comfy stores FP32 scales but rounds the scale to the activation dtype
    # before division. An FP32 reciprocal changes ~7% of INT8 codes.
    var math_scale = (amax / Float32(127)).cast[in_dtype]()
    for k in range(lane, K, NUM_THREADS):
        var scaled = (
            a[row, k].cast[DType.float32]() / math_scale.cast[DType.float32]()
        ).cast[in_dtype]()
        var value = round(scaled.cast[DType.float32]())
        # Comfy's activation quantizer uses the full signed INT8 range.
        value = min(max(value, Float32(-128)), Float32(127))
        q[row, k] = value.cast[DType.int8]()


@extensibility.register("h3_int8_quant")
struct H3Int8Quant:
    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.int8, rank=2, ...],
        scales: OutputTensor[dtype=DType.float32, rank=1, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var scales_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        comptime NUM_THREADS = 256
        comptime kernel = int8_quant_kernel[
            type_of(x_tt).LayoutType,
            type_of(out_tt).LayoutType,
            type_of(scales_tt).LayoutType,
            DType.bfloat16,
            NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, out_tt, scales_tt, grid_dim=M, block_dim=NUM_THREADS
        )


@extensibility.register("h3_int8_quant_fp32")
struct H3Int8QuantFP32:
    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.int8, rank=2, ...],
        scales: OutputTensor[dtype=DType.float32, rank=1, ...],
        x: InputTensor[dtype=DType.float32, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var scales_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        comptime NUM_THREADS = 256
        comptime kernel = int8_quant_kernel[
            type_of(x_tt).LayoutType,
            type_of(out_tt).LayoutType,
            type_of(scales_tt).LayoutType,
            DType.float32,
            NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, out_tt, scales_tt, grid_dim=M, block_dim=NUM_THREADS
        )


def convrot_quant_kernel[
    a_layout: TensorLayout,
    q_layout: TensorLayout,
    s_layout: TensorLayout,
    MAX_K: Int,
    NUM_THREADS: Int,
](
    a: TileTensor[DType.bfloat16, a_layout, MutAnyOrigin],
    q: TileTensor[mut=True, DType.int8, q_layout, MutAnyOrigin],
    scales: TileTensor[mut=True, DType.float32, s_layout, MutAnyOrigin],
):
    """h3_convrot256 followed by h3_int8_quant, one block per row.

    The same arithmetic in the same order, so the INT8 codes and scales are
    bit-identical. Block-wide barriers were most of the two kernels' time,
    so here a warp owns a whole 256-wide group: its 32 lanes exchange values
    through a private shared tile and only need `syncwarp`. The rotated BF16
    row waits in shared memory for the row maximum instead of making a round
    trip through global memory. Two block barriers per row in total.
    """
    comptime WARPS = NUM_THREADS // WARP_SIZE
    var row = Int(block_idx.x)
    var tid = Int(thread_idx.x)
    var warp_index, lane = udivmod(tid, WARP_SIZE)
    var tile = warp_index * 256
    var K = Int(a.dim[1]())
    var x = stack_allocation[DType.float32, address_space=.SHARED](
        row_major[WARPS * 256]()
    )
    var y = stack_allocation[DType.float32, address_space=.SHARED](
        row_major[WARPS * 256]()
    )
    var rotated = stack_allocation[DType.bfloat16, address_space=.SHARED](
        row_major[MAX_K]()
    )
    var partial = stack_allocation[DType.float32, address_space=.SHARED](
        row_major[WARPS]()
    )
    var local_max = Float32(0)
    for group in range(warp_index, K // 256, WARPS):
        for i in range(lane, 256, WARP_SIZE):
            x[tile + i] = a[row, group * 256 + i].cast[DType.float32]()
        syncwarp()
        # 64 independent H4 butterflies at each of four stages, two per lane,
        # ping-ponging between the warp's two tiles.
        comptime for stage in range(4):
            comptime stride = 4**stage
            comptime for half in range(2):
                var index = lane + half * WARP_SIZE
                var start = (
                    tile + (index // stride) * (stride * 4) + index % stride
                )
                comptime if stage % 2 == 0:
                    var x0 = x[start]
                    var x1 = x[start + stride]
                    var x2 = x[start + 2 * stride]
                    var x3 = x[start + 3 * stride]
                    y[start] = x0 + x1 + x2 - x3
                    y[start + stride] = x0 + x1 - x2 + x3
                    y[start + 2 * stride] = x0 - x1 + x2 + x3
                    y[start + 3 * stride] = -x0 + x1 + x2 + x3
                else:
                    var x0 = y[start]
                    var x1 = y[start + stride]
                    var x2 = y[start + 2 * stride]
                    var x3 = y[start + 3 * stride]
                    x[start] = x0 + x1 + x2 - x3
                    x[start + stride] = x0 + x1 - x2 + x3
                    x[start + 2 * stride] = x0 - x1 + x2 + x3
                    x[start + 3 * stride] = -x0 + x1 + x2 + x3
            syncwarp()
        # A lane reads back exactly the elements it overwrites next group.
        for i in range(lane, 256, WARP_SIZE):
            var value = (x[tile + i] / Float32(16)).cast[DType.bfloat16]()
            rotated[group * 256 + i] = value
            local_max = max(local_max, abs(value.cast[DType.float32]()))

    var warp_max = warp.max(SIMD[DType.float32, 1](local_max))
    if lane == 0:
        partial[warp_index] = warp_max
    barrier()
    var amax = Float32(1e-30)
    comptime for i in range(WARPS):
        amax = max(amax, partial[i])
    if tid == 0:
        scales[row] = amax / Float32(127)
    # Comfy stores FP32 scales but rounds the scale to the activation dtype
    # before division. An FP32 reciprocal changes ~7% of INT8 codes.
    var math_scale = (amax / Float32(127)).cast[DType.bfloat16]().cast[
        DType.float32
    ]()
    var q_words = q.bitcast[DType.uint64]()
    for word in range(tid, K // 8, NUM_THREADS):
        var packed = UInt64(0)
        comptime for i in range(8):
            var scaled = (
                rotated[word * 8 + i].cast[DType.float32]() / math_scale
            ).cast[DType.bfloat16]()
            var value = round(scaled.cast[DType.float32]())
            # Comfy's activation quantizer uses the full signed INT8 range.
            value = min(max(value, Float32(-128)), Float32(127))
            packed |= value.cast[DType.int8]().cast[DType.uint8]().cast[
                DType.uint64
            ]() << UInt64(8 * i)
        q_words.raw_store[width=1](
            row * (K // 8) + word, SIMD[DType.uint64, 1](packed)
        )


@extensibility.register("h3_convrot_quant")
struct H3ConvRotQuant:
    """ConvRot-256 and row-wise INT8 activation quantization in one kernel."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.int8, rank=2, ...],
        scales: OutputTensor[dtype=DType.float32, rank=1, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var scales_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if K % 256 != 0:
            raise Error("h3_convrot_quant requires K divisible by 256")
        comptime NUM_THREADS = 256
        var gpu_ctx = ctx
        # The rotated row lives in shared memory; size it for the layer.
        if K <= 7168:
            comptime kernel = convrot_quant_kernel[
                type_of(x_tt).LayoutType,
                type_of(out_tt).LayoutType,
                type_of(scales_tt).LayoutType,
                7168,
                NUM_THREADS,
            ]
            gpu_ctx.enqueue_function[kernel](
                x_tt, out_tt, scales_tt, grid_dim=M, block_dim=NUM_THREADS
            )
        elif K <= 14336:
            comptime kernel = convrot_quant_kernel[
                type_of(x_tt).LayoutType,
                type_of(out_tt).LayoutType,
                type_of(scales_tt).LayoutType,
                14336,
                NUM_THREADS,
            ]
            gpu_ctx.enqueue_function[kernel](
                x_tt, out_tt, scales_tt, grid_dim=M, block_dim=NUM_THREADS
            )
        else:
            raise Error("h3_convrot_quant supports K up to 14336")


@inline(.always)
def mma_s8(
    a0: UInt32, a1: UInt32, a2: UInt32, a3: UInt32,
    b0: UInt32, b1: UInt32,
    c: SIMD[DType.int32, 4],
) -> SIMD[DType.int32, 4]:
    """One signed-INT8 m16n8k32 MMA on packed 32-bit operand registers.

    MAX 26.7 has no NVIDIA signed-INT8 mma lowering; emit the instruction.
    """
    var result = inlined_assembly[
        (
            "mma.sync.aligned.m16n8k32.row.col.s32.s8.s8.s32 "
            "{$0, $1, $2, $3}, {$4, $5, $6, $7}, {$8, $9}, "
            "{$10, $11, $12, $13};"
        ),
        _RegisterPackType[Int32, Int32, Int32, Int32],
        constraints="=r,=r,=r,=r,r,r,r,r,r,r,r,r,r,r",
    ](a0, a1, a2, a3, b0, b1, c[0], c[1], c[2], c[3])
    return SIMD[DType.int32, 4](result[0], result[1], result[2], result[3])


def int8_mma_kernel[
    a_layout: TensorLayout,
    w_layout: TensorLayout,
    c_layout: TensorLayout,
    BM: Int,
    BN: Int,
    BK: Int,
    WM: Int,
    WN: Int,
    NUM_THREADS: Int,
](
    A: TileTensor[DType.int8, a_layout, MutAnyOrigin],
    W: TileTensor[DType.int8, w_layout, MutAnyOrigin],
    C: TileTensor[mut=True, DType.int32, c_layout, MutAnyOrigin],
):
    comptime MMA_M = 16
    comptime MMA_N = 8
    comptime MMA_K = 32
    comptime assert WM % MMA_M == 0 and WN % MMA_N == 0 and BK == MMA_K

    var warp_y, warp_x = udivmod(warp_id(), BN // WN)
    var C_block = C.tile[BM, BN](block_idx.y, block_idx.x)
    var A_smem = stack_allocation[DType.int8, address_space=.SHARED](
        row_major[BM, BK]()
    )
    var W_smem = stack_allocation[DType.int8, address_space=.SHARED](
        row_major[BN, BK]()
    )
    var c_reg = stack_allocation[DType.int32, address_space=.LOCAL](
        row_major[WM // MMA_M, (WN * 4) // MMA_N]()
    ).fill(0)
    var c_smem = stack_allocation[DType.int32, address_space=.SHARED](
        row_major[BM, BN]()
    )
    var warp_region = c_smem.tile[WM, WN](warp_y, warp_x)

    for k_i in range(Int(A.dim[1]()) // BK):
        var A_tile = A.tile[BM, BK](block_idx.y, k_i)
        var W_tile = W.tile[BN, BK](block_idx.x, k_i)
        copy_dram_to_sram[thread_layout=row_major[2, 32]()](A_smem, A_tile)
        copy_dram_to_sram[thread_layout=row_major[2, 32]()](W_smem, W_tile)
        barrier()

        var A_warp = A_smem.tile[WM, BK](warp_y, 0)
        var W_warp = W_smem.tile[WN, BK](warp_x, 0)
        comptime for mma_m in range(WM // MMA_M):
            comptime for mma_n in range(WN // MMA_N):
                var out_reg = c_reg.tile[1, 4](mma_m, mma_n)
                var a_reg = stack_allocation[DType.int8, address_space=.LOCAL](
                    row_major[1, 16]()
                )
                var b_reg = stack_allocation[DType.int8, address_space=.LOCAL](
                    row_major[8, 1]()
                )
                # Standard m16n8k32 operand lane mappings, four INT8 values
                # per 32-bit register. MAX's typed loaders exclude INT8.
                comptime for register in range(16):
                    var row = lane_id() // 4 + 8 * ((register // 4) % 2)
                    var k = (lane_id() % 4) * 4 + 16 * ((register // 4) // 2) + register % 4
                    a_reg[0, register] = A_warp.tile[MMA_M, MMA_K](mma_m, 0)[row, k]
                comptime for register in range(8):
                    var col = lane_id() // 4
                    var k = (lane_id() % 4) * 4 + 16 * (register // 4) + register % 4
                    b_reg[register, 0] = W_warp.tile[MMA_N, MMA_K](mma_n, 0)[col, k]
                var a_packed = a_reg.vectorize[1, 16]().load((0, 0))
                var b_packed = b_reg.vectorize[8, 1]().load((0, 0))
                var a_words = bitcast[DType.uint32, 4](a_packed)
                var b_words = bitcast[DType.uint32, 2](b_packed)
                out_reg.vectorize[1, 4]().store(
                    (0, 0),
                    mma_s8(
                        a_words[0], a_words[1], a_words[2], a_words[3],
                        b_words[0], b_words[1],
                        out_reg.vectorize[1, 4]().load((0, 0)),
                    ),
                )
        barrier()

    comptime for mma_m in range(WM // MMA_M):
        comptime for mma_n in range(WN // MMA_N):
            var C_tile = warp_region.tile[MMA_M, MMA_N](mma_m, mma_n)
            var fragment = c_reg.tile[1, 4](mma_m, mma_n)
            # store_d is artificially restricted to FP32/FP64 in MAX 26.7.
            # INT8 uses the same four-register NVIDIA accumulator mapping.
            comptime for register in range(4):
                var row = lane_id() // 4 + (register // 2) * 8
                var col = (lane_id() % 4) * 2 + register % 2
                C_tile[row, col] = fragment[0, register]
    barrier()
    for flat in range(Int(thread_idx.x), BM * BN, NUM_THREADS):
        var i, j = udivmod(flat, BN)
        C_block[i, j] = c_smem[i, j]


# Blocks have 256 threads. Declaring 512 is a register budget: unhinted, the
# kernel takes enough registers that an SM holds one block; told two must fit
# (128 registers a thread) it still does not spill. 768 would, 4x slower.
@__llvm_metadata(MAX_THREADS_PER_BLOCK_METADATA=StaticTuple[Int32, 1](512))
def w4a8_mma_kernel[
    a_layout: TensorLayout,
    w_layout: TensorLayout,
    s_layout: TensorLayout,
    cb_layout: TensorLayout,
    xs_layout: TensorLayout,
    sc_layout: TensorLayout,
    c_layout: TensorLayout,
    out_dtype: DType,
    scaled: Bool,
    BM: Int,
    BN: Int,
    BK: Int,
    WM: Int,
    WN: Int,
    NUM_THREADS: Int,
](
    A: TileTensor[DType.int8, a_layout, MutAnyOrigin],
    W: TileTensor[DType.int8, w_layout, MutAnyOrigin],
    S: TileTensor[DType.float8_e4m3fn, s_layout, MutAnyOrigin],
    CB: TileTensor[DType.float32, cb_layout, MutAnyOrigin],
    XS: TileTensor[DType.float32, xs_layout, MutAnyOrigin],
    SC: TileTensor[DType.float32, sc_layout, MutAnyOrigin],
    C: TileTensor[mut=True, out_dtype, c_layout, MutAnyOrigin],
):
    """Packed W4A8 weights -> INT8 shared tile -> signed INT8 MMA.

    The kernel is bound by how fast weights and activations reach shared
    memory, not by decode arithmetic or the MMA itself, so it is built
    around the loads:

    - Activations, packed weights and group scales arrive by `cp.async`, one
      K step ahead of their use, into double-buffered shared tiles. A
      blocking load stalls its warp for a full DRAM round trip per 8 bytes.
    - A block decodes its BN x BK weight tile once per K step and all of its
      warps along M share it; BM sets how often a layer's weights are read.
    - `round(codebook * scale)` has 256 x 16 possible inputs. Every block
      tabulates them once; decoding a weight is then one shared byte load.
    - Shared tiles stay row-major, because `cp.async` is far slower when a
      warp's destinations are scattered, but each row's four 16-byte K-chunks
      are stored in the order `chunk ^ ((row >> 1) & 3)`. The eight rows an
      `ldmatrix` reads for one MMA operand then fall in 32 distinct banks.

    Rows past M load as zero and are not written, so M needs no alignment.
    """
    comptime MMA_M = 16
    comptime MMA_N = 8
    comptime MMA_K = 32
    comptime FRAGS_M = WM // MMA_M
    comptime FRAGS_N = WN // MMA_N
    comptime A_TILE = BM * BK
    comptime W_TILE = BN * BK // 2
    comptime GROUPS = BN * BK // 16
    comptime assert WM % MMA_M == 0 and WN % MMA_N == 0 and BK == 64
    comptime assert BM % WM == 0 and BN % WN == 0
    comptime assert NUM_THREADS == (BM // WM) * (BN // WN) * WARP_SIZE

    var M = Int(A.dim[0]())
    var K = Int(A.dim[1]())
    var steps = K // BK
    var tid = Int(thread_idx.x)
    var lane = Int(lane_id())
    var warp_y, warp_x = udivmod(Int(warp_id()), BN // WN)
    var row0 = Int(block_idx.y) * BM
    var col0 = Int(block_idx.x) * BN
    var warp_row0 = row0 + warp_y * WM
    var frag_row = lane // 4

    # Two stages of everything cp.async writes.
    var A_smem = stack_allocation[
        DType.int8, address_space=.SHARED, alignment=16
    ](row_major[2 * A_TILE]())
    var W_smem = stack_allocation[
        DType.int8, address_space=.SHARED, alignment=16
    ](row_major[2 * W_TILE]())
    var S_smem = stack_allocation[
        DType.float8_e4m3fn, address_space=.SHARED, alignment=4
    ](row_major[2 * GROUPS]())
    var B_smem = stack_allocation[
        DType.int8, address_space=.SHARED, alignment=16
    ](row_major[BN * BK]())
    var lut = stack_allocation[DType.uint8, address_space=.SHARED](
        row_major[256 * 16]()
    )
    var c_reg = stack_allocation[DType.int32, address_space=.LOCAL](
        row_major[FRAGS_M * FRAGS_N * 4]()
    ).fill(0)
    var b_reg = stack_allocation[DType.uint32, address_space=.LOCAL](
        row_major[FRAGS_N * 2]()
    )
    # ldmatrix takes one row address per lane: lanes 0-7 and 8-15 name the
    # rows of the first K-chunk's two 8-row matrices (A) or of both
    # K-chunks' single matrix (B); A's lanes 16-31 repeat for the second.
    # Tile rows start at multiples of 16 (A) and 8 (B), so a row's swizzle
    # depends on the lane alone.
    var a_row = lane & 15
    var a_chunk = lane >> 4
    var a_swizzle = (a_row >> 1) & 3
    var b_row = lane & 7
    var b_chunk = (lane >> 3) & 1
    var b_swizzle = (b_row >> 1) & 3

    var A_src = A.ptr.unsafe_address_space_cast[.GLOBAL]()
    var W_src = W.ptr.unsafe_address_space_cast[.GLOBAL]()
    var S_src = S.ptr.unsafe_address_space_cast[.GLOBAL]()
    var A_dst = A_smem.ptr
    var W_dst = W_smem.ptr
    var S_dst = S_smem.ptr
    var A_frag = A_smem.ptr
    var B_frag = B_smem.ptr
    var B_words = B_smem.bitcast[DType.uint64]()
    var W_words = W_smem.bitcast[DType.uint64]()
    var S_bytes = S_smem.bitcast[DType.uint8]()

    @inline(.always)
    def load_a(step: Int) {imm}:
        var stage = step & 1
        var k0 = step * BK
        if step < steps:
            # Chunk-major on purpose: four neighbouring lanes take one row's
            # 64 bytes. One lane per row (a lane copying its own four chunks)
            # issues fewer instructions and is 2.4x slower at 4352 rows.
            for chunk in range(tid, A_TILE // 16, NUM_THREADS):
                var r, kc = udivmod(chunk, BK // 16)
                var valid = row0 + r < M
                # A masked copy reads nothing, but keep its address in bounds.
                var row = row0 + r if valid else M - 1
                async_copy[16, fill=Int8(0)](
                    A_src.unsafe_offset(row * K + k0 + kc * 16),
                    A_dst.unsafe_offset(
                        stage * A_TILE + r * BK + (kc ^ ((r >> 1) & 3)) * 16
                    ),
                    Int32(16) if valid else Int32(0),
                )
        async_copy_commit_group()

    @inline(.always)
    def load_w(step: Int) {imm}:
        var stage = step & 1
        var k0 = step * BK
        if step < steps:
            for chunk in range(tid, W_TILE // 16, NUM_THREADS):
                var n, kc = udivmod(chunk, BK // 32)
                async_copy[16](
                    W_src.unsafe_offset(
                        (col0 + n) * (K // 2) + k0 // 2 + kc * 16
                    ),
                    W_dst.unsafe_offset(stage * W_TILE + chunk * 16),
                )
            for chunk in range(tid, GROUPS // 4, NUM_THREADS):
                var n, kc = udivmod(chunk, BK // 64)
                async_copy[4](
                    S_src.unsafe_offset(
                        (col0 + n) * (K // 16) + k0 // 16 + kc * 4
                    ),
                    S_dst.unsafe_offset(stage * GROUPS + chunk * 4),
                )
        async_copy_commit_group()

    # Weights come from DRAM and get two K steps to arrive; activations are
    # re-read by every block along N, sit in L2, and get one. Each call
    # commits a group even when it is past the end, so "all but the newest
    # group" below always means "everything except the next weights".
    load_a(0)
    load_w(0)
    load_w(1)

    # lut[scale byte * 16 + code]: the same expression, clamp and rounding
    # as h3_w4a8_dequant, so the decode stays bit-exact. The two NaN scale
    # encodings produce unused entries.
    for scale_bits in range(tid, 256, NUM_THREADS):
        var scale = bitcast[DType.float8_e4m3fn, 1](
            SIMD[DType.uint8, 1](UInt8(scale_bits))
        )[0].cast[DType.float32]()
        comptime for code in range(16):
            var decoded = round(CB[code] * scale)
            decoded = min(max(decoded, Float32(-127)), Float32(127))
            lut[scale_bits * 16 + code] = decoded.cast[DType.int8]().cast[
                DType.uint8
            ]()

    for step in range(steps):
        var stage = step & 1
        # This step's tiles have landed for every thread, and the previous
        # step's MMAs no longer read the other A stage or the decoded tile.
        async_copy_wait_group(1)
        barrier()
        load_a(step + 1)

        # One thread per 16-weight scale group: 8 packed bytes in, 16 out.
        for group in range(tid, GROUPS, NUM_THREADS):
            var n, kc = udivmod(group, BK // 16)
            var packed = W_words.raw_load[width=1](stage * GROUPS + group)[0]
            var table = Int(
                S_bytes.raw_load[width=1](stage * GROUPS + group)[0]
            ) * 16
            var lo = UInt64(0)
            var hi = UInt64(0)
            comptime for i in range(8):
                lo |= lut[table + Int((packed >> UInt64(4 * i)) & 0xF)].cast[
                    DType.uint64
                ]() << UInt64(8 * i)
                hi |= lut[
                    table + Int((packed >> UInt64(32 + 4 * i)) & 0xF)
                ].cast[DType.uint64]() << UInt64(8 * i)
            var at = (n * BK + (kc ^ ((n >> 1) & 3)) * 16) // 8
            B_words.raw_store[width=1](at, SIMD[DType.uint64, 1](lo))
            B_words.raw_store[width=1](at + 1, SIMD[DType.uint64, 1](hi))
        barrier()
        # Every thread has decoded this step's packed tile; refill it.
        load_w(step + 2)

        if warp_row0 < M:
            comptime for mma_k in range(BK // MMA_K):
                comptime for mma_n in range(FRAGS_N):
                    var b = bitcast[DType.uint32, 2](
                        ld_matrix[simd_width=8](
                            B_frag.unsafe_offset(
                                (warp_x * WN + mma_n * MMA_N + b_row) * BK
                                + ((mma_k * 2 + b_chunk) ^ b_swizzle) * 16
                            )
                        )
                    )
                    b_reg[mma_n * 2] = b[0]
                    b_reg[mma_n * 2 + 1] = b[1]
                comptime for mma_m in range(FRAGS_M):
                    var a = bitcast[DType.uint32, 4](
                        ld_matrix[simd_width=16](
                            A_frag.unsafe_offset(
                                stage * A_TILE
                                + (warp_y * WM + mma_m * MMA_M + a_row) * BK
                                + ((mma_k * 2 + a_chunk) ^ a_swizzle) * 16
                            )
                        )
                    )
                    comptime for mma_n in range(FRAGS_N):
                        var slot = (mma_m * FRAGS_N + mma_n) * 4
                        c_reg.raw_store[width=4](
                            slot,
                            mma_s8(
                                a[0], a[1], a[2], a[3],
                                b_reg[mma_n * 2], b_reg[mma_n * 2 + 1],
                                c_reg.raw_load[width=4](slot),
                            ),
                        )

    # Accumulator registers map to rows lane/4 (+8) and columns 2*(lane%4)
    # (+1). Scale and write straight from registers; store_d is restricted
    # to FP32/FP64 in MAX 26.7 and a shared INT32 staging tile is not needed.
    # Read every scale before the first store: the compiler must assume the
    # output aliases them, and a reload per value is a blocking global load.
    if warp_row0 < M:
        var N = Int(W.dim[0]())
        var xs = stack_allocation[DType.float32, address_space=.LOCAL](
            row_major[FRAGS_M * 2]()
        )
        var sc = stack_allocation[DType.float32, address_space=.LOCAL](
            row_major[FRAGS_N * 2]()
        )
        var col_base = col0 + warp_x * WN + (lane % 4) * 2
        var row_base = warp_row0 + frag_row
        comptime if scaled:
            comptime for i in range(FRAGS_M * 2):
                xs[i] = XS[min(row_base + i * 8, M - 1)]
            comptime for mma_n in range(FRAGS_N):
                comptime for pair in range(2):
                    sc[mma_n * 2 + pair] = SC[col_base + mma_n * MMA_N + pair]
        comptime for mma_m in range(FRAGS_M):
            comptime for half in range(2):
                var row = row_base + mma_m * MMA_M + half * 8
                if row < M:
                    comptime for mma_n in range(FRAGS_N):
                        var acc = c_reg.raw_load[width=4](
                            (mma_m * FRAGS_N + mma_n) * 4
                        )
                        var out = SIMD[out_dtype, 2]()
                        comptime for pair in range(2):
                            comptime if scaled:
                                out[pair] = (
                                    acc[half * 2 + pair].cast[DType.float32]()
                                    * xs[mma_m * 2 + half]
                                    * sc[mma_n * 2 + pair]
                                ).cast[out_dtype]()
                            else:
                                out[pair] = acc[half * 2 + pair].cast[
                                    out_dtype
                                ]()
                        # Columns come in even/odd pairs: one aligned store.
                        C.raw_store[width=2, alignment=2 * size_of[out_dtype]()](
                            row * N + col_base + mma_n * MMA_N, out
                        )


@extensibility.register("h3_w4a8_mma")
struct H3W4A8MMA:
    """Packed W4A8 decode fused into signed INT8 tensor-core GEMM."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.int32, rank=2, ...],
        x: InputTensor[dtype=DType.int8, rank=2, ...],
        weight: InputTensor[dtype=DType.int8, rank=2, ...],
        scales: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
        codebook: InputTensor[dtype=DType.float32, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var weight_tt = weight.to_tile_tensor().as_unsafe_any_origin()
        var scales_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var codebook_tt = codebook.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var N = Int(weight_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if N % 64 != 0 or K % 256 != 0:
            raise Error("h3_w4a8_mma requires N divisible by 64 and K by 256")
        if Int(weight_tt.dim[1]()) != K // 2 or Int(scales_tt.dim[1]()) != K // 16:
            raise Error("h3_w4a8_mma got inconsistent packed shapes")
        comptime BM = 256
        comptime BN = 64
        comptime BK = 64
        comptime WM = 64
        comptime WN = 32
        comptime NUM_WARPS = (BM // WM) * (BN // WN)
        comptime NUM_THREADS = NUM_WARPS * WARP_SIZE
        comptime kernel = w4a8_mma_kernel[
            type_of(x_tt).LayoutType,
            type_of(weight_tt).LayoutType,
            type_of(scales_tt).LayoutType,
            type_of(codebook_tt).LayoutType,
            type_of(codebook_tt).LayoutType,
            type_of(codebook_tt).LayoutType,
            type_of(out_tt).LayoutType,
            DType.int32,
            False,
            BM, BN, BK, WM, WN, NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, weight_tt, scales_tt, codebook_tt, codebook_tt, codebook_tt, out_tt,
            grid_dim=(ceildiv(N, BN), ceildiv(M, BM)), block_dim=NUM_THREADS,
        )


@extensibility.register("h3_w4a8_linear")
struct H3W4A8Linear:
    """Packed W4A8 MMA with FP32 row/channel scaling and BF16 output."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        x: InputTensor[dtype=DType.int8, rank=2, ...],
        x_scales: InputTensor[dtype=DType.float32, rank=1, ...],
        weight: InputTensor[dtype=DType.int8, rank=2, ...],
        scales: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
        codebook: InputTensor[dtype=DType.float32, rank=1, ...],
        channel_scales: InputTensor[dtype=DType.float32, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var xs_tt = x_scales.to_tile_tensor().as_unsafe_any_origin()
        var weight_tt = weight.to_tile_tensor().as_unsafe_any_origin()
        var scales_tt = scales.to_tile_tensor().as_unsafe_any_origin()
        var codebook_tt = codebook.to_tile_tensor().as_unsafe_any_origin()
        var channel_tt = channel_scales.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var N = Int(weight_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if N % 64 != 0 or K % 256 != 0:
            raise Error("h3_w4a8_linear requires N divisible by 64 and K by 256")
        if Int(weight_tt.dim[1]()) != K // 2 or Int(scales_tt.dim[1]()) != K // 16:
            raise Error("h3_w4a8_linear got inconsistent packed shapes")
        comptime BM = 256
        comptime BN = 64
        comptime BK = 64
        comptime WM = 64
        comptime WN = 32
        comptime NUM_WARPS = (BM // WM) * (BN // WN)
        comptime NUM_THREADS = NUM_WARPS * WARP_SIZE
        comptime kernel = w4a8_mma_kernel[
            type_of(x_tt).LayoutType,
            type_of(weight_tt).LayoutType,
            type_of(scales_tt).LayoutType,
            type_of(codebook_tt).LayoutType,
            type_of(xs_tt).LayoutType,
            type_of(channel_tt).LayoutType,
            type_of(out_tt).LayoutType,
            DType.bfloat16,
            True,
            BM, BN, BK, WM, WN, NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, weight_tt, scales_tt, codebook_tt, xs_tt, channel_tt, out_tt,
            grid_dim=(ceildiv(N, BN), ceildiv(M, BM)), block_dim=NUM_THREADS,
        )


@extensibility.register("h3_int8_mma")
struct H3Int8MMA:
    """Unscaled signed INT8 x INT8 -> INT32 tensor-core GEMM; GPU only."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.int32, rank=2, ...],
        x: InputTensor[dtype=DType.int8, rank=2, ...],
        weight: InputTensor[dtype=DType.int8, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var weight_tt = weight.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var M = Int(x_tt.dim[0]())
        var N = Int(weight_tt.dim[0]())
        var K = Int(x_tt.dim[1]())
        if M % 64 != 0 or N % 64 != 0 or K % 32 != 0:
            raise Error("h3_int8_mma requires M,N divisible by 64 and K by 32")
        comptime BM = 64
        comptime BN = 64
        comptime BK = 32
        comptime WM = 64
        comptime WN = 32
        comptime NUM_WARPS = (BM // WM) * (BN // WN)
        comptime NUM_THREADS = NUM_WARPS * WARP_SIZE
        comptime kernel = int8_mma_kernel[
            type_of(x_tt).LayoutType,
            type_of(weight_tt).LayoutType,
            type_of(out_tt).LayoutType,
            BM, BN, BK, WM, WN, NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, weight_tt, out_tt,
            grid_dim=(ceildiv(N, BN), ceildiv(M, BM)), block_dim=NUM_THREADS,
        )
