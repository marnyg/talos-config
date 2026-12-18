# Blank metal to cluster member, as sequence diagrams
> Method: Mermaid sequence diagrams, every arrow numbered and backed by a citation. Scope: hub unseal (precondition), first contact, the owner's approval, the first installed boot, and a reinstall, for a Talos machine under `talos/machines/`. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I read the provisioning path in code order (`config-server/oauth.go`,
`config-server/main.go`, `config-server/deviceflow/deviceflow.go`,
`config-server/nodeenroll.go`, `config-server/boottoken/boottoken.go`,
`config-server/kms.go`, `config-server/nodeagent/`,
`config-server/bootstrap.go`, `config-server/hubseal.go`,
`config-server/gitsrc/gitsrc.go`), then used the tests as the script
(`config-server/approval_test.go:42`,
`config-server/nodeenroll_test.go:69`,
`config-server/bootstrap_test.go:37`) and drew one arrow per message
that crosses a trust boundary. Each diagram uses `autonumber`; the
numbered legend under it gives, per arrow, the line that makes it true
and what is signed or verified on that hop.

What this method shows well:

- **Order and who speaks first.** The machine always initiates
  (device flow, KMS, enrollment); the hub only initiates once a member
  cert exists (auto-bootstrap over the identity plane).
- **Where a signature is checked, and by whom.** A sequence diagram
  forces each verification onto a lifeline.
- **What a reinstall replays.** Laying diagram 4 beside diagrams 2 and
  3 makes the repeated arrows, and the human arrows among them,
  countable.

What it cannot show:

- **State that persists across diagrams.** Git (the machine directory),
  the hub's in-memory master and the node's EPHEMERAL partition span
  all the diagrams. I list them in a table instead.
- **Failure branches.** Each diagram is the happy path plus at most one
  `alt`. Retries (sealed hub, `slow_down`, 503 from a sealed Issuer)
  are named in the legend, not drawn.
- **Talos internals.** Talos's side of the device flow, the install and
  the LUKS work are a black box here. I cite the repo's description of
  the kernel arguments (`CLAUDE.md:109`), not Talos source.
- **Whether the live deployment matches.** I did not touch the cluster
  or the hub (no kubectl, talosctl or network).

Vocabulary is the glossary's: *hub*, *member*, *Kit*, *boot token*,
*speak-as*, *NodeId*, *beat*, *identity plane*.

## The cast

| Lifeline | What it is | Holds |
|---|---|---|
| Owner | the human: wallet `0xf568…9406` plus `~/.ssh/id_ed25519` (`docs/desired-state/invariants.md:90`) | the only roots of trust |
| GitHub | transport for the signed git tip, not a root of trust (`config-server/gitsrc/gitsrc.go:9`) | `talos/machines/MAC/` |
| Hub | `config-server` on fly, one process: HTTPS, the device flow, `/config`, KMS on `:8443`, enrollment, the Issuer | master and hubkey, in memory only |
| Node | Talos in maintenance mode, later installed | disk key (LUKS), served config in STATE |
| Agent | `p0agent`, the node's system extension (`docs/technical/adrs/0023-own-the-talos-install-image-for-third-party-extensions.md:71`) | NodeId seed and Kit under `/var/lib/p0agent` (`config-server/nodeagent/state.go:3`) |

## Diagram 0: the precondition, a hub that can serve

Every later diagram needs an unsealed hub. A sealed hub refuses
`/config` (`config-server/main.go:70`), KMS (`config-server/kms.go:12`)
and enrollment (`config-server/nodeenroll.go:98`). A deploy re-seals
(`docs/technical/guides/reinstall.md:28`). The unseal is per hub
process, not per machine.

```mermaid
sequenceDiagram
    autonumber
    actor Owner
    participant Hub
    Owner->>Hub: POST /status/login, signature over login message and nonce
    Hub-->>Owner: session cookie (12 h)
    Owner->>Hub: POST /unseal, signature over MasterMessage
    Hub->>Hub: recover signer, check allowlist, master = KDF(signature), age-decrypt repo secrets
    Owner->>Hub: POST /unseal, speakas_signature over the Issuer proposal
    Hub->>Hub: verify speak-as, wallet must equal the master's wallet
    Hub-->>Owner: hub unsealed, hub identity unsealed
```

