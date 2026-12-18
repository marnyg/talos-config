# Authority (the sovereign, the hot key, delegation depth three, pins and rotation), seen by an attacker who holds one key at a time

> Method: threat model from the attacker's chair, one key compromised at a time; every claim tied to the check that makes it true. Scope: the keys behind domain-model §2 Authority, plus the secrets seed and git signing that feed it. Read against talos-config a82bdbe and sap 9f064ec.

## Method

For each key in the system I took the attacker's chair: "I hold this one key and nothing
else." For that key I asked four questions. What can I do? What stops me? Who would notice?
How does the owner get rid of me? An answer counts only if it points at the line of code or
the ruled decision that makes it true. If I could only infer it, it is marked "I infer". If
I could not settle it, it went to Open questions.

What this method shows:

- The blast radius of each key, bounded by the checks that actually run. These are often
  narrower than the docs, and sometimes wider.
- Recovery paths that exist only on paper. The owner's remedy has to be a check somewhere.
- Seams where two keys were meant to be independent and are not.

What it cannot show:

- **Co-location.** "One key at a time" is a fiction for the hub. The hubkey, the Enroll key,
  the master and the decrypted repo secrets share one process
  (`config-server/hubseal.go:120`, `config-server/hubseal.go:146`,
  `config-server/hubseal.go:170`). A fly-machine compromise yields all of them together. I
  treat that case once, at the end of the inventory, not per key.
- **Likelihood.** It ranks blast radius, not probability.
- **The live deployment.** I did not read fly secrets or the live config, so I do not know
  whether `CONFIG_SERVER_ADMIN_TOKEN` is set.
- **Exploits.** Nothing was run against a hub. Evidence is the code, the ADRs and the
  existing test suites, which I ran (see the last section).

## Key inventory

