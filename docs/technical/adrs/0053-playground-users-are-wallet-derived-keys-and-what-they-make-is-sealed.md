# ADR-0053: A playground user is a key derived from a wallet signature, and what they make is sealed to it

- Status: Proposed (drafted 2026-12-09 after the owner merged the
  try-out and said to keep it; the text itself is not yet reviewed)
- Date: 2026-12-09
- Related: epic `talos-config-e6rx`; spike `talos-config-e6rx.25`
  (closed), follow-ups `e6rx.26`–`.31`; decision `talos-config-fje` (the
  Provisioner seed is HKDF'd from a wallet signature: the same trade,
  accepted there); invariant 1 (wallet, EOA only), invariant 8
  (plaintext only in memory); goal "every exposed service authenticates
  against the wallet". Code and the user-facing account:
  `k8s/apps/comfyui/max-common/` (`seal.js`, `sealed.py`, `gallery.py`,
  `README.md`, "Users, and what the server keeps of them").

## Context and Problem Statement

The MAX playground (Krea 2, Qwen-Image 2.1, H3 Image behind one page and
one queue) was one person's tool: no users, bound to 127.0.0.1, every
image and its prompt a plain file in one folder, with a tomb for what
should not lie open. The owner wants other people to use it, and asked
whether the wallet in the browser could make an image readable only by
whoever generated it.

Two things had to be decided together: what a *user* is, and what the
server may keep of one.

## Decision Drivers

- Other users, and whoever reads the disk or a backup, must not be able
  to read a user's images, prompts or tags.
- The wallet is already the identity everywhere else in this deployment;
  a second kind of account is a cost.
- No key custody on the server: a key the server holds is a key the
  server (and its operator, and its backups) can use.
- Generation must not need the user present: a queued job finishes with
  the tab closed and the wallet locked.
- One wallet interaction per session at most. A prompt per image is
  unusable for a gallery.
- The server is a stdlib HTTP server beside a GPU process; whatever is
  chosen has to be small.

## Considered Options

### A. A key derived from a wallet signature; the server seals to its public half

The page has the wallet sign one fixed message (`personal_sign`) and
HKDFs the signature into an X25519 key pair. The server gets the public
key, encrypts to it whatever it writes (ephemeral X25519, HKDF,
AES-256-GCM) and cannot decrypt. The browser decrypts.

- Pros: one signature per browser; no custody; jobs finish without the
  user; the same wallet is the same key anywhere, nothing to back up.
- Cons: the signature is a deterministic, phishable secret; only wallets
  that sign deterministically work; the server can do nothing with what
  it stores.

### B. MetaMask's own `eth_getEncryptionPublicKey` / `eth_decrypt`

- Pros: the private key never leaves the wallet.
- Cons: deprecated by MetaMask; a confirmation per decryption; no
  hardware wallets. Wrapping one long-lived key with it to avoid the
  prompts ends at option A with an extra step.

### C. Encryption at rest under a key the server holds (the tomb, an encrypted volume)

- Pros: nothing changes in the page; the server can still list, search
  and thumbnail.
- Cons: does not separate users from each other or from the operator;
  it is what the single-user playground already had.

### D. Wallet login (SIWE) with per-user keys kept by the server

- Pros: per-user access control, server-side features intact.
- Cons: custody. "Only the user can view" becomes "the server promises".

### E. A key from a passkey (WebAuthn PRF) or a passphrase

- Pros: no wallet needed; a passkey's secret is bound to the origin, so
  it is not phishable the way a signature is.
- Cons: a second identity beside the wallet; a passkey is per device or
  per sync account, a passphrase is a passphrase.

## Decision Outcome

Chosen: **A**, because it is the only option that gives per-user
secrecy on disk with no custody and one wallet interaction, with the
identity the deployment already uses.

What that fixes in place:

- **A user is the derived key**, not the address. `/login` takes the
  public key and answers with a session token sealed to it, so a session
  is proof of the private half. The server verifies no signature and
  never learns the address. A user's folder is named by a hash of the
  public key.
- **Everything a job leaves is sealed before it is written**: the image,
  its JSON (prompt, settings, tags) and an edit's reference image. The
  format is `sealed.py`'s (`MXP1`), read and written by `seal.js`.
- **Plaintext lives only in memory**: the queue, and a tmpfs directory
  for the files the GPU process reads and writes, emptied as each job
  ends. A job that has ended is kept as its sealed JSON.
- **The gallery is the page's work**: listing, tags (the page seals the
  JSON again), and the source of an edit or a "reuse" (the page opens it
  and sends it back with the request).
- **The private key stays in the browser** (IndexedDB; not exportable
  where the browser has WebCrypto) until "lock".
- **The signing message and both HKDF labels are frozen.** Another byte
  in any of them is another key for everyone, and what was sealed to the
  old one stays shut. A change needs a version beside the old one and a
  re-seal by each user's page, not an edit.

### Consequences

- The server cannot read what it stores, so nothing server-side can use
  it: no search, no server-made thumbnails (`e6rx.30`), no moderation,
  no repair of a damaged JSON. Whatever the gallery learns to do, the
  page does.
- **The server still sees everything while a job waits and runs.** It
  makes the image. This protects what is stored, not what is computed;
  only running the model inside something the operator cannot read
  would change that.
- The signature is the key: a site that gets the user to sign the same
  message can read their images. The message says so. This is the trade
  decision `fje` accepted for the Provisioner seed; unlike there, a
  rotation here is a re-seal of every file by the user's own page.
- A lost wallet is lost images. There is no other copy of the key and no
  recovery path, on purpose.
- Wallets that do not sign deterministically (contract and MPC wallets)
  cannot be users. That matches invariant 1's "EOA only"; the page asks
  before going on when a wallet's key changed since last time.
- The playground's own login decides *which key*, not *who may come in*:
  any key gets a session and the card (`e6rx.26`). It binds 127.0.0.1.
  Exposed, it would go behind the gateway's gates like every other
  service, and its login would then only be how the page and the server
  agree on a key.
- Left open by this decision: H3's prompt-conditioning cache, which is
  on disk in the clear and shared (`e6rx.27`); fairness and quotas in
  the one queue (`e6rx.29`); the images made before this, which stay
  plain files and are not shown (`e6rx.28`).
- The server needs `cryptography`. The page uses WebCrypto (X25519,
  HKDF, AES-GCM) where there is a secure context, and since 2026-12-09 a
  bundled pure-JavaScript implementation of the same (`seal-soft.js`,
  the noble libraries) where there is not: over the mesh a member's own
  port is plain http, and the wallet app's browser on a phone would not
  trust the device's TLS root (ADR-0033). Same key, same blobs; there
  the private key is kept as bytes a page script could read, not as a
  key that can only be used.

### Confirmation

`node test_playground.mjs` holds the property this was chosen for: two
users against the real server, and after jobs, edits, failures and
deletes no file under the output folder is anything but a sealed blob,
no prompt is in the server's log, the tmpfs is empty, and one user gets
nothing of the other's.

It was the wrong call if stored images turn out to need server-side
work (search, sharing between users, an operator who must be able to
look), if the people invited use wallets that cannot derive a key, or
if a signature-derived key is phished in practice. Sharing an image
with another user is the first feature that will test it: it needs a
key per image wrapped for each reader, which this format does not have.