1. Login. `config-server/status.go:104` recovers the EIP-191 signer
   over `loginMessage` (`config-server/session.go:33`), whose nonce is
   single-use (`config-server/session.go:69`). **Signed:** a session
   only. The message prefix differs from both other messages so the
   signature grants nothing else (`config-server/session.go:31`).
2. `config-server/session.go:27`: the session lasts 12 h and lives in
   memory. **Verified:** nothing further. A restart logs everyone out.
3. `config-server/hubseal.go:536` calls `unsealWithSignature`
   (`config-server/hubseal.go:392`). **Signed:** the frozen
   `MasterMessage` (`config-server/masterderive/masterderive.go:44`).
   This signature *is* the master. It must never be published
   (`config-server/masterderive/masterderive.go:41`).
4. `config-server/hubseal.go:396` recovers the signer.
   `config-server/hubseal.go:400` checks the allowlist.
   `config-server/hubseal.go:403` derives the master.
   **Verified:** the age decrypt is the wallet check. A wrong wallet
   derives a key that is not the committed recipient
   (`config-server/hubseal.go:479`, decrypt at
   `config-server/hubseal.go:492`).
5. `config-server/hubseal.go:544` calls `unsealIssuer`. **Signed:** a
   `speak-as` from the wallet to this process's fresh hubkey
   (`docs/technical/adrs/0018-unseal-is-a-speak-as-delegation-to-an-ephemeral-hub-key.md:127`).
6. `config-server/hubseal.go:444`. **Verified:** that the hub's pins
   admit the signer, and that it is the wallet that unsealed the master
   (`config-server/hubseal.go:447`, decision `ce8` at
   `config-server/hubseal.go:21`).
7. `config-server/hubseal.go:551`. Afterwards `/sealed` returns 200
   (`config-server/hubseal.go:556`).

Arrows 1, 3 and 5 are three wallet signatures. None of them names a
machine.

## Diagram 1: first contact

A blank machine boots the owned install image with the device-flow
kernel arguments (`CLAUDE.md:109`). It knows nothing owner-held. Its
first fetch trusts web PKI: this is invariant 3's stated exception
(`docs/desired-state/invariants.md:93`).

```mermaid
sequenceDiagram
    autonumber
    participant Node
    participant Hub
    actor Owner
    participant GitHub
    Node->>Hub: POST /device/code client_id, uuid, mac, serial
    Hub-->>Node: device_code, user_code, verification_uri
    loop every 5 s until approved or 10 min
        Node->>Hub: POST /token device_code
        Hub-->>Node: authorization_pending
    end
    Owner->>Hub: GET /status (session)
    Hub-->>Owner: pending card showing user_code, mac, uuid, and the message to sign
    Owner->>GitHub: push ssh-signed commit adding talos/machines/MAC/ (name, uuid, diskEncryption)
    Hub->>GitHub: ls-remote, then fetch the moved tip
    Hub->>Hub: verify SSHSIG against the baked allowed-signers, materialize, decrypt, swap
```

1. `config-server/oauth.go:64`. Every non-OAuth form field is recorded
   as machine identity (`config-server/oauth.go:76`). **Signed:**
   nothing. The MAC, UUID and serial are claims.
2. `config-server/oauth.go:88` opens the pending authorization
   (`config-server/deviceflow/deviceflow.go:150`) with a fresh nonce
   (`config-server/deviceflow/deviceflow.go:159`). The reply is at
   `config-server/oauth.go:92`. **Verified:** only `client_id`, if one
   is configured (`config-server/oauth.go:71`). The authorization lives
   in memory for `AuthTTL` = 10 min
   (`config-server/deviceflow/deviceflow.go:23`).
3. `config-server/oauth.go:103` → `Poll`
   (`config-server/deviceflow/deviceflow.go:258`). Faster than
   `PollInterval` gets `slow_down`
   (`config-server/deviceflow/deviceflow.go:269`).
4. `config-server/deviceflow/deviceflow.go:276`.
5. `config-server/status.go:61`: without a session the page renders
   the login form (`config-server/status.go:70`), which is diagram 0
   arrow 1.
