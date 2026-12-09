#!/usr/bin/env node
// The playground's server and seal.js (with WebCrypto and without) against each other, without a GPU, a wallet
// or a browser:
// test_playground_stub.py is the server with a model that paints a colour, and "signatures" here are
// made-up bytes. What the page does with all of this (playground.html) is not covered.
//
//     node test_playground.mjs
import assert from 'node:assert/strict';
import {spawn} from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import vm from 'node:vm';

const here = import.meta.dirname;
const source = fs.readFileSync(path.join(here, 'seal.js'), 'utf8') + '\nreturn Seal';
const Seal = new Function(source)();
// seal.js as it runs where there is no WebCrypto: crypto without `subtle`, and seal-soft.js loaded
vm.runInThisContext(fs.readFileSync(path.join(here, 'seal-soft.js'), 'utf8'));
const Soft = new Function('crypto', source)({getRandomValues: a => crypto.getRandomValues(a)});
const text = b => new TextDecoder().decode(b), bytes = s => new TextEncoder().encode(s);
const PNG = '89504e470d0a1a0a';

const port = await new Promise(ok => { const s = net.createServer().listen(0, '127.0.0.1', () => { const p = s.address().port; s.close(() => ok(p)) }) });
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'playground-test-'));
const out = path.join(dir, 'out'), tmp = path.join(dir, 'tmp');
fs.mkdirSync(tmp);
const server = spawn(path.join(here, 'run.sh'), ['test_playground_stub.py'], {cwd: here, stdio: ['ignore', 'pipe', 'pipe'],
  env: {...process.env, PORT: String(port), PLAYGROUND_OUT: out, PLAYGROUND_TMP: tmp}});
let log = '';
server.stdout.on('data', d => log += d); server.stderr.on('data', d => log += d);
const url = p => `http://127.0.0.1:${port}${p}`;
const sleep = ms => new Promise(ok => setTimeout(ok, ms));
async function until(what, f, seconds = 20) {
  for (const end = Date.now() + seconds * 1000; Date.now() < end; await sleep(50)) { const v = await f(); if (v) return v }
  throw new Error(`timed out: ${what}\n${log}`);
}
const files = d => fs.readdirSync(d, {recursive: true, withFileTypes: true}).filter(e => e.isFile()).map(e => path.join(e.parentPath, e.name));

class User {
  static async of(byte, S = Seal) { const u = new User(); u.S = S; u.key = await S.keyFromSignature('0x' + byte.repeat(64) + '1b'); return u }
  async login() {
    const r = await (await fetch(url('/login'), {method: 'POST', body: JSON.stringify({key: Seal.hex(this.key.pub)})})).json();
    this.token = text(await this.S.unseal(this.key, Seal.unb64(r.sealed)));
  }
  raw(p, body) {
    return fetch(url(p), {method: body === undefined ? 'GET' : 'POST', headers: {Authorization: 'Bearer ' + this.token},
      body: body === undefined ? undefined : JSON.stringify(body)});
  }
  async api(p, body) { return (await this.raw(p, body)).json() }
  async open(blob) { return JSON.parse(text(await this.S.unseal(this.key, typeof blob === 'string' ? Seal.unb64(blob) : blob))) }
  async image(p) { const r = await this.raw(p); assert.equal(r.status, 200, p); return this.S.unseal(this.key, await r.arrayBuffer()) }
  async list() { return Promise.all((await this.api('/list')).map(async e => ({...e, meta: await this.open(e.sealed)}))) }
  job(id) { return until(`job ${id} to end`, async () => (await this.api('/queue')).jobs.find(j => j.id === id && j.sealed)) }
  async run(req) {  // one job, to its end: the queue's entry, with what it left opened
    const r = await this.api('/generate', {model: 'stub', seed: 7, width: 256, height: 256, steps: 1, ...req});
    assert.ok(r.jobs, JSON.stringify(r));
    const j = await this.job(r.jobs[0]);
    return {...j, left: await this.open(j.sealed)};
  }
}

