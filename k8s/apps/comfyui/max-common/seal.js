// Sealing to a user's key, the browser's half (sealed.py is the server's, and has the format).
//
// The key is an X25519 pair derived from a wallet signature of MESSAGE: the same wallet signs the same
// bytes every time (RFC 6979; true of MetaMask's own accounts and of hardware wallets, not of contract
// or MPC wallets), so the signature is the secret and nothing has to be stored. MESSAGE and the two HKDF
// labels are therefore frozen: another byte in any of them is another key, and what was sealed to the
// old one stays shut.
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
  async function hkdf(ikm, salt, info) {
    const k = await S.importKey('raw', ikm, 'HKDF', false, ['deriveBits']);
    return new Uint8Array(await S.deriveBits({name: 'HKDF', hash: 'SHA-256', salt, info}, k, 256));
  }
  const x25519 = (bytes, format, extractable) =>
    S.importKey(format, bytes, {name: 'X25519'}, extractable, format === 'raw' ? [] : ['deriveBits']);
  async function shared(priv, pub) {
    return new Uint8Array(await S.deriveBits({name: 'X25519', public: await x25519(pub, 'raw', true)}, priv, 256));
  }
  const aes = async (secret, ephemeral, pub, use) =>
    S.importKey('raw', await hkdf(secret, cat(ephemeral, pub), INFO), 'AES-GCM', false, [use]);

  // The message as personal_sign takes it.
  const messageHex = () => '0x' + hex(te.encode(MESSAGE));

  // signature: personal_sign's "0x" r | s | v. Only r | s is used: wallets differ in how they write v.
  // -> {priv: a CryptoKey that cannot be exported, pub: 32 bytes}
  async function keyFromSignature(signature) {
    const rs = unhex(signature.replace(/^0x/, '')).subarray(0, 64);
    if (rs.length !== 64) throw new Error('not a signature');
    const pkcs8 = cat(PKCS8, await hkdf(rs, te.encode('max-playground'), te.encode('x25519 v1')));
    const jwk = await S.exportKey('jwk', await x25519(pkcs8, 'pkcs8', true));  // the public half is its "x"
    return {priv: await x25519(pkcs8, 'pkcs8', false), pub: unb64(jwk.x)};
  }

  async function seal(pub, data) {
    const e = await S.generateKey({name: 'X25519'}, true, ['deriveBits']);
    const ephemeral = new Uint8Array(await S.exportKey('raw', e.publicKey));
    const nonce = crypto.getRandomValues(new Uint8Array(12));
    const key = await aes(await shared(e.privateKey, pub), ephemeral, pub, 'encrypt');
    return cat(MAGIC, ephemeral, nonce,
      new Uint8Array(await S.encrypt({name: 'AES-GCM', iv: nonce, additionalData: MAGIC}, key, data)));
  }

  // key: what keyFromSignature returned. Throws when the blob is not sealed to it.
  async function unseal(key, blob) {
    blob = new Uint8Array(blob);
    if (blob.length < 64 || hex(blob.subarray(0, 4)) !== hex(MAGIC)) throw new Error('not sealed');
    const ephemeral = blob.subarray(4, 36), nonce = blob.subarray(36, 48);
    const k = await aes(await shared(key.priv, ephemeral), ephemeral, key.pub, 'decrypt');
    return new Uint8Array(await S.decrypt({name: 'AES-GCM', iv: nonce, additionalData: MAGIC}, k, blob.subarray(48)));
  }

  return {MESSAGE, messageHex, keyFromSignature, seal, unseal, hex, b64, unb64};
})();