6. `config-server/status.go:783` builds the card, with the canonical
   approve and deny messages from `approvalMessage`
   (`config-server/oauth.go:26`). **Shown, not signed:** the hardware
   identity. The UUID is "shown on /status at approval" so the owner
   can declare it (`config-server/machines/machines.go:26`).
7. Owner's commit. Commits are ssh-signed by the owner key (repo
   `AGENTS.md`). **Signed:** the whole tree, by `~/.ssh/id_ed25519`.
   The directory is the ratified config selection
   (`docs/desired-state/invariants.md:144`), and it makes the machine
   set enumerable from git (`docs/desired-state/invariants.md:28`).
   A disk-encrypted machine cannot be served without `uuid`
   (`config-server/machines/machines.go:56`).
8. `config-server/gitsrc/gitsrc.go:342` (head), then
   `config-server/gitsrc/gitsrc.go:349` (commit). The poll is 3 min, or
   sooner on `POST /git/nudge`
   (`docs/technical/adrs/0030-hub-serves-talos-from-the-signed-git-tip.md:95`).
9. `config-server/gitsrc/gitsrc.go:357` calls `Verify`
   (`config-server/gitsrc/gitsrc.go:132`). **Verified:** SSHSIG over the
   tip against the hub's baked copy of `talos/allowed-signers`, never
   the fetched copy (`config-server/gitsrc/gitsrc.go:11`). Then
   decrypt (`config-server/gitsrc/gitsrc.go:381`) and atomic swap
   (`config-server/gitsrc/gitsrc.go:392`). A failed check keeps the
   previous tree (`config-server/gitsrc/gitsrc.go:13`).

Arrows 7 to 9 can come before arrow 1 when the owner already knows the
MAC and UUID. They must land before the config is served in diagram 2:
an undeclared MAC gets 404 even with a valid token
(`config-server/main.go:155`).

## Diagram 2: the owner's approval

This is the signature the north star names
(`docs/vision.md:9`, `docs/desired-state/goals.md:12`). It authorizes
**one config serve to one MAC**. Membership comes from the boot token
inside that config (diagram 3).

```mermaid
sequenceDiagram
    autonumber
    actor Owner
    participant Hub
    participant Node
    Owner->>Hub: POST /verify user_code, action=approve, signature
    Hub->>Hub: rebuild approval message from the stored nonce, recover signer, check allowlist
    Hub->>Hub: mark the authorization approved
    Node->>Hub: POST /token device_code
    Hub-->>Node: access_token (single-use, 10 min, bound to the MAC)
    Node->>Hub: GET /config?mac=MAC, Authorization Bearer
    Hub->>Hub: validate token kind and MAC
    Hub->>Hub: compose base + patches + diskEncryption block + agent patch with a fresh boot token
    Hub-->>Node: machine config YAML
    Hub->>Hub: consume the token, record the fetch
```

1. `config-server/oauth.go:151`. Signing can be done in the browser or
   headless with `cast wallet sign` (`CLAUDE.md:123`). **Signed:**
   `talos config-server machine approval / action / user_code / nonce`
   (`config-server/oauth.go:28`). The bytes name neither the MAC nor
   the machine's name (see Surprises).
2. `config-server/oauth.go:164` → `authorizeAdmin`
   (`config-server/oauth.go:203`). The nonce comes from server memory
   (`config-server/oauth.go:205`). The signer is recovered offline
   (`config-server/oauth.go:209`, `config-server/ethsig/ethsig.go:34`)
   and compared with `--admin-address`
   (`config-server/oauth.go:214`). **Verified:** EIP-191, EOA only, no
   chain RPC (`docs/desired-state/invariants.md:11`). A signature over
   `deny` cannot approve (`config-server/approval_test.go:72`). A
   non-allowlisted key gets 403 (`config-server/approval_test.go:63`).
   The break-glass admin token is the other way in
   (`config-server/oauth.go:224`).
3. `config-server/oauth.go:183` → `Approve`
   (`config-server/deviceflow/deviceflow.go:206`).
