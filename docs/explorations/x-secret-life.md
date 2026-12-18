# The wallet seed, followed through its whole life

> Method: follow one datum (the signature over `MasterMessage`, and the master it becomes) from birth to death, stopping at every place a copy exists. Scope: the hub's secrets seed and everything derived from it; the hub identity and the playground key only as contrast. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I picked one value and asked of it, at every step: where is it now, in
what container (wallet, browser, wire, process heap, tmpfs file, disk,
served config), who can read it there, and what ends that copy. I read
every function that touches the master or a value derived from it,
listed every caller (`rg 'hub\.current\(\)|masterderive\.'`), and
followed each output to where it is written or sent.

Three things were run, not only read (details under "How this was
verified"): the derivation tree on a throwaway signature, a probe of
the unseal path with two allowlisted wallets, and a probe of the git
sync's tree pruning. Each settles a claim in this file.

What the method shows well: the full list of places plaintext exists,
the lifetime of each copy, and where the docs describe a copy that the
code does not make (or the reverse).

What it cannot show: anything below the Go runtime. Whether the GC has
left old copies of the master in freed heap, whether fly's VM has swap,
what fly's proxy keeps in memory, what Talos does with a passphrase
after it reads its config. Those are listed as open questions, not
claims. It is also a bad method for the identity plane: the hubkey's
authority is a delegation, not a secret, and following it as a datum
says little. ADR-0018 moved most of the hub's authority there, so this
file covers less of the hub than it would have in August.

## The datum, named

"The wallet seed" is not stored anywhere, on any host. Three things
carry the name in different documents:

| Name | What it is | Where it is defined |
|---|---|---|
| Wallet private key | secp256k1 key in the owner's wallet, `0xf568…9406` | `docs/desired-state/invariants.md:90` |
| Unseal signature | 65-byte EIP-191 `personal_sign` over the frozen text `talos-config/wg/master/v1` | `config-server/masterderive/masterderive.go:44` |
| Master / secrets seed | 32 bytes, HKDF-SHA256 of the signature's `r‖s` | `config-server/masterderive/masterderive.go:59` |

The private key never leaves the wallet, and nothing in this repo
touches it. The signature **is** the secret: the hub's own unseal page
says "This signature IS the fleet master key"
(`config-server/status.go:352`). The signature is deterministic
(RFC 6979, `config-server/hubseal.go:6`), so the same wallet signing the
same text yields the same bytes every time. The master is a pure
function of it. Only `r‖s` feed the KDF, so the encoding of `v`
(27/28 against 0/1) does not change the master
(`config-server/masterderive/masterderive.go:63`; tested at
`config-server/masterderive/masterderive_test.go:73`).

So the datum has two kinds of life. The **value** lives forever: it
can be re-derived at any time by anyone who can get the wallet to sign
that string, and a copy taken once is valid for as long as the frozen
message and the wallet stay in use. Each **copy** has a short life: in a
browser tab, a request, a process heap. Everything below follows the
copies. The value's only death is a change of `MasterMessage` or of the
wallet, which re-keys the fleet (`config-server/masterderive/masterderive.go:10`).

## Life, stage by stage

### 1. Birth: the wallet signs

The hub starts with no key material. `fly.toml:1` says it holds no fly
secrets, and `fly/entrypoint.sh:4` says the image and the VM disk hold
only `.age` ciphertext. While sealed the hub refuses config serves
(`config-server/main.go:71`), KMS calls
(`config-server/kms.go:66`), boot-token redemption
(`config-server/nodeenroll.go:99`) and auto-bootstrap
(`config-server/bootstrap.go:201`).

The owner opens `/status`, and the page calls `personal_sign` through
the one in-page helper (`config-server/status.go:277`). The other route
is `cast wallet sign` offline, pasted into the same form
(`config-server/status.go:367`). The signature first exists as a JS
string in the page and is written into a form field.

### 2. Transit: `POST /unseal`

The form posts `signature` (and optionally `speakas_signature`) to
`/unseal` (`config-server/main.go:289`, read at
`config-server/hubseal.go:529`). Public HTTPS on fly terminates at fly's
proxy and continues to `internal_port = 8080` (`fly.toml:55`). I infer
from fly's model (not from this repo) that the signature is plaintext
inside fly's proxy for the length of the request. Invariant 3 names fly
"trusted infrastructure, not a root of trust"
(`docs/desired-state/invariants.md:90`). In practice that means fly can
see the fleet master in transit on every unseal.

### 3. Check and derivation

`unsealWithSignature` (`config-server/hubseal.go:392`) does, in order:

1. recover the signer's address offline
   (`config-server/hubseal.go:396` → `config-server/ethsig/ethsig.go:34`);
2. refuse unless the address is in `--admin-address`
   (`config-server/hubseal.go:400`; one address on fly, `fly.toml:13`);
3. derive the master (`config-server/hubseal.go:403`);
4. hand it to `unsealWithMaster` (`config-server/hubseal.go:407`) and
   record which wallet did it (`config-server/hubseal.go:411`).

Rejections log the error, never the signature
(`config-server/hubseal.go:537`).

### 4. First use: the age decrypt, which is also the wallet check

`unsealWithMaster` decrypts the repo's secrets **before** it stores the
master (`config-server/hubseal.go:492`, then `config-server/hubseal.go:496`).
`decryptAgeSecrets` derives the age identity from the master
(`config-server/agedecrypt.go:32` → `config-server/masterderive/age.go:23`)
and decrypts every `*.age` under `clusters/` (`config-server/agedecrypt.go:56`).
A wrong wallet, or the right wallet over a different message, derives
an identity that is not the committed recipient (`talos/age-recipient.txt:1`),
so the decrypt fails and the master is never stored. My throwaway
signature showed this: its recipient did not match the committed one.

The plaintext goes to a file beside its ciphertext, mode 0600
(`config-server/agedecrypt.go:64`). The root is
`/dev/shm/hub/talos` (`fly/entrypoint.sh:54`), a symlink into tmpfs
(`fly/entrypoint.sh:19`). Four files decrypt today:
`talos/clusters/homelab/secrets.yaml.age`, `worker-secrets.yaml.age`,
`sealed-secrets.yaml.age`, `longhorn-crypto-secrets.yaml.age`.

### 5. Held: what the master does while the process lives

The master sits in `hubManager.master` (`config-server/hubseal.go:120`)
and is handed out by `current()` (`config-server/hubseal.go:382`), which
returns the slice itself, not a copy. Each use derives a child value,
uses it, and drops it:

| Use | Call site | Child value | Who gets plaintext |
|---|---|---|---|
| Config serve, disk-encryption patch | `config-server/main.go:81` → `config-server/kms.go:178` | recovery passphrase | the machine, in its config |
| Config serve, agent patch | `config-server/main.go:91` → `config-server/nodeenroll.go:55` | boot token (HMAC under boot-token key) | the machine, in its config |
| Boot-token redemption | `config-server/nodeenroll.go:104` | boot-token key | nobody; HMAC compare |
| KMS Seal | `config-server/kms.go:120` | KMS seal key | the hub, briefly (the disk key) |
| KMS Unseal | `config-server/kms.go:156` | KMS seal key | the machine (its disk key) |
| Git sync of a new tip | `config-server/gitsync.go:16`, `config-server/gitsrc/gitsrc.go:381` | age identity | tmpfs files of the new tree |

The served config also carries the age-decrypted cluster secrets: the
control-plane machine's `meta.yaml` lists
`clusters/homelab/secrets.yaml` as a patch
(`talos/machines/b0-41-6f-15-3b-8f/meta.yaml:25`), and `BuildConfig`
reads patches from the tree (`config-server/machines/machines.go:121`).

Every new signed tip is decrypted into a staging directory before the
swap (`config-server/gitsrc/gitsrc.go:381`). The current and the
previous tree are kept (`config-server/gitsrc/gitsrc.go:413`), so at
steady state **two copies** of each decrypted secret sit in tmpfs. The
baked tree (`/dev/shm/hub/talos-baked`) is pruned on the first
successful sync, because its name matches the `talos-` prefix
(`config-server/gitsrc/gitsrc.go:409`). I confirmed that with a probe (see
"How this was verified").

### 6. Death

No code path sets `hubManager.master` back to nil or overwrites it.
The only `master = nil` state is the zero value at construction. The
identity half can be re-sealed in-process (`config-server/issuer/issuer.go:336`,
called from `config-server/hubseal.go:248` when a pin stops admitting the
root), but the secrets half cannot. **The master's in-hub copy dies only
with the process.** Every fly deploy, crash or machine stop ends it.
The quint model treats exactly that event as the only exit from
`Unsealed` (`verification/quint/hub.qnt:47`). That model has no variable
for the master or for the tmpfs files, though, so it says nothing about
them. Its invariants cover sessions and the policy overlay only
(`verification/quint/hub.qnt:92`).

The tmpfs files die when the VM stops (tmpfs is RAM-backed; inference,
not checked against fly). `auto_stop_machines = "stop"` (`fly.toml:57`)
is a full stop, not a memory-snapshotting suspend. If that setting were
ever changed to `suspend`, the master and the decrypted tree would be
written to fly's snapshot storage (also inference).

Some state also dies with the process: the KMS grace set for
undeclared UUIDs (`config-server/kms.go:19`, `config-server/kms.go:126`)
and the boot-token single-use guard (`config-server/boottoken/boottoken.go:13`).
Neither is secret, but both are bound to "this process holds this
master".

Nothing dies at the source. The next unseal re-creates the identical
master from the identical signature (`config-server/hubseal_test.go:369`
asserts a re-unseal is a no-op; the KMS test at
`config-server/kms_test.go:65` asserts a blob sealed before a restart
opens after it).

## Derivation and use

```mermaid
flowchart TD
    W["Wallet private key<br/>(never leaves the wallet)"]
    S["Unseal signature<br/>EIP-191 over MasterMessage<br/>(the secret)"]
    M["Master, 32 B<br/>HKDF(r||s, master-from-sig)<br/>hub heap, process life"]
    A["age identity<br/>HKDF(master, age/v1/identity)<br/>per decrypt call"]
    K["KMS seal key per UUID<br/>HKDF(master, kms/v1/seal-key/uuid)<br/>per KMS call"]
    R["Recovery passphrase per UUID<br/>HKDF(master, kms/v2/recovery/uuid)<br/>per config serve"]
    B["Boot-token key<br/>HKDF(master, boot-token/v1/mac-key)<br/>per mint/verify"]
    AG[".age files in git<br/>(ciphertext)"]
    PT["Decrypted cluster secrets<br/>/dev/shm tmpfs, 0600<br/>current + previous tip"]
    CFG["Served machine config<br/>(HTTPS response)"]
    DK["Talos disk key<br/>random, born on the node"]
    BLOB["Sealed blob<br/>in the LUKS token"]
    META["Node META partition<br/>(plaintext passphrase)"]
    STATE["Node STATE partition<br/>(LUKS)"]
    TOK["Boot token<br/>(in served config)"]
    REC["recover CLI on a laptop<br/>(break-glass)"]
    SSH["owner ssh key<br/>(2nd age recipient)"]

    W -->|personal_sign| S
    S -->|MasterFromSignature| M
    S -->|recover -sig| REC
    M --> A & K & R & B
    AG -->|age.Decrypt| PT
    A -.decrypts.-> AG
    SSH -.decrypts too.-> AG
    PT -->|patches| CFG
    R --> CFG
    B -->|HMAC| TOK
    TOK --> CFG
    CFG --> META
    CFG --> STATE
    DK -->|KMS Seal| K
    K -->|AES-GCM| BLOB
    BLOB -->|KMS Unseal| DK
    REC --> R
```

Function per edge: `MasterFromSignature`
(`config-server/masterderive/masterderive.go:59`), `AgeIdentity`
(`config-server/masterderive/age.go:22`), `KMSSealKey`
(`config-server/masterderive/masterderive.go:109`), `RecoveryPassphrase`
(`config-server/masterderive/masterderive.go:136`), `BootTokenKey`
(`config-server/masterderive/masterderive.go:123`), HMAC at
`config-server/boottoken/boottoken.go:85`, AES-GCM at
`config-server/kms.go:211`. All HKDF calls go through one helper with no
salt (`config-server/masterderive/masterderive.go:77`). The info strings
are frozen (`config-server/masterderive/masterderive.go:30`).

## Lifecycle table per secret

| Secret | Born where | Derived from (function) | Lives in memory | On disk | Dies when |
|---|---|---|---|---|---|
| Wallet private key | owner's wallet | n/a | wallet only | wallet's keystore | owner retires the wallet |
| Unseal signature | wallet, on `/status` or `cast wallet sign` | ECDSA over `MasterMessage` (`config-server/status.go:277`) | browser tab; request form; fly proxy (inferred); `recover` argv | nowhere by design; shell history if pasted as `-sig` (`config-server/cmd/recover/main.go:30`) | copy: request ends / GC. Value: never (deterministic) |
| Master (secrets seed) | hub process at unseal; `recover` on a laptop | `MasterFromSignature` (`config-server/masterderive/masterderive.go:59`) | `hubManager.master` (`config-server/hubseal.go:120`), process life | never on the hub; `-master-hex` prints it (`config-server/cmd/recover/main.go:72`); `WG_MASTER_KEY` env in dev (`config-server/main.go:41`) | process exit; no in-process seal |
| age identity | hub, per decrypt | `AgeIdentity` (`config-server/masterderive/age.go:22`) | locals in `decryptAgeSecrets` (`config-server/agedecrypt.go:32`) | never | function returns (GC) |
| age recipient | same | same, public half (`config-server/masterderive/age.go:26`) | n/a, public | `talos/age-recipient.txt:1`, in git | when the master changes |
| Cluster secrets (`secrets.yaml`, `worker-secrets.yaml`, sealed-secrets key, Longhorn passphrase) | owner's laptop, then encrypted to two recipients (`flake.nix:150`) | not derived; random or `talosctl gen` | hub; node | hub tmpfs, 0600 (`config-server/agedecrypt.go:64`); laptop worktree, gitignored (`flake.nix:166`); node STATE (in its config) | hub: tree pruned (`config-server/gitsrc/gitsrc.go:416`) or VM stop. Laptop: manual delete. Node: reinstall |
| KMS seal key | hub, per KMS call | `KMSSealKey` (`config-server/masterderive/masterderive.go:109`) | one gRPC call | never | call returns |
| Talos disk key | the node, at install (`config-server/kms.go:4`) | random (Talos) | node; hub during Seal/Unseal (`config-server/kms.go:165`) | sealed blob in LUKS token; plaintext never on disk (assumed) | install wiped |
| Recovery passphrase (v2) | hub per serve; `recover` | `RecoveryPassphrase(master, uuid)` (`config-server/masterderive/masterderive.go:136`) | hub during serve; node | **node META, plaintext** (`docs/technical/adrs/0004-disk-encryption-protects-disposal-not-runtime.md:12`); LUKS slot 1 | install wiped, or a re-key ceremony (`docs/technical/adrs/0028-break-glass-passphrase-binds-to-the-install-not-the-selector.md:98`) |
| Recovery passphrase (v1, MAC) | frozen, unused | `RecoveryPassphraseMAC` (`config-server/masterderive/masterderive.go:146`) | only if `recover -mac` is run | none since 2026-10-04 | dead in practice; code kept frozen |
| Boot-token key | hub, per mint/verify | `BootTokenKey` (`config-server/masterderive/masterderive.go:123`) | one call | never | call returns |
| Boot token | hub at serve (`config-server/nodeenroll.go:55`) | HMAC under the boot-token key | node agent while redeeming | node STATE, in the served config (`config-server/boottoken/boottoken.go:17`) | TTL 1 h (`config-server/boottoken/boottoken.go:41`); single-use per process |
| Hubkey (contrast) | hub, per process (`config-server/hubseal.go:146`) | random, **not** from the seed | process life | never | process exit, or loses authority at `Issuer.Seal` |
| `/status` session token (contrast) | hub (`config-server/session.go:84`) | random, not from the seed | process life, max 12 h | never | expiry or restart (`config-server/session.go:5`) |

## Where plaintext exists

Every place, as of a82bdbe, that a secret in the tree above is readable
without a further key. **(code)** means a cited line makes the copy.
**(doc)** means an ADR says so. **(inferred)** means neither; it rests
on how the platform works.

On the hub (fly machine):

1. The master, in process heap, from unseal to process exit
   (`config-server/hubseal.go:496`). **(code)**
2. The signature and every child key, transiently, in request handlers.
   **(code)**
3. Cluster secrets as 0600 files under `/dev/shm/hub/talos-<sha>/clusters/`,
   two trees' worth (`config-server/gitsrc/gitsrc.go:413`). **(code)**
   That includes the Longhorn passphrase, which no served config
   references. ADR-0044 says it is encrypted to the wallet recipient
   "so the hub could serve it later"
   (`docs/technical/adrs/0044-app-state-is-encrypted-at-rest-and-backed-up-as-ciphertext-to-tigris.md:69`).
4. Talos disk keys, in Seal requests and Unseal responses
   (`config-server/kms.go:120`, `config-server/kms.go:165`). **(code)**

In transit:

5. The signature on `POST /unseal`, and every served config (which
   carries the recovery passphrase, a boot token and, for cp1, the
   cluster PKI), inside fly's proxy, where TLS ends (`fly.toml:54`).
   **(inferred)**
6. Disk keys on the KMS port. `handlers = ["tls", "http"]`
   (`fly.toml:74`) with an h2c backend (`fly.toml:80`) means fly ends TLS
   and forwards cleartext h2 to the process. **(code for the config,
   inferred for what fly does)**

On the nodes:

7. The recovery passphrase in **plaintext META** for the life of the
   install
   (`docs/technical/adrs/0004-disk-encryption-protects-disposal-not-runtime.md:67`).
   **(doc)** This is the copy that makes disk encryption
   "disposal and RMA protection only"
   (`docs/technical/adrs/0004-disk-encryption-protects-disposal-not-runtime.md:78`).
8. Cluster secrets and the boot token in the machine config on STATE
   (LUKS, unlocked while running). **(doc:
   `config-server/boottoken/boottoken.go:17`)**
9. The Longhorn passphrase in its CSI plugin's log line, which Alloy
   drops before Loki
   (`docs/technical/adrs/0044-app-state-is-encrypted-at-rest-and-backed-up-as-ciphertext-to-tigris.md:138`).
   **(doc)**

On the owner's laptop:

10. Decrypted `*secrets.yaml` files in the worktree, gitignored,
    written by `nix run .#decrypt-secrets` with the ssh key
    (`flake.nix:166`). ADR-0044 names this file as the Longhorn
    passphrase's source of truth
    (`docs/technical/adrs/0044-app-state-is-encrypted-at-rest-and-backed-up-as-ciphertext-to-tigris.md:66`;
    `k8s/apps/longhorn/crypto.sealed.yaml:3`). **(code + doc)**
11. The signature in argv and shell history, and the master or
    passphrase on stdout, whenever `recover` runs
    (`config-server/cmd/recover/main.go:30`, `config-server/cmd/recover/main.go:61`). **(code)**

Not plaintext anywhere: the image (`fly/image.nix:17`; it is built from
a flake source, which sees only tracked files, and the plaintext is
gitignored), git, and fly secrets.

Invariant 8 says "Secrets plaintext exists only in memory (tmpfs on
fly; never in images, registries, or git)"
(`docs/desired-state/invariants.md:157`). Items 1–6 fit it. Item 7 is a
recorded, deliberate exception (ADR-0004 cites invariant 8 as a driver
and accepts the gap). Items 10 and 11 are on disks the invariant does
not mention. The parenthetical lists the places where plaintext must
never appear, and the owner's laptop is not on that list. Read
literally, "only in memory" excludes them. I found no ADR that records
the laptop as an accepted exception.

