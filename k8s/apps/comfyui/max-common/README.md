# max-common: the MAX playground, and what the three ports share

| File | |
|---|---|
| `playground.py`, `playground.html` | the playground's server (queue, GPU process, HTTP) and its page |
| `models.py` | the three models, server side: form, limits, which GPU process a job needs |
| `worker.py` | the GPU processes' side of the protocol; `../max-*/*_worker.py` are the three |
| `gallery.py` | images on disk, per user and sealed: listing, delete, the settings' blob |
| `sealed.py`, `seal.js` | sealing to a user's key: the server's half (seals) and the page's (derives the key from a wallet signature, seals and opens) |
| `seal-soft.js`, `seal-soft.entry.js` | what `seal.js` uses where the browser has no WebCrypto: the noble libraries, bundled (generated; the entry file says how) |
| `test_playground.mjs`, `test_playground_stub.py` | the server and `seal.js` against each other, with a model that needs no GPU: `node test_playground.mjs` |
| `adapters.py` | what a LoRA / LoKr file is, from its safetensors header (no MAX) |
| `nvfp4.py` | NVFP4 weights for MAX; checkpoints stored nibble-swapped (`talos-config-m8xe`) |
| `qwen3vl_vision.py` | Qwen3-VL's vision tower and MRoPE for an image in a text encoder's prompt (below); `test_qwen3vl_vision.py` |
| `wan_vae.py` | what max-krea2's and max-qwen21's VAE ports share: ComfyUI's checkpoint names onto MAX's Qwen-Image VAE blocks, tiled decoding |
| `run.sh` | Python from the MAX venv with its pinned cuBLAS and cuDNN on the library path; `../max-*/run.sh` are links to it |
| `ref_vae_encode.py` | ComfyUI's VAEEncode of an image with any of the three VAEs (ComfyUI venv): what the `test_vae_encoder.py` of each port compares to |

## Playground (`talos-config-e6rx.14`)

```sh
./run.sh playground.py    # http://127.0.0.1:8190, local only (PORT=...); the page wants a wallet (MetaMask)
```

Krea 2, Qwen-Image 2.1 and MiniMax H3 Image behind one page, one queue and
one gallery. Until 2026-12-05 each model had its own `webapp.py` (queue,
HTTP handler and page copied three times; two of them on port 8191), and
since MAX takes the whole card, a second one failed or blocked.

**One model on the GPU at a time.** The server never touches the GPU. A job
runs in its model's GPU process (`max-krea2/krea2_worker.py`,
`max-qwen21/qwen21_worker.py`, `max-h3/h3_worker.py`), which stays
resident, so the next job costs its sampling and decode. The process is
replaced when a job needs another one:

| Model | A process is | Replaced for |
|---|---|---|
| Krea 2 | the plain DiT with the LoRA side path, or a LoKr-capable one | a LoKr of another factor layout (the LoKr one also runs plain jobs, at 1.6x the time a step) |
| Krea 2 + a LoKr | the plain DiT on a checkpoint with that LoKr merged in, LoRA side path | nothing (another model: Krea 2, or another merge) |
| Qwen-Image 2.1 | the Turbo-merged checkpoint, or the plain one with the side path; either as the graph for text to image or the one for edits | a LoRA selection other than Turbo alone at 1, and back; an edit after text-to-image jobs, and back |
| H3 Image | the DiT for one image size | another size |

A replacement is a model load, so the queue runs the jobs the resident
process can run as it is first, then the oldest: jobs for two models queued
alternately run as two groups. The process is stopped after
`PLAYGROUND_IDLE` seconds without work (default 300), or by "release now"
in the queue box, which gives the card back to other GPU users. A process
that fails (out of memory) takes its job with it and the next job starts a
fresh one; a cancel lands between sampling steps, or kills a process that
is still loading.

**Users, and what the server keeps of them** (2026-12-09,
`talos-config-e6rx.25`). A user is a key. The page has
the browser's wallet (MetaMask) sign one fixed message (`personal_sign`, no
transaction) and derives an X25519 key pair from the signature (`seal.js`:
HKDF-SHA256 of its `r | s`), so the same wallet is the same key in any
browser and nothing is stored to get it back. The server gets the public
half at `/login` and answers with a session token sealed to it: a session
proves the private half, and the server checks no signature and never
learns the address. The private key stays in the browser (IndexedDB, not
exportable) until "lock" in the queue box.

