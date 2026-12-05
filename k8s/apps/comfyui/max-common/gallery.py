"""A model's images on disk, for the playground (playground.py has one
Gallery per model, models.py says where): listing, file lookup, delete, tags.

An image is `<name>.png` with its settings in a sidecar `<name>.png.json`.
`out` is where the model's images are written; `read` are further folders shown,
searched recursively (a tomb that is only readable while unsealed; a sealed
one is skipped). A gallery entry's `file` token is the plain name for `out`
and `@<n>/<path>` for the n-th `read` folder; `path()` turns a token back
into a file and never leaves its folder.

Tags live in the sidecar (`"tags": [...]`), so they travel with the image,
and a tag on a vault image stays inside the tomb. Tagging is the one write
into a `read` folder; delete is `out`-only.
"""
from __future__ import annotations

import json
import os
from pathlib import Path

from PIL import Image

MAX_TAGS, MAX_TAG_LEN = 32, 40


def normalize_tags(tags) -> list[str]:
    """A list or a comma-separated string -> trimmed, whitespace collapsed,
    no empties, at most MAX_TAG_LEN characters, deduplicated ignoring case
    (first spelling wins), at most MAX_TAGS, in the given order."""
    if isinstance(tags, str):
        tags = tags.split(",")
    out, seen = [], set()
    for t in tags or ():
        t = " ".join(str(t).replace(",", " ").split())[:MAX_TAG_LEN]
        if t and t.lower() not in seen:
            seen.add(t.lower())
            out.append(t)
    return out[:MAX_TAGS]


def _created_ms(png: Path) -> int:
    """The playgrounds name files <unix ms>_<seed>.png; anything else sorts by mtime."""
    head = png.name.split("_", 1)[0]
    return int(head) if head.isdigit() and len(head) >= 12 else int(png.stat().st_mtime * 1000)


def _sidecar(png: Path) -> Path:
    return png.with_name(png.name + ".json")


class Gallery:
    def __init__(self, out: Path, read: list[Path] = ()) -> None:
        self.out, self.read = Path(out), [Path(p) for p in read]

    def list(self) -> list[dict]:
        """Every image's metadata, newest first, with `file`, `created`,
        `source` ("vault" for read folders, else None) and `tags`."""
        found = [(png, png.name) for png in self.out.glob("*.png")]
        for i, root in enumerate(self.read, 1):
            try:
                found += [(png, f"@{i}/{png.relative_to(root).as_posix()}") for png in root.rglob("*.png")]
            except OSError:  # sealed tomb (root-owned mount point), missing folder
                continue
        metas = []
        for png, token in found:
            try:
                side = _sidecar(png)
                meta = json.loads(side.read_text()) if side.exists() else {}
                if "width" not in meta:  # no sidecar, or one holding only tags
                    with Image.open(png) as im:
                        meta = dict(prompt=f"({png.name}, no metadata)", seed=None, steps=None,
                                    width=im.width, height=im.height, loras=[], nometa=True) | meta
                meta.update(file=token, created=_created_ms(png), source="vault" if token[0] == "@" else None,
                            tags=normalize_tags(meta.get("tags")))
                metas.append(meta)
            except (OSError, ValueError) as e:
                print(f"  gallery: skipping {png}: {e}", flush=True)
        return sorted(metas, key=lambda m: m["created"], reverse=True)

    def path(self, token: str) -> Path | None:
        """A gallery file token -> the PNG on disk, None if it is not one."""
        if token.startswith("@"):
            index, _, rel = token[1:].partition("/")
            if not index.isdigit() or not 1 <= int(index) <= len(self.read):
                return None
            root = self.read[int(index) - 1].resolve()
            f = (root / rel).resolve()
            if not f.is_relative_to(root):
                return None
        else:
            f = self.out / Path(token).name
        try:
            return f if f.suffix == ".png" and f.is_file() else None
        except OSError:  # a sealed tomb
            return None

    def delete(self, name: str) -> str:
        """Move one of `out`'s own images and its sidecar to out/trash
        (recoverable; empty it by hand). Read folders are never touched."""
        if not name or name != Path(name).name or not name.endswith(".png"):
            raise ValueError(f"not an image of this playground: {name!r}")
        png = self.out / name
        if not png.is_file():
            raise ValueError(f"no such image: {name}")
        trash = self.out / "trash"
        trash.mkdir(exist_ok=True)
        for f in (png, _sidecar(png)):
            if f.exists():
                f.rename(trash / f.name)
        return name

    def set_tags(self, token: str, tags) -> list[str]:
        """Replace an image's tags (any gallery token); returns them normalized.
        The sidecar is rewritten atomically; one is created for an image
        that has none."""
        png = self.path(token)
        if png is None:
            raise ValueError(f"no such image: {token!r}")
        side = _sidecar(png)
        meta = json.loads(side.read_text()) if side.exists() else {}
        meta["tags"] = normalize_tags(tags)
        tmp = side.with_name(side.name + ".tmp")
        tmp.write_text(json.dumps(meta))
        os.replace(tmp, side)
        return meta["tags"]