| # | Key | Where it lives | Lifetime | What vouches for it |
|---|---|---|---|---|
| K1 | **Wallet** (sovereign root, EOA `0xf568…9406`) | owner's wallet; never on the wire except as signatures | until rotated (ADR-0010) | itself; the hub's pin `talos/pins/eth-0xf56863bf40a75dc3c632c17fc65aa2eb06a89406.json:2` and the `-admin-address` allowlist (`config-server/hubseal.go:400`) |
| K2 | **Guardian set** of K1 | today = K1 itself, `k: 1` (`talos/pins/eth-0xf56863bf40a75dc3c632c17fc65aa2eb06a89406.json:6`) | epoch-scoped | the epoch-0 policy pinned in git (hub) or trivially at Kit (members, `config-server/nodeagent/agent.go:574`) |
| K3 | **Master / secrets seed**: HKDF of K1's EIP-191 signature over `MasterMessage` | hub memory while unsealed (`config-server/hubseal.go:120`); re-derivable by anyone who holds the signature | forever: the signature is deterministic (`config-server/masterderive/masterderive.go:44`, `config-server/masterderive/masterderive.go:63`) | the age decrypt of the committed secrets succeeding (`config-server/hubseal.go:492`) |
| K3a | derived from K3: age identity, KMS seal key per UUID, recovery passphrase per UUID, boot-token HMAC key | not stored; derived on demand | as K3 | K3 (`config-server/masterderive/masterderive.go:109`, `config-server/masterderive/masterderive.go:123`, `config-server/masterderive/masterderive.go:136`) |
| K4 | **hubkey** (Issuer, the hot key) | hub process memory, random per process (`config-server/hubseal.go:146`) | the process; authority ≤ 120 d (`config-server/issuer/issuer.go:54`), serves ≤ 90 d (`config-server/issuer/issuer.go:75`) | the speak-as K1 signs at unseal (`config-server/issuer/issuer.go:247`) |
| K5 | **Enroll key** | hub process memory (`config-server/enroll/enroll.go:42`) | the process | the Issuer's sibling consent for `#mint-device` only (`config-server/issuer/mintdevice.go:128`) |
| K6 | **Member key** (device or machine NodeId) | on the member; machines under `/var/lib` on a LUKS volume | until re-keyed | member cert 90 d and beat grant 90 d from K4 (`config-server/issuer/issuer.go:440`, `config-server/issuer/issuer.go:450`); compiled grants 7 d |
| K7 | **Owner ssh signing key** (`~/.ssh/id_ed25519`) | owner's laptop | forever | `talos/allowed-signers:14`, the copy baked into the hub image (`config-server/gitsrc/gitsrc.go:11`) |
| K8 | **Gateway token key** (the gateway's member key, used for the per-request identity token) | gateway's own volume | as K6 | pinned in git for the bridge (`config-server/meshtoken/meshtoken.go:7`) |
| K9 | **Admin token** `CONFIG_SERVER_ADMIN_TOKEN` (if set) | fly secret | until changed | nothing owner-held (`config-server/main.go:357`) |

Not keys, but credentials the analysis touches:

- the speak-as signature, public by design (`config-server/hubseal.go:613`);
- the boot token: 1 h, single use per process (`config-server/boottoken/boottoken.go:12`);
- the sealed KMS blob in LUKS token metadata.

```mermaid
flowchart LR
  K1[K1 wallet] -->|speak-as at unseal| K4[K4 hubkey]
  K1 -->|EIP-191 over MasterMessage| K3[K3 master]
  K3 --> K3a[age / KMS / recovery / boot-token key]
  K4 -->|sibling consent| K5[K5 Enroll]
  K4 -->|member cert + grants| K6[K6 member]
  K3a -->|boot token → Issuer.Mint| K6
  K7[K7 ssh key] -->|signed tip: policy, blocklist, pins, machines| HUB[(hub compiler input)]
  K2[K2 guardians = K1] -->|rotate-root| K1
  K9[K9 admin token] -.->|approves config fetch| K3a
```

## Per key: can, cannot, detected by, recovered by

### K1: the wallet (sovereign root)

**Can.**

- **Derive K3 and everything under it.** It can sign `MasterMessage`. The hub needs only that
  the recovered address is on the allowlist (`config-server/hubseal.go:396` to 403).
- **Sign a speak-as to a key of its own.** No verifier caps a speak-as's lifetime. `resolve`
  checks only signature, expiry, verbs and groups (`sap:protocol/cert/authorize.go:285`). A
  thief's speak-as can run for decades, and its hot key mints like K4 for that long.
- **Approve device enrollments** at the live hub (`config-server/issuer/mintdevice.go:166`).
- **Open `/status` sessions.**
- **Sign `rotate-root`.** K1 is its own sole guardian (K2).

**Cannot.**

- **Use a rotation without K7.** Rotations reach the hub only through git: `reloadPins`
  rebuilds pins from the checkout (`config-server/hubseal.go:208`). They reach members only in
  the hub's `#bundle` (`config-server/nodeagent/agent.go:577`). A thief holding K1 alone has
  no channel to land a rotation or an equivocation anywhere.
- **Change policy, blocklist or machines.** Those are git, gated by K7
  (`config-server/gitsrc/gitsrc.go:357`).

**Detected by.** Nothing in-protocol. Grantor-side state is "a log or projection at most"
(`docs/desired-state/invariants.md:36`). What the thief's own hot key mints is never seen by
the hub. Device enrollments it approves do appear on the live hub (its witness cache,
`config-server/issuer/issuer.go:128`).

**Recovered by.**

- Rotate the root: a guardian-signed `rotate-root`, committed with K7 into `talos/pins/`.
  - The hub re-seals any speak-as whose issuer no pin admits any more
    (`config-server/hubseal.go:247`).
  - Members fold the rotation off the next bundle. From then on the old root resolves to
    nothing: `Pin.Admits` holds only for the current root
    (`sap:protocol/cert/rotation.go:399`), and the pin hop subtracts the pinned address
    (`sap:protocol/cert/authorize.go:296`).
- With `guardians = {K1}, k = 1`, the thief can also sign a competing rotation at the same
  epoch. Two rotations from one predecessor are equivocation, and the identity is dead until
  re-pinned out of band (`sap:protocol/cert/rotation.go:380`). ADR-0010 says this outright:
  `{root}, k=1` is "today's security as a declared choice"
  (`sap:docs/technical/adrs/0010-root-rotation-via-guardian-signed-epoch-chain.md:75`).
- **Rotation does not recover K3.** See K3.

### K2: the guardian set

Today K2 = K1, so K2 adds nothing to K1's analysis. With a real k-of-n set, a single guardian
key can sign rotations, but they do not assemble below k (`sap:protocol/cert/rotation.go:328`
lists `ErrInsufficientGuardians`). The hub's epoch-0 policy, however, comes from a K7-signed
file: see K7.

### K3: the master (secrets seed) and what derives from it

**Can.**

- **Decrypt the repo's age secrets**, given repo read access.
- **Derive every machine's recovery passphrase** from its UUID
  (`config-server/masterderive/masterderive.go:136`). The UUIDs are in git.
- **Derive every KMS seal key**, and so decrypt any sealed disk-key blob it can read
  (`config-server/masterderive/masterderive.go:109`).
- **Forge boot tokens.** The HMAC key is a pure function of K3
  (`config-server/masterderive/masterderive.go:123`). `POST /mesh/enroll/node` checks the
  token's HMAC and TTL (`config-server/nodeenroll.go:104`) and calls `Issuer.Mint` for the
  MAC's git-declared name in group `machines` (`config-server/nodeenroll.go:135`). So **K3
  plus a live hub buys a member cert, signed by the current hubkey, under any declared
  machine's name**, to a NodeId the attacker chose.
  - The replay guard is per process (`config-server/nodeenroll.go:130`). The attacker mints a
    fresh token each time anyway.
  - The recipe deliberately grants group `machines` nothing at control surfaces
    (`talos/mesh-policy-v3.yaml:58`). But the forged cert enters the witness cache under the
    real machine's name (`config-server/issuer/issuer.go:467`). The name map then lists both
    NodeIds, and "the caller picks by `iat` or dials both"
    (`docs/technical/adrs/0024-hub-actors-cut-by-key-grants-name-the-sovereign.md:255`). I
    infer that name-keyed dials can reach the attacker's NodeId. TLS above the transport
    (apid's certSAN) still protects talosctl.

**Cannot.**

- **Sign as the hub.** K3 is "never a signing key"
  (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:186`).
  The speak-as is a separate signature over a proposal naming one hubkey
  (`config-server/issuer/issuer.go:286`).
- **Unseal a disk without the hub, if it lacks the blob.** KMS refuses undeclared UUIDs
  (`config-server/kms.go:151`). With the blob, K3 opens it offline anyway.

**Detected by.**

- Each forged enrollment logs on the hub. The name map shows a second NodeId under a
  machine's name.
- Offline use of K3 is invisible.

**Recovered by.**

- **Not by root rotation.** The master unseal checks the recovered address against
  `adminAddrs` (`config-server/hubseal.go:400`), not against a pin. The derivation is a fixed
  HKDF of that address's signature (`config-server/masterderive/masterderive.go:63`).
- After a rotation the owner must still sign `MasterMessage` with the **old** key. A
  `MasterMessage` signature in a thief's hands stays the seed. The only recovery is a re-key:
  - a new seed domain;
  - a new age recipient;
  - re-sealing every disk key;
  - re-keying every LUKS slot 1.
- ADR-0018 accepted that the seed half is "still a deterministic, phishable secret — narrow
  (repo secrets, KMS, recovery) and rotatable"
  (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:194`).
  "Narrow" omits boot-token admission. The domain model does state the Provisioner version of
  this ("requesting machine certs adds no new power", `docs/desired-state/domain-model.md:263`).

### K4: the hubkey (hot key)

**Can.**

- **Mint any member cert and any invoke grant** within the speak-as.
  - The verbs are `member` and `invoke` (`config-server/issuer/issuer.go:79`).
  - The groups are **all** of `policy.Groups` (`config-server/issuer/issuer.go:253`,
    `config-server/policy/policy.go:230`).
  - So the group caveat narrows nothing today. A forged `admins` member reaches every facet
    the recipe gives admins (`talos/mesh-policy-v3.yaml:55`).
  - At nodes it resolves through the wallet, like a laptop: node consents name the wallet
    (`config-server/nodeagent/agent.go:547`).
  - At the gateway, the forged name and groups become the identity headers and the signed
    token (`config-server/gateway/gateway.go:99`). That passes the app layer's group gate.
- **Pick lifetimes.** Effective expiry is `min(cert.exp, speakas.exp)`
  (`sap:protocol/cert/authorize.go:291`). The hub sets no `RenewTTL`, so a forged cert keeps
  its own stated lifetime across renewals (`sap:protocol/actor/renew.go:185`).
- **Outlive its own process.** After a redeploy, the new hub renews what the dead key signed,
  provided the speak-as W→A in the proof is live (`sap:protocol/actor/renew.go:262` to 271;
  `sap:protocol/actor/actor_test.go:489`). The new hub's `#bundle` accepts such a member too
  (`config-server/issuer/bundle.go:316`). Renewal re-signs with the live key
  (`sap:protocol/actor/renew.go:193`). I infer that a stolen hubkey's certs **launder into
  live-hubkey certs** and renew on every beat after that. The 120 d speak-as bounds the
  stolen key, not what it minted.
- **Push every verifier's clock forward.** A rooted cert with a far-future `iat` advances
  `lw` uncapped (`sap:protocol/clock/mark.go:12`, `sap:protocol/clock/mark.go:48`). Every
  cert then reads as expired. ADR-0019 accepts this as a residual
  (`docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:145`).

**Cannot.**

- **Re-delegate.** Speak-as resolution is one hop
  (`sap:protocol/cert/authorize.go:257`). A speak-as K4 signs for another key resolves to K4,
  never to the wallet.
- **Touch K3.** The master comes from a different signature
  (`config-server/hubseal.go:396`).
- **Change policy.** Git is K7's (`config-server/gitsrc/gitsrc.go:357`).
- **Pass a member's own pin after a rotation.** See K1.
- **Get past the transport-level layers.** I infer that talosctl's mTLS, kube-api auth, ssh
  keys, RDP credentials and the SIWE person gate are unaffected. The mesh admits a stream; it
  does not hold those credentials.

**Detected by.**

- Only what the attacker presents at a live hub's `#bundle` enters the witness cache and
  `/status` (`config-server/issuer/issuer.go:128`).
- Forged grants used directly at nodes leave no grantor-side trace. "Exact enumeration of
  current access is not a query this system answers" (`docs/desired-state/invariants.md:41`).

**Recovered by.**

- **Blocklist (per NodeId).** The blocklist names peers. `Authorize` checks
  `Blocklist[in.Peer]` (`sap:protocol/cert/authorize.go:763`). The Issuer refuses
  `#renew`/`#bundle` to the caller id (`config-server/issuer/issuer.go:166`). Neither looks
  at a cert's issuer, so the owner must enumerate every NodeId the thief minted for. The
  stolen hubkey itself cannot be listed.
- **Root rotation.** Kills every speak-as from the old root: the pin hop
  (`sap:protocol/cert/authorize.go:296`), and renewal's literal `p.Iss == s.Iss`
  (`sap:protocol/actor/renew.go:270`). I infer it also strands every legitimate member,
  which then has to re-enroll. See Open questions.
- **Clock poisoning.** ADR-0019's remedy is "re-unseal with a fresh hot key + restart
  verifiers". But the node agent persists `lw` on every beat
  (`config-server/nodeagent/agent.go:655`) and restores it at start
  (`config-server/nodeagent/agent.go:222`). A restart does not clear the poison. See
  Surprises.

### K5: the Enroll key

**Can.** Call `Issuer#mint-device`, the only facet its consent names
(`config-server/issuer/mintdevice.go:133`). It can replay a captured approval: the Issuer
keeps no replay state, and a replay "re-mints the same kit to the same node"
(`config-server/issuer/mintdevice.go:11`).

**Cannot.** Mint anything without a wallet signature over the v3 message naming the NodeId.
The Issuer rebuilds the message and compares the recovered address with the wallet it speaks
for (`config-server/issuer/mintdevice.go:161` to 166). This is ADR-0024's confirmation
clause, and the code meets it.

**Detected by / recovered by.** Not needed. The key dies with the process, and its consent is
bounded by the speak-as (`config-server/issuer/mintdevice.go:137`).

### K6: a member key (device or machine)

**Can.**

- Exercise its compiled grants: 7 d each, refreshed on every `#bundle`.
- Hold its beat grant, which lives as long as the member cert (90 d,
  `config-server/issuer/issuer.go:70`). A stolen member renews indefinitely: renewal needs
  only the held cert and an aud match (`sap:protocol/actor/renew.go:162`).
- Through the gateway, it gets a 60 s identity token per request
  (`config-server/meshtoken/meshtoken.go:37`).

**Cannot.**

- Widen its caveats. Renewal accepts only same-or-narrower (`sap:protocol/actor/renew.go:172`).
- Change its groups. Groups are fixed at mint (`config-server/issuer/issuer.go:435`).

**Detected by.** Nothing in-protocol distinguishes a clone from the original. Both beat under
one NodeId.

**Recovered by.**

- **Blocklist the NodeId** in git:
  - The Issuer refuses its `#renew`/`#bundle` at once (`config-server/issuer/issuer.go:166`).
  - Receivers refuse it as a peer after their own next beat carries the list
    (`sap:protocol/cert/authorize.go:763`).
  - Latency is a beat interval at receivers. It is bounded by the 7 d grant for receivers
    that cannot beat. This is the stated trade-off
    (`docs/desired-state/invariants.md:168`).
- **Re-enroll** with a key minted on the device.

A machine's key sits behind LUKS whose slot 0 opens through KMS. Anyone presenting the blob
and a declared UUID gets the disk key (`config-server/kms.go:156`). A stolen disk is therefore
a stolen K6 while the hub is reachable. The documented revocation is deleting the UUID line
(`config-server/kms.go:17`).

### K7: the owner's ssh commit-signing key

**Can.** Serve any `talos/` tree: the tip need only verify against the baked
allowed-signers (`config-server/gitsrc/gitsrc.go:152`). That covers:

- recipe rows (who reaches which facet);
- the blocklist (it can DoS any member);
- machine declarations;
- **the epoch-0 pin**.

`ParsePin` validates the file's `policy0` as a well-formed policy
(`config-server/policy/pins.go:136`). It does not check that `policy0.root` equals the
address for a legacy EOA. Its package comment says "nothing here is trusted on read"
(`config-server/policy/pins.go:25`). I infer the consequences:

- A K7 holder can pin the wallet's address to a root key it owns.
- The hub re-seals the owner's speak-as (`config-server/hubseal.go:247`).
- The hub's unseal then admits a speak-as from the attacker's key
  (`config-server/hubseal.go:440`).
- Existing members refuse it, because they pin trivially
  (`config-server/nodeagent/agent.go:574`). For them the identity plane stops.
- Members that enroll after that pin `kit.SpeakAs.Iss`, the attacker
  (`config-server/nodeagent/agent.go:542`).

**Cannot.**

- Change the hub's trust anchor. The hub reads its baked allowed-signers, "never the fetched
  one" (`config-server/gitsrc/gitsrc.go:11`).
- Produce K3. The master needs K1 (`config-server/hubseal.go:396`).
- Forge a rotation. The rotation certs are re-verified (`config-server/hubseal.go:231`).

**Detected by.** `/status` shows the served tip, its signer and its age. The pin reload logs
epoch and root (`config-server/hubseal.go:236`).

**Recovered by.** A hub redeploy with a new `talos/allowed-signers`, which is "a hub deploy,
like changing talos/age-recipient.txt" (`talos/allowed-signers:11`). Then a corrective commit.

### K8: the gateway's token key

**Can.** Mint the per-request identity token for any name and groups, to any app the bridge
fronts. The bridge trusts the git-pinned key (`config-server/meshtoken/meshtoken.go:7`).
Anything past the bridge is ambient authority by the stated trade-off.

**Cannot.**

- Pass the SIWE person gate.
- Reach anything at the network layer beyond the gateway's own grants.

**Recovered by.** Re-key the gateway and re-pin the bridge's issuer in git. Tokens expire in
60 s.

### K9: the admin token (if configured)

**Can.**

- **Approve a device-flow grant** in place of a wallet signature
  (`config-server/oauth.go:224`). A machine-kind grant opens `/config` for that MAC under
  `--require-auth` (`config-server/main.go:182`). That config carries a fresh boot token
  (`config-server/nodeenroll.go:55`) and the machine's recovery passphrase
  (`config-server/kms.go:183`). I infer that K9 plus a declared MAC buys K3a's per-machine
  outputs and a `machines`-group member cert, without the wallet.
- **Open a `/status` session** (`config-server/status.go:84`). The session can switch the
  served ref, but only to another signed tip (`config-server/gitsync.go:151`).

**Cannot.** Unseal anything, or sign a cert.

**Detected by.** `status login: admin token session opened` in the hub log.

**Recovered by.** Changing the fly secret. Invariant 3 says "roots of trust are keys the owner
holds" (`docs/desired-state/invariants.md:91`). A fly secret that approves admission sits
awkwardly beside that. See Open questions.

### The whole hub process at once (the co-location case)

A fly-machine or image compromise while the hub is unsealed holds at once:

- K4 and K5;
- K3 (`config-server/hubseal.go:120`);
- the decrypted secrets on tmpfs.

That is K3's power plus K4's. K3 survives rotation; K4's mints launder through renewal. The
compromise does **not** yield K1, K2 or K7, so the owner keeps both recovery levers: rotation,
and a re-key of the seed.

## Top residual risks, ranked

1. **The secrets seed outlives root rotation and confers admission.**
   - The `MasterMessage` signature is deterministic and phishable. Once leaked:
     - it decrypts the repo's secrets;
     - it unseals every disk whose blob is readable;
     - it derives every recovery passphrase;
     - it forges boot tokens into live-hubkey member certs under any declared machine's name.
   - Rotating K1 does not touch it (`config-server/hubseal.go:400`).
   - ADR-0010 was meant to make wallet theft recoverable. For this half it is not.
   - *Cheapest mitigation:* move the boot-token HMAC key off the seed onto a per-process key.
     ADR-0018 already lists this as an open trade-off
     (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:219`).
     The cost is stranding an unredeemed token across a deploy, and the machine re-fetches
     anyway. That removes admission from the seed. Secrets and disks still need a re-key.
2. **A stolen hubkey persists past the redeploy that should kill it.**
   - Renewal launders its mints into live-hubkey certs (`sap:protocol/actor/renew.go:262`).
   - The blocklist cannot name an issuer (`sap:protocol/cert/authorize.go:763`).
   - The only issuer-level kill is root rotation, which I infer strands every member.
   - *Cheapest mitigation:* a hub-side check, no protocol change. Let the Issuer's `#renew`
     wrapper (`config-server/issuer/issuer.go:162`) and `verifyMember`
     (`config-server/issuer/bundle.go:316`) refuse certs whose `iss` is listed. That is a
     dead-hubkey line in the git blocklist: the compiler declining output, as the NodeId
     check already does.
3. **The git transport can roll the served tree back.**
   - `Syncer.Sync` checks the tip's signature and nothing else: no ancestry, no freshness
     (`config-server/gitsrc/gitsrc.go:357`).
   - The hub rebuilds its pins wholly from the checkout (`config-server/hubseal.go:70`).
   - So whoever controls the GitHub ref can serve any older signed commit. That un-lists a
     blocklisted key, or un-rotates a root: the hub's pin reverts, and members re-fold "the
     last bundle's rotations, nothing older" after a restart
     (`config-server/nodeagent/agent.go:181`).
   - ADR-0030's claim that GitHub is "a transport, not a root of trust" holds for forgery,
     not for replay.
   - *Cheapest mitigation:* refuse a tip that is not a descendant of the served one
     (go-git's ancestry check in `Sync`). Use the image's build commit as the floor after a
     restart.

## Surprises

- **ADR-0018 is stale against the code on the unseal shape.** The ADR rules "ONE EIP-712
  typed-data signature"
  (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:190`).
  The code takes two EIP-191 signatures (`config-server/hubseal.go:21`,
  `config-server/issuer/issuer.go:22`; decision `ce8`). The domain model already draws two
  (`docs/desired-state/domain-model.md:172`).
- **The persisted mark defeats ADR-0019's stated recovery** from a lying issuer
  (`config-server/nodeagent/agent.go:655` vs
  `docs/technical/adrs/0019-time-is-a-trust-input-iat-low-water-mark-bounds-rollback.md:150`).
- **The speak-as group caveat is all groups** (`config-server/issuer/issuer.go:253`). The
  verifier-side machinery is literal and tested, but it narrows nothing in this deployment.
- **The hub and the members disagree about the epoch-0 pin.** The hub reads `policy0` from
  git (`config-server/hubseal.go:231`). A member always starts trivial
  (`config-server/nodeagent/agent.go:574`). Today the file is trivial
  (`talos/pins/eth-0xf56863bf40a75dc3c632c17fc65aa2eb06a89406.json:4`), so they agree. A K7
  edit makes them diverge without either side noticing.
- **Stale comment.** `config-server/issuer/issuer.go:24` still says the `MasterMessage`
  signature serves "the nebula CA". `config-server/hubseal.go:14` records that the CA left in
  Phase 4.
- **A possible nil dereference.** `Issuer.Mint` checks `Serving()` and only then dereferences
  `*i.SpeakAs()` (`config-server/issuer/issuer.go:432`). A `Seal()` from `reloadPins` in
  between would dereference nil. I infer it is a narrow race. I did not test it.

## Open questions

- **Does root rotation strand every member?** Renewal compares speak-as issuers literally
  (`sap:protocol/actor/renew.go:270`). Receivers drop the old root through the pin hop. What
  would settle it: a talos-side test that rotates the hub's pin and beats an existing member,
  or a reading of `talos-config-d0o0`'s rollout notes.
- **Is `CONFIG_SERVER_ADMIN_TOKEN` set in production?** Settle with
  `fly secrets list -a marnyg-talos-config` (names only). If it is unset, K9 does not exist.
- **Can a K4 thief impersonate the hub to members** that have not yet learned the new hubkey?
  It would bind the dead key's EndpointId on the relay and answer `#bundle` with its own
  blocklist and name map. The relay gate is open while cold (`config-server/relayadmit.go:83`).
  Settle with an iroh-tagged e2e test, not reading.
- **Is the GitHub branch protection on `main`** (force-push refusal) the intended control
  against rollback? If so, it is an account-level control, which invariant 3 says is not a
  root.
- **Should a verifier cap a speak-as lifetime?** It would bound K1 theft's tail. Settle in
  sap's `authorize.qnt` before touching Go.

## How this was verified

Ran (all green):

```
cd config-server && go test -count=1 ./issuer/ ./policy/ ./gitsrc/ ./masterderive/ ./boottoken/ ./nodeagent/
  ok issuer 0.228s · policy 0.056s · gitsrc 0.655s · masterderive 0.008s · boottoken 0.002s · nodeagent 5.045s
cd ~/git/sap/protocol && go test -count=1 ./cert/ ./actor/ ./clock/
  ok cert 28.811s · actor 0.260s · clock 2.379s
```

These are the untagged suites. The iroh-tagged suite (`scripts/test-iroh.sh`) was not run.

The suites exercise:

- cross-hubkey renewal (`sap:protocol/actor/actor_test.go:489`);
- pin laws;
- the mark.

None of them was written to test the attacker paths above. Laundering, rollback, mark
persistence and the `policy0` check are inferences from the cited code. No new test was
written. The scratch area `/tmp/swarm/x-attacker.work/` holds only the test logs.

Only read, not run:

- the ADRs (0018, 0019, 0024, 0030 here; sap 0010, 0011);
- the code paths cited above.

Not touched: the live hub, fly secrets, `kubeconfig`, `talos/talosconfig`, any `.age` file.