## What the break-glass path changes

"Break-glass" means three different paths here. Each one changes where
the datum lives.

**`recover` (ADR-0028's tool).** It re-derives the master off the hub,
from the signature alone, and "never dials anything"
(`config-server/cmd/recover/main.go:3`). Effects:

- A second host holds the master: the laptop, in a short-lived process.
  The signature arrives as a command-line flag
  (`config-server/cmd/recover/main.go:30`), so it is visible in
  `/proc/<pid>/cmdline` and kept in shell history unless the shell is
  told otherwise.
- ADR-0028 changed only the **handle**, not the storage. The
  passphrase now derives from the SMBIOS UUID under a new info string
  (`config-server/masterderive/masterderive.go:137`). Before, it derived
  from the config-selector MAC (`config-server/masterderive/masterderive.go:146`).
  The rule is "a secret derives only from a handle that outlives it"
  (`docs/technical/adrs/0028-break-glass-passphrase-binds-to-the-install-not-the-selector.md:80`,
  now invariant 7 at `docs/desired-state/invariants.md:151`). For the
  datum this means break-glass needs the signature plus a string read
  off the chassis. It needs neither the hub nor the git directory
  layout. The hub and the tool now read the same handle
  (`config-server/machines/machines.go:59`), and
  `config-server/kms_test.go:265` pins that a directory rename does not
  change the passphrase.
- Nothing new is stored. ADR-0028 rejected the stored alternative
  (Option D,
  `docs/technical/adrs/0028-break-glass-passphrase-binds-to-the-install-not-the-selector.md:73`).

**The ssh key as the second age recipient** (`config-server/masterderive/age.go:8`,
`flake.nix:150`). This path bypasses the wallet entirely: the repo's
secrets have two independent roots, and losing the wallet does not lose
them. It is also the path that writes plaintext to a laptop disk
(item 10 above).

**`WG_MASTER_KEY`** (`config-server/main.go:430`). This is a dev hatch,
not break-glass, but it is the one path where the master is not born
from a signature in the hub's own process. It arrives as a 64-hex
environment variable, readable in `/proc/<pid>/environ`. It is not set
on fly (`fly.toml:12` has no such key).

## A sibling datum: the playground key (ADR-0053)

ADR-0053 makes the same trade in another place. The browser signs a
fixed message (`k8s/apps/comfyui/max-common/seal.js:20`) and HKDFs
`r‖s` into an X25519 key (`k8s/apps/comfyui/max-common/seal.js:79`).
The ADR cites the hub's decision `fje` as precedent
(`docs/technical/adrs/0053-playground-users-are-wallet-derived-keys-and-what-they-make-is-sealed.md:122`).
The lifecycle differs in one important way: the derived private key
never leaves the browser, and the server only ever holds the public
half. Plaintext exists server-side only while a job runs
(`docs/technical/adrs/0053-playground-users-are-wallet-derived-keys-and-what-they-make-is-sealed.md:99`).
In the hub, by contrast, the server **is** the holder. Both share the
"value never dies" property, and the playground has no break-glass by
design
(`docs/technical/adrs/0053-playground-users-are-wallet-derived-keys-and-what-they-make-is-sealed.md:126`).

## Surprises

1. **A second allowlisted wallet overwrites the record of who unsealed.**
   Once the master is held, `unsealWithMaster` returns early
   (`config-server/hubseal.go:486`), but `unsealWithSignature` still sets
   `m.wallet` to the new signer (`config-server/hubseal.go:411`). Wallet
   B's signature is never checked against the held master: B's master
   would fail the age decrypt, but the decrypt never runs. Afterwards
   `unsealIssuer` binds the speak-as to B (`config-server/hubseal.go:437`),
   which breaks decision `ce8`'s "the second must come from the wallet
   that signed the first" (`config-server/hubseal.go:24`). Probed (see
   below). It is harmless today only because fly lists one admin
   address (`fly.toml:13`).
