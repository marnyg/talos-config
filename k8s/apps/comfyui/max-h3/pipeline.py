"""The pieces around the H3 Image DiT on MAX: checkpoint loading and
ComfyUI's Euler loop (`DiT`). One compile serves every prompt length: the
text rows are a symbolic dimension of the graph (talos-config-e6rx.11).

Mirrors what ComfyUI v0.45.5 does for bench.py's h3_image graphs:
MiniMaxH3SigmaShift + `simple` + `euler` at cfg 1, CONST prediction, bf16
model input and output (ref_sample.py is the reference).
"""
from __future__ import annotations

import time
from pathlib import Path

import numpy as np
from max.experimental import functional as F
from max.experimental.tensor import Tensor
from max.graph.weights import load_weights

import h3

PROJ = ("attn.qkv_proj", "attn.out_proj", "mlp.fc1", "mlp.fc2")
META = (".comfy_quant", ".attn.comfy_attention.config")
HOST = ("adaln_t_table", "rope.inv_freq", "final_layer.video_out.weight", "final_layer.video_out.bias")
INPUTS = ("visual", "context", "t_emb", "mod_indices", "target_indices", "rope_cos", "rope_sin",
          "pdd_weight", "pdd_bias")
PER_STEP = (0, 2, 7, 8)  # visual, t_emb, PDD head; the rest is fixed for a prompt
REFINER = ("condition_proj.", "token_refiner.")


def bf16_round(x: np.ndarray) -> np.ndarray:
    """float32 -> nearest BF16 (ties to even), kept as float32."""
    bits = np.ascontiguousarray(x, dtype=np.float32).view(np.uint32)
    bits = (bits + (((bits >> 16) & 1) + 0x7FFF)) & np.uint32(0xFFFF0000)
    return bits.view(np.float32)


def flow_sigmas(steps: int, shift: float) -> np.ndarray:
    """ComfyUI's `simple` scheduler over ModelSamplingDiscreteFlow(shift), in float32."""
    t = (np.arange(1, 1001, dtype=np.float32) / np.float32(1000)) * np.float32(1000)
    t = t / np.float32(1000)
    s = np.float32(shift)
    table = (s * t / (np.float32(1) + (s - np.float32(1)) * t)).astype(np.float32)
    ss = len(table) / steps
    return np.array([table[-(1 + int(x * ss))] for x in range(steps)] + [0.0], dtype=np.float32)


def checkpoint(ckpt: Path, cache_dir: Path | None, log=print) -> tuple[Path, bool]:
    """(file, swapped) for DiT(file, ..., swapped=swapped): with a
    `cache_dir`, `ckpt` stored once with its NVFP4 codes in MAX's nibble
    order, so that the weights are views of that file instead of a 9 GiB
    host copy MAX keeps (../max-common/nvfp4.py, talos-config-m8xe)."""
    return h3.nvfp4.checkpoint(ckpt, cache_dir, log)


