# Custom Krea 2 operations for MAX 26.7. The Python graph remains the model
# frontend; these kernels are compiled by MAX and run on the selected device.

from std.math import ceildiv
from std.memory import bitcast

import extensibility

from max.gpu import block_idx, thread_idx
from max.gpu.host import DeviceContext
from max.gpu.sync import barrier
from extensibility import InputTensor, OutputTensor, foreach
from layout import TensorLayout, TileTensor, row_major, stack_allocation
from linalg.matmul.gpu import _matmul_gpu
from std.utils.coord import Coord
from std.utils import StaticTuple


@extensibility.register("krea2_nvfp4_dequant")
struct Krea2NVFP4Dequant:
    """Decode low-first packed NVFP4 with plain [N, K/16] scales to BF16."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        weight: InputTensor[dtype=DType.uint8, rank=2, ...],
        scales: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
        global_scale: InputTensor[dtype=DType.float32, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime E2M1 = StaticTuple[Float32, 16](
            0.0, 0.5, 1.0, 1.5, 2.0, 3.0, 4.0, 6.0,
            -0.0, -0.5, -1.0, -1.5, -2.0, -3.0, -4.0, -6.0,
        )

        @inline(.always)
        def dequant[width: Int](idx: Coord) {var} -> SIMD[output.dtype, width]:
            var result = SIMD[output.dtype, width]()
            var scalar_scale = global_scale.load[1](Coord(0))[0].cast[output.dtype]()
            for lane in range(width):
                var row = Int(idx[0])
                var col = Int(idx[1]) + lane
                var packed = weight.load[1](Coord(row, col // 2))[0].cast[DType.int32]()
                var code = (packed >> Int32(4 * (col & 1))) & 0xF
                var block_scale = scales.load[1](Coord(row, col // 16))[0].cast[output.dtype]()
                result[lane] = E2M1[code].cast[output.dtype]() * (block_scale * scalar_scale)
            return result

        foreach[target=target](dequant, output, ctx)


@extensibility.register("krea2_fp8_dequant")
struct Krea2FP8Dequant:
    """Match MAX's FP8->BF16 cast followed by a BF16 scalar multiply."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor,
        weight: InputTensor[
            dtype=DType.float8_e4m3fn,
            rank=output.rank,
            ...,
        ],
        scale: InputTensor[dtype=DType.float32, rank=1, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert output.dtype == DType.bfloat16

        @inline(.always)
        def dequant[width: Int](idx: Coord) {var} -> SIMD[output.dtype, width]:
            # This load must stay inside the device function. Reading a GPU
            # tensor from execute()'s host side dereferences a device pointer.
            var scalar_scale = scale.load[1](Coord(0))[0].cast[output.dtype]()
            return weight.load[width](idx).cast[output.dtype]() * scalar_scale

        foreach[target=target](dequant, output, ctx)


def nvfp4_dequant_lut_kernel[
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
    """One thread per 16-value scale group: 8 packed bytes -> 16 BF16.

    A weight is `E2M1[code] * BF16(BF16(block scale) * BF16(global scale))`
    rounded to BF16: a function of one scale byte and one 4-bit code. Each
    block tabulates all 256 x 16 results once, so dequantizing is a table
    lookup and the kernel runs at memory speed. Bit-identical to
    krea2_nvfp4_dequant; the product of a BF16 scale and an E2M1 value is
    exact in FP32, so the FP32->BF16 cast is the one rounding a BF16 multiply
    would do.
    """
    var tid = Int(thread_idx.x)
    var groups = Int(S.dim[0]()) * Int(S.dim[1]())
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
        var packed = W_words.raw_load[width=1](group)[0]
        var table = Int(S_bytes.raw_load[width=1](group)[0]) * 16
        comptime for word in range(4):
            var out = UInt64(0)
            comptime for i in range(4):
                var code = Int((packed >> UInt64(4 * (word * 4 + i))) & 0xF)
                out |= lut_bits[table + code].cast[DType.uint64]() << UInt64(
                    16 * i
                )
            C_words.raw_store[width=1](group * 4 + word, SIMD[DType.uint64, 1](out))


def enqueue_nvfp4_dequant(
    output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
    weight: InputTensor[dtype=DType.uint8, rank=2, ...],
    scales: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
    global_scale: InputTensor[dtype=DType.float32, rank=1, ...],
    ctx: DeviceContext,
) raises:
    var w_tt = weight.to_tile_tensor().as_unsafe_any_origin()
    var s_tt = scales.to_tile_tensor().as_unsafe_any_origin()
    var g_tt = global_scale.to_tile_tensor().as_unsafe_any_origin()
    var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
    var N = Int(s_tt.dim[0]())
    var groups_per_row = Int(s_tt.dim[1]())
    if (
        Int(w_tt.dim[1]()) != groups_per_row * 8
        or Int(out_tt.dim[1]()) != groups_per_row * 16
        or Int(w_tt.dim[0]()) != N
        or Int(out_tt.dim[0]()) != N
    ):
        raise Error("krea2 nvfp4 dequant got inconsistent packed shapes")
    comptime NUM_THREADS = 256
    comptime ITERS = 64
    comptime kernel = nvfp4_dequant_lut_kernel[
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
        grid_dim=ceildiv(N * groups_per_row, NUM_THREADS * ITERS),
        block_dim=NUM_THREADS,
    )


def fp8_dequant_lut_kernel[
    w_layout: TensorLayout,
    s_layout: TensorLayout,
    c_layout: TensorLayout,
    NUM_THREADS: Int,
    ITERS: Int,
](
    W: TileTensor[DType.float8_e4m3fn, w_layout, MutAnyOrigin],
    S: TileTensor[DType.float32, s_layout, MutAnyOrigin],
    C: TileTensor[mut=True, DType.bfloat16, c_layout, MutAnyOrigin],
):
    """One thread per 16 weights; BF16(weight) * BF16(scale) for all 256
    FP8 encodings is tabulated once per block. Bit-identical to
    krea2_fp8_dequant."""
    var tid = Int(thread_idx.x)
    var chunks = Int(W.dim[0]()) * Int(W.dim[1]()) // 16
    var lut = stack_allocation[DType.bfloat16, address_space=.SHARED](
        row_major[256]()
    )
    var scale = S.raw_load[width=1](0)[0].cast[DType.bfloat16]()
    for bits in range(tid, 256, NUM_THREADS):
        lut[bits] = bitcast[DType.float8_e4m3fn, 1](
            SIMD[DType.uint8, 1](UInt8(bits))
        )[0].cast[DType.bfloat16]() * scale
    barrier()

    var lut_bits = lut.bitcast[DType.uint16]()
    var W_words = W.bitcast[DType.uint64]()
    var C_words = C.bitcast[DType.uint64]()
    var first = Int(block_idx.x) * (NUM_THREADS * ITERS) + tid
    for chunk in range(first, min(first + NUM_THREADS * ITERS, chunks), NUM_THREADS):
        comptime for half in range(2):
            var packed = W_words.raw_load[width=1](chunk * 2 + half)[0]
            comptime for word in range(2):
                var out = UInt64(0)
                comptime for i in range(4):
                    var code = Int(
                        (packed >> UInt64(8 * (word * 4 + i))) & 0xFF
                    )
                    out |= lut_bits[code].cast[DType.uint64]() << UInt64(16 * i)
                C_words.raw_store[width=1](
                    chunk * 4 + half * 2 + word, SIMD[DType.uint64, 1](out)
                )


@extensibility.register("krea2_nvfp4_dequant_rt")
struct Krea2NVFP4DequantRuntime:
    """krea2_nvfp4_dequant with a never-read runtime `anchor` input.

    MAX folds any subgraph that depends only on bound weights into model
    setup, which materializes every BF16 weight at once and OOMs the full
    model. A dependency on a per-call tensor keeps the dequantization in
    the forward pass, so each BF16 weight lives only for its own GEMM.
    """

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
        enqueue_nvfp4_dequant(output, weight, scales, global_scale, ctx)


@extensibility.register("krea2_fp8_dequant_rt")
struct Krea2FP8DequantRuntime:
    """krea2_fp8_dequant with a never-read runtime `anchor` input."""

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        weight: InputTensor[dtype=DType.float8_e4m3fn, rank=2, ...],
        scale: InputTensor[dtype=DType.float32, rank=1, ...],
        anchor: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var w_tt = weight.to_tile_tensor().as_unsafe_any_origin()
        var s_tt = scale.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var elements = Int(w_tt.dim[0]()) * Int(w_tt.dim[1]())
        if elements % 16 != 0:
            raise Error("krea2_fp8_dequant_rt requires N * K divisible by 16")
        comptime NUM_THREADS = 256
        comptime ITERS = 64
        comptime kernel = fp8_dequant_lut_kernel[
            type_of(w_tt).LayoutType,
            type_of(s_tt).LayoutType,
            type_of(out_tt).LayoutType,
            NUM_THREADS,
            ITERS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            w_tt, s_tt, out_tt,
            grid_dim=ceildiv(elements // 16, NUM_THREADS * ITERS),
            block_dim=NUM_THREADS,
        )


@extensibility.register("krea2_matmul_bt")
struct Krea2MatmulTransposedB:
    """`x @ w.T` with the transpose inside the GEMM (cuBLAS on sm_120).

    The graph's `x @ w.T` folds the transpose only for bound weights; for a
    weight computed in the forward pass it copies all of it first.
    """

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=2, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        weight: InputTensor[dtype=DType.bfloat16, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        _matmul_gpu[transpose_b=True](
            output.to_tile_tensor(),
            x.to_tile_tensor(),
            weight.to_tile_tensor(),
            ctx,
        )


def rope_kernel[
    x_layout: TensorLayout,
    t_layout: TensorLayout,
    o_layout: TensorLayout,
    NUM_THREADS: Int,
](
    X: TileTensor[DType.bfloat16, x_layout, MutAnyOrigin],
    COS: TileTensor[DType.float32, t_layout, MutAnyOrigin],
    SIN: TileTensor[DType.float32, t_layout, MutAnyOrigin],
    OUT: TileTensor[mut=True, DType.bfloat16, o_layout, MutAnyOrigin],
):
    """One thread per four (even, odd) pairs of a [B, L, H, D] tensor."""
    var chunk = Int(block_idx.x) * NUM_THREADS + Int(thread_idx.x)
    var L = Int(X.dim[1]())
    var H = Int(X.dim[2]())
    var D = Int(X.dim[3]())
    if chunk >= Int(X.dim[0]()) * L * H * D // 8:
        return
    var element = chunk * 8
    var token = (element // (H * D)) % L
    var table = token * (D // 2) + (element % D) // 2
    var x = X.raw_load[width=8](element)
    var cos = COS.raw_load[width=4](table).cast[DType.bfloat16]()
    var sin = SIN.raw_load[width=4](table).cast[DType.bfloat16]()
    var out = SIMD[DType.bfloat16, 8]()
    comptime for pair in range(4):
        var x0 = x[2 * pair]
        var x1 = x[2 * pair + 1]
        # MAX compiles the graph's `a * b - c * d` to one rounded product
        # and one fused multiply-add. Spell out which is which; left to
        # contraction, the compiler fused the other product in the odd half.
        out[2 * pair] = cos[pair].fma(x0, -(sin[pair] * x1))
        out[2 * pair + 1] = sin[pair].fma(x0, cos[pair] * x1)
    OUT.raw_store[width=8](element, out)


@extensibility.register("krea2_rope")
struct Krea2RoPE:
    """Rotate adjacent pairs of x [B, L, H, D] by per-token cos/sin [L, D/2].

    Bit-identical to the graph's BF16 form (`apply_rope_graph`), in one pass
    over q or k instead of eight.
    """

    @staticmethod
    def execute[
        target: StaticString,
    ](
        output: OutputTensor[dtype=DType.bfloat16, rank=4, ...],
        x: InputTensor[dtype=DType.bfloat16, rank=4, ...],
        cos: InputTensor[dtype=DType.float32, rank=2, ...],
        sin: InputTensor[dtype=DType.float32, rank=2, ...],
        ctx: DeviceContext,
    ) raises:
        comptime assert target == "gpu"
        var x_tt = x.to_tile_tensor().as_unsafe_any_origin()
        var cos_tt = cos.to_tile_tensor().as_unsafe_any_origin()
        var sin_tt = sin.to_tile_tensor().as_unsafe_any_origin()
        var out_tt = output.to_tile_tensor().as_unsafe_any_origin()
        var D = Int(x_tt.dim[3]())
        var elements = (
            Int(x_tt.dim[0]()) * Int(x_tt.dim[1]()) * Int(x_tt.dim[2]()) * D
        )
        if D % 8 != 0 or Int(cos_tt.dim[1]()) * 2 != D:
            raise Error("krea2_rope requires D divisible by 8 and D/2 angles")
        if Int(cos_tt.dim[0]()) != Int(x_tt.dim[1]()):
            raise Error("krea2_rope needs one cos/sin row per token")
        comptime NUM_THREADS = 256
        comptime kernel = rope_kernel[
            type_of(x_tt).LayoutType,
            type_of(cos_tt).LayoutType,
            type_of(out_tt).LayoutType,
            NUM_THREADS,
        ]
        var gpu_ctx = ctx
        gpu_ctx.enqueue_function[kernel](
            x_tt, cos_tt, sin_tt, out_tt,
            grid_dim=ceildiv(elements // 8, NUM_THREADS),
            block_dim=NUM_THREADS,
        )