4. `config-server/oauth.go:113`.
5. `config-server/deviceflow/deviceflow.go:284` retires the
   authorization and mints a random token that carries the captured
   identity (`config-server/deviceflow/deviceflow.go:286`) and lives
   `TokenTTL` = 10 min (`config-server/deviceflow/deviceflow.go:25`).
   Test: `config-server/approval_test.go:84`.
6. `config-server/main.go:173`. `/config` is gated only because the fly
   entrypoint passes `--require-auth` (`fly/entrypoint.sh:57`;
   `config-server/main.go:182`).
7. `config-server/deviceflow/deviceflow.go:308`. **Verified:** the token
   is unused and unexpired, kind `machine`
   (`config-server/deviceflow/deviceflow.go:316`), and its captured MAC
   equals the requested one (`config-server/deviceflow/deviceflow.go:319`).
8. `config-server/main.go:191` → `composeFor`
   (`config-server/main.go:147`) → `serveTimePatches`
   (`config-server/main.go:56`). The tree is the signed tip
   (`config-server/main.go:148`). A sealed hub refuses
   (`config-server/main.go:67`). The disk block comes from
   `diskEncryptionPatch` (`config-server/kms.go:178`): slot 0 is the
   network KMS, slot 1 a passphrase derived from (master, UUID)
   (`config-server/kms.go:183`). The agent patch
   (`config-server/nodeenroll.go:51`) carries a boot token
   (`config-server/nodeenroll.go:55`) and the `<name>.<zone>` certSAN
   (`config-server/nodeenroll.go:70`). **Signed:** the boot token is
   `bt1.` + payload + HMAC-SHA256 under `BootTokenKey(master)` over
   {mac, iat, nonce} (`config-server/boottoken/boottoken.go:69`,
   `config-server/masterderive/masterderive.go:123`). No private key is
   served (`config-server/nodeenroll_test.go:97`).
9. `config-server/main.go:199`.
10. `config-server/main.go:201`: the token is burned only after a
    successful serve. `recordFetch` is the `/status` "last fetch"
    (`config-server/main.go:127`).

## Diagram 3: the first installed boot

No human arrow here. This is the "everything else is automatic" half
of the north star.

```mermaid
sequenceDiagram
    autonumber
    participant Node
    participant Agent
    participant Hub
    Node->>Hub: KMS Seal(node UUID, fresh disk key) on 8443
    Hub-->>Node: AES-GCM blob under a key derived from (master, UUID)
    Note over Node: install owned image, reboot
    Node->>Hub: KMS Unseal(node UUID, blob)
    Hub-->>Node: disk key
    Agent->>Agent: no key file, mint a NodeId seed
    Agent->>Hub: POST /mesh/enroll/node, NodeId and boot token
    Hub->>Hub: HMAC and TTL, MAC still in git, Issuer serving, replay guard
    Hub-->>Agent: Kit = member cert, beat grant, speak-as
    Agent->>Agent: CheckKit, pin the speak-as wallet, sign consent to the Owner
    alt the only declared control plane
        Hub->>Agent: dial apid facet, presenting the hub bundle
        Agent->>Agent: Authorize under its own consent
        Hub->>Node: ServiceList over the facet, etcd waiting twice
        Hub->>Node: Bootstrap with a 1 h os-admin cert
    end
```

1. `config-server/kms.go:110`. The policy is "open but logged"
   (`config-server/kms.go:13`). **Signed:** nothing on the request. The
   UUID is remembered for this hub process
   (`config-server/kms.go:126`). The endpoint is WAN, not the mesh
   (`config-server/kms.go:22`; invariant 4 at
   `docs/desired-state/invariants.md:101`).
2. `config-server/kms.go:120`, key `KMSSealKey`
   (`config-server/masterderive/masterderive.go:109`).
3. `config-server/kms.go:138`. **Verified:** the UUID is declared in a
   `meta.yaml`, or was sealed by this process
   (`config-server/kms.go:151`). The blob authenticates under the
   derived key (`config-server/kms.go:156`). Test:
   `config-server/kms_test.go:79`.
4. `config-server/kms.go:165`.
5. `config-server/nodeagent/agent.go:199` → `State.Key`
   (`config-server/nodeagent/state.go:66`). With no file it draws 32
   random bytes (`config-server/nodeagent/state.go:75`). **Never
   derived from hardware or the master** (invariant 6,
   `docs/desired-state/invariants.md:148`).
