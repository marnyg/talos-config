"""Qwen-Image 2.1 text encoder on MAX: Qwen3-VL-8B text tower, last layer.

Mirrors ComfyUI v0.45.5 comfy/text_encoders/qwen_image21.py for a text-only
prompt:

- the prompt goes into the Qwen-Image 2.1 chat template and is tokenized
  with the Qwen2 BPE tokenizer;
- the output of the last (36th) layer, without the final RMSNorm, is the
  conditioning [1, seq, 4096];
- the system turn (everything before the second <|im_start|>) is cut off.

Text-only positions are equal on Qwen3-VL's three MRoPE axes, so its
interleaved MRoPE is plain 1D RoPE (theta 5e6); the vision tower and
DeepStack do not take part. The transformer is MAX's own encoder-only Qwen3
(`qwen3_modulev3.text_encoder`), as in max-krea2, with its projections
swapped for the checkpoint's quantized form:

- `qwen3vl_8b_w4a8`: ComfyUI's `asym_w4a8_int8` (4-bit codebook weights with
  grouped scales, activations rotated by a 256-wide Hadamard and quantized to
  INT8 per token), which is what max-h3's `h3_convrot_quant` +
  `h3_w4a8_linear` kernels run. The weights stay packed: 3.9 GiB.

The embedding table (INT8 rows with a row scale, stored Hadamard-rotated)
stays on the host; the rows a prompt needs are dequantized and rotated back
there. Tokenization does not implement ComfyUI's "(text:1.2)" weight syntax.
Task talos-config-e6rx.13.
"""
from __future__ import annotations

import functools
import json
import os
import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.nn import Module
from max.experimental.tensor import Tensor
from max.graph import DeviceRef, TensorType
from max.graph.weights import load_weights

import qwen21

