"""The playground's models, server side: what each offers on the page, how
a request becomes a job, and which GPU process a job needs (the model's
../max-*/*_worker.py, with a spec). Nothing here imports MAX or touches
the GPU.

A spec is the JSON a worker is started with: checkpoints and whatever else
makes one resident model. A process serves a job when its spec is the one
the job asks for (`Model.serves`; Krea 2 widens that). Per model:

    krea2    the plain model, or one per LoKr layout (which runs plain
             jobs too); a LoRA selection is an input, not a load
    krea2.*  a LoKr merged into the checkpoint (Krea2Merged): the plain
             model on that file, one process
    qwen21   the Turbo-merged checkpoint for the default selection, the
             plain one with the LoRA side path for any other
    h3       one process per image size
"""
from __future__ import annotations

import math
import os
from pathlib import Path

import adapters
import gallery

AI = Path.home() / "disks/1TB-2024/ai"
M = AI / "models"
ROOT = Path(__file__).resolve().parent.parent
NIBBLES = AI / "cache/max-nvfp4"  # the NVFP4 DiT checkpoints in MAX's nibble order (written once; nvfp4.py)

ONE_MP = [
    ["~1 MP (native)", [[1024, 1024, "1:1"], [1152, 896, "9:7"], [896, 1152, "7:9"], [1216, 832, "~3:2"],
                        [832, 1216, "~2:3"], [1344, 768, "7:4"], [768, 1344, "4:7"], [1536, 640, "12:5"],
                        [640, 1536, "5:12"]]],
    ["small, fast", [[512, 512, "1:1"], [640, 640, "1:1"], [768, 768, "1:1"], [896, 640, "7:5"], [640, 896, "5:7"]]],
    ["large, up to 2.4 MP (slower)", [[1280, 1280, "1:1"], [1536, 1024, "3:2"], [1024, 1536, "2:3"],
                                      [1920, 1088, "~16:9"], [1088, 1920, "~9:16"], [1536, 1536, "1:1"]]],
]
RANK_HINT = ("up to a combined rank of {0} they are exact, beyond that each layer gets the best rank-{0} "
             "approximation of their sum.")