6. The enroll loop is at `config-server/nodeagent/agent.go:320`, the
   call at `config-server/nodeagent/agent.go:514`, the client at
   `config-server/nodeagent/hubclient.go:91`. HTTPS on the provisioning
   plane, not the overlay (`config-server/nodeenroll.go:7`).
7. `config-server/nodeenroll.go:84`. **Verified:** HMAC and TTL
   (`config-server/nodeenroll.go:104` →
   `config-server/boottoken/boottoken.go:110`, TTL 1 h at
   `config-server/boottoken/boottoken.go:41`). The MAC is still
   declared (`config-server/nodeenroll.go:118`): deleting the directory
   un-approves. The Issuer holds a speak-as
   (`config-server/nodeenroll.go:126`), checked *before* the replay
   guard so a sealed Issuer cannot burn the token. Single use per hub
   process (`config-server/nodeenroll.go:130`,
   `config-server/boottoken/boottoken.go:135`). Tests:
   `config-server/nodeenroll_test.go:111` (Issuer sealed → 503),
   `config-server/nodeenroll_test.go:140` (replay → 409),
   `config-server/nodeenroll_test.go:149` (undeclared MAC → 401).
8. `config-server/nodeenroll.go:135` → `Issuer.Mint`
   (`config-server/issuer/issuer.go:419`). **Signed by the hubkey:** a
   member cert to the NodeId with name and groups from git
   (`config-server/issuer/issuer.go:440`), 90 d
   (`config-server/issuer/issuer.go:56`), and a beat grant
   (`config-server/issuer/issuer.go:450`). It is delivered with the
   wallet's speak-as, which makes the hubkey's signature count as the
   wallet's.
9. `config-server/nodeagent/agent.go:519` persists the Kit.
   `CheckKit` (`config-server/nodeagent/hubclient.go:131`) verifies the
   three signatures (`sap:protocol/cert/sign.go:81`) and that the
   speak-as names the issuer
   (`config-server/nodeagent/hubclient.go:142`). `installAuthority`
   pins the speak-as issuer as the Owner
   (`config-server/nodeagent/agent.go:542`, trivial pin at
   `config-server/nodeagent/hubclient.go:153`) and signs the node's
   consent to it (`config-server/nodeagent/agent.go:544`). **Signed by
   the NodeId:** consent for exactly the forwarded facets.
10. Only one declared control plane
    (`config-server/bootstrap.go:223`).
    `config-server/bootstrap.go:346` → `dialMember`
    (`config-server/hubcaller.go:111`). The hub is an ordinary caller
    under the policy row `{facet: apid, host: hub}`
    (`talos/mesh-policy-v3.yaml:65`).
11. The node is the verifier. It reads no git and no registry
    (`config-server/nodeagent/agent.go:30`). The decision is the
    protocol's `Authorize` (`sap:protocol/cert/authorize.go:734`).
12. `config-server/bootstrap.go:281`. The streak rule is at
    `config-server/bootstrap.go:105`, with tests at
    `config-server/bootstrap_test.go:37` and
    `config-server/bootstrap_test.go:67`. **Verified (TLS):** apid's
    cert against `<name>.mesh.internal`, the SAN injected in diagram 2
    arrow 8 (`config-server/bootstrap.go:334`).
13. `config-server/bootstrap.go:314`. The client cert is minted from the
    OS CA in the composed CP config, 1 h
    (`config-server/bootstrap.go:367`). **Signed:** an `os:admin` X.509
    cert, by the Talos OS CA, which is cluster secret material the hub
    already holds (`config-server/bootstrap.go:8`).

A worker gets no arrow 10 to 13. Its kubelet joins on cp1's declared
LAN address, with no overlay
(`docs/desired-state/invariants.md:111`).

## Diagram 4: what a reinstall replays

The runbook: reset, find the node, approve, apply, bootstrap (CP only),
verify (`docs/technical/guides/reinstall.md:64`).

