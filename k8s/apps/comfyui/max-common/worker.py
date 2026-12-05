"""The worker side of the playground's GPU processes (playground.py starts
them; ../max-*/*_worker.py are the three).

    <model>_worker.py <spec.json>     jobs on stdin, one JSON object per line

A worker holds one model, as its spec describes it, for as long as it
lives. A job is {"id", "png", "prompt", "seed", "steps", "width", "height",
...}; {"cancel": id} stops a job at its next progress report. The process
prints
    LOADING <text>                    what the load is doing, if worth saying
    READY                             models loaded and warm
    PROGRESS <id> <stage>|[step]      before each stage, after each sampling step
    DONE <id> <json>                  the PNG is written; {"times": ..., ...}
                                      goes into the image's JSON
    CANCELLED <id>
    FAILED <id> <json string>         this job only; the process is fine
and anything else is for the console. It exits when stdin closes (the
server wants the card back, or another model) and on any other error, with
the traceback on stderr: the server starts a fresh one for the next job.

    spec = worker.start()             # before MAX is imported
    ...load and warm the models...
    worker.serve(run)                 # run(job, progress) -> dict for DONE
"""
import json
import os
import queue
import sys
import threading
from pathlib import Path

_jobs: queue.Queue = queue.Queue()
_cancelled: set[int] = set()


class Cancelled(Exception):
    pass


class Failed(Exception):
    """A job's own fault (an unreadable LoRA file): reported, and the
    process stays."""


def say(line: str) -> None:
    print(line, flush=True)


def start() -> dict:
    """The spec, and stdin read from now on, so that a cancel sent during
    the load is known when the job starts. `pool_percent` in the spec is the
    share of the free GPU memory MAX takes as its pool; it is read when the
    Accelerator is created."""
    spec = json.loads(Path(sys.argv[1]).read_text())
    if spec.get("pool_percent"):
        os.environ.setdefault("MODULAR_DEVICE_CONTEXT_MEMORY_MANAGER_SIZE_PERCENT", str(spec["pool_percent"]))

    def reader():
        for line in sys.stdin:
            msg = json.loads(line)
            if "cancel" in msg:
                _cancelled.add(msg["cancel"])
            else:
                _jobs.put(msg)
        _jobs.put(None)

    threading.Thread(target=reader, daemon=True).start()
    return spec


def serve(run) -> None:
    """READY, then every job through run(job, progress) until stdin closes.
    progress(stage, step=None) reports and raises Cancelled once the job is
    cancelled; run() cleans up after itself and lets that through."""
    say("READY")
    while (job := _jobs.get()) is not None:
        jid = job["id"]

        def progress(stage, step=None):
            if jid in _cancelled:
                raise Cancelled()
            say(f"PROGRESS {jid} {stage}|{'' if step is None else step}")

        try:
            say(f"DONE {jid} " + json.dumps(run(job, progress)))
        except Cancelled:
            say(f"CANCELLED {jid}")
        except Failed as e:
            say(f"FAILED {jid} " + json.dumps(str(e)))
