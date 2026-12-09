"""The playground's images on disk: per user, and sealed.

Everything of a user is under `out/users/<uid>/` and was sealed to the
user's key (sealed.py) before it got here; this module stores, lists and
moves blobs it cannot read.

    <name>.png.mxp         an image
    <name>.png.json.mxp    its settings: the JSON, with the tags in it
    inputs/<id>.png.mxp    the reference images of the user's edits
    trash/                 what the user deleted (recoverable; empty it by hand)

An entry is its settings; the page opens them. A job that failed leaves
its settings alone (with `error` in them, which only the page sees): no
image beside them is what says so here. It is listed like an image, so the
prompt is kept and the job can be queued again, and it can be tagged and
deleted. Tags are in the settings, so the page changes them: it seals the
JSON again and `set_meta` replaces the blob.
"""
from __future__ import annotations

import os
import re
from pathlib import Path

import sealed

MAX_TAGS, MAX_TAG_LEN = 32, 40
MAX_META = 64 << 10  # bytes of sealed settings the page may store for an entry
EXT = ".mxp"
NAME = re.compile(r"[0-9]{12,}_[0-9]+\.png")  # the playground's <unix ms>_<seed>.png
INPUT = re.compile(r"[0-9a-f]{16}\.png")


def normalize_tags(tags) -> list[str]:
    """A list or a comma-separated string -> trimmed, whitespace collapsed,
    no empties, at most MAX_TAG_LEN characters, deduplicated ignoring case
    (first spelling wins), at most MAX_TAGS, in the given order. The page's
    `tidy` does the same to the tags it seals."""
    if isinstance(tags, str):
        tags = tags.split(",")
    out, seen = [], set()
    for t in tags or ():
        t = " ".join(str(t).replace(",", " ").split())[:MAX_TAG_LEN]
        if t and t.lower() not in seen:
            seen.add(t.lower())
            out.append(t)
    return out[:MAX_TAGS]


def _write(path: Path, blob: bytes) -> None:
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    tmp = path.with_name(path.name + ".tmp")
    tmp.write_bytes(blob)
    os.replace(tmp, path)


def _read(path: Path) -> bytes | None:
    try:
        return path.read_bytes()
    except OSError:
        return None


class Gallery:
    def __init__(self, out: Path) -> None:
        self.root = Path(out) / "users"

    def _png(self, uid: str, name: str) -> Path:
        """Where the image `name` of `uid` is, or would be."""
        if not NAME.fullmatch(name):
            raise ValueError(f"not an image of this playground: {name!r}")
        return self.root / uid / (name + EXT)

    @staticmethod
    def _meta(png: Path) -> Path:
        return png.with_name(png.name[:-len(EXT)] + ".json" + EXT)

    def list(self, uid: str) -> list[dict]:
        """A user's entries, newest first: `file`, `created` (ms), `failed`
        and `sealed`, the settings as stored."""
        entries = []
        for side in (self.root / uid).glob("*.png.json" + EXT):
            name = side.name[:-len(".json" + EXT)]
            blob = _read(side)
            if NAME.fullmatch(name) and blob is not None:
                entries.append(dict(file=name, created=int(name.split("_", 1)[0]), sealed=blob,
                                    failed=not self._png(uid, name).exists()))
        return sorted(entries, key=lambda e: e["created"], reverse=True)

    def image(self, uid: str, name: str) -> bytes | None:
        return _read(self._png(uid, name)) if NAME.fullmatch(name) else None

    def put(self, uid: str, name: str, meta: bytes, png: bytes | None = None) -> None:
        """A job's settings and, unless it failed, its image; both sealed."""
        path = self._png(uid, name)
        if png is not None:
            _write(path, png)
        _write(self._meta(path), meta)

    def failed(self, uid: str, name: str) -> bool:
        """Whether `name` is a failed job: settings without an image."""
        if not NAME.fullmatch(name):
            return False
        png = self._png(uid, name)
        return not png.exists() and self._meta(png).is_file()

    def set_meta(self, uid: str, name: str, meta: bytes) -> None:
        """Replace an entry's settings with what the page sealed (a tag
        added or removed)."""
        side = self._meta(self._png(uid, name))
        if not side.is_file():
            raise ValueError(f"no such image: {name}")
        if not meta.startswith(sealed.MAGIC) or len(meta) > MAX_META:
            raise ValueError("not sealed settings")
        _write(side, meta)

    def delete(self, uid: str, name: str) -> str:
        """Move an image and its settings, or a failed job's settings, to
        the user's trash."""
        png = self._png(uid, name)
        if not self._meta(png).is_file():
            raise ValueError(f"no such image: {name}")
        trash = png.parent / "trash"
        trash.mkdir(exist_ok=True)
        for f in (png, self._meta(png)):
            if f.exists():
                f.rename(trash / f.name)
        return name

    def input(self, uid: str, name: str) -> bytes | None:
        """An edit's reference image, sealed."""
        return _read(self.root / uid / "inputs" / (name + EXT)) if INPUT.fullmatch(name) else None

    def put_input(self, uid: str, name: str, blob: bytes) -> None:
        if not INPUT.fullmatch(name):
            raise ValueError(f"not an input's name: {name!r}")
        path = self.root / uid / "inputs" / (name + EXT)
        if not path.exists():  # named by content
            _write(path, blob)