2. **The master cannot be re-sealed without killing the process.** The
   identity can (`config-server/issuer/issuer.go:336`). If the
   signature were known to have leaked, the only hub-side response is a
   restart, and a restart does not help, because the value is unchanged.
   The real response is a new `MasterMessage` or wallet, which re-keys
   the fleet.
3. **The domain model says disk keys derive from the seed; they do not.**
   `docs/desired-state/domain-model.md:1009` says "node STATE/EPHEMERAL
   keys derive from the secrets seed per (machine, partition)". In the
   code the disk key is random and born on the node
   (`config-server/kms.go:4`). The seed derives only a per-UUID wrapping
   key (`config-server/masterderive/masterderive.go:110`), and nothing is
   per partition. One wrapping key serves both STATE and EPHEMERAL.
4. **The domain model disagrees with itself on the seed's reach.**
   `docs/desired-state/domain-model.md:1011` says the seed roots "the age
   identity and recovery passphrases and nothing else". The same file
   at `docs/desired-state/domain-model.md:765` and the code
   (`config-server/masterderive/masterderive.go:123`) add boot tokens.
   ADR-0018 left that choice open
   (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:219`),
   and the code settled it for the seed.
5. **ADR-0018 still describes the unseal as one EIP-712 signature**
   (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:190`).
   The code does two EIP-191 signatures (`config-server/hubseal.go:21`).
   The domain model records the amendment
   (`docs/desired-state/domain-model.md:762`); the ADR does not.
