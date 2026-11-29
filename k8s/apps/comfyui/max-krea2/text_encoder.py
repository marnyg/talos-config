"""Krea 2 text encoder on MAX: Qwen3-VL-4B text tower, 12-layer tap.

Mirrors ComfyUI v0.45.5 comfy/text_encoders/krea2.py for a text-only
prompt:

- the prompt goes into Qwen-Image's system template and is tokenized with
  the Qwen2 BPE tokenizer;
- the hidden states *entering* layers 2, 5, ..., 35 (HF `hidden_states[k]`,
  no final norm) are stacked into [1, seq, 12 * 2560];
- everything up to and including "<|im_start|>user\\n" is cut off.

Text-only positions are equal on Qwen3-VL's three MRoPE axes, so its
interleaved MRoPE is plain 1D RoPE (theta 5e6); the vision tower and
DeepStack do not take part. The transformer is MAX's own encoder-only
Qwen3 (`qwen3_modulev3.text_encoder`), truncated to the 35 layers the taps
need, with its projections swapped for krea2's per-forward FP8 dequant
(`RuntimeDequantFP8Linear`), so the `fp8_scaled` weights stay FP8 in
memory, and the embedding table stays on the host (rows gathered per
prompt): 3.5 GiB on the GPU instead of ~7.8 GB as BF16.

Tokenization does not implement ComfyUI's "(text:1.2)" weight syntax.
Task talos-config-02g7.2.
"""
from __future__ import annotations

import functools
import os
import time
from pathlib import Path

import numpy as np
from max.dtype import DType
from max.experimental import functional as F
from max.experimental.tensor import Tensor
from max.graph import DeviceRef, TensorType
from max.graph.weights import load_weights

import krea2