**On plain http that is not localhost** (2026-12-09) a browser has no
WebCrypto: `crypto.subtle` is only there in a secure context. That is how
the page arrives on a phone, at `http://<this machine>.mesh.internal:8190`
over the mesh in a wallet app's own browser: the mesh's device TLS is for
names behind the gateway, and a wallet app would not trust its root anyway
(ADR-0033). `seal.js` then takes the same primitives from `seal-soft.js`
(@noble/curves, hashes and ciphers, bundled), loaded on first use. The key
is the same for the same signature and the blobs are the same, so what was
made at the desktop opens on the phone. The difference: there the private
key in IndexedDB is its 32 bytes, which a script on the page could read
out, where a WebCrypto key can only be used.

Whatever a job leaves is sealed to its user's key before it is written
(`sealed.py`: an ephemeral X25519 key, HKDF, AES-256-GCM): the image, its
JSON and an edit's reference image. The server cannot open them again; the
page fetches them sealed and opens them. So the gallery is the page's
work: it opens every JSON for the listing, shows images from `blob:` URLs
(opened as they come near the view, given up when they leave it), seals
the JSON again when tags change, and sends a gallery image or a stored
reference back as a `data:` URL for an edit or a "reuse". A user sees
their own gallery and jobs; someone else's waiting or running job is a
line in the queue box with its model and no prompt.

| Against | |
|---|---|
| who reads the disk or a backup | ciphertext, in one folder per user: how many images, when (the names are `<unix ms>_<seed>`), how large |
| another user of the page | nothing of yours is served: every request is a session's, and a session is a key's |
| the server while a job waits and runs | **not protected**: it makes the image, so it has the prompt, the reference image and the result in the clear. In memory, and as files for the GPU process in `PLAYGROUND_TMP` (a tmpfs), removed when the job ends and with the server |
| the server afterwards | a job that has ended is kept as its sealed JSON, and its console line has no prompt. Not covered: the GPU processes' prompt caches, in memory in all three and **on disk for H3** (`cache/h3-cond`, named by a hash of the prompt); a traceback on the console; swap |
| a site that gets the same signature | **not protected**: the signature is the key. The message the wallet shows says so |
| losing the wallet | the images are lost: there is no other copy of the key. A wallet that does not sign the same way each time (contract and MPC wallets) is another key each time; the page asks before going on when a wallet's key is not the one it was in that browser |

Not there: who may log in at all (any key gets a session and the card; it
binds 127.0.0.1, and what is put in front of it decides), fairness between
users in the queue, quotas, thumbnails (the gallery opens full images),
and a way to bring in what was made before this: the plain files in the
output folder and the tomb are still there, and no longer shown.

