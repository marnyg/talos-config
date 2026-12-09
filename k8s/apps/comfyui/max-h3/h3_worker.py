#!/usr/bin/env python3
"""MiniMax H3 Image for the playground: its GPU process (the protocol and
the loop are ../max-common/worker.py; ../max-common/playground.py starts it).

Resident for one image size: the DiT compiled for it, the VAE decoder and,
from the first prompt that is not cached, the text tower. The VAE and the
text tower are streamed (stream.py: one block's weights on the card at a
time), so both run beside the DiT, up to 2048^2, once MAX's pool is 95%
of the free GPU memory (`pool_percent`): by default it is 12.75 of the
14.4 GiB free here (90%, rounded down to its 256 MB pages), of which the
DiT at 2048^2 leaves 0.75 GiB; 95% is 13.5 GiB. What is left outside the
pool has to hold CUDA's own allocations and whatever the desktop grows by.
Another size is another process: a second size's DiT in the same one
fragments the pool. A cancel lands between sampling steps or text layers.

Conditionings are cached as .npy in spec["cache"], so a repeat prompt skips
the text tower in every later process too.

With spec["ref"] the process is for edits (talos-config-e6rx.20): the DiT's
graph has a reference image of the output's size in its sequence, and every
job brings one ("image", a name beside the output). The picture goes
through the vision tower into the prompt (cached with the conditioning, per
prompt and picture) and through the VAE encoder (the latent is kept for the
picture's next jobs). None of that fits beside the DiT: a picture is 1000
rows or more through the vision tower (its attention alone asks for 1 GB)
and the text tower. So an edit process loads its DiT with the first job,
after the conditioning, and a later job with a new prompt or picture takes
the DiT off the card, encodes, and loads it again; a re-roll does not.
"""
import gc
import hashlib
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import worker  # noqa: E402

spec = worker.start()  # sets the pool share: before MAX is imported

import numpy as np  # noqa: E402
from max.driver import Accelerator  # noqa: E402
from max.dtype import DType  # noqa: E402
from PIL import Image  # noqa: E402

import h3  # noqa: E402
import pipeline  # noqa: E402
import stream  # noqa: E402
import text  # noqa: E402
import vae  # noqa: E402