6. **The "fallback" baked tree is gone after the first sync.** The
   comments describe it as the fallback (`config-server/gitsync.go:6`,
   `fly/entrypoint.sh:11`), but the prune loop matches it as an old tip
   (`config-server/gitsrc/gitsrc.go:409`). For secrets this is good news:
   one fewer plaintext tree. For the comments it is wrong. The real
   fallback is the last good tip, which is already what a failed sync
   leaves in place.
7. **The hub decrypts a secret it never serves.** The Longhorn
   passphrase is decrypted into tmpfs on every unseal and every sync,
   because `decryptAgeSecrets` takes every `*.age` under `clusters/`
   (`config-server/agedecrypt.go:42`). No machine patch lists it; its
   consumer is a SealedSecret
   (`k8s/apps/storage/storageclass.yaml:145`).
8. **`main.go` says serve-time patches "never touch disk"**
   (`config-server/main.go:52`, `config-server/machines/machines.go:111`).
   That is true on the hub. The passphrase in one of those patches is
   then written in plaintext to the node's META, by design.
9. **The two UUID normalisations differ.** `KMSSealKey` trims and
   lowercases (`config-server/masterderive/masterderive.go:116`).
   `RecoveryPassphrase` only lowercases
   (`config-server/masterderive/masterderive.go:137`), and so does
   `RecoveryHandle` (`config-server/machines/machines.go:59`). A UUID
   typed with a trailing space at `recover -uuid` would give a different
   passphrase than the hub served. YAML parsing makes this unlikely on
   the hub side; at a console it is plausible.

