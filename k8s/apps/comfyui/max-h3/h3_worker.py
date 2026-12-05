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
"""
import hashlib
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "max-common"))
import worker  # noqa: E402

spec = worker.start()  # sets the pool share: before MAX is imported

import numpy as np  # noqa: E402
from max.driver import Accelerator  # noqa: E402
from PIL import Image  # noqa: E402

import pipeline  # noqa: E402
import stream  # noqa: E402
import text  # noqa: E402
import vae  # noqa: E402


def main() -> None:
    paths = {k: Path(v) for k, v in spec["paths"].items()}
    cache = Path(spec["cache"])
    cache.mkdir(parents=True, exist_ok=True)
    h, w = spec["height"] // 16, spec["width"] // 16
    dev = Accelerator()
    checkpoint, swapped = pipeline.checkpoint(
        paths["dit"], Path(spec["nibble_cache"]) if spec.get("nibble_cache") else None, worker.say)
    stream.prefetch(checkpoint)
    dit = pipeline.DiT(checkpoint, dev, latent_hw=(h, w), attn=spec["attn"], swapped=swapped)
    # First executions in the order that fits: the DiT's, then the VAE's;
    # the text tower's come last, with the first new prompt.
    rng = np.random.default_rng(0)
    dit.sample(rng.standard_normal((1, 24, 1, h, w), dtype=np.float32),
               rng.standard_normal((1, 8, text.HIDDEN), dtype=np.float32), pipeline.flow_sigmas(1, spec["shift"]))
    dev.synchronize()
    decoder = vae.VAEDecoder(paths["vae"], dev)
    decoder.decode(np.zeros((1, 24, 1, vae.TILE, vae.TILE), dtype=np.float32))
    dev.synchronize()
    worker.say(f"resident for {spec['width']}x{spec['height']}: pool free {dev.stats['free_memory'] / 2**30:.2f} GiB")

    encoder = None
    contexts: dict[str, np.ndarray] = {}

    def conditioning(prompt: str, progress) -> np.ndarray:
        nonlocal encoder
        if prompt not in contexts:
            cached = cache / (hashlib.sha256(prompt.encode()).hexdigest()[:24] + ".npy")
            if cached.exists():
                contexts[prompt] = np.load(cached)
            else:
                progress("text encoder")
                if encoder is None:
                    # The DiT checkpoint's page cache is not needed again;
                    # the text tower's 12.8 GiB, read once per prompt, is.
                    stream.forget(checkpoint)
                    encoder = text.TextEncoder(paths["te"], dev)
                stream.prefetch(paths["te"])
                layers = len(encoder.weights)
                contexts[prompt] = encoder.encode_ids(
                    encoder.tokenize(prompt), tap=lambda i, x: progress(f"text encoder {i + 1}/{layers}"))
                dev.synchronize()
                np.save(cached, contexts[prompt])
            if len(contexts) > 256:
                contexts.pop(next(iter(contexts)))
        return contexts[prompt]

    def run(job: dict, progress) -> dict:
        try:
            t0 = time.monotonic()
            context = conditioning(job["prompt"], progress)
            t1 = time.monotonic()
            progress("sampling", 0)
            noise = np.random.default_rng(job["seed"]).standard_normal((1, 24, 1, h, w), dtype=np.float32)
            latent = dit.sample(noise, context, pipeline.flow_sigmas(job["steps"], spec["shift"]),
                                callback=lambda i, out: progress("sampling", i + 1))
            t2 = time.monotonic()
            progress("decoding")
            image = (decoder.decode(latent) * 255.0).round().clip(0, 255).astype(np.uint8)
            dev.synchronize()
            t3 = time.monotonic()
            # zlib level 3: a third of level 6's time (0.4 s against 1.3 s at 2048^2) for 6% more bytes
            Image.fromarray(image).save(job["png"], compress_level=3)
            return dict(times=dict(text=round(t1 - t0, 2), sample=round(t2 - t1, 2), vae=round(t3 - t2, 2),
                                   save=round(time.monotonic() - t3, 2)))
        except worker.Cancelled:
            dev.synchronize()
            raise

    worker.serve(run)


if __name__ == "__main__":
    main()
