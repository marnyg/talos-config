"""Krea 2 text encoder on MAX: Qwen3-VL-4B text tower, 12-layer tap.

Mirrors ComfyUI v0.45.5 comfy/text_encoders/krea2.py for a text-only
prompt:

- the prompt goes into Qwen-Image's system template and is tokenized with
  the Qwen2 BPE tokenizer;
- the hidden states *entering* layers 2, 5, ..., 35 (HF `hidden_states[k]`,
  no final norm) are stacked into [1, seq, 12 * 2560];
- everything up to and including "<|im_start|>user\\n" is cut off.

With a picture (`encode_style`, a style reference, talos-config-e6rx.21;
ComfyUI's TextEncodeQwenImageEditPlus) the prompt goes into the edit
template with "Picture 1: <|vision_start|><|image_pad|><|vision_end|>" in
front, the pad token becomes the vision tower's rows for the picture at
384² of area (../max-common/qwen3vl_vision.py), their positions run over
Qwen3-VL's three MRoPE axes, DeepStack's rows are added after the first
three layers, and the picture's rows stay in the conditioning.

The graph takes the RoPE cos/sin and DeepStack's rows as inputs, so one
graph serves both: text-only positions are equal on the three axes (plain
1D RoPE, theta 5e6) and DeepStack is zeros. The transformer is MAX's own encoder-only
Qwen3 (`qwen3_modulev3.text_encoder`), truncated to the 35 layers the taps
need, with its projections swapped for krea2's per-forward FP8 dequant
(`RuntimeDequantFP8Linear`), so the `fp8_scaled` weights stay FP8 in
memory, and the embedding table stays on the host (rows gathered per
prompt): 3.5 GiB on the GPU instead of ~7.8 GB as BF16.

Tokenization does not implement ComfyUI's "(text:1.2)" weight syntax.
Task talos-config-02g7.2.
"""
from __future__ import annotations

import math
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
import qwen3vl_vision as vision  # ../max-common, on the path once krea2 is imported

TAPS = [2, 5, 8, 11, 14, 17, 20, 23, 26, 29, 32, 35]
TEMPLATE = (
    "<|im_start|>system\nDescribe the image by detailing the color, shape, size, texture, quantity, text, "
    "spatial relationships of the objects and background:<|im_end|>\n<|im_start|>user\n{}<|im_end|>\n"
    "<|im_start|>assistant\n"
)
# comfy_extras/nodes_qwen.py TextEncodeQwenImageEditPlus, one picture
STYLE_TEMPLATE = (
    "<|im_start|>system\nDescribe the key features of the input image (color, shape, size, texture, objects, "
    "background), then explain how the user's text instruction should alter or modify the image. Generate a new "
    "image that meets the user's requirements while maintaining consistency with the original input where "
    "appropriate.<|im_end|>\n<|im_start|>user\nPicture 1: <|vision_start|><|image_pad|><|vision_end|>{}<|im_end|>\n"
    "<|im_start|>assistant\n"
)
VL_PIXELS, REF_PIXELS = 384 * 384, 1024 * 1024  # the picture for the text encoder, and for the VAE
HIDDEN, DEEPSTACK = 2560, 3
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


def style_images(image) -> tuple[np.ndarray, np.ndarray]:
    """A PIL picture -> (what the text encoder sees, what the VAE encodes),
    float [H, W, 3] in [0, 1]: TextEncodeQwenImageEditPlus's two copies,
    "area" scaled to 384² and 1024² of area. The second has sides that are
    multiples of 16 (the node: of 8, and the DiT pads an odd latent)."""
    x = np.asarray(image.convert("RGB"), dtype=np.float32) / 255.0
    h, w = x.shape[:2]
    scale = math.sqrt(VL_PIXELS / (w * h))
    vl = vision.resize_area(x, round(h * scale), round(w * scale))
    scale = math.sqrt(REF_PIXELS / (w * h))
    return vl, vision.resize_area(x, round(h * scale / 16) * 16, round(w * scale / 16) * 16)


def picture_rows(ckpt: Path, dev, image: np.ndarray) -> tuple[np.ndarray, np.ndarray, tuple[int, int]]:
    """A picture as the text encoder is to see it -> (its rows for the
    language model [n, 2560], DeepStack's [3, n, 2560], the patch grid).
    The vision tower (1.55 GB in FP32) is loaded for it and let go: beside
    a resident DiT there is room for it or for the language model, not both."""
    import gc

    tower = vision.VisionTower(Path(ckpt), dev, "4b", out=HIDDEN)
    out = tower.encode(image)
    del tower
    gc.collect()
    dev.synchronize()
    return out


