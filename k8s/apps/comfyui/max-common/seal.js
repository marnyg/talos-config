// Sealing to a user's key, the browser's half (sealed.py is the server's, and has the format).
//
// The key is an X25519 pair derived from a wallet signature of MESSAGE: the same wallet signs the same
// bytes every time (RFC 6979; true of MetaMask's own accounts and of hardware wallets, not of contract
// or MPC wallets), so the signature is the secret and nothing has to be stored. MESSAGE and the two HKDF
// labels are therefore frozen: another byte in any of them is another key, and what was sealed to the
// old one stays shut.
//
// The primitives are WebCrypto's where the browser has it. It has it only in a secure context (https,
// or http on localhost): on plain http, which is how the page arrives over the mesh and in a wallet
// app's own browser, crypto.subtle is not there, and the same primitives come from seal-soft.js (the
// noble libraries, bundled; loaded on first use). Both give the same key for the same signature and read
// each other's blobs. Without WebCrypto a private key is its 32 bytes, not a CryptoKey that cannot be
// exported.
//
// A classic script: the page loads it as /seal.js, test_playground.mjs runs it in node.
'use strict';
const Seal = (() => {
  const S = crypto.subtle, te = new TextEncoder();
  const MESSAGE = 'MAX playground: unlock my images\n\n' +
    'Signing this gives this page the key to the images you make here. Sign it only on the playground ' +
    'itself: any other site that gets this signature can read them.\n\nKey: v1';
  const MAGIC = te.encode('MXP1'), INFO = te.encode('max-playground seal v1');
  const PKCS8 = unhex('302e020100300506032b656e04220420');  // an X25519 private key's PKCS#8 head; its 32 bytes follow

  function hex(b) { return [...b].map(x => x.toString(16).padStart(2, '0')).join('') }
  function unhex(s) { return new Uint8Array((s.match(/../g) || []).map(x => parseInt(x, 16))) }
  function b64(b) { let s = ''; for (const x of b) s += String.fromCharCode(x); return btoa(s) }
  function unb64(s) { return Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0)) }
  function cat(...parts) {
    const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
    let at = 0;
    for (const p of parts) { out.set(p, at); at += p.length }
    return out;
  }

  let loading = null;
  const soft = () => loading ||= globalThis.SealSoft ? Promise.resolve(globalThis.SealSoft) : new Promise((ok, no) => {
    const s = document.createElement('script');
    s.src = '/seal-soft.js';
    s.onload = () => ok(globalThis.SealSoft);
    s.onerror = () => { loading = null; no(new Error('seal-soft.js did not load')) };
    document.head.append(s);
  });

  async function hkdf(ikm, salt, info) {
    if (!S) { const n = await soft(); return n.hkdf(n.sha256, ikm, salt, info, 32) }
    const k = await S.importKey('raw', ikm, 'HKDF', false, ['deriveBits']);
    return new Uint8Array(await S.deriveBits({name: 'HKDF', hash: 'SHA-256', salt, info}, k, 256));
  }
  // 32 bytes -> the X25519 pair they are the private key of: {priv, pub}
  async function pair(secret) {
    if (!S) return {priv: secret, pub: (await soft()).x25519.getPublicKey(secret)};
    const pkcs8 = cat(PKCS8, secret), alg = {name: 'X25519'};
    const jwk = await S.exportKey('jwk', await S.importKey('pkcs8', pkcs8, alg, true, ['deriveBits']));  // the public half is its "x"
    return {priv: await S.importKey('pkcs8', pkcs8, alg, false, ['deriveBits']), pub: unb64(jwk.x)};
  }
  async function shared(priv, pub) {
    if (priv instanceof Uint8Array) return (await soft()).x25519.getSharedSecret(priv, pub);
    const theirs = await S.importKey('raw', pub, {name: 'X25519'}, true, []);
    return new Uint8Array(await S.deriveBits({name: 'X25519', public: theirs}, priv, 256));
  }
  // AES-256-GCM under the key of one blob: `secret` is X25519(ephemeral, pub) from either side
  async function aes(open, secret, ephemeral, pub, nonce, data) {
    const key = await hkdf(secret, cat(ephemeral, pub), INFO);
    if (!S) { const c = (await soft()).gcm(key, nonce, MAGIC); return open ? c.decrypt(data) : c.encrypt(data) }
    const k = await S.importKey('raw', key, 'AES-GCM', false, [open ? 'decrypt' : 'encrypt']);
    return new Uint8Array(await S[open ? 'decrypt' : 'encrypt']({name: 'AES-GCM', iv: nonce, additionalData: MAGIC}, k, data));
  }

  // The message as personal_sign takes it.
  const messageHex = () => '0x' + hex(te.encode(MESSAGE));

  // signature: personal_sign's "0x" r | s | v. Only r | s is used: wallets differ in how they write v.
  // -> {priv, pub: 32 bytes}; priv is a CryptoKey that cannot be exported, or without WebCrypto its 32 bytes
  async function keyFromSignature(signature) {
    const rs = unhex(signature.replace(/^0x/, '')).subarray(0, 64);
    if (rs.length !== 64) throw new Error('not a signature');
    return pair(await hkdf(rs, te.encode('max-playground'), te.encode('x25519 v1')));
  }

  async function seal(pub, data) {
    const e = await pair(crypto.getRandomValues(new Uint8Array(32)));
    const nonce = crypto.getRandomValues(new Uint8Array(12));
    return cat(MAGIC, e.pub, nonce, await aes(false, await shared(e.priv, pub), e.pub, pub, nonce, data));
  }

  // key: what keyFromSignature returned. Throws when the blob is not sealed to it.
  async function unseal(key, blob) {
    blob = new Uint8Array(blob);
    if (blob.length < 64 || hex(blob.subarray(0, 4)) !== hex(MAGIC)) throw new Error('not sealed');
    const ephemeral = blob.subarray(4, 36);
    return aes(true, await shared(key.priv, ephemeral), ephemeral, key.pub, blob.subarray(36, 48), blob.subarray(48));
  }

  return {MESSAGE, messageHex, keyFromSignature, seal, unseal, hex, b64, unb64, webcrypto: !!S};
})();