class DiT:
    """A compiled NVFP4 H3 Image DiT for one latent size and any prompt length.

    `text_rows`: None compiles the text length as a symbol; an int pins it
    (the pre-e6rx.11 behaviour, kept for the bit-identity test).
    `swapped`: `ckpt` is a `swapped_checkpoint` (below).
    `ref_hw`: the latent size of one reference image (an edit,
    talos-config-e6rx.20): its rows sit between the text and the target at
    their own AdaLN time level, which makes it another graph. That graph
    is without the text refiner: `context` is `Refiner`'s output, and the
    refiner's 1.5 GiB are room for the longer sequence.
    """

    def __init__(self, ckpt: Path, dev, latent_hw: tuple[int, int] = (128, 128), layers: int = 50,
                 quant: str = "nvfp4", attn: str = "int8", text_rows: int | None = None,
                 swapped: bool = False, ref_hw: tuple[int, int] | None = None) -> None:
        t0 = time.monotonic()
        self.dev, self.latent_hw, self.ref_hw = dev, latent_hw, ref_hw
        self.refined = ref_hw is not None
        weights = load_weights([Path(ckpt)])
        self.host = {k: np.array(weights[k].data().to_buffer().to_numpy(), copy=True) for k in HOST}
        sd = {}
        for key, value in weights.items():
            if key in HOST or key.endswith(META) or (self.refined and key.startswith(REFINER)):
                continue
            if key.startswith("blocks.") and int(key.split(".")[1]) >= layers:
                continue
            if key.startswith("blocks.") and any(n in key for n in PROJ):
                sd[key] = h3.prepare_nvfp4_weight(key, value.data(), swapped)
            else:
                sd[key] = value.data()
        with F.lazy():
            model = h3.H3ImageDiT(layers=layers, quant=quant, attn=attn, refined=self.refined)
            model.to(dev)
        params = set(dict(model.parameters))
        if params ^ set(sd):
            raise RuntimeError(f"missing {sorted(params - set(sd))[:6]} extra {sorted(set(sd) - params)[:6]}")
        rows = latent_hw[0] // 2 * (latent_hw[1] // 2)
        ref_rows = ref_hw[0] // 2 * (ref_hw[1] // 2) if ref_hw else 0
        self.run = model.compile(
            *model.input_types(dev, visual_rows=ref_rows + rows,
                               text_rows="text_rows" if text_rows is None else text_rows,
                               time_levels=2 if ref_hw else 1, target_rows=rows),
            weights=sd, custom_extensions=[h3.KERNELS])
        self.times: list[float] = []
        print(f"DiT ({quant}, {attn} attention, {layers} blocks, latent {latent_hw[0]}x{latent_hw[1]}, "
              + (f"reference {ref_hw[0]}x{ref_hw[1]}, " if ref_hw else "")
              + f"{'any' if text_rows is None else text_rows} text rows) ready in {time.monotonic() - t0:.0f}s; "
              f"pool free {dev.stats['free_memory'] / 2**30:.2f} GiB", flush=True)

    def _gpu(self, array: np.ndarray):
        return Tensor.from_dlpack(np.ascontiguousarray(array)).to(self.dev)

    def prepare(self, x: np.ndarray, context: np.ndarray, sigma: float, sigmas: np.ndarray, tags=None,
                ref: np.ndarray | None = None, ref_rows: np.ndarray | None = None) -> dict:
        step = h3.prepare_inputs(
            bf16_round(x), context, float(sigma), sigmas, self.host["adaln_t_table"], self.host["rope.inv_freq"],
            self.host["final_layer.video_out.weight"], self.host["final_layer.video_out.bias"],
            text_token_tags=tags, refs=None if ref is None else [ref],
            ref_rows=None if ref_rows is None else [ref_rows])
        if len(step["unique_t"]) != (2 if self.ref_hw else 1):
            raise ValueError(f"sigma {float(sigma)}: the reference's time level (t {h3.VISUAL_COND_TIMESTEP}) "
                             "is the target's, and this graph has two")
        return step

    def sample(self, noise: np.ndarray, context: np.ndarray, sigmas: np.ndarray, tags=None,
               callback=None, ref: np.ndarray | None = None, seed: int = 0, states: list | None = None,
               init: np.ndarray | None = None) -> np.ndarray:
        """k-diffusion sample_euler for a CONST model: [1,24,1,H,W] noise ->
        final latent. callback(i, model_output) after each forward; `states`
        collects (x, denoised) per step. `ref`: the reference latent
        [..., h, w] of a DiT compiled with `ref_hw`; `seed` draws the 0.1%
        of noise ComfyUI mixes into its rows (the sampler's seed there).
        `init`: img2img, the latent the noise is mixed into at sigmas[0]
        (CONST.noise_scaling), for a schedule that starts below 1."""
        if tuple(noise.shape[-2:]) != tuple(self.latent_hw):
            raise ValueError(f"compiled for latent {self.latent_hw}, got {noise.shape[-2:]}")
        if (None if ref is None else tuple(ref.shape[-2:])) != (None if self.ref_hw is None else tuple(self.ref_hw)):
            raise ValueError(f"compiled for a reference of {self.ref_hw}, got {None if ref is None else ref.shape[-2:]}")
        ref_rows = None
        if ref is not None:
            import vae

            ref = np.asarray(ref, dtype=np.float32).reshape(1, 24, 1, *self.ref_hw)
            ref_rows = h3.reference_rows(ref, vae.torch_randn(  # torch seeds its generator with the low 32 bits
                seed & 0xFFFFFFFF, (ref.shape[-2] // 2 * (ref.shape[-1] // 2), h3.PATCH_DIM)))
        h, w = self.latent_hw
        x = noise * sigmas[0]
        if init is not None:
            x = x + (np.float32(1.0) - sigmas[0]) * np.asarray(init, dtype=np.float32).reshape(noise.shape)
        inputs = None
        self.times = []
        for i in range(len(sigmas) - 1):
            s, s_next = np.float32(sigmas[i]), np.float32(sigmas[i + 1])
            step = self.prepare(x, context, s, sigmas, tags, ref, ref_rows)
            if inputs is None:
                inputs = [self._gpu(step[n]) for n in INPUTS]
            else:
                for j in PER_STEP:
                    inputs[j] = self._gpu(step[INPUTS[j]])
            t0 = time.monotonic()
            result = self.run(*inputs)
            self.dev.synchronize()
            self.times.append(time.monotonic() - t0)
            out = bf16_round(h3.unpatchify(result.to_numpy(), h, w))
            result = None
            if callback is not None:
                callback(i, out)
            denoised = x - out * s
            if states is not None:
                states.append((x, denoised))
            x = x + ((x - denoised) / s) * (s_next - s)
        return x


class Refiner:
    """The DiT's text refiner as a model of its own, for a `DiT` with a
    reference: conditioning [1, rows, 5120] -> [1, rows, 5376]. Load it,
    refine, let it go: 1.5 GiB that the card does not have beside that DiT."""

    def __init__(self, ckpt: Path, dev) -> None:
        t0 = time.monotonic()
        self.dev = dev
        sd = {k: v.data() for k, v in load_weights([Path(ckpt)]).items()
              if k.startswith(REFINER) and not k.endswith(META)}
        with F.lazy():
            model = h3.TextRefiner()
            model.to(dev)
        params = set(dict(model.parameters))
        if params ^ set(sd):
            raise RuntimeError(f"missing {sorted(params - set(sd))[:6]} extra {sorted(set(sd) - params)[:6]}")
        self.run = model.compile(*model.input_types(dev), weights=sd)
        print(f"text refiner ready in {time.monotonic() - t0:.1f}s", flush=True)

    def __call__(self, context: np.ndarray) -> np.ndarray:
        rows = np.ascontiguousarray(context.reshape(-1, context.shape[-1]), dtype=np.float32)
        return self.run(Tensor.from_dlpack(rows).to(self.dev)).to_numpy()[None]


def render(paths: dict[str, Path], dev, jobs: list[dict], width: int = 2048, height: int = 2048,
           steps: int = 2, shift: float = 12.0, attn: str = "int8", log=print, contexts: dict | None = None,
           progress=None) -> tuple[list[np.ndarray], list[dict], dict[str, np.ndarray]]:
    """Prompt(s) -> uint8 images, one model resident at a time.

    The card holds one of the three models at a time with room for its
    activations: loaded together, the DiT's first forward finds the pool
    fragmented by the other two (talos-config-e6rx.12). So the stages run in
    order, each released before the next loads: text encoder (only for the
    prompts not in `contexts`), DiT (every sample, host latents), VAE (every
    decode). A job is {"prompt", "seed"} and optionally "noise" (a
    [1,24,1,h,w] array) or "context" (conditioning to use instead of ours).

    An edit (every job of a call or none, one reference size) also has
    "vision_image" and "ref_image", the picture as float [H, W, 3] at
    text.vision_size and text.reference_size: the first goes into the
    prompt, the second through the VAE encoder (after the text encoder,
    before the DiT) into the DiT's sequence. "context" with "tags" and "ref"
    (the reference latent) stand in for either. The jobs get what was
    computed under those names; an edit's "context" ends up as the refined
    rows its DiT takes (`Refiner`).

    `contexts` maps prompts to conditioning the caller already has; the
    returned dict adds the ones encoded here. `progress(stage, step)` is
    called before each stage and after each sampling step; it may raise to
    stop the render (the models are released by the caller's gc).
    """
    import gc

    import stream
    import text
    import vae

    progress = progress or (lambda stage, step=None: None)
    h, w = height // 16, width // 16
    contexts = dict(contexts or {})
    t0 = time.monotonic()
    edits = [j for j in jobs if "vision_image" in j or "ref" in j]
    if edits and len(edits) != len(jobs):
        raise ValueError("edits and text-to-image jobs need different DiT graphs: one kind a call")
    pictures = [j for j in edits if "context" not in j]
    need = list(dict.fromkeys(j["prompt"] for j in jobs if "context" not in j and j["prompt"] not in contexts
                              and "vision_image" not in j))
    t_text = 0.0
    if need or pictures:
        progress("text encoder")
        stream.prefetch(paths["te"])
        encoder = text.TextEncoder(paths["te"], dev)
        for prompt in need:
            progress("text encoder")
            contexts[prompt] = encoder.encode(prompt)
        for job in pictures:
            progress("text encoder")
            job["context"], job["tags"] = encoder.encode_edit(job["prompt"], job["vision_image"])
        t_text = time.monotonic() - t0
        del encoder
        gc.collect()
        dev.synchronize()
        log(f"text: {len(need) + len(pictures)} prompt(s) in {t_text:.1f}s; released")
    if edits:
        progress("text encoder")
        refiner = Refiner(paths["dit"], dev)
        for job in edits:
            if job["context"].shape[-1] == text.HIDDEN:
                job["conditioning"], job["context"] = job["context"], refiner(job["context"])
        del refiner
        gc.collect()
        dev.synchronize()
    for job in jobs:  # img2img: "init_image" [H, W, 3] at the output's size -> "init", its latent
        if "init_image" in job and "init" not in job:
            from max.dtype import DType

            encoder = vae.VAEEncoder(paths["vae"], dev, DType.float32)
            job["init"] = encoder.encode(job["init_image"])
            del encoder
            gc.collect()
            dev.synchronize()
    if any("ref" not in j for j in edits):
        from max.dtype import DType

        progress("encoding the image")
        t1 = time.monotonic()
        encoder = vae.VAEEncoder(paths["vae"], dev, DType.float32)  # as close to ComfyUI's FP16 as it gets
        for job in edits:
            if "ref" not in job:
                job["ref"] = encoder.encode(job["ref_image"])
        del encoder
        gc.collect()
        dev.synchronize()
        log(f"reference: VAE encode in {time.monotonic() - t1:.1f}s; released")
    ref_hw = tuple(edits[0]["ref"].shape[-2:]) if edits else None

    progress("loading the model")
    stream.prefetch(paths["dit"])
    dit = DiT(paths["dit"], dev, latent_hw=(h, w), attn=attn, ref_hw=ref_hw)
    latents, t_sample, t_steps = [], [], []
    for job in jobs:
        noise = job.get("noise")
        if noise is None:
            noise = np.random.default_rng(job["seed"]).standard_normal((1, 24, 1, h, w), dtype=np.float32)
        context = job["context"] if "context" in job else contexts[job["prompt"]]
        t1 = time.monotonic()
        latents.append(dit.sample(noise, context, job.get("sigmas", flow_sigmas(steps, shift)), job.get("tags"),
                                  callback=lambda i, out: progress("sampling", i + 1),
                                  ref=job.get("ref"), seed=job["seed"], states=job.get("states"),
                                  init=job.get("init")))
        t_sample.append(time.monotonic() - t1)
        t_steps.append(dit.times)
        log(f"sample seed {job['seed']}: {t_sample[-1]:.2f}s ({steps} steps)")
    del dit
    gc.collect()
    dev.synchronize()
    log("dit: released")

    progress("decoding")
    decoder = vae.VAEDecoder(paths["vae"], dev)
    images, t_decode = [], []
    for latent in latents:
        t1 = time.monotonic()
        images.append((decoder.decode(latent) * 255.0).round().clip(0, 255).astype(np.uint8))
        t_decode.append(time.monotonic() - t1)
    stats = [dict(sample=s, decode=d, steps=list(dit_times)) for s, d, dit_times in zip(t_sample, t_decode, t_steps)]
    stats.append(dict(text=t_text))
    for job, latent in zip(jobs, latents):
        job["latent"] = latent
    return images, stats, contexts