TAPS = [2, 5, 8, 11, 14, 17, 20, 23, 26, 29, 32, 35]
TEMPLATE = (
    "<|im_start|>system\nDescribe the image by detailing the color, shape, size, texture, quantity, text, "
    "spatial relationships of the objects and background:<|im_end|>\n<|im_start|>user\n{}<|im_end|>\n"
    "<|im_start|>assistant\n"
)
IM_START, USER, NEWLINE = 151644, 872, 198
TOKENIZER_DIR = Path(os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI/comfy/text_encoders/qwen25_tokenizer"))
PROJECTIONS = {  # attribute -> (in, out) for Qwen3-VL-4B
    "self_attn.q_proj": (2560, 4096), "self_attn.k_proj": (2560, 1024),
    "self_attn.v_proj": (2560, 1024), "self_attn.o_proj": (4096, 2560),
    "mlp.gate_proj": (2560, 9728), "mlp.up_proj": (2560, 9728), "mlp.down_proj": (9728, 2560),
}


def template_end(tokens: list[int]) -> int:
    """ComfyUI Krea2TEModel.encode_token_weights: index after '<|im_start|>user\\n'."""
    end, seen = -1, 0
    for i, t in enumerate(tokens):
        if t == IM_START and seen < 2:
            end, seen = i, seen + 1
    if len(tokens) > end + 3 and tokens[end + 1] == USER and tokens[end + 2] == NEWLINE:
        end += 3
    return end


class Krea2TextEncoder:
    def __init__(self, ckpt: Path, dev, tokenizer_dir: Path = TOKENIZER_DIR) -> None:
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.model import Qwen3TextEncoderModel
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.model_config import (
            Qwen3TextEncoderConfig,
        )
        from max.experimental.nn.common_layers.rotary_embedding import RotaryEmbedding
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.qwen3 import (
            Qwen3TextEncoderTransformer,
        )

        class DeviceRope(RotaryEmbedding):
            # MAX 26.7 builds the cos/sin table on the CPU on purpose, and
            # Module.to() skips it (not a parameter): on a GPU graph the
            # first multiply then fails on mixed devices. Move it explicitly.
            @functools.cached_property
            def freqs_cis(self) -> Tensor:
                return RotaryEmbedding.freqs_cis.func(self).to(self.device)
        from transformers import Qwen2Tokenizer

        t0 = time.monotonic()
        self.dev = dev
        self.tokenizer = Qwen2Tokenizer.from_pretrained(str(tokenizer_dir))
        self._bias = Qwen3TextEncoderModel.attention_bias_from_attention_mask_array
        layers = max(TAPS)  # the last tap is the input of layer 35: 35 blocks
        config = Qwen3TextEncoderConfig(
            hidden_size=2560, num_attention_heads=32, num_key_value_heads=8, num_hidden_layers=layers,
            head_dim=128, vocab_size=151936, intermediate_size=9728, rope_theta=5000000.0,
            max_seq_len=8192, rms_norm_eps=1e-6, dtype=DType.bfloat16,
            device=DeviceRef.from_device(dev), hidden_state_layers=TAPS,
        )

        class Encoder(Qwen3TextEncoderTransformer):
            """Takes the token embeddings instead of the tokens: the 151936-row
            table (0.73 GiB) stays on the host, where gathering ~50 rows is
            free, so the encoder fits on the GPU beside the DiT."""

            def input_types(self):
                return (TensorType(DType.float32, ["seq", 2560], device=self.device),
                        TensorType(DType.float32, [1, 1, "seq", "seq"], device=self.device))

            def forward(self, h: Tensor, attention_bias: Tensor) -> Tensor:
                h, taps = h.cast(DType.bfloat16), {}
                for i, layer in enumerate(self.layers):
                    if i in TAPS:  # HF hidden_states[i]: the input of layer i
                        taps[i] = h
                    h = layer(h, self.rope, attention_bias)
                taps[len(self.layers)] = h
                stacked = F.stack([taps[t] for t in TAPS], axis=1)  # [S, 12, D]
                return F.reshape(stacked, [1, h.shape[0], len(TAPS) * 2560]).cast(DType.float32)

        sd = {}
        for k, w in load_weights([Path(ckpt)]).items():
            if not k.startswith("model.") or k.endswith(".comfy_quant") or k == "model.norm.weight":
                continue
            k = k[len("model."):]
            if k.startswith("visual."):
                continue
            if k.startswith("layers.") and int(k.split(".")[1]) >= layers:
                continue
            if k == "embed_tokens.weight":  # bf16 bits, widened per lookup
                self.embed = w.data().to_buffer().view(DType.uint16).to_numpy().copy()
                continue
            sd[k] = w.data()

        with F.lazy():
            model = Encoder(config)
            del model.embed_tokens
            model.rope = DeviceRope(dim=2560, n_heads=32, theta=config.rope_theta, max_seq_len=config.max_seq_len,
                                    device=dev, head_dim=128, interleaved=False)
            for block in model.layers:
                for path, (n_in, n_out) in PROJECTIONS.items():
                    parent, name = path.split(".")
                    setattr(getattr(block, parent), name, krea2.RuntimeDequantFP8Linear(n_in, n_out))
            model.to(dev)
        params = set(dict(model.parameters))
        if params ^ set(sd):
            raise KeyError(f"text encoder weights: missing {sorted(params - set(sd))[:6]}, "
                           f"unused {sorted(set(sd) - params)[:6]}")
        self.run = model.compile(*model.input_types(), weights=sd, custom_extensions=[krea2.KERNELS])
        print(f"text encoder ready in {time.monotonic() - t0:.1f}s")

    def tokenize(self, prompt: str) -> list[int]:
        return self.tokenizer(TEMPLATE.format(prompt), add_special_tokens=False)["input_ids"]

    def encode(self, prompt: str) -> np.ndarray:
        """prompt -> DiT conditioning [1, seq, 12 * 2560] float32."""
        tokens = self.tokenize(prompt)
        h = (self.embed[np.asarray(tokens)].astype(np.uint32) << 16).view(np.float32)
        h = Tensor.from_dlpack(np.ascontiguousarray(h)).to(self.dev)
        bias = Tensor.from_dlpack(self._bias(np.ones(len(tokens), dtype=np.bool_))).to(self.dev)
        out = self.run(h, bias).to_numpy()
        return out[:, template_end(tokens):]
