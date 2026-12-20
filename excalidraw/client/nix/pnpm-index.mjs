// pnpm 11 keeps its store index in SQLite (v11/index.db): one row per
// package, key -> a msgpack blob that lists the package's files and, per
// file, `checkedAt` — the millisecond the file was written. Neither the
// page layout nor those stamps repeat between two fetches, so a store
// cannot be a fixed-output derivation as pnpm leaves it. This turns the
// index into text that does repeat, and back:
//
//   node pnpm-index.mjs dump index.db > index.jsonl   ["key","base64"] per row,
//                                                     by key, stamps zeroed
//   node pnpm-index.mjs load index.db < index.jsonl   a fresh index.db
//
// A zero stamp means "never verified", which is what a file in a fresh
// store is. The blob is walked token by token (msgpack is self-delimiting,
// and msgpackr's records are ordinary tokens at that level); the only
// float64s in it are the stamps, and a row without one, or with a float64
// that is not a plausible time, fails the dump rather than passing through.
import { DatabaseSync } from "node:sqlite";
import { readFileSync } from "node:fs";

const SCHEMA =
  "CREATE TABLE package_index (key TEXT PRIMARY KEY, data BLOB NOT NULL) WITHOUT ROWID";

// [header bytes, payload length] of the token at `i`; containers count as
// a header only, their members are the tokens that follow.
const token = (b, i) => {
  const t = b[i];
  if (t <= 0x7f || t >= 0xe0) return [1, 0]; // fixint
  if (t <= 0x9f) return [1, 0]; // fixmap, fixarray
  if (t <= 0xbf) return [1, t & 0x1f]; // fixstr
  switch (t) {
    case 0xc0: case 0xc2: case 0xc3: return [1, 0]; // nil, false, true
    case 0xc4: case 0xd9: return [2, b[i + 1]]; // bin8, str8
    case 0xc5: case 0xda: return [3, b.readUInt16BE(i + 1)]; // bin16, str16
    case 0xc6: case 0xdb: return [5, b.readUInt32BE(i + 1)]; // bin32, str32
    case 0xc7: return [3, b[i + 1]]; // ext8
    case 0xc8: return [4, b.readUInt16BE(i + 1)]; // ext16
    case 0xc9: return [6, b.readUInt32BE(i + 1)]; // ext32
    case 0xca: return [1, 4]; // float32
    case 0xcb: return [1, 8]; // float64
    case 0xcc: case 0xd0: return [1, 1]; // uint8, int8
    case 0xcd: case 0xd1: return [1, 2];
    case 0xce: case 0xd2: return [1, 4];
    case 0xcf: case 0xd3: return [1, 8];
    case 0xd4: return [2, 1]; // fixext 1..16
    case 0xd5: return [2, 2];
    case 0xd6: return [2, 4];
    case 0xd7: return [2, 8];
    case 0xd8: return [2, 16];
    case 0xdc: case 0xde: return [3, 0]; // array16, map16
    case 0xdd: case 0xdf: return [5, 0]; // array32, map32
  }
  throw new Error(`msgpack: unknown token 0x${t.toString(16)} at ${i}`);
};

const unstamp = (key, data) => {
  const b = Buffer.from(data);
  let stamps = 0;
  for (let i = 0; i < b.length; ) {
    const [head, len] = token(b, i);
    if (b[i] === 0xcb) {
      const v = b.readDoubleBE(i + 1);
      // 2001 .. 2286, in milliseconds
      if (!(v > 1e12 && v < 1e13)) throw new Error(`${key}: float64 ${v} is not a time`);
      b.fill(0, i + 1, i + 9);
      stamps++;
    }
    i += head + len;
    if (i > b.length) throw new Error(`${key}: msgpack runs past the end`);
  }
  if (!stamps) throw new Error(`${key}: no checkedAt stamp found — has pnpm's index format changed?`);
  return b;
};

const [cmd, file] = process.argv.slice(2);
if (cmd === "dump") {
  const db = new DatabaseSync(file, { readOnly: true });
  const rows = db.prepare("SELECT key, data FROM package_index").all();
  rows.sort((a, b) => (a.key < b.key ? -1 : a.key > b.key ? 1 : 0));
  for (const { key, data } of rows) {
    process.stdout.write(`${JSON.stringify([key, unstamp(key, data).toString("base64")])}\n`);
  }
} else if (cmd === "load") {
  const db = new DatabaseSync(file);
  db.exec(SCHEMA);
  const put = db.prepare("INSERT INTO package_index (key, data) VALUES (?, ?)");
  db.exec("BEGIN");
  for (const line of readFileSync(0, "utf8").split("\n")) {
    if (!line) continue;
    const [key, data] = JSON.parse(line);
    put.run(key, Buffer.from(data, "base64"));
  }
  db.exec("COMMIT");
  db.close();
} else {
  console.error("usage: pnpm-index.mjs dump|load <index.db>");
  process.exit(2);
}