class Model:
    id = label = ""
    worker = Path()                    # the GPU process's script
    steps, max_steps = 4, 50           # the page's default, and the most a job may ask for
    side = dict(min=256, max=2048, step=16)
    max_pixels = 1536 * 1536
    sizes, size = ONE_MP, "1024x1024"  # the page's presets and its default
    hint = ""
    has_loras = True
    edits = False                      # takes a reference image: the job edits it
    edit_pixels = 1024 * 1024          # an edit's size: its sequence holds the image twice

    def __init__(self) -> None:
        self._headers: dict[tuple, object] = {}

    image_title = ""                   # the page's tooltip on "image…", when the image is not an edit's source

    def describe(self) -> dict:
        """For the page's form."""
        return dict(id=self.id, label=self.label, steps=dict(default=self.steps, max=self.max_steps), side=self.side,
                    sizes=self.sizes, size=self.size, hint=self.hint, loras=self.has_loras, edits=self.edits,
                    image_title=self.image_title)

    def parse(self, req: dict) -> dict:
        """A /generate request -> a job's params; ValueError says what is wrong with it."""
        prompt = str(req.get("prompt", "")).strip()
        if not prompt:
            raise ValueError("empty prompt")
        lo, hi, step = self.side["min"], self.side["max"], self.side["step"]
        w, h = (max(lo, min(hi, int(req.get(k, 1024)))) // step * step for k in ("width", "height"))
        if w * h > self.max_pixels:
            raise ValueError(f"{w}x{h} is {w * h / 1e6:.2f} MP; {self.label} here goes up to "
                             f"{self.max_pixels / 1e6:.2f} MP ({int(self.max_pixels ** 0.5)}\u00b2)")
        return dict(model=self.id, prompt=prompt, seed=int(req.get("seed", -1)),
                    steps=max(1, min(self.max_steps, int(req.get("steps", self.steps)))), width=w, height=h,
                    tags=gallery.normalize_tags(req.get("tags")), loras=self.parse_loras(req.get("loras") or []))

    def edit(self, params: dict, image: str, size: tuple[int, int]) -> dict:
        """`params` as an edit of the stored image `image` of `size` (w, h).
        The output takes the image's shape at about the pixel count asked
        for, sides multiples of 32: the reference is resized to that, as
        ComfyUI's TextEncodeQwenImage21 does it."""
        if not self.edits:
            raise ValueError(f"{self.label} here takes no image")
        area, ratio = min(params["width"] * params["height"], self.edit_pixels), size[0] / size[1]
        w, h = (max(32, round(math.sqrt(side) / 32) * 32) for side in (area * ratio, area / ratio))
        return params | dict(image=image, width=w, height=h)

    def parse_loras(self, selection: list) -> list[list]:
        """[[name, strength], ...] as a job carries it: checked, zero strengths dropped."""
        have = self.loras()["loras"]
        missing = [n for n, _ in selection if n not in have]
        if missing:
            raise ValueError(f"LoRA not on disk (any more): {missing}; press \u21bb")
        return [[str(n), round(float(s), 3)] for n, s in selection if float(s)]

    def loras(self) -> dict:
        """{"loras": {name: {"label", "ok"}}, "default": the name the page starts with or None}."""
        return dict(loras={}, default=None)

    def spec(self, params: dict) -> dict:
        """The GPU process this job asks for."""
        raise NotImplementedError

    def serves(self, spec: dict, params: dict) -> bool:
        """Whether a process started with `spec` runs this job as it is."""
        return spec == self.spec(params)

    def checkpoint(self, spec: dict) -> str:
        """For an image's JSON: the DiT file it came from."""
        return Path(spec["dit"]).stem

    def variant(self, spec: dict) -> str | None:
        """What the page says about a process beyond the model's name, if anything."""
        return None

    def relabel(self, meta: dict) -> dict:
        """An image's JSON (this model's) as the page should see it."""
        return meta

    def lora_file(self, name: str) -> Path:
        return M / f"loras/{name}.safetensors"

    def _header(self, path: Path, read):
        """read(path), cached until the file changes: a header is read once."""
        key = (read, path, path.stat().st_mtime_ns)
        if key not in self._headers:
            try:
                self._headers[key] = read(path)
            except Exception as e:  # not a safetensors file, truncated download
                self._headers[key] = e
        return self._headers[key]


class Krea2(Model):
    id, label = "krea2", "Krea 2"
    worker = ROOT / "max-krea2/krea2_worker.py"
    steps = 8
    max_pixels = 1536 * 1536  # beside a desktop: 1792² only sometimes, 2048² never (5.4 GB DiT arena)
    LORA_RANK = 64  # rank budget of the compiled side path (max-krea2/lora.py Packer.pack)
    SUPPORTED = ("LoRA", "LoKr")
    DIT = M / "diffusion_models/krea2_turbo_nvfp4.safetensors"
    hint = ("LoRAs want their style named in the prompt (e.g. \"neon drip style, ...\"). Any number; "
            + RANK_HINT.format(LORA_RANK) + " One LoKr at a time: it runs on a LoKr-capable model (first time ever "
            "a ~25 min compile), at 1.6x the time a step, which does not fit the card at ~1 MP beside a busy "
            "desktop. A LoKr merged into a checkpoint is a model of its own in the model list. With an image the "
            "prompt is drawn in the image's style (the style-reference LoRA is added by itself, and takes the "
            "whole rank budget: other LoRAs beside it are approximated); the size stays the selected one, 1 MP "
            "at most, and it is a model load from and to plain jobs.")
    edits = True  # an image here is a style reference, not an edit's source
    image_title = ("with an image the prompt is drawn in its style (krea2_style_reference): the size stays the "
                   "selected one. Also: paste an image")
    STYLE = "krea2_style_reference"

    def __init__(self) -> None:
        super().__init__()
        self.merges: list[Krea2Merged] = []  # all_models() fills it

    def kinds(self) -> dict[str, str]:
        """{name: adapter kind}. Skipped: the turbo LoRA (turns the *raw*
        model turbo; the base here already is) and style_reference (drives
        the reference-image path, not ported)."""
        out = {}
        for p in sorted((M / "loras").glob("krea2_*.safetensors")):
            if "turbo_lora" in p.stem or "style_reference" in p.stem:
                continue
            kind = self._header(p, adapters.adapter_kind)
            out[p.stem] = kind if isinstance(kind, str) else "unreadable"
        return out

    def loras(self) -> dict:
        """A LoKr also lists the models it is merged into (`merged`:
        [[strength, model id], ...]), which the page offers instead."""
        out = {}
        for n, k in self.kinds().items():
            out[n] = dict(label=n.removeprefix("krea2_") + {"LoRA": "", "LoKr": " (LoKr)"}.get(k, f" ({k}, not supported)"),
                          ok=k in self.SUPPORTED)
            if k == "LoKr":
                out[n]["merged"] = [[m.strength, m.id] for m in self.merges if m.lokr_name == n]
        return dict(default=None, loras=out)

    def parse_loras(self, selection: list) -> list[list]:
        selection = [l for l in selection if l[0] != self.STYLE]  # `edit` adds it, with the image
        out, have = super().parse_loras(selection), self.kinds()
        other = [f"{n} ({have[n]})" for n, _ in out if have[n] not in self.SUPPORTED]
        if other:
            raise ValueError(f"unsupported adapter type: {', '.join(other)}")
        lokrs = [n for n, _ in out if have[n] == "LoKr"]
        if len(lokrs) > 1:
            raise ValueError("one LoKr at a time (any number of LoRAs alongside)")
        if lokrs and self.layout(self.lora_file(lokrs[0])) is None:
            raise ValueError(f"{lokrs[0]}: not a LoKr this model can take")
        return out

    def layout(self, path: Path):
        """A LoKr file's factor layout (None if it has none that fits): files
        sharing it share the compiled model."""
        try:
            shapes = self._header(path, adapters.lokr_shapes)
        except OSError:
            return None
        return shapes if isinstance(shapes, dict) else None

    def edit(self, params: dict, image: str, size: tuple[int, int]) -> dict:
        """`params` with `image` as its style reference (ComfyUI's
        image_krea2_turbo_int8_image_style_reference): the output keeps its
        size, and the style LoRA joins the selection at strength 1."""
        if not self.lora_file(self.STYLE).exists():
            raise ValueError(f"{self.STYLE}.safetensors is not in models/loras: no style reference without it")
        if params["width"] * params["height"] > self.edit_pixels:
            raise ValueError(f"a style reference here goes up to {self.edit_pixels / 1e6:.2f} MP "
                             "(its tokens are a second 1 MP image in the sequence)")
        if self.lokr(params):
            raise ValueError("no LoKr beside a style reference: there is no such model here")
        loras = [l for l in params["loras"] if l[0] != self.STYLE]
        return params | dict(image=image, loras=[[self.STYLE, 1.0], *loras])

    def lokr(self, params: dict) -> Path | None:
        kinds = self.kinds()
        return next((self.lora_file(n) for n, _ in params["loras"] if kinds.get(n) == "LoKr"), None)

    def spec(self, params: dict) -> dict:
        lokr = self.lokr(params)
        return dict(dit=str(self.DIT),
                    vae=str(M / "vae/qwen_image_vae.safetensors"),
                    te=str(M / "text_encoders/qwen3vl_4b_fp8_scaled.safetensors"),
                    loras=str(M / "loras"), lora_rank=self.LORA_RANK, nibble_cache=str(NIBBLES),
                    # The 28 blocks' attention: max-h3's INT8 kernel (7% off a step; max-krea2/README.md,
                    # "INT8 attention") or "bf16", MAX's flash attention. The LoKr model is on bf16 either
                    # way: its graph is a 25 min, 42 GB compile.
                    attn=os.environ.get("KREA2_WEB_ATTN", "int8"),
                    refs=bool(params.get("image")),  # a style reference: the DiT graph with reference tokens
                    lokr=str(lokr) if lokr else None)

    def variant(self, spec: dict) -> str | None:
        return "LoKr model" if spec.get("lokr") else "style reference" if spec.get("refs") else None

    def serves(self, spec: dict, params: dict) -> bool:
        """The LoKr model also runs plain jobs (zero LoKr inputs; 10.5 s
        against 6.6 s for 8 steps at 1024²), rather than a model load each
        way."""
        if bool(spec.get("refs")) != bool(params.get("image")):
            return False
        want = self.lokr(params)
        if want is None:
            return True
        return bool(spec["lokr"]) and self.layout(Path(spec["lokr"])) == self.layout(want)

    def relabel(self, meta: dict) -> dict:
        """An image's JSON as the page should see it. A job with a merged
        LoKr in its LoRA list, as the playground recorded it before merged
        checkpoints were models of their own (2026-12-06), is that model's:
        one made on the merged checkpoint, and one that failed (the LoKr
        model ran out of memory), so that "retry" runs it where it fits.
        An image made on the LoKr model stays a Krea 2 one."""
        if meta.get("image"):  # the style LoRA came with the image, and comes again with it
            meta = dict(meta, loras=[l for l in meta.get("loras") or [] if l[0] != self.STYLE])
        made_merged = "+" in str(meta.get("checkpoint") or "")
        if not (made_merged or meta.get("error")):
            return meta
        for m in self.merges:
            if [m.lokr_name, m.strength] in [[n, float(s)] for n, s in meta.get("loras") or []]:
                if made_merged and meta["checkpoint"] != m.checkpoint({"dit": str(m.file)}):
                    continue
                return dict(meta, model=m.id, loras=[l for l in meta["loras"] if l[0] != m.lokr_name])
        return meta


class Krea2Merged(Krea2):
    """Krea 2 with a LoKr baked into the checkpoint (max-krea2/merge_lokr.py
    writes `<base>+<lokr>@<strength>.safetensors`): the plain model on that
    file, any LoRAs on the side path, no LoKr."""

    def __init__(self, file: Path) -> None:
        super().__init__()
        self.file = file
        name, _, strength = file.stem[len(self.DIT.stem) + 1:].rpartition("@")
        self.lokr_name, self.strength = name, float(strength)
        short = name.removeprefix("krea2_")
        self.id = f"krea2.{short}" + ("" if self.strength == 1 else f"@{self.strength:g}")
        self.label = f"Krea 2 + {short}" + ("" if self.strength == 1 else f" at {self.strength:g}")
        self.hint = (f"Krea 2 with the LoKr {short} baked into the checkpoint at strength {self.strength:g} "
                     "(max-krea2/merge_lokr.py): the plain model on another file, as fast; switching between it and "
                     "Krea 2 is a model load. Any number of LoRAs on top; " + RANK_HINT.format(self.LORA_RANK)
                     + " No LoKr: the model has one.")

    def loras(self) -> dict:
        kinds = self.kinds()
        return dict(default=None, loras={n: v for n, v in super().loras()["loras"].items() if kinds[n] != "LoKr"})

    def parse_loras(self, selection: list) -> list[list]:
        kinds = self.kinds()
        if any(kinds.get(n) == "LoKr" for n, _ in selection):
            raise ValueError(f"{self.label} has its LoKr built in; no LoKr on top (LoRAs only)")
        return super().parse_loras(selection)

    def spec(self, params: dict) -> dict:
        return dict(super().spec(params), dit=str(self.file))

    def variant(self, spec: dict) -> str | None:
        return "style reference" if spec.get("refs") else None

    def serves(self, spec: dict, params: dict) -> bool:
        return spec == self.spec(params)

    def relabel(self, meta: dict) -> dict:
        if meta.get("image"):
            meta = dict(meta, loras=[l for l in meta.get("loras") or [] if l[0] != self.STYLE])
        return meta

    @classmethod
    def found(cls) -> list[Krea2Merged]:
        """The merged checkpoints on disk; none with KREA2_WEB_MERGED=0."""
        if os.environ.get("KREA2_WEB_MERGED") == "0":
            return []
        out = []
        for f in sorted(cls.DIT.parent.glob(f"{cls.DIT.stem}+*@*.safetensors")):
            try:
                out.append(cls(f))
            except ValueError:  # no strength after the @
                pass
        return out


class Qwen21(Model):
    id, label = "qwen21", "Qwen-Image 2.1"
    worker = ROOT / "max-qwen21/qwen21_worker.py"
    steps = 4
    TURBO = "chatrlabs-omni-turbo-4step-fp32"
    LORA_RANK = 128  # rank budget of the compiled side path: the Turbo LoRA (64) and as much again
    DITS = {"nvfp4": "qwen-image-2.1-step90000-NVFP4-comfy", "fp8": "qwen-image-2.1-step90000-FP8-comfy"}
    # The Turbo LoRA merged into the NVFP4 checkpoint (max-qwen21/README.md, "Turbo LoRA merged"): a job
    # with exactly that selection runs on it, without the side path.
    MERGED = M / "diffusion_models/qwen-image-2.1-step90000-NVFP4-comfy-turbo4-gridsr.safetensors"
    hint = ("The 4-step Turbo LoRA at strength 1 is what makes this a 4-step, CFG-free model: keep it (without it "
            "the merge wants ~35 steps and CFG 5, which this playground does not do). Alone it is merged into "
            "the checkpoint (fastest); any other selection is a model load. Add any number of LoRAs beside it; "
            + RANK_HINT.format(LORA_RANK) + " With an image the prompt edits it: the result takes the image's "
            "shape at about the selected size's pixel count (1 MP at most), a step takes 2.3x as long, and going "
            "from text-to-image jobs to edits or back is a model load.")
    edits = True

    def __init__(self) -> None:
        super().__init__()
        quant = os.environ.get("QWEN21_DIT", "nvfp4")  # or fp8
        self.dit = M / f"diffusion_models/{self.DITS[quant]}.safetensors"
        self.merged = os.environ.get("QWEN21_WEB_MERGED", "1") != "0" and quant == "nvfp4" and self.MERGED.exists()

    @staticmethod
    def fit(path: Path) -> int:
        """A LoRA's rank if the file names this model's projections, else 0."""
        fits = any(".img_mlp.gate_layer." in k or ".img_mlp.gate_up." in k for k in adapters.header(path))
        return adapters.rank(path) if fits and adapters.adapter_kind(path) == "LoRA" else 0

    def loras(self) -> dict:
        ranks = {p.stem: self._header(p, Qwen21.fit) for p in sorted((M / "loras").glob("*.safetensors"))}
        return dict(default=self.TURBO, loras={n: dict(label=f"{n} (rank {r})", ok=True)
                                               for n, r in ranks.items() if isinstance(r, int) and r})

    def spec(self, params: dict) -> dict:
        merged = self.merged and params["loras"] == [[self.TURBO, 1.0]]
        return dict(dit=str(self.MERGED if merged else self.dit), merged=merged,
                    lora_rank=0 if merged else self.LORA_RANK,
                    vae=str(M / "vae/qwen_image_2.1_vae_bf16.safetensors"),
                    te=str(M / "text_encoders/qwen3vl_8b_w4a8.safetensors"),
                    loras=str(M / "loras"), nibble_cache=str(NIBBLES),
                    refs=1 if params.get("image") else 0,  # an edit: the DiT graph with a reference image
                    # tiles from 768² up: the untiled 1024² arena leaves no room for the encoder
                    vae_tile=int(os.environ.get("QWEN21_WEB_VAE_TILE", 48 * 48)))


class H3(Model):
    id, label = "h3", "MiniMax H3 Image"
    worker = ROOT / "max-h3/h3_worker.py"
    steps, max_steps = 2, 4  # 2 is the distilled recipe; 3-4 are the LoRA card's alternative
    side = dict(min=512, max=2048, step=32)
    max_pixels = 2048 * 2048
    sizes = [[None, [[1024, 1024, "1:1"], [1536, 1024, "3:2"], [1024, 1536, "2:3"], [1536, 1536, "1:1"],
                     [2048, 2048, "1:1, native"], [1920, 1088, "~16:9"], [1088, 1920, "~9:16"]]]]
    size = "2048x2048"
    has_loras = False
    hint = ("Steps: 2 is the distilled recipe, 3-4 the LoRA card's alternative. Every size is its own model load, "
            "and the first use of a size compiles the model for it (minutes once, then cached). A new prompt "
            "runs the text tower (cached per prompt on disk). With an image the prompt edits it; call it "
            "<Picture 1>, e.g. \"Replace the car in <Picture 1> with a red tram\". The result takes the image's "
            "shape at about the selected size's pixel count, short side 1024 or more, 1536\u00b2 at most. A new "
            "prompt or image costs about 10 s more than a re-roll (the model leaves the card for the text "
            "tower and comes back), and edits and text-to-image jobs are different model loads.")
    SHIFT = 12.0  # MiniMaxH3SigmaShift: the 2-step pDMD recipe (talos-config-e6rx.10)
    edits = True
    EDIT_SHORT = 1024  # ComfyUI's node gives the DiT a reference with its short edge within 1024 to 2048
    edit_pixels = 1536 * 1536  # 2048² does not fit, by 0.7 GiB: max-h3/README.md, "Memory, and what an edit costs"

    def parse_loras(self, selection: list) -> list[list]:
        return []

    def edit(self, params: dict, image: str, size: tuple[int, int]) -> dict:
        """The output, and with it the reference in the DiT's sequence, takes
        the image's shape at about the pixel count asked for, the short side
        no less than 1024 (MiniMaxH3ImageConditioning's reference scaling;
        ComfyUI's template goes on to 4 MP, which does not fit here). An
        image too long for that at `edit_pixels` gets the pixels instead,
        its short side under 1024."""
        area = min(params["width"] * params["height"], self.edit_pixels)
        ratio = max(size) / min(size)
        short = min(max(math.sqrt(area / ratio), self.EDIT_SHORT), math.sqrt(self.edit_pixels / ratio))
        w, h = (max(32, round(side * short / min(size) / 32) * 32) for side in size)
        return params | dict(image=image, width=w, height=h)

    def spec(self, params: dict) -> dict:
        paths = dict(dit=M / "diffusion_models/minimax_h3_image_pdmd2_nvfp4_gridsr.safetensors",
                     te=M / "text_encoders/qwen3vl_32b_minimax_h3_nvfp4_awq.safetensors",
                     vae=M / "vae/minimax_h3_image_vae_fp16.safetensors")
        return dict(paths={k: str(v) for k, v in paths.items()}, width=params["width"], height=params["height"],
                    ref=bool(params.get("image")),  # an edit: the DiT graph with a reference of the output's size
                    shift=self.SHIFT, attn="int8", nibble_cache=str(NIBBLES),
                    cache=str(AI / "cache/h3-cond"),  # prompt conditionings (.npy, ~0.5 MB each)
                    # % of the free GPU memory for MAX's pool: 13.5 GiB beside the desktop, where MAX's own
                    # default (90%) is 12.75 (max-h3/README.md, "Playground")
                    pool_percent=int(os.environ.get("H3_WEB_POOL", 95)))

    def checkpoint(self, spec: dict) -> str:
        return Path(spec["paths"]["dit"]).stem


def all_models() -> dict[str, Model]:
    """Every model, in the page's order; a merged Krea 2 checkpoint is one
    (read at start: a new one needs a restart)."""
    krea2 = Krea2()
    krea2.merges = Krea2Merged.found()
    return {m.id: m for m in (krea2, *krea2.merges, Qwen21(), H3())}
