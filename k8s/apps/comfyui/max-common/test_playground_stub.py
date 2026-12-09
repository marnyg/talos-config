#!/usr/bin/env python3
"""playground.py with one model that needs no GPU, for test_playground.mjs.

    ./run.sh test_playground_stub.py           the server (PORT, PLAYGROUND_OUT, PLAYGROUND_TMP as usual)
    test_playground_stub.py <spec.json>        the model's "GPU process": the server starts it

The model paints a seed's colour, or with an image returns it resized (so
the test sees that the reference reached the process). The prompt "fail"
fails the job; "slow" takes ten seconds, cancellable.
"""
import runpy
import sys
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent

if len(sys.argv) > 1:
    from PIL import Image

    import worker

    worker.start()

    def run(job, progress):
        progress("sampling", 0)
        if job["prompt"] == "fail":
            raise worker.Failed("the stub fails on request")
        if job["prompt"] == "slow":
            for _ in range(100):
                time.sleep(0.1)
                progress("sampling", 1)
        size = job["width"], job["height"]
        if job.get("image"):
            picture = Image.open(Path(job["png"]).parent / job["image"]).convert("RGB").resize(size)
        else:
            picture = Image.new("RGB", size, (job["seed"] % 256, 64, 128))
        picture.save(job["png"])
        return dict(times=dict(text=0, sample=0, vae=0))

    worker.serve(run)
else:
    import models

    class Stub(models.Model):
        id, label = "stub", "Stub"
        worker = Path(__file__).resolve()
        has_loras, edits = False, True

        def parse_loras(self, selection):
            return []

        def spec(self, params):
            return dict(dit="stub", refs=bool(params.get("image")))

    models.all_models = lambda: {"stub": Stub()}
    runpy.run_path(str(HERE / "playground.py"), run_name="__main__")
