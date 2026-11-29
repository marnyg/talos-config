# MiniMax H3 AdaLN modulation for MAX 26.7.
#
# A block's modulation is a [time levels x modalities, 6 x hidden] table and
# one row index per token. Expanding that to per-token tensors in the graph
# costs 16 [tokens, hidden] BF16 tensors a block, and because they depend
# only on graph inputs MAX computes all 50 blocks' worth before the first
# block runs: 18.7 GB at 4352 tokens. These kernels index the table instead.
#
# Arithmetic is BF16 with the rounding MAX's compiled graph ops have: a sum
# is rounded, a product feeding a sum is not (one fused multiply-add).

from std.math import ceildiv
from std.math.uutils import udivmod

import extensibility
from extensibility import InputTensor, OutputTensor
from layout import TensorLayout, TileTensor
from max.gpu import block_idx, thread_idx
from max.gpu.host import DeviceContext


def affine_kernel[
    x_layout: TensorLayout,
    t_layout: TensorLayout,
    i_layout: TensorLayout,
    o_layout: TensorLayout,
    scale_chunk: Int,
    shift_chunk: Int,
    NUM_THREADS: Int,
](
    X: TileTensor[DType.bfloat16, x_layout, MutAnyOrigin],
    TABLE: TileTensor[DType.float32, t_layout, MutAnyOrigin],
    ROWS: TileTensor[DType.int64, i_layout, MutAnyOrigin],
    OUT: TileTensor[mut=True, DType.bfloat16, o_layout, MutAnyOrigin],
):
    """One thread per eight values of x [tokens, hidden]."""
    var chunk = Int(block_idx.x) * NUM_THREADS + Int(thread_idx.x)
    var hidden = Int(X.dim[1]())
    if chunk >= Int(X.dim[0]()) * hidden // 8:
        return
    var token, column = udivmod(chunk, hidden // 8)
    var entry = (
        Int(ROWS.raw_load[width=1](token)[0]) * Int(TABLE.dim[1]()) + column * 8
    )
    var x = X.raw_load[width=8](chunk * 8)
    var scale = TABLE.raw_load[width=8](entry + scale_chunk * hidden).cast[
        DType.bfloat16
    ]()
    var shift = TABLE.raw_load[width=8](entry + shift_chunk * hidden).cast[
        DType.bfloat16
    ]()
    OUT.raw_store[width=8](
        chunk * 8, x.fma(SIMD[DType.bfloat16, 8](1.0) + scale, shift)
    )


def gated_add_kernel[
    x_layout: TensorLayout,
    y_layout: TensorLayout,
    t_layout: TensorLayout,
    i_layout: TensorLayout,
    o_layout: TensorLayout,
    gate_chunk: Int,
    NUM_THREADS: Int,
](
    X: TileTensor[DType.bfloat16, x_layout, MutAnyOrigin],
    Y: TileTensor[DType.bfloat16, y_layout, MutAnyOrigin],
    TABLE: TileTensor[DType.float32, t_layout, MutAnyOrigin],
    ROWS: TileTensor[DType.int64, i_layout, MutAnyOrigin],
    OUT: TileTensor[mut=True, DType.bfloat16, o_layout, MutAnyOrigin],
):
    """One thread per eight values of x and y [tokens, hidden]."""
    var chunk = Int(block_idx.x) * NUM_THREADS + Int(thread_idx.x)
    var hidden = Int(X.dim[1]())
    if chunk >= Int(X.dim[0]()) * hidden // 8:
        return
    var token, column = udivmod(chunk, hidden // 8)
    var entry = (
        Int(ROWS.raw_load[width=1](token)[0]) * Int(TABLE.dim[1]()) + column * 8
    )
    var gate = TABLE.raw_load[width=8](entry + gate_chunk * hidden).cast[
        DType.bfloat16
    ]()
    OUT.raw_store[width=8](
        chunk * 8,
        Y.raw_load[width=8](chunk * 8).fma(gate, X.raw_load[width=8](chunk * 8)),
    )


def check_shapes(
    tokens: Int, hidden: Int, table_columns: Int, rows: Int, chunks: Int
) raises:
    if hidden % 8 != 0 or table_columns < chunks * hidden or rows != tokens:
        raise Error("H3 AdaLN kernel got inconsistent shapes")


@extensibility.register("h3_adaln_affine")
struct H3AdaLNAffine:
    """x * (1 + scale) + shift, with scale/shift = table[rows[token]] chunks."""

    @staticmethod
    def execute[
        target: StaticString,
        scale_chunk: Int,
        shift_chunk: Int,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        table: InputTensor[dtype=DType.float32, rank=2, ...],
        rows: InputTensor[dtype=DType.int64, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var table_tt = table.to_tile_tensor().as_unsafe_any_origin()
        var rows_tt = rows.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var tokens = Int(x_tt.dim[0]())
        var hidden = Int(x_tt.dim[1]())
        check_shapes(
            tokens, hidden, Int(table_tt.dim[1]()), Int(rows_tt.dim[0]()),
            max(scale_chunk, shift_chunk) + 1,
        )
        comptime NUM_THREADS = 256
        comptime kernel = affine_kernel[
            type_of(x_tt).LayoutType,
            type_of(table_tt).LayoutType,
            type_of(rows_tt).LayoutType,
            type_of(out_tt).LayoutType,
            scale_chunk,
            shift_chunk,
            NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, table_tt, rows_tt, out_tt,
            grid_dim=ceildiv(tokens * hidden // 8, NUM_THREADS),
            block_dim=NUM_THREADS,
        )


@extensibility.register("h3_adaln_gated_add")
struct H3AdaLNGatedAdd:
    """x + y * gate, with gate = one table[rows[token]] chunk."""

    @staticmethod
    def execute[
        target: StaticString,
        gate_chunk: Int,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        y: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        table: InputTensor[dtype=DType.float32, rank=2, ...],
        rows: InputTensor[dtype=DType.int64, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var y_tt = y.to_tile_tensor().as_unsafe_any_origin()
        var table_tt = table.to_tile_tensor().as_unsafe_any_origin()
        var rows_tt = rows.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var tokens = Int(x_tt.dim[0]())
        var hidden = Int(x_tt.dim[1]())
        check_shapes(
            tokens, hidden, Int(table_tt.dim[1]()), Int(rows_tt.dim[0]()),
            gate_chunk + 1,
        )
        comptime NUM_THREADS = 256
        comptime kernel = gated_add_kernel[
            type_of(x_tt).LayoutType,
            type_of(y_tt).LayoutType,
            type_of(table_tt).LayoutType,
            type_of(rows_tt).LayoutType,
            type_of(out_tt).LayoutType,
            gate_chunk,
            NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, y_tt, table_tt, rows_tt, out_tt,
            grid_dim=ceildiv(tokens * hidden // 8, NUM_THREADS),
            block_dim=NUM_THREADS,
        )
