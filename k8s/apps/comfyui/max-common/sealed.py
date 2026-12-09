"""Sealing to a user's key: what the playground keeps for a user, only that
user can open.

A user is an X25519 public key. The private half is derived in the browser
from a wallet signature (seal.js) and never reaches the server, so the
server seals and cannot unseal. seal(pub, data) is

    "MXP1" | ephemeral public key (32) | nonce (12) | AES-256-GCM(data)

with the AES key HKDF-SHA256(X25519(ephemeral, pub), salt = ephemeral
public key | pub, info = "max-playground seal v1") and "MXP1" as the
associated data. seal.js writes and reads the same.
"""
import hashlib
import os

from cryptography.hazmat.primitives import hashes
from cryptography.hazmat.primitives.asymmetric.x25519 import X25519PrivateKey, X25519PublicKey
from cryptography.hazmat.primitives.ciphers.aead import AESGCM
from cryptography.hazmat.primitives.kdf.hkdf import HKDF
from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat

MAGIC = b"MXP1"
INFO = b"max-playground seal v1"


def seal(pub: bytes, data: bytes) -> bytes:
    """ValueError for a `pub` that is no X25519 public key."""
    ephemeral = X25519PrivateKey.generate()
    mine = ephemeral.public_key().public_bytes(Encoding.Raw, PublicFormat.Raw)
    shared = ephemeral.exchange(X25519PublicKey.from_public_bytes(pub))
    key = HKDF(hashes.SHA256(), 32, salt=mine + pub, info=INFO).derive(shared)
    nonce = os.urandom(12)
    return MAGIC + mine + nonce + AESGCM(key).encrypt(nonce, data, MAGIC)


def uid(pub: bytes) -> str:
    """A user's folder name: says nothing about the key to who reads the disk."""
    return hashlib.sha256(b"max-playground user" + pub).hexdigest()[:32]