BF16, FP32 = DType.bfloat16, DType.float32
HIDDEN, LAYERS = 4096, 36
SYSTEM_PROMPT = "<|im_start|>system\nComprehend and analyze the provided prompt.<|im_end|>\n"
TEMPLATE = SYSTEM_PROMPT + "<|im_start|>user\n{}<|im_end|>\n<|im_start|>assistant\n"
IM_START = 151644
TOKENIZER_DIR = Path(os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI/comfy/text_encoders/qwen25_tokenizer"))
PROJECTIONS = {  # attribute -> (in, out) for Qwen3-VL-8B
    "self_attn.q_proj": (4096, 4096), "self_attn.k_proj": (4096, 1024),
    "self_attn.v_proj": (4096, 1024), "self_attn.o_proj": (4096, 4096),
    "mlp.gate_proj": (4096, 12288), "mlp.up_proj": (4096, 12288), "mlp.down_proj": (12288, 4096),
}
CONVROT = 256  # width of the Hadamard blocks ComfyUI's ConvRot formats rotate by


def hadamard(size: int = CONVROT) -> np.ndarray:
    """comfy_kitchen's normalized regular Hadamard matrix (Kronecker powers of H4)."""
    h4 = np.array([[1, 1, 1, -1], [1, 1, -1, 1], [1, -1, 1, 1], [-1, 1, 1, 1]], dtype=np.float32)
    h = h4
    while h.shape[0] < size:
        h = np.kron(h, h4)
    return h / np.float32(size ** 0.5)


class W4A8Linear(Module[[Tensor], Tensor]):
    """ComfyUI `asym_w4a8_int8` on [M, K] rows with max-h3's kernels
    (kernels/h3_w4a8.mojo): N divisible by 64, K by 256."""

    weight: Tensor
    weight_s_rel: Tensor
    weight_s_channel: Tensor
    weight_codebook: Tensor

    def __init__(self, in_dim: int, out_dim: int) -> None:
        self.weight = Tensor.zeros([out_dim, in_dim // 2], dtype=DType.int8)
        self.weight_s_rel = Tensor.zeros([out_dim, in_dim // 16], dtype=DType.float8_e4m3fn)
        self.weight_s_channel = Tensor.zeros([out_dim], dtype=FP32)
        self.weight_codebook = Tensor.zeros([16], dtype=FP32)

    def forward(self, x: Tensor) -> Tensor:
        m, k, n = x.shape[0], x.shape[1], self.weight.shape[0]
        xq, xs = F.custom(
            "h3_convrot_quant", device=x.device, values=[x.cast(BF16)],
            out_types=[TensorType(DType.int8, [m, k], x.device), TensorType(FP32, [m], x.device)],
        )
        return F.custom(
            "h3_w4a8_linear", device=x.device,
            values=[xq, xs, self.weight, self.weight_s_rel, self.weight_codebook, self.weight_s_channel],
            out_types=[TensorType(BF16, [m, n], x.device)],
        )[0]


def system_turn_end(tokens: list[int]) -> int:
    """ComfyUI QwenImage21TEModel: the index of the second <|im_start|>."""
    starts = [i for i, t in enumerate(tokens) if t == IM_START]
    return starts[1] if len(starts) > 1 else 0


class Qwen21TextEncoder:
    def __init__(self, ckpt: Path, dev, tokenizer_dir: Path = TOKENIZER_DIR) -> None:
        from max.experimental.nn.common_layers.rotary_embedding import RotaryEmbedding
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.model import Qwen3TextEncoderModel
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.model_config import (
            Qwen3TextEncoderConfig,
        )
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.qwen3 import (
            Qwen3TextEncoderTransformer,
        )
        from transformers import Qwen2Tokenizer

        class DeviceRope(RotaryEmbedding):
            # MAX 26.7 builds the cos/sin table on the CPU on purpose, and
            # Module.to() skips it (not a parameter): on a GPU graph the
            # first multiply then fails on mixed devices. Move it explicitly.
            @functools.cached_property
            def freqs_cis(self) -> Tensor:
                return RotaryEmbedding.freqs_cis.func(self).to(self.device)

        t0 = time.monotonic()
        self.dev = dev
        self.tokenizer = Qwen2Tokenizer.from_pretrained(str(tokenizer_dir))
        self._bias = Qwen3TextEncoderModel.attention_bias_from_attention_mask_array
        with open(ckpt, "rb") as f:
            header = json.loads(f.read(int.from_bytes(f.read(8), "little")))
        if "model.layers.0.mlp.down_proj.weight_s_rel" not in header:
            raise NotImplementedError(f"{Path(ckpt).name}: only the asym_w4a8_int8 text encoder (qwen3vl_8b_w4a8) "
                                      "is ported")
        config = Qwen3TextEncoderConfig(
            hidden_size=HIDDEN, num_attention_heads=32, num_key_value_heads=8, num_hidden_layers=LAYERS,
            head_dim=128, vocab_size=151936, intermediate_size=12288, rope_theta=5000000.0,
            max_seq_len=8192, rms_norm_eps=1e-6, dtype=BF16,
            device=DeviceRef.from_device(dev), hidden_state_layers=[LAYERS],
        )

        class Encoder(Qwen3TextEncoderTransformer):
            """Takes the token embeddings instead of the tokens: the 151936-row
            table stays on the host, where gathering a prompt's rows is free."""

            def input_types(self):
                return (TensorType(FP32, ["seq", HIDDEN], device=self.device),
                        TensorType(FP32, [1, 1, "seq", "seq"], device=self.device))

            def forward(self, h: Tensor, attention_bias: Tensor) -> Tensor:
                h = h.cast(BF16)
                for layer in self.layers:
                    h = layer(h, self.rope, attention_bias)
                return h.cast(FP32)  # HF hidden_states[-1]: no final norm

        sd = {}
        for k, w in load_weights([Path(ckpt)]).items():
            if not k.startswith("model.layers."):
                continue  # vision tower, lm_head, final norm; the embedding is read below
            if not k.endswith(".comfy_quant"):
                sd[k[len("model."):]] = w.data()
        weights = load_weights([Path(ckpt)])
        # INT8 rows and their FP32 scales, stored rotated (int8_tensorwise + convrot)
        self.embed = weights["model.embed_tokens.weight"].data().to_buffer().to_numpy().copy()
        self.embed_scale = weights["model.embed_tokens.weight_scale"].data().to_buffer().to_numpy().copy()
        self._hadamard = hadamard()

        with F.lazy():
            model = Encoder(config)
            del model.embed_tokens
            model.rope = DeviceRope(dim=HIDDEN, n_heads=32, theta=config.rope_theta, max_seq_len=config.max_seq_len,
                                    device=dev, head_dim=128, interleaved=False)
            for block in model.layers:
                for path, (n_in, n_out) in PROJECTIONS.items():
                    parent, name = path.split(".")
                    setattr(getattr(block, parent), name, W4A8Linear(n_in, n_out))
            model.to(dev)
        params = set(dict(model.parameters))
        if params ^ set(sd):
            raise KeyError(f"text encoder weights: missing {sorted(params - set(sd))[:6]}, "
                           f"unused {sorted(set(sd) - params)[:6]}")
        self.run = model.compile(*model.input_types(), weights=sd, custom_extensions=qwen21.KERNELS)
        print(f"text encoder ready in {time.monotonic() - t0:.1f}s")

    def tokenize(self, prompt: str) -> list[int]:
        return self.tokenizer(TEMPLATE.format(prompt), add_special_tokens=False)["input_ids"]

    def embed_tokens(self, tokens: list[int]) -> np.ndarray:
        """[seq, 4096] float32: the rows dequantized, then rotated back."""
        idx = np.asarray(tokens)
        rows = self.embed[idx].astype(np.float32) * self.embed_scale[idx].reshape(-1, 1)
        return (rows.reshape(len(idx), -1, CONVROT) @ self._hadamard.T).reshape(len(idx), HIDDEN)

    def encode(self, prompt: str) -> np.ndarray:
        """prompt -> DiT conditioning [1, seq, 4096] float32."""
        tokens = self.tokenize(prompt)
        h = Tensor.from_dlpack(np.ascontiguousarray(self.embed_tokens(tokens))).to(self.dev)
        bias = Tensor.from_dlpack(self._bias(np.ones(len(tokens), dtype=np.bool_))).to(self.dev)
        out = self.run(h, bias).to_numpy()
        return out[None, system_turn_end(tokens):]