```mermaid
sequenceDiagram
    autonumber
    actor Owner
    participant Node
    participant Agent
    participant Hub
    Owner->>Node: talosctl reset, whole disk, reboot
    Node->>Hub: POST /device/code (new user_code)
    Owner->>Hub: POST /verify, wallet signature over the new user_code and nonce
    Node->>Hub: POST /token, then GET /config
    Hub-->>Node: same name, same diskEncryption block, NEW boot token
    Node->>Hub: KMS Seal, then after reboot Unseal (UUID declared)
    Agent->>Agent: key file gone with EPHEMERAL, mint a NEW NodeId
    Agent->>Hub: POST /mesh/enroll/node, NEW NodeId and boot token
    Hub-->>Agent: Kit, same name and groups, new audience
    alt control plane, bootstrap loop already done in this hub process
        Owner->>Node: talosctl bootstrap
    else control plane, hub restarted since (re-sealed)
        Hub->>Node: auto-bootstrap as in diagram 3
    end
```

1. `docs/technical/guides/reinstall.md:66`. This needs the owner's
   `talosconfig` (admin client cert), physical or LAN access
   (`docs/technical/guides/reinstall.md:22`).
2. As diagram 1 arrows 1 and 2. The DHCP lease moves, and nothing may
   depend on it (`docs/technical/guides/reinstall.md:75`).
3. `docs/technical/guides/reinstall.md:80` ("waits for a wallet
   signature"). Code: diagram 2 arrows 1 and 2. **Signed:** a new
   approval message. The nonce is new per authorization
   (`config-server/deviceflow/deviceflow.go:159`), so no earlier
   signature replays.
4. Diagram 2 arrows 4 to 10.
5. **Re-derived, not stored:** the disk block depends only on
   (master, UUID) (`config-server/kms.go:177`), and a directory rename
   leaves it byte-identical (`config-server/kms_test.go:265`,
   `docs/technical/adrs/0028-break-glass-passphrase-binds-to-the-install-not-the-selector.md:80`).
   Every serve mints a fresh boot token
   (`config-server/nodeenroll_test.go:158`).
6. `config-server/kms.go:151`: the declared UUID means no grace window
   is needed.
7. `config-server/nodeagent/state.go:74`: no file, new seed. The
   member key is the one thing a reinstall cannot re-derive
   (`docs/desired-state/invariants.md:35`).
8. Diagram 3 arrows 6 and 7.
9. `config-server/nodeenroll.go:135`: name from `machines.DNSName`
   (`config-server/machines/machines.go:72`). Two NodeIds now share
   the name; dials pick the newest member cert
   (`config-server/hubcaller.go:107`).
10. `config-server/bootstrap.go:96`: once `done`, `next` returns
    `actNone` forever, and `attempted` blocks a second call
    (`config-server/bootstrap.go:105`). Test: "done state must be
    terminal even if etcd flaps" (`config-server/bootstrap_test.go:60`).
    So a cp1 wipe under a hub that has seen etcd running needs the
    manual step (`docs/technical/guides/reinstall.md:92`).
11. State is in memory, and a restart re-observes
    (`config-server/bootstrap.go:22`). A restart also re-seals
    (diagram 0).

### What survives, what is replayed, what is lost

| Item | Where it lives | On reinstall | Cited |
|---|---|---|---|
| Machine directory (name, uuid, patches) | git, signed tip | survives, untouched | `config-server/nodeenroll.go:112` |
| Device-flow approval | hub memory, 10 min | **replayed: new wallet signature** | `docs/technical/guides/reinstall.md:80` |
| Served config | node STATE | re-served, same except the boot token | `config-server/main.go:165` |
| Boot token | in the served config | new one, old one dead (TTL 1 h) | `config-server/boottoken/boottoken.go:41` |
| Disk key | LUKS header | new, sealed under the same derived key | `config-server/kms.go:120` |
| Break-glass passphrase | nowhere (derived) | identical | `config-server/kms.go:183` |
| NodeId | `/var/lib/p0agent/key` | **lost, re-minted** | `config-server/nodeagent/state.go:29` |
| Member cert / Kit | `/var/lib/p0agent/kit.json` | lost, re-issued with the same name | `config-server/nodeagent/state.go:33` |
| etcd (cp1) | node disk | lost; no backup target yet | `docs/technical/guides/reinstall.md:135` |

## Where the human is

Every point on the path where a person must act. For each one: why it
cannot be automated without breaking an invariant.

1. **Booting the box with the device-flow kernel arguments**
   (`CLAUDE.md:109`). Physical. Nothing owner-held is on the box yet
   (`docs/desired-state/invariants.md:94`).
2. **Declaring the machine in git: an ssh-signed commit of
   `talos/machines/MAC/`, including `uuid` when the disk is encrypted**
   (`config-server/machines/machines.go:56`). The hub serves only a tip
   the owner key signed (`docs/desired-state/invariants.md:65`). If the
   hub wrote this itself, the compiler would be writing its own input,
   and git would stop being the owner's ratification (invariants 2 and
   6).