try {
  await until('the server', () => log.includes('ready on'));
  const a = await User.of('aa'), b = await User.of('bb');

  // ---- sessions
  assert.equal((await fetch(url('/models'))).status, 200);
  for (const p of ['/list', '/queue', '/loras?model=stub', '/out/1700000000000_1.png'])
    assert.equal((await fetch(url(p))).status, 401, p);
  assert.equal((await fetch(url('/generate'), {method: 'POST', body: '{}'})).status, 401);
  assert.equal((await fetch(url('/login'), {method: 'POST', body: JSON.stringify({key: 'zz'})})).status, 400);
  assert.equal((await fetch(url('/login'), {method: 'POST', body: JSON.stringify({key: '00'.repeat(32)})})).status, 400);
  await a.login(); await b.login();
  // naming someone else's key gets a token one cannot open
  const forA = await (await fetch(url('/login'), {method: 'POST', body: JSON.stringify({key: Seal.hex(a.key.pub)})})).json();
  await assert.rejects(Seal.unseal(b.key, Seal.unb64(forA.sealed)));

  // ---- a job: its user opens what it left, the disk has nothing in the clear
  const fox = await a.run({prompt: 'a secret fox', tags: 'x,  y , X'});
  assert.equal(fox.status, 'done');
  assert.equal(fox.params, undefined);
  assert.deepEqual([fox.left.prompt, fox.left.tags, fox.left.file, fox.left.model], ['a secret fox', ['x', 'y'], fox.file, 'stub']);
  let list = await a.list();
  assert.deepEqual(list.map(e => [e.file, e.failed, e.meta.prompt]), [[fox.file, false, 'a secret fox']]);
  const png = await a.image('/out/' + fox.file);
  assert.equal(Seal.hex(png.subarray(0, 8)), PNG);
  assert.deepEqual(files(tmp), [], 'nothing stays in TMP after a job');
  for (const f of files(out)) {
    assert.ok(f.endsWith('.mxp'), f);
    const data = fs.readFileSync(f);
    assert.ok(!data.includes('secret fox') && !data.includes(Buffer.from(PNG, 'hex')), f);
  }
  assert.ok(!log.includes('secret fox'), 'the prompt is not in the server\'s log');

  // ---- without WebCrypto (plain http that is not localhost): the same key from the same signature, the same blobs
  assert.deepEqual([Seal.webcrypto, Soft.webcrypto], [true, false]);
  const plain = await User.of('aa', Soft);
  assert.equal(Seal.hex(plain.key.pub), Seal.hex(a.key.pub));
  assert.ok(plain.key.priv instanceof Uint8Array);
  await plain.login();
  assert.deepEqual((await plain.list()).map(e => e.meta.prompt), ['a secret fox']);
  assert.equal(Seal.hex((await plain.image('/out/' + fox.file)).subarray(0, 8)), PNG);
  assert.equal(text(await Seal.unseal(a.key, await Soft.seal(a.key.pub, bytes('soft to webcrypto')))), 'soft to webcrypto');
  assert.equal(text(await Soft.unseal(plain.key, await Seal.seal(a.key.pub, bytes('webcrypto to soft')))), 'webcrypto to soft');
  await assert.rejects(Soft.unseal(plain.key, await Seal.seal(b.key.pub, bytes('not for this key'))));

  // ---- someone else: not the list, not the file, not the settings
  assert.deepEqual(await b.list(), []);
  assert.equal((await b.raw('/out/' + fox.file)).status, 404);
  assert.equal((await b.raw('/delete', {file: fox.file})).status, 400);
  await assert.rejects(b.open(list[0].sealed));

  // ---- the queue: someone else's job is a place in it
  const slow = (await a.api('/generate', {model: 'stub', prompt: 'slow', seed: 1, width: 256, height: 256})).jobs[0];
  const waiting = (await a.api('/generate', {model: 'stub', prompt: 'a waiting heron', seed: 2, width: 256, height: 256})).jobs[0];
  const seenByB = await until('b to see the running job', async () => (await b.api('/queue')).jobs.find(j => j.id === slow && j.status === 'running'));
  assert.deepEqual(seenByB, {id: slow, status: 'running', model: 'stub'});
  assert.ok(!JSON.stringify(await b.api('/queue')).includes('heron'));
  assert.equal((await a.api('/queue')).jobs.find(j => j.id === waiting).params.prompt, 'a waiting heron');
  assert.deepEqual(await b.api('/cancel', {}), {cancelled: 0});
  assert.deepEqual(await a.api('/cancel', {id: waiting}), {cancelled: 1});  // queued: gone at once, its settings sealed
  const gone = (await a.api('/queue')).jobs.find(j => j.id === waiting);
  assert.deepEqual([gone.status, gone.params, (await a.open(gone.sealed)).prompt], ['cancelled', undefined, 'a waiting heron']);
  assert.deepEqual(await a.api('/cancel', {id: slow}), {cancelled: 1});  // running: at its next progress report
  assert.equal((await a.job(slow)).status, 'cancelled');
  assert.equal((await b.api('/queue')).jobs.length, 0, 'an ended job of someone else is not listed');

  // ---- tags: the page seals the settings again
  const tagged = await Seal.seal(a.key.pub, bytes(JSON.stringify({...fox.left, tags: ['kept']})));
  assert.equal((await b.raw('/meta', {file: fox.file, sealed: Seal.b64(tagged)})).status, 400);
  assert.equal((await a.raw('/meta', {file: fox.file, sealed: Seal.b64(bytes('{"tags": []}'))})).status, 400, 'not sealed');
  assert.deepEqual(await a.api('/meta', {file: fox.file, sealed: Seal.b64(tagged)}), {});
  assert.deepEqual((await a.list())[0].meta.tags, ['kept']);

  // ---- an edit: the reference reaches the process, is kept sealed, and leaves TMP
  const data = 'data:image/png;base64,' + Buffer.from(png).toString('base64');
  const edit = await a.run({prompt: 'make it snow', image: data});
  assert.equal(edit.status, 'done', JSON.stringify(edit.left));
  assert.match(edit.left.image, /^inputs\/[0-9a-f]{16}\.png$/);
  const stored = await a.image('/in/' + edit.left.image.slice(7));
  assert.equal(Seal.hex(stored.subarray(0, 8)), PNG);
  assert.equal((await b.raw('/in/' + edit.left.image.slice(7))).status, 404);
  // the stored reference, sent back as the page does for "reuse": the same picture, so the same name
  const again = await a.run({prompt: 'make it rain', image: 'data:image/png;base64,' + Buffer.from(stored).toString('base64')});
  assert.equal(again.left.image, edit.left.image);
  assert.equal((await a.api('/generate', {model: 'stub', prompt: 'x', image: fox.file})).error, 'an image comes with the request, as a data: URL');
  assert.deepEqual(files(tmp), []);

  // ---- a failed job: listed, retried, replaced
  const bad = await a.run({prompt: 'fail', seed: 3});
  assert.deepEqual([bad.status, bad.left.error, bad.left.prompt], ['error', 'the stub fails on request', 'fail']);
  assert.deepEqual((await a.list()).filter(e => e.failed).map(e => e.file), [bad.file]);
  await a.run({prompt: 'works now', seed: 3, retry: bad.file});
  list = await a.list();
  assert.deepEqual(list.filter(e => e.failed), []);
  assert.equal(list.length, 4);

  // ---- delete: to the user's trash
  assert.deepEqual(await a.api('/delete', {file: fox.file}), {deleted: fox.file});
  assert.equal((await a.list()).length, 3);
  assert.equal((await a.raw('/out/' + fox.file)).status, 404);
  assert.equal(files(out).filter(f => f.includes(`${path.sep}trash${path.sep}`)).length, 3);  // fox's two, the failed job's one

  // ---- nothing in the clear anywhere, and one folder per user that has made something
  for (const f of files(out)) assert.ok(f.endsWith('.mxp'), f);
  assert.equal(fs.readdirSync(path.join(out, 'users')).length, 1);
  for (const word of ['secret fox', 'heron', 'snow']) assert.ok(!log.includes(word), word);
  console.log('ok');
} catch (e) {
  console.error(log);
  throw e;
} finally {
  server.kill();
  await new Promise(ok => server.on('exit', ok));
  assert.deepEqual(fs.readdirSync(tmp), [], 'the server removes its TMP');
  fs.rmSync(dir, {recursive: true});
}