## Open questions

- **What does fly do with plaintext at the proxy, and does the VM swap?**
  Items 5 and 6 of the plaintext list, and the assumption that tmpfs
  never reaches a disk, rest on fly's architecture, not on this repo.
  Fly's documentation for `handlers = ["tls"]` and for machine memory
  would settle it. `fly ssh console -C 'cat /proc/swaps'` would settle
  the swap half, but that is out of scope for this read-only pass.
- **Does Talos keep the static passphrase anywhere besides META?** The
  served config carries it, so it is presumably also in the machine
  config on STATE (encrypted). The Talos source for `systemDiskEncryption`
  key handlers would settle it.
- **How long do heap copies outlive their use?** Go does not zero freed
  memory, strings are immutable, and `current()` hands out the shared
  slice. A heap dump of a running hub after unseal would show how many
  copies of the 32 bytes exist. Nothing in the threat model
  (ADR-0004's "runtime is not protected") makes this urgent.
- **Is the owner's laptop an accepted plaintext location?** Invariant 8
  does not mention it, and ADR-0044 relies on it. Only the owner can
  settle this, by amending the invariant or recording a decision.
- **Is the two-tree retention intended for secrets?** Keeping the
  previous tip serves rollback of config. Whether a rotated secret
  should survive one extra tip in tmpfs was not discussed in anything I
  read.
- `verification/quint/hub.qnt` was not run here: `quint` was not on
  PATH in this worktree's shell. Running it would not settle anything
  above anyway, since the model has no secret-bearing variables.

## How this was verified

Read: `config-server/masterderive/{masterderive,age}.go`,
`config-server/{hubseal,kms,agedecrypt,session,main,nodeenroll,bootstrap,gitsync,status}.go`
(the relevant ranges), `config-server/gitsrc/gitsrc.go:336` to 418,
`config-server/boottoken/boottoken.go`, `config-server/ethsig/ethsig.go`,
`config-server/cmd/recover/main.go`, `config-server/machines/machines.go:52`
to 138, `fly.toml`, `fly/entrypoint.sh`, `fly/image.nix:14` to 41,
`flake.nix:118` to 170, `verification/quint/hub.qnt`, ADR-0004, -0018
(parts), -0028, -0044, -0053, and `docs/desired-state/invariants.md`.
I decrypted nothing, opened no `.age` file, and read neither
`kubeconfig` nor `talos/talosconfig`.

Run:

- `go test -count=1 ./masterderive/ ./boottoken/ ./ethsig/` in
  `config-server/`: all `ok`.
- `go test -count=1 -v -run 'TestDecryptAgeSecrets|TestKMSUnsealDeclaredSurvivesRestart|TestDiskEncryptionSurvivesRename|TestUnsealWithSignature|TestConfigRefusedWhileSealed|TestKMSSealedServerRefuses' .`:
  all six PASS.
- Derivation walk (scratch module under `/tmp/swarm/x-secret-life.work/demo`,
  importing `masterderive` by `replace`). A fixed 65-byte non-signature
  gave the same master fingerprint for `v = 27` and `v = 0`. Uppercase
  and lowercase UUIDs gave the same KMS seal key. The recovery
  passphrase is 35 characters. The derived recipient did **not** equal
  `talos/age-recipient.txt`, which is the wrong-wallet check of stage 4.
  Only sha256 fingerprints were printed.
- Second-wallet probe (a copy of `config-server/` in scratch, plus one
  test using the existing helpers `testHubManager`, `otherKey`,
  `personalSign`). Wallet A unsealed, then wallet B posted its own
  master signature. Result: `err = nil`, `masterWallet` became B, and
  the held master was unchanged. This is Surprise 1.
- Prune probe (the same copy; one `os.Stat` added to
  `TestGitSyncServesSignedTip` after its first sync). Result: `stat
  …/hub/talos-baked: no such file or directory`. This is Surprise 6.
- `quint run` on `verification/quint/hub.qnt`: not run (`quint`: command
  not found).

Only read, not executed: everything about fly's proxy, VM memory and
Talos's handling of META, which is why those sit under "Open questions".