3. **Logging in to `/status` with the wallet**
   (`config-server/status.go:104`), unless a 12 h session is still
   open. The approve message embeds a nonce that is shown only on that
   page (`config-server/status.go:785`). The break-glass admin token is
   the alternative (`config-server/oauth.go:224`). Invariant 3 forbids
   hosted accounts, so the session is wallet-rooted.
4. **The approval signature, once per config serve**
   (`config-server/oauth.go:209`). Invariant 6 requires "per-machine,
   single-use" human ratification
   (`docs/desired-state/invariants.md:147`). With `--require-auth`
   (`fly/entrypoint.sh:57`), every `/config` serve to a machine needs
   one. That includes a reinstall
   (`docs/technical/guides/reinstall.md:80`).
5. **Unsealing the hub after every deploy or restart: two signatures,
   plus the login** (`config-server/hubseal.go:21`). The master and
   hubkey authority exist only in memory (invariant 8,
   `docs/desired-state/invariants.md:157`; ADR-0018). An automatic
   unseal would need the key at rest.
6. **Recording a UUID that sealed while undeclared**, before the next
   hub restart. Otherwise the KMS grace window closes and the disk
   stops unsealing (`config-server/kms.go:132`). The allowlist is git
   (`config-server/kms.go:16`).
7. **Reinstall only: the reset** (`docs/technical/guides/reinstall.md:66`)
   **and, for cp1 under a hub that already saw etcd running, the
   manual `talosctl bootstrap`** (`config-server/bootstrap.go:96`).
   The reset is a decision. The bootstrap guard prevents split-brain
   (`config-server/bootstrap.go:12`), and loosening it is a design
   change, not an automation.

Counting for one new encrypted machine on an unsealed hub with a fresh
session: one physical boot, one signed commit, one wallet signature.
The north star counts only the last.

## Surprises

- **The reinstall costs a wallet signature that ADR-0015 and the model
  say it does not.** ADR-0015 lists "a wiped, approved machine still
  rejoins without a human act" as a driver
  (`docs/technical/adrs/0015-machine-keys-are-minted-on-the-machine.md:60`),
  and `approval.qnt` asserts `approvalActs == 1` after a wipe and
  rejoin (`verification/quint/approval.qnt:298`). The model's
  `serveConfigTo` has no human step
  (`verification/quint/approval.qnt:125`), but the code gates every
  serve on a device-flow token (`config-server/main.go:182`,
  `fly/entrypoint.sh:57`), and the runbook says so
  (`docs/technical/guides/reinstall.md:80`). ADR-0015 half-admits this
  ("fetching config is gated the same either way",
  `docs/technical/adrs/0015-machine-keys-are-minted-on-the-machine.md:98`).
  What is unattended is a **reboot** inside the Kit's life (no serve)
  and re-enrollment from a still-valid stored token. A wipe is not
  unattended. The model's `approvals` set reads as the git declaration,
  but its counter is named for wallet signatures
  (`verification/quint/approval.qnt:59`), and that naming hides the gap.
- **The approval signature does not cover the hardware.** The signed
  text is action + user_code + nonce (`config-server/oauth.go:28`). The
  MAC binding lives in server memory, captured from the machine's
  unauthenticated claim (`config-server/oauth.go:76`). Invariant 6 says
  approval "ratifies the name↔hardware binding". The signature ratifies
  a user code, and the hub supplies the binding.
