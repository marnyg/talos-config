#!/usr/bin/env python3
"""Decode sampled H3 Image latents (sample.py --save) with a running ComfyUI
server's VAE: the latent goes through the latent format's process_out (as
ComfyUI's sampler returns it), is written as a .latent into the server's
input directory, and LoadLatent -> VAEDecode -> SaveImage runs over the API.
(In-process, ComfyUI's VAE asks for ~14 GB at 2048^2; the server does not.)
ComfyUI venv; the server must be up (../run.sh).

    comfy_decode.py /tmp/a.npy [...]    -> output/max-h3/<name>_00001_.png
"""
import argparse
import json
import os
import sys
import time
import urllib.request

ap = argparse.ArgumentParser()
ap.add_argument("--comfy", default=os.path.expanduser("~/disks/1TB-2024/ai/ComfyUI"))
ap.add_argument("--input-dir", default=os.path.expanduser("~/disks/1TB-2024/ai/input"))
ap.add_argument("--url", default="http://127.0.0.1:8188")
ap.add_argument("--vae", default="minimax_h3_image_vae_fp16.safetensors")
ap.add_argument("latent", nargs="+")
a = ap.parse_args()
sys.argv = sys.argv[:1]
sys.path.insert(0, a.comfy)

import numpy as np  # noqa: E402
import torch  # noqa: E402
from safetensors.torch import save_file  # noqa: E402

import comfy.latent_formats  # noqa: E402

fmt = comfy.latent_formats.MiniMaxH3Video()


def post(path, body):
    req = urllib.request.Request(a.url + path, data=json.dumps(body).encode(),
                                 headers={"Content-Type": "application/json"})
    return json.load(urllib.request.urlopen(req))


for path in a.latent:
    name = os.path.basename(path).rsplit(".", 1)[0]
    x = fmt.process_out(torch.from_numpy(np.load(path)).float()).contiguous()
    save_file({"latent_tensor": x, "latent_format_version_0": torch.tensor([])},
              os.path.join(a.input_dir, f"{name}.latent"))
    graph = {
        "1": {"class_type": "LoadLatent", "inputs": {"latent": f"{name}.latent"}},
        "2": {"class_type": "VAELoader", "inputs": {"vae_name": a.vae}},
        "3": {"class_type": "VAEDecode", "inputs": {"samples": ["1", 0], "vae": ["2", 0]}},
        "4": {"class_type": "SaveImage", "inputs": {"images": ["3", 0], "filename_prefix": f"max-h3/{name}"}},
    }
    pid = post("/prompt", {"prompt": graph})["prompt_id"]
    while True:
        hist = json.load(urllib.request.urlopen(f"{a.url}/history/{pid}"))
        if pid in hist and hist[pid].get("status", {}).get("completed") is not None:
            break
        time.sleep(0.5)
    status = hist[pid]["status"]
    images = [i for o in hist[pid].get("outputs", {}).values() for i in o.get("images", [])]
    print(path, "->", [f"{i['subfolder']}/{i['filename']}" for i in images] or status)