**A failed job keeps its settings** (2026-12-06). It leaves the JSON its
image would have had, with `error` and no image, and the gallery shows it
as a failed entry among the images: the error in full (up to 2000
characters; the queue's row shows the start, the rest as its tooltip), the
settings, "reuse",
"retry" and "delete", and tags like an image; the "failed" chip in the
filter bar shows only them. "retry" (also ↻ on the
job's row in the queue) queues it again as it was, same seed; when that
job ends, with an image or with a failure of its own, the old entry goes
to `trash/`, so a job that fails three times is one entry. A cancelled
retry leaves it. Before this a failed job was a line in the queue box,
gone with "clear finished", the 50-job history or a restart, and its
prompt with it. Cancelled jobs still leave nothing.

Measured 2026-12-05 on the RTX 5070 Ti beside the desktop (GPU process
started for the job; "cold" is the checkpoints read from the SATA SSD):

| | re-roll | first job of a process, page cache warm / cold |
|---|---:|---:|
| Krea 2, 1024², 8 steps | 6.8 s (1536²: 16.8 s) | ~40 s / 73 s |
| Krea 2 with a LoKr, 1024² | 11.3 s | 50 s |
| Krea 2 with a merged LoKr (2026-12-06), 1216x832 | 6.6 s (1536x1024: 11.5 s) | 80 s cold |
| Qwen-Image 2.1 merged, 1024², 4 steps | 2.4 s | 30 s / 65 s |
| Qwen-Image 2.1 side path | 2.7 s | 57 s (DiT cold) |
| H3 Image, 1024x1536, 4 steps | 1.3 s | ~15 s / 71 s |

The per-job times are the three separate playgrounds' (same code in the
workers). What a process per model costs: Qwen-Image 2.1's merged/side-path
switch was a DiT load in the same process (8-45 s) and is now a process
start (30 s with the page cache warm), and a new process starts with an
empty prompt cache (Krea 2, Qwen-Image 2.1: the text encoder loads again,
6-8 s; H3's cache is on disk).

**The page.** Model, prompt, size (the model's presets, or custom), steps,
seed, count, tags, and for Krea 2 and Qwen-Image 2.1 any number of LoRAs
(↻ re-reads the folder); each model keeps its settings while the page is
open. A LoKr merged into a checkpoint (`max-krea2/merge_lokr.py`) is a model of
its own, "Krea 2 + <LoKr>", listed after Krea 2 (merged checkpoints are
read at start: restart after a merge). It takes any LoRAs and no LoKr.
The LoKr picked on Krea 2 instead runs on the LoKr model, and its row
says so with a link that switches to the merged model, carrying the form
over. A Krea 2 job that failed with such a LoKr in its LoRA list is
recorded as the merged model's (so "retry" runs where it fits). The queue shows the user's jobs with their model, per-step progress and
cancel, and which model holds the GPU. The gallery shows every model's
images together, newest first; the bar above it filters by model
and by tags (all selected tags must match; "untagged" too). Click an image
to step through the gallery (wheel, arrow keys, filmstrip; new images join
it as they finish). "reuse" puts an image's model and settings back into
the form. "delete" (or the Delete key in the zoomed view) moves an image
and its JSON to `trash/` in the user's folder. Tags: the form's field goes onto
new images, every image (and the zoomed view, `t`) has a tag row. Tags live
in each image's JSON, which the page seals again when they change.

**One folder per user.** Every model's images go to
`~/disks/1TB-2024/ai/output/playground/users/<uid>/` (`<uid>` is a hash of
the user's key) as `<unix ms>_<seed>.png.mxp` with a `.png.json.mxp`
beside it, both sealed: the JSON holds the settings, tags, stage times,
and `model` (`krea2`, `qwen21`, `h3`) and `checkpoint`, which is all that
says where an image came from. A `.png.json.mxp` without its `.png.mxp` is
a failed job (its JSON has `error`). `inputs/` holds the reference images
of edits, `trash/` what was deleted.

| | |
|---|---|
| `PLAYGROUND_OUT` | the users' folders are in its `users/`; default `~/disks/1TB-2024/ai/output/playground` |
| `PLAYGROUND_TMP` | where the server makes its directory for files in the clear (a job's PNG until it is sealed, an edit's reference while jobs of it wait); default `/dev/shm`. Not a disk |
| `PLAYGROUND_IDLE` | seconds a model stays on the card after the last job (300) |
| `KREA2_WEB_ATTN` | `int8` (default) or `bf16` attention for Krea 2's plain model |
| `KREA2_WEB_MERGED` | `0`: no model for a checkpoint with a LoKr merged in (`max-krea2/README.md`, "LoKr merged into the checkpoint") |
| `QWEN21_DIT`, `QWEN21_WEB_MERGED`, `QWEN21_WEB_VAE_TILE` | `fp8` for the FP8 DiT; `0` to never use the merged checkpoint; latent pixels above which the VAE tiles (48²) |
| `H3_WEB_POOL` | % of the free GPU memory for MAX's pool in the H3 process (95) |

**Adding a model**: a `Model` in `models.py` (form, `parse`, `spec`) and a
worker that calls `worker.start()`, loads what its spec says and hands
`worker.serve()` a `run(job, progress)`.

Found while porting, 2026-12-05:

- **Krea 2's LoKr-capable model does not fit at ~1 MP beside a busy
  desktop** (2026-12-06): 9.1 GB held, 2.3-2.8 GB more for the first step.
  With 12.75 GiB to MAX at process start it ran 5-9 jobs at 832x1216 before
  running out, with 12.00 none (6 of 6, each a dead process and a model
  load). The one LoKr in use is merged into a checkpoint since, and runs as
  the plain model; any other strength of it still takes this path.

- **A Krea 2 LoKr job at 1024² ran out of memory in the VAE decode** (a
  1.2 GB arena refused beside the LoKr DiT and its 1.9 GB of inputs), in
  the old playground too. The inputs now leave the card for the decode and
  are uploaded again for the next job (0.1 s).
- **H3's text tower beside the DiT needs the 13.5 GiB pool.** With the
  desktop holding ~1.75 GiB instead of ~1.55 the pool is 13.25 GiB (95% of
  what is free, in 256 MB pages) and a new prompt failed once at 1024x1536;
  the next job started a process with 13.5 and ran.

## Image input (`talos-config-e6rx.16` to `.23`)

The three ports are text to image. What an image as input needs, and where
it stands (2026-12-08):

| Piece | |
|---|---|
| VAE encoders (`e6rx.17`) | done, below |
| Qwen3-VL vision tower (`e6rx.16`) | done for all three encoders (4B Krea 2, 8B Qwen-Image 2.1, 32B H3 Image), below |
| Qwen-Image 2.1 edit (`e6rx.19`) | done: [max-qwen21](../max-qwen21/README.md#edits-a-reference-image-e6rx19) |
| H3 Image edit (`e6rx.20`) | done: [max-h3](../max-h3/README.md#edits-a-picture-in-the-prompt-and-in-the-sequence-talos-config-e6rx20) |
| Krea 2 style reference (`e6rx.21`) | done: [max-krea2](../max-krea2/README.md#style-reference-talos-config-e6rx21-2026-12-09) |
| playground: an image in the form (`e6rx.18`) | done for all three, below |
| plain img2img (`e6rx.22`) | in the three `generate.py` (`--init`, `--denoise`), below; not in the playground |
| H3 video on MAX (`e6rx.23`) | spike; a 16 GB DiT on a 16 GB card without offload. If memory blocks it, it waits for MAX to offload |

### In the playground (`e6rx.18`)

A model with `edits` (Qwen-Image 2.1, H3 Image) gets "image…" in the form:
a file, a pasted image, or "edit" on a gallery image. With an image the
prompt edits it. The server stores the source by content under `inputs/` in
the output folder (so a job keeps it when the gallery image goes), sizes
the job to the image's shape at about the selected size's pixel count
(`Model.edit`: sides multiples of 32; Qwen-Image 2.1 1 MP at most, H3 Image
the short side 1024 or more and 1536² at most: an edit's sequence holds the
image twice), and the image's JSON carries `image`, so "reuse" and "retry"
bring it back. An edit needs the DiT's other graph, so the first edit after
text-to-image jobs is a model load, and the other way round. H3 Image wants
its picture named in the prompt (`<Picture 1>`), and its process puts the
DiT aside for every new prompt or picture
([max-h3](../max-h3/README.md#memory-and-what-an-edit-costs)).

On Krea 2 the image is not edited: it is a **style reference**
(`Krea2.edit`, `image_title` for the form's tooltip). The job keeps the
selected size (1 MP at most), the `krea2_style_reference` LoRA joins its
selection by itself and is left out of what "reuse" shows, and "edit" on a
gallery image while Krea 2 is selected makes that image the reference.

### Plain img2img (`e6rx.22`)

`generate.py --init picture.png --denoise d` in all three ports: the
picture VAE-encoded at the output's size, noise mixed in at the first sigma
(`sigma * noise + (1 - sigma) * latent`), and ComfyUI's KSampler `denoise`
for the schedule: the last `steps` of `steps / denoise` sigmas. No new
graph, the text-to-image DiT as it is. Not compared with ComfyUI; one
picture (a fox in snow, 1024²), one prompt asking for an oil painting, by
eye:

| | steps | denoise: first sigma | what comes out |
|---|---|---|---|
| Krea 2 | 8 | 0.3: 0.58, 0.5: 0.76, 0.7: 0.89 | works as img2img should: the oil paint gets thicker with the strength and the composition holds; at 0.7 the background is new |
| Qwen-Image 2.1 (Turbo) | 4 | 0.3: 0.47, 0.5: 0.67, 0.7: 0.89 | the picture is kept at every strength and the prompt's style never arrives: a photo throughout, the background redrawn at 0.7 |
| H3 Image (pDMD) | 2 | 0.1: 0.57, 0.2: 0.75, 0.3: 0.86, 0.5: 0.92 | shift 12 puts the schedule near pure noise, so only 0.1 and 0.2 keep the layout, with a painterly restyle and a regular texture over it (the LoRA's crosshatch, off the sigmas its heads were distilled for); from 0.3 on it is another picture of a fox. With 2 steps `denoise` also moves in jumps: 0.7 is 1.0 |

So strength is usable on Krea 2's 8 steps, does little on Qwen-Image 2.1's
4 (where the edit path is the tool anyway), and on H3's 2 steps it is a
narrow band. Nothing of it is in the playground: the form has no strength,
and on Krea 2 an image means a style reference.

### Vision tower (`e6rx.16`)

`qwen3vl_vision.py`: 24 or 27 blocks over 16 px patches, the merger and
DeepStack's three, one FP32 graph (1.6 GB for the 8B's); patches, the
interpolated positions, RoPE tables and the language model's MRoPE ids are
NumPy. H3 Image runs the same blocks with their weights as graph inputs
(`../max-h3/vision_stream.py`): the 32B's tower does not fit beside
anything there.

**MAX's float32 matmul is not float32.** A wide one runs on TF32 tensor
cores, 10 mantissa bits of each operand: 7.7e-4 from a float64 product
(4096x1536 by 1536x1152), where NumPy's float32 is 4e-7. There is no
opt-out (`NVIDIA_TF32_OVERRIDE=0` changes nothing; max's own
`minimax_music3` code says the same and works around it). So `linear`
multiplies twice: the part of its input that BF16 holds exactly, and the
remainder; the weights are BF16 in all three checkpoints, exact as they
are. Until 2026-12-08 the tower was a plain matmul, and what was read as
"the tower amplifies rounding" was this: ComfyUI's tower in float32 is
1e-5 from itself in float64.

Against ComfyUI, relative error of the merged rows and DeepStack's three:

| | ComfyUI with TF32 off | ComfyUI as it runs | before the split, as it runs |
|---|---|---|---|
| 32B, 1024² (1024 rows, 1.7 s) | 0.01%; 0.00%, 0.01%, 0.01% | 0.42% (ComfyUI's own two differ by that) | 0.95%; 0.33%, 0.78%, 0.99% |
| 8B, 832x1248 (1014 rows, 1.7 s) | 0.01%; 0.00%, 0.01%, 0.01% | 1.16% (again ComfyUI's own two) | 2.1%; 0.4%, 0.9%, 1.5% |
| 4B, 384² (144 rows) | not dumped | 0.36%; 0.02%, 0.9%, 0.5% | not run |

Patches and MRoPE ids are equal. ComfyUI's patch embedding is a Conv3d,
which cuDNN runs in TF32 unless told not to (`ref_pipeline.py --no-tf32`):
that is the whole of its "as it runs" column. A BF16 tower is 7% off.

### VAE encoders (`e6rx.17`)

`VAEEncoder` beside each `VAEDecoder`: image `[H, W, 3]` in `[0, 1]` to
the latent the DiT takes.

- Krea 2 (`max-krea2/pipeline.py`): MAX's own `QwenImageEncoder3d` with
  ComfyUI's key names mapped, three graphs.
- Qwen-Image 2.1 (`max-qwen21/pipeline.py`): the Wan 2.2 layout for one
  frame, MAX's Qwen-Image blocks plus the "AvgDown" shortcut around each
  downsampling stage (`avg_down`: 2x2 mean; with a temporal factor every
  other output channel is the zero frame in front). RGBA in, alpha opaque.
- H3 Image (`max-h3/vae.py`): the causal 3D conv encoder as a 2D one (a
  conv's last temporal slice), GroupNorm + SiLU, reflect padding. ComfyUI
  encodes it in 256 px tiles and blends the moments, so the graph has one
  shape; and it conditions on a posterior sample drawn with torch's seed-42
  noise, which `vae.torch_randn` reproduces (4.8e-7 from torch). The
  sample's noise is 2.6% of the mean by itself.

Relative error of the latent, one 1024x768 image, RTX 5070 Ti:

| | MAX BF16 vs ComfyUI as it runs | MAX FP32 vs ComfyUI FP32 | ComfyUI as it runs vs its FP32 | warm |
|---|---|---|---|---|
| Krea 2 (ComfyUI: BF16) | 0.40% | 0.09% | 0.52% | 0.11 s |
| Qwen-Image 2.1 (BF16) | 1.82% | 0.16% | 2.11% | 0.13 s |
| H3 Image (FP16), the posterior's mean | 1.94% | 0.29% | 0.49% | 0.30 s |

So the ports are right to FP32, and BF16 costs what it costs ComfyUI,
except for H3, where ComfyUI's FP16 is 4x closer than BF16 (`VAEEncoder`
takes the dtype; FP32 doubles the weights, 0.34 GB to 0.68 GB for H3).
A first compile takes 1 to 2.5 minutes, then MAX's cache has it.

```sh
~/disks/1TB-2024/ai/venv/bin/python ref_vae_encode.py --vae qwen_image_2.1_vae_bf16 \
    --image in.png --width 1024 --height 768 --out /tmp/q21-vae-enc.npz    # --fp32
(cd ../max-qwen21 && ./run.sh test_vae_encoder.py --ref /tmp/q21-vae-enc.npz)  # --fp32
```