class Krea2TextEncoder:
    def __init__(self, ckpt: Path, dev, tokenizer_dir: Path = TOKENIZER_DIR) -> None:
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.model import Qwen3TextEncoderModel
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.model_config import (
            Qwen3TextEncoderConfig,
        )
        from max.pipelines.architectures.qwen3_modulev3.text_encoder.qwen3 import (
            Qwen3TextEncoderTransformer,
        )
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
                        TensorType(DType.float32, [1, 1, "seq", "seq"], device=self.device),
                        TensorType(DType.float32, ["seq", 64], device=self.device),   # MRoPE cos
                        TensorType(DType.float32, ["seq", 64], device=self.device),   # MRoPE sin
                        TensorType(DType.float32, [DEEPSTACK, "seq", HIDDEN], device=self.device))

            def forward(self, h: Tensor, attention_bias: Tensor, cos: Tensor, sin: Tensor,
                        deepstack: Tensor) -> Tensor:
                h, taps = h.cast(DType.bfloat16), {}
                cos, sin = (F.unsqueeze(F.unsqueeze(t.cast(DType.bfloat16), 0), 2) for t in (cos, sin))

                def rope(x: Tensor) -> Tensor:  # [1, seq, heads, 128]; pair i is (x[i], x[i + 64])
                    re, im = x[..., :64], x[..., 64:]
                    return F.concat([re * cos - im * sin, re * sin + im * cos], axis=-1)

                for i, layer in enumerate(self.layers):
                    if i in TAPS:  # HF hidden_states[i]: the input of layer i
                        taps[i] = h
                    h = layer(h, rope, attention_bias)
                    if i < DEEPSTACK:
                        h = h + deepstack[i].cast(DType.bfloat16)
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
            del model.rope  # the positions come in as cos/sin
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

    def embed_tokens(self, tokens: list[int]) -> np.ndarray:
        return (self.embed[np.asarray(tokens)].astype(np.uint32) << 16).view(np.float32)

    def _run(self, rows: np.ndarray, positions: np.ndarray, deepstack: np.ndarray | None = None) -> np.ndarray:
        """Language model input rows [seq, 2560] and their positions ([seq], or
        MRoPE's [3, seq]) -> the tapped states [1, seq, 12 * 2560]."""
        seq = len(rows)
        if deepstack is None:
            deepstack = np.zeros((DEEPSTACK, seq, HIDDEN), dtype=np.float32)
        cos, sin = vision.mrope_tables(positions)
        inputs = (rows, self._bias(np.ones(seq, dtype=np.bool_)), cos, sin, deepstack)
        return self.run(*(Tensor.from_dlpack(np.ascontiguousarray(x, dtype=np.float32)).to(self.dev)
                          for x in inputs)).to_numpy()

    def encode(self, prompt: str) -> np.ndarray:
        """prompt -> DiT conditioning [1, seq, 12 * 2560] float32."""
        tokens = self.tokenize(prompt)
        return self._run(self.embed_tokens(tokens), np.arange(len(tokens)))[:, template_end(tokens):]

    def style_rows(self, prompt: str, picture: tuple):
        """The language model's input for a prompt with a style reference
        (`picture`: its `picture_rows`): (tokens with the pad token still in,
        rows, MRoPE positions, DeepStack rows, the picture's first row, its
        row count)."""
        tokens = self.tokenizer(STYLE_TEMPLATE.format(prompt), add_special_tokens=False)["input_ids"]
        start = tokens.index(vision.IMAGE_PAD)
        merged, deep, (gh, gw) = picture
        rows = np.concatenate([self.embed_tokens(tokens[:start]), merged, self.embed_tokens(tokens[start + 1:])])
        deepstack = np.zeros((DEEPSTACK, len(rows), HIDDEN), dtype=np.float32)
        deepstack[:, start:start + len(merged)] = deep
        return tokens, rows, vision.mrope_position_ids(len(rows), start, gh, gw), deepstack, start, len(merged)

    def encode_style(self, prompt: str, picture: tuple) -> np.ndarray:
        """prompt and its style reference (`picture_rows` of the picture as
        `style_images` sizes it for the text encoder) -> DiT conditioning
        [1, seq, 12 * 2560], the picture's rows in it."""
        tokens, rows, positions, deepstack, _, _ = self.style_rows(prompt, picture)
        return self._run(rows, positions, deepstack)[:, template_end(tokens):]