- **A device-flow token without a MAC validates for every MAC.** If
  `/device/code` arrives without `mac`, the grant is unbound
  (`config-server/deviceflow/deviceflow.go:319`), and a test pins this
  as intended (`config-server/deviceflow/deviceflow_test.go:94`).
  Approving such a card hands out one serve of *any* declared
  machine's config, including cp1's, which carries the OS CA key
  (`config-server/bootstrap.go:418`). Vision principle 3 says approval
  is "identity-bound" (`docs/vision.md:46`).
- **The approval does not check git.** `/verify` approves any pending
  `machine` authorization (`config-server/oauth.go:183`). An
  undeclared MAC learns it is undeclared only at `/config` with a 404
  (`config-server/main.go:157`), after the signature has been spent.
- **Auto-bootstrap is once per hub lifetime, not once per cluster.**
  The header says "exactly once per cluster"
  (`config-server/bootstrap.go:12`). The state machine is terminal per
  process (`config-server/bootstrap.go:96`). The two agree only because
  a restart re-observes. For a cp1 reinstall the runbook's manual step
  is load-bearing, not legacy.
- **The node pins whichever wallet its first Kit names.** The pin is
  the Kit's speak-as issuer (`config-server/nodeagent/agent.go:542`),
  and the Kit came over web-PKI HTTPS. This is invariant 3's stated
  exception carried one step further than "the first config fetch":
  the first *enrollment* is trust-on-first-use too.

## Open questions

- **Does a reset node re-run the kernel-argument device flow, or sit in
  maintenance mode waiting for `apply-config`?** The runbook has both:
  step 3 approves a device flow and step 4 applies a config
  (`docs/technical/guides/reinstall.md:84`). It depends on where the
  boot medium's kernel arguments live after a whole-disk reset (USB,
  PXE, or the wiped install). Settled by one observed reset, or by the
  Talos docs on `talos.config` after `reset`.
- **What does Talos do on a `/config` 404 or 503 after a successful
  `/token`?** Retry the fetch with the same token (valid 10 min), or
  restart the device flow (a new signature)? This decides whether
  diagram 1's commit can trail the approval. Settled by Talos source or
  a test boot against an undeclared MAC.
- **Is the second wallet signature per reinstall intended?** Either
  ADR-0015's driver and `approval.qnt` need a "config serve is gated by
  a device-flow approval" step, or `/config` should accept a different
  gate for an already-declared MAC. This is the owner's call. The
  ADR's rejected option "signature-per-reinstall enrollment"
  (`docs/technical/adrs/0015-machine-keys-are-minted-on-the-machine.md:106`)
  is what the code does today at the config layer.
- **Does `CheckKit` need to tie the speak-as issuer to anything the
  node already trusts?** Today nothing on the node predates the Kit
  (see Surprises). The fix is the "bake the wallet into the boot image"
  idea (`docs/desired-state/invariants.md:98`), not v0.

## How this was verified

Run, from the worktree root at a82bdbe:

- `cd config-server && go test -count=1 -v -run 'TestHTTPSignatureApproval|TestNodeBootEnroll|TestBootState|TestStep|TestKMSUndeclaredPolicy|TestDiskEncryptionSurvivesRename|TestConfigRefusedWhileSealed|TestUnsealEndpointBothSignatures' .`
  → all 11 matched tests PASS. These are the untagged tests. The
  iroh-tagged agent runtime (`config-server/nodeagent/agent.go:1`) was
  **read, not run**.
- `go test -count=1 -run TestTokenNotBoundWithoutMAC -v ./deviceflow/`
  → PASS (the MAC-less grant validates for any MAC).
- `quint test approval.qnt --match reinstallTest` (quint 0.30.0 from
  the nix store, since `quint` was not on PATH) → `ok reinstallTest
  passed 10000 test(s)`. The model really does assert one approval
  across a wipe.

Read only: the rest of the cited code, ADR-0015/0018/0023/0028/0030,
`docs/technical/guides/reinstall.md`, `fly/entrypoint.sh`, and sap's
`protocol/cert` at 9f064ec. Not done: anything live (hub, cluster,
Talos console). The Talos side of the device flow and of KMS is
inferred from the repo's own descriptions, not from Talos source.
Mermaid syntax was written to the GitHub subset (`autonumber`, `loop`,
`alt`, `Note`, `actor`), but I did not render it.
