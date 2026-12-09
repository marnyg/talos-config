// What seal.js uses where the browser has no WebCrypto (plain http that is not localhost). seal-soft.js
// is this file bundled, and is what is served; build it again after changing a version here:
//
//     bun add @noble/curves@2.5.0 @noble/hashes@2.5.0 @noble/ciphers@2.5.0
//     bun build seal-soft.entry.js --format=iife --minify --outfile seal-soft.js
//
// and put the header of the old seal-soft.js (versions, licence) back on top.
import {x25519} from '@noble/curves/ed25519.js';
import {hkdf} from '@noble/hashes/hkdf.js';
import {sha256} from '@noble/hashes/sha2.js';
import {gcm} from '@noble/ciphers/aes.js';

globalThis.SealSoft = {x25519, hkdf, sha256, gcm};