def main() -> None:
    paths = {k: Path(v) for k, v in spec["paths"].items()}
    cache = Path(spec["cache"])
    cache.mkdir(parents=True, exist_ok=True)
    h, w = spec["height"] // 16, spec["width"] // 16
    ref_hw = (h, w) if spec.get("ref") else None
    dev = Accelerator()
    checkpoint, swapped = pipeline.checkpoint(
        paths["dit"], Path(spec["nibble_cache"]) if spec.get("nibble_cache") else None, worker.say)
    stream.prefetch(checkpoint)
    free = lambda: f"pool free {dev.stats['free_memory'] / 2**30:.2f} GiB"  # noqa: E731

    def load_dit() -> pipeline.DiT:
        dit = pipeline.DiT(checkpoint, dev, latent_hw=(h, w), attn=spec["attn"], swapped=swapped, ref_hw=ref_hw)
        # Its first execution, with as many text rows as a job brings: an
        # edit's prompt holds the picture, about as many rows as it has.
        rng = np.random.default_rng(0)
        dit.sample(rng.standard_normal((1, 24, 1, h, w), dtype=np.float32),
                   rng.standard_normal((1, 8 + (h * w // 4 if ref_hw else 0), h3.HIDDEN if ref_hw else text.HIDDEN),
                                       dtype=np.float32),
                   pipeline.flow_sigmas(1, spec["shift"]),
                   ref=np.zeros((1, 24, 1, h, w), dtype=np.float32) if ref_hw else None)
        dev.synchronize()
        return dit

    # First executions in the order that fits: the DiT's, then the VAE's;
    # the text tower's come last, with the first new prompt. An edit's DiT
    # comes with its first job instead (`run`).
    dit = None if ref_hw else load_dit()
    decoder = vae.VAEDecoder(paths["vae"], dev)
    decoder.decode(np.zeros((1, 24, 1, vae.TILE, vae.TILE), dtype=np.float32))
    dev.synchronize()
    worker.say(f"{'ready for edits at' if ref_hw else 'resident for'} {spec['width']}x{spec['height']}: {free()}")

    encoder = None
    contexts: dict = {}  # prompt -> conditioning; (prompt, picture) -> (conditioning, tags)
    latents: dict[str, np.ndarray] = {}  # picture -> its reference latent at this process's size

    def text_tower(progress) -> text.TextEncoder:
        nonlocal encoder
        progress("text encoder")
        if encoder is None:
            # The DiT checkpoint's page cache is not needed again;
            # the text tower's 12.8 GiB, read once per prompt, is.
            stream.forget(checkpoint)
            encoder = text.TextEncoder(paths["te"], dev)
        stream.prefetch(paths["te"])
        return encoder

    def remember(key, value) -> None:
        contexts[key] = value
        if len(contexts) > 256:
            contexts.pop(next(iter(contexts)))

    def conditioning(prompt: str, progress) -> np.ndarray:
        if prompt not in contexts:
            cached = cache / (hashlib.sha256(prompt.encode()).hexdigest()[:24] + ".npy")
            if cached.exists():
                remember(prompt, np.load(cached))
            else:
                tower = text_tower(progress)
                layers = len(tower.weights)
                remember(prompt, tower.encode_ids(
                    tower.tokenize(prompt), tap=lambda i, x: progress(f"text encoder {i + 1}/{layers}")))
                dev.synchronize()
                np.save(cached, contexts[prompt])
        return contexts[prompt]

    def picture(job: dict) -> Image.Image:
        return Image.open(Path(job["png"]).parent / job["image"])

    def edit_file(job: dict) -> Path:
        key = "\0".join((job["prompt"], job["image"], "picture 1, refined"))
        return cache / (hashlib.sha256(key.encode()).hexdigest()[:24] + ".npz")

    def edit_conditioning(job: dict, progress) -> tuple[np.ndarray, np.ndarray]:
        """The prompt with its picture in front, as Qwen3-VL sees it (short
        edge 1024) -> (the DiT's text rows, refined, and their tags)."""
        key = (job["prompt"], job["image"])
        if key not in contexts:
            if edit_file(job).exists():
                with np.load(edit_file(job)) as cached:
                    remember(key, (cached["context"], cached["tags"]))
            else:
                tower = text_tower(progress)
                layers = len(tower.weights)
                image = picture(job)
                progress("text encoder, the picture")
                context, tags = tower.encode_edit(
                    job["prompt"], text.resized(image, text.vision_size(*image.size)),
                    tap=lambda i, x: progress(f"text encoder {i + 1}/{layers}"))
                dev.synchronize()
                refiner = pipeline.Refiner(checkpoint, dev)  # the DiT's text side: not in an edit's graph
                remember(key, (refiner(context), tags))
                del refiner
                gc.collect()
                dev.synchronize()
                np.savez(edit_file(job), context=contexts[key][0], tags=contexts[key][1])
        return contexts[key]

    def reference(job: dict, progress) -> np.ndarray:
        """The picture at the output's size, as the DiT takes it."""
        if job["image"] not in latents:
            progress("encoding the picture")
            encoder = vae.VAEEncoder(paths["vae"], dev, DType.float32)  # as close to ComfyUI's FP16 as it gets
            latents[job["image"]] = encoder.encode(text.resized(picture(job), (spec["width"], spec["height"])))
            del encoder
            gc.collect()
            dev.synchronize()
            if len(latents) > 16:
                latents.pop(next(iter(latents)))
        return latents[job["image"]]

    def run(job: dict, progress) -> dict:
        if bool(job.get("image")) != bool(ref_hw):
            raise worker.Failed("this process is for " + ("edits: the job has no image" if ref_hw
                                                             else "text to image: the job has an image"))
        nonlocal dit
        try:
            t0 = time.monotonic()
            tags = ref = None
            t_load = 0.0
            if ref_hw:
                # A picture in the prompt is 1000 rows or more through both
                # towers, and its VAE encoder is a model of its own: none of
                # that fits beside the DiT, so a new prompt or picture takes
                # the card and the DiT is loaded (again) afterwards.
                new = ((job["prompt"], job["image"]) not in contexts and not edit_file(job).exists()
                       or job["image"] not in latents)
                if new and dit is not None:
                    dit = None
                    gc.collect()
                    dev.synchronize()
                    worker.say(f"  DiT off the card for a new prompt or picture: {free()}")
                context, tags = edit_conditioning(job, progress)
                ref = reference(job, progress)
                if dit is None:
                    progress("loading the model")
                    t_load = time.monotonic()
                    dit = load_dit()
                    t_load = time.monotonic() - t_load
            else:
                context = conditioning(job["prompt"], progress)
            t1 = time.monotonic()
            progress("sampling", 0)
            noise = np.random.default_rng(job["seed"]).standard_normal((1, 24, 1, h, w), dtype=np.float32)
            latent = dit.sample(noise, context, pipeline.flow_sigmas(job["steps"], spec["shift"]), tags,
                                callback=lambda i, out: progress("sampling", i + 1), ref=ref, seed=job["seed"])
            t2 = time.monotonic()
            progress("decoding")
            image = (decoder.decode(latent) * 255.0).round().clip(0, 255).astype(np.uint8)
            dev.synchronize()
            t3 = time.monotonic()
            # zlib level 3: a third of level 6's time (0.4 s against 1.3 s at 2048^2) for 6% more bytes
            Image.fromarray(image).save(job["png"], compress_level=3)
            return dict(times=dict(text=round(t1 - t0 - t_load, 2), **({"load": round(t_load, 2)} if t_load else {}),
                                   sample=round(t2 - t1, 2), vae=round(t3 - t2, 2),
                                   save=round(time.monotonic() - t3, 2)))
        except worker.Cancelled:
            dev.synchronize()
            raise

    worker.serve(run)


if __name__ == "__main__":
    main()
