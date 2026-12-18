# The shared vocabulary, by concept graph and term-drift diff of the two glossaries

> Method: parse both glossaries, diff every shared entry word by word, build a "definition uses term" graph, and count each term's uses with `rg`. Scope: the talos glossary (`docs/desired-state/domain-model.md:422` to 1141) against sap's "Shared vocabulary — verbatim from the root scope" (`sap:docs/desired-state/domain-model.md:224`) and its protocol-native terms (`sap:docs/desired-state/domain-model.md:465`). Read against talos-config a82bdbe and sap 9f064ec.

## Method

Two Python scripts (Appendix) do the mechanical part:

1. **Parse.** A glossary entry is a top-level `- **Term** —` bullet. It runs to the next
   such bullet or heading. Result: 50 talos entries, 20 sap "shared" entries, 31 sap
   "protocol-native" entries.
2. **Match.** Terms are keyed by lower-casing and dropping parentheticals and
   backticks (`Verb (`can`)` → `verb`). Twelve sap shared entries match a talos entry.
   The other eight do not.
3. **Diff.** Whitespace is collapsed. Sap's trailing `_(root glossary: …)_` provenance
   note is stripped, since sap adds it by design. Then a word-level `difflib` diff runs.
   "Identical" means equal after those two steps.
4. **Graph.** Each term has aliases (`Sovereign / Owner` → `sovereign`, `owner`).
   A → B is an edge when A's definition text mentions an alias of B. For shared terms
   both definitions count. Longer aliases are matched first and mask their span, so
   "Starter kit" does not also count as "Kit". Six common English words (Time,
   Pin/View, Identity, Policy, Reply, Transport) only match when capitalised.
5. **Usage.** For each term, `rg` counts alias hits in talos-config and in sap. Both
   `domain-model.md` files are excluded, so a term that only its own glossary uses
   scores zero.

**What it can show:** where the "verbatim" copy is not verbatim, word for word. Which
terms exist on one side only. Which terms other definitions lean on (in-degree). Which
definitions lean on many others (out-degree). Which terms nothing else uses.

**What it cannot show:** whether a difference matters. I classified every diff by
reading both sides, and only that classification carries judgement. The graph is
lexical. "key" in "hot key" counts as a use of **Key**. "relay" counts as sap's
**Relay** actor even where talos means the hub's keyless iroh relay, which is a
homonym (see below). Usage counts are alias hits, not uses of the concept. The method
says nothing about whether the code matches either glossary. I made a few spot checks
against code, and each one is cited where it is used.

## Result in one table

| Bucket | Count | Terms |
|---|---|---|
| Shared, identical after normalisation | 3 | Actor, Sovereign / Owner, Delegate |
| Shared, differ only in provenance note | 1 | Verb |
| Shared, differ in substance | 8 | Grant, Consent grant, Facet, Attenuation, Speak-as, Time / `lw`, Authorize, Projection |
| In sap's "shared" section, absent from talos glossary | 8 | Chain-on-connect, Policy, Guardian, Rotation, Epoch, Pin / View, Equivocation, Membership profile |
| Talos glossary only | 38 | everything from Name map to Forgejo, except the 12 above |
| Same headword in talos and sap-native, different concept | 2 | Network, Provisioner |

Sap claims a verbatim copy in three places:
`sap:docs/desired-state/domain-model.md:12` ("copies the root definition verbatim"),
`sap:docs/desired-state/domain-model.md:229` ("copied verbatim so the two scopes
cannot drift") and `sap:docs/README.md:50`. The claim holds for 3 of the 12 matched
entries. Sap's README lists exactly those 12 terms as shared
(`sap:docs/README.md:45`). Its glossary's shared section holds 20.

## Drift table: shared terms whose definitions differ

Columns: talos line, sap line, word-level similarity (difflib ratio), and what differs.
Direction: **T⊃S** means sap dropped talos content. **S⊃T** means sap has content talos
lacks. **≠** means the two contradict.

| Term | talos | sap | ratio | Difference |
|---|---|---|---|---|
| Verb (`can`) | `docs/desired-state/domain-model.md:436` | `sap:docs/desired-state/domain-model.md:249` | 0.96 | Provenance only. Talos's `_(Pinned … 359.2.)_` moves into sap's tail note. Same rule text. |
| Grant | `docs/desired-state/domain-model.md:443` | `sap:docs/desired-state/domain-model.md:256` | 0.68 | T⊃S, a narrower rule. Talos: an *expired or unresolvable* cert does not renew (`docs/desired-state/domain-model.md:450`). Sap: only *expired*. Sap also drops the missed-nag corollary ("unseal, let one beat run, then deploy", `docs/desired-state/domain-model.md:455`) and the recipe sentence. Sap's tail renames the recipe `mesh-policy.yaml` (`sap:docs/desired-state/domain-model.md:265`). That file is `talos/mesh-policy-v3.yaml` (`docs/desired-state/domain-model.md:445`). |
| Consent grant | `docs/desired-state/domain-model.md:460` | `sap:docs/desired-state/domain-model.md:267` | 0.86 | S⊃T in currency. Talos still says "Today implicit (the node trusts the CA …)" (`docs/desired-state/domain-model.md:462`). Talos's own Node agent entry says the node signs its consent itself (`docs/desired-state/domain-model.md:804`), and so does the code (`config-server/nodeagent/agent.go:33`). Sap removed the stale sentence and generalised "node agent" to "receiver" (`sap:docs/desired-state/domain-model.md:269`). |
| Facet | `docs/desired-state/domain-model.md:466` | `sap:docs/desired-state/domain-model.md:273` | 0.39 | T⊃S and ≠. Sap drops the closed facet set, "the iroh relay is not a facet" (`docs/desired-state/domain-model.md:482`), kind ≡ facet vocabulary, natural ports and the route gate. Sap's tail note then lists "the closed talos set — `apid`, `kube-api`, `ingress-http`, `jellyfin`, `hub-http`, `relay`" (`sap:docs/desired-state/domain-model.md:289`). That contradicts talos twice: `jellyfin` was retired (`docs/desired-state/domain-model.md:471`) and the relay is not a facet. The code's table has no `jellyfin` or `relay` and has `rdp`, `syncthing`, `ssh` (`config-server/policy/policy.go:97` to 110). S⊃T as well: sap adds "a stream facet is not only the compatibility mode" (`sap:docs/desired-state/domain-model.md:292`). |
| Attenuation | `docs/desired-state/domain-model.md:595` | `sap:docs/desired-state/domain-model.md:321` | 0.74 | S⊃T. Talos states the consent side as a deployment habit: "the hub's consent shape stays `target: {hubkey, wallet}`" (`docs/desired-state/domain-model.md:602`). Sap states it as a rule: "a **consent** whose target is `["*"]` roots no chain" (`sap:docs/desired-state/domain-model.md:330`). The code enforces sap's version (`sap:protocol/cert/authorize.go:506`). Sap also adds "mixed rejects at decode" and "absent = ∅". No contradiction. |
| Speak-as | `docs/desired-state/domain-model.md:744` | `sap:docs/desired-state/domain-model.md:346` | 0.71 | T⊃S. Sap drops "rules quantify **one consented wallet**, never compare sets" and the `zpf` rule "caveats are literal on both sides" (`docs/desired-state/domain-model.md:753`). Sap's code still carries `zpf` (`sap:protocol/cert/authorize_speakas_test.go:12`), so the doc omits it but does not reverse it. Sap's tail adds the "cold-root / hot-key split" framing (`sap:docs/desired-state/domain-model.md:355`). |
| Time / low-water mark (`lw`) | `docs/desired-state/domain-model.md:654` | `sap:docs/desired-state/domain-model.md:411` | 0.63 | T⊃S. Sap drops the cert tuple `{iss, aud, can, cav, iat, exp, sig}` (`docs/desired-state/domain-model.md:659`), the list of which certs are "rooted", "expired-but-rooted certs still count", why the advance is uncapped, the starvation bound, and the residual about a lying `iat` (`docs/desired-state/domain-model.md:677`). Sap adds the model law name `invStrangerNeverAdvances` (`sap:verification/quint/clock.qnt:72`). |
| Authorize | `docs/desired-state/domain-model.md:617` | `sap:docs/desired-state/domain-model.md:429` | 0.28 | S⊃T and T⊃S, the largest drift. Sap adds **pins** as a receiver-held input (`sap:docs/desired-state/domain-model.md:433`, ADR-0011) and "never one from the caller's bundle". It also frames Authorize as `VerifyChain` plus a deployment layer. Talos has none of the pins, although its own Pin authority entry says "`Authorize` resolves a signer to the identity through the pin" (`docs/desired-state/domain-model.md:853`). Talos keeps the numbered steps, blocklist timing, the 1 h stream cap, and a model path that is no longer in this repo (`docs/desired-state/domain-model.md:652`). |
| Projection | `docs/desired-state/domain-model.md:681` | `sap:docs/desired-state/domain-model.md:459` | 0.85 | T⊃S. Sap drops "(bound + log only — invariant 1 …)" (`docs/desired-state/domain-model.md:686`), a talos invariant reference. |

Summary of direction. Sap dropped talos content in 7 of 8 substantive diffs (expected
for a deployment-free copy). Sap is *ahead* of talos in 3: Consent grant, Attenuation,
Authorize. Sap contradicts talos in 1: Facet's deployment note. So the root scope is
not the newer text for the two terms that reach into code most (Authorize, Consent
grant). The "authoritative" direction does not describe what happens.

### In sap's "shared" section, but not in the talos glossary

| Term | sap | talos-config uses (rg hits, docs / code) | Comment |
|---|---|---|---|
| Chain-on-connect | `sap:docs/desired-state/domain-model.md:297` | 0 / 0 | The stream-facet admission rule. Talos's Bundle entry describes the same mechanism without the name (`docs/desired-state/domain-model.md:890`). |
| Policy | `sap:docs/desired-state/domain-model.md:357` | 12 / 88 (capitalised only) | Homonym in talos: `talos/mesh-policy-v3.yaml`, package `config-server/policy`, section "Policy: payload, not identity" (`docs/desired-state/domain-model.md:296`). |
| Guardian | `sap:docs/desired-state/domain-model.md:364` | 0 / 31 | Talos mentions it only inside Pin authority (`docs/desired-state/domain-model.md:843`). |
| Rotation | `sap:docs/desired-state/domain-model.md:370` | 30 / 115 | |
| Epoch | `sap:docs/desired-state/domain-model.md:377` | 1 / 65 | |
| Pin / View | `sap:docs/desired-state/domain-model.md:380` | 40 / 176 | Talos glosses a different term, **Pin authority** (`docs/desired-state/domain-model.md:841`). |
| Equivocation | `sap:docs/desired-state/domain-model.md:405` | 0 / 12 | |
| Membership profile | `sap:docs/desired-state/domain-model.md:449` | 0 / 0 | Names the *talos* layer ("the talos layer", "bundle on connect"). Talos never uses the name. |

All eight came from sap ADRs 0010/0011 or later sap decisions
(`sap:docs/technical/adrs/0010-root-rotation-via-guardian-signed-epoch-chain.md:1`,
`sap:docs/technical/adrs/0011-receiver-resolves-root-keys-through-held-pins.md:1`).
They are protocol-native, but they sit under the "verbatim from the root scope" heading.

### Homonyms: one headword, two concepts

The diff only matches equal keys. These pairs were found by reading the
"talos only" and "sap-native" lists side by side.

| Word | talos meaning | sap meaning |
|---|---|---|
| Network | "sovereign-rooted bundle: namespace + admission policy + rendezvous services" (`docs/desired-state/domain-model.md:723`) | "a bundle a founder roots: {lighthouse endpoints, lighthouse identity, your publish-cap}" (`sap:docs/desired-state/domain-model.md:522`) |
| Provisioner | hub actor that provisions *machines*, a "Phase-1, fused instance" of spawner + provisioner (`docs/desired-state/domain-model.md:879`) | platform actor that renders a lease into a container and "never learns about birth" (`sap:docs/desired-state/domain-model.md:708`) |
| Relay | the hub's iroh relay: "a transport component, not an actor" (`docs/desired-state/domain-model.md:738`) | "an actor selling a `#relay` facet" (`sap:docs/desired-state/domain-model.md:560`) |
| Identity | retired as a name for the Owner (`docs/desired-state/domain-model.md:430`). Role is "abstract identity" (`docs/desired-state/domain-model.md:705`), Key "concrete identity" (`docs/desired-state/domain-model.md:712`) | "the *address* of a keypair: a short hash of the public key" (`sap:docs/desired-state/domain-model.md:471`) |
| Kit / Starter kit | `{member, beat_grant, speak_as}` (`docs/desired-state/domain-model.md:861`) | `{grants, locations}` (`sap:docs/desired-state/domain-model.md:653`) |
| Bundle | (a) connect-time bundle, (b) `#bundle` reply (`docs/desired-state/domain-model.md:890`) | a third sense inside sap's Network ("a bundle a founder roots") |

Talos knows about Provisioner, Relay and Kit and says so at the entry
(`docs/desired-state/domain-model.md:875`, `docs/desired-state/domain-model.md:482`). The
Network, Identity and Bundle pairs have no cross-reference on either side.

## Concept graph

Nodes are the 24 terms with the highest in-degree + out-degree over all 87 terms in the
union. Edges are every "definition uses term" pair among those 24 (169 edges). The number
on a node is its in-degree over the whole union. Blue: talos glossary (shared terms
included). Amber: sap shared-only. Green: sap protocol-native.

```mermaid
flowchart LR
  facet["Facet · 27"]:::talos
  key["Key · 45"]:::talos
  hub["Hub · 30"]:::talos
  actor["Actor · 32"]:::talos
  authorize["Authorize · 17"]:::talos
  grant["Grant · 22"]:::talos
  sovereign___owner["Sovereign / Owner · 23"]:::talos
  bundle["Bundle · 15"]:::talos
  envelope["Envelope · 19"]:::sapnative
  speak_as["Speak-as · 17"]:::talos
  provisioner["Provisioner (talos) · 9"]:::talos
  group["Group · 19"]:::talos
  kit["Kit · 11"]:::talos
  starter_kit["Starter kit · 8"]:::sapnative
  gateway["Gateway · 10"]:::talos
  chain_on_connect["Chain-on-connect · 2"]:::sapshared
  node_agent["Node agent · 3"]:::talos
  relay["Relay · 12"]:::sapnative
  verb["Verb (can) · 13"]:::talos
  name_map["Name map · 3"]:::talos
  location_record["Location record (reach-me-at) · 3"]:::sapnative
  spawner["Spawner · 5"]:::sapnative
  attenuation["Attenuation · 6"]:::talos
  lease["Lease · 7"]:::sapnative
  facet --> actor & chain_on_connect & envelope & gateway & grant & group & hub & key & node_agent & relay & sovereign___owner & verb
  hub --> actor & envelope & facet & gateway & key & provisioner & relay & speak_as
  actor --> gateway & hub & key & sovereign___owner
  authorize --> attenuation & bundle & facet & gateway & grant & group & hub & key & speak_as & verb
  grant --> actor & authorize & facet & group & hub & key & sovereign___owner & speak_as
  sovereign___owner --> actor & key
  bundle --> authorize & envelope & grant & key & kit & speak_as
  envelope --> actor & facet & key
  speak_as --> bundle & grant & group & hub & key & verb
  provisioner --> actor & facet & hub & kit & lease & sovereign___owner & spawner & starter_kit
  group --> authorize & grant & node_agent & sovereign___owner
  kit --> bundle & facet & gateway & grant & hub & key & sovereign___owner & speak_as & starter_kit
  starter_kit --> actor & envelope & facet & grant & kit & location_record & relay
  gateway --> actor & authorize & bundle & group & hub & key & kit & node_agent & relay
  chain_on_connect --> actor & authorize & bundle & envelope & facet & group & key & spawner & speak_as & starter_kit & verb
  node_agent --> actor & bundle & facet & grant & hub & key & kit & name_map & relay & speak_as
  relay --> actor & envelope & facet & key & starter_kit
  verb --> attenuation & facet & grant & relay & speak_as
  name_map --> actor & authorize & bundle & envelope & facet & grant & hub & key & relay & sovereign___owner
  location_record --> actor & attenuation & authorize & envelope & facet & hub & relay & verb
  spawner --> actor & envelope & key & kit & lease & provisioner & sovereign___owner & starter_kit
  attenuation --> actor & authorize & facet & grant & group & hub & key & sovereign___owner & speak_as & verb
  lease --> actor & facet & grant & provisioner & sovereign___owner & spawner
  classDef talos fill:#dbeafe,stroke:#1e40af
  classDef sapshared fill:#fef3c7,stroke:#92400e
  classDef sapnative fill:#dcfce7,stroke:#166534
```

How to read it:

- **Sinks** (many in, few out): Key (45 in, 0 out), Actor (32/4), Sovereign / Owner
  (23/4). These are the vocabulary's atoms. Their definitions are three to five lines
  (`docs/desired-state/domain-model.md:424`, `docs/desired-state/domain-model.md:712`).
- **Hubs** (many in, many out): Facet (27/19), Hub (30/11), Authorize (17/16), Grant
  (22/10). Facet's definition is the longest in either glossary: 64 lines from
  `docs/desired-state/domain-model.md:466`.
- **Sources** (few in, many out): Chain-on-connect (2/18), Node agent (3/16), Name map
  (3/14), Location record (3/14), Pin authority (0/12). These are mechanism
  descriptions that use the vocabulary and are rarely named back.
- **Cycles**: Actor ↔ Hub, Grant ↔ Authorize, Bundle ↔ Authorize, Bundle ↔ Kit. Actor
  names hub and gateway as examples (`docs/desired-state/domain-model.md:425`). So no
  term order is free of forward references.

### Load-bearing words with no glossary entry

Count of the 87 definitions that use each word (regex over definition bodies):

| Word | Definitions using it | Where it is actually defined |
|---|---|---|
| cert | 39 | sap: "The one primitive" (`sap:docs/desired-state/domain-model.md:21`). Talos: only inside the Time entry, "the primitive is `{iss, aud, can, cav, iat, exp, sig}`" (`docs/desired-state/domain-model.md:659`) |
| member | 31 | Talos Binding: "exactly the `member` cert … one thing, two names" (`docs/desired-state/domain-model.md:710`) |
| chain | 28 | Not defined as a term on either side |
| wallet | 18 | Talos Sovereign / Owner, implicitly (`docs/desired-state/domain-model.md:428`) |
| beat | 16 | Sap only: Renewal beat (`sap:docs/desired-state/domain-model.md:499`). Talos's beat is spread over Node agent and Cert classes |

The cert is the most-used concept in either glossary and has no talos entry.

## Defined but not used anywhere else

"Elsewhere" means `rg` over talos-config and sap, both `domain-model.md` files excluded,
plus the in-degree inside the union glossary. Exact phrase, case-insensitive, unless
noted.

| Term | Defined at | talos hits | sap hits | in-degree | Note |
|---|---|---|---|---|---|
| Signature distance | `docs/desired-state/domain-model.md:720` | 0 | 0 | 0 | Its only other use is a table header in the same file (`docs/desired-state/domain-model.md:188`) |
| Workload plane | `docs/desired-state/domain-model.md:1017` | 0 | 0 | 0 | |
| Volume robustness | `docs/desired-state/domain-model.md:1059` | 0 | 0 | 0 | |
| Storage tier / data class | `docs/desired-state/domain-model.md:1031` | 0 ("storage tier") | 0 | 0 | |
| Member runtime | `docs/desired-state/domain-model.md:785` | 0 | 0 | 1 | Used only by the next entry, Node agent |
| Owner-only permission | `docs/desired-state/domain-model.md:688` | 2 ("owner-only") | 0 | 0 | |
| Observability stack | `docs/desired-state/domain-model.md:1066` | 1 | 0 | 0 | |
| Pin authority | `docs/desired-state/domain-model.md:841` | 1 | 4 | 0 | Sap docs use it more than talos does |
| Mesh zone | `docs/desired-state/domain-model.md:982` | 4 | 0 | 0 | |
| Served tip | `docs/desired-state/domain-model.md:832` | 4 | 2 | 0 | |
| Data-plane credential | `docs/desired-state/domain-model.md:971` | 4 | 3 | 1 | |
| Chain-on-connect | `sap:docs/desired-state/domain-model.md:297` | 0 | 27 | 2 | Shared section, zero talos use |
| Membership profile | `sap:docs/desired-state/domain-model.md:449` | 0 | 10 | 1 | Names talos's layer; talos never says it |
| Equivocation / Customer / Self-lapse / Conformance vector | `sap:docs/desired-state/domain-model.md:405` and on | — | 22 / 72 / 13 / 12 | 0 | Used in sap code and docs, never by another glossary entry |

The first four talos rows are pure glossary entries. The words appear nowhere else in
either repo. The concepts may be in use under other words (Longhorn states, the ArgoCD
"workload" layer), but `rg` cannot tell.

## Reading order: five terms a newcomer needs first

Chosen from the graph. Each term has high in-degree, and as far as the cycles allow,
its definition uses only terms read before it.

1. **Actor** (`docs/desired-state/domain-model.md:424`). In-degree 32. Shortest of the
   load-bearing definitions. It brings in Key and Owner, and it is identical on both sides.
2. **Sovereign / Owner** (`docs/desired-state/domain-model.md:428`). In-degree 23. Uses
   only Actor, Key and Delegate. Every chain ends here. Also identical on both sides.
3. **Grant** (`docs/desired-state/domain-model.md:443`). In-degree 22. This is the
   delegation cert in use. Read sap's "one primitive" (`sap:docs/desired-state/domain-model.md:21`)
   alongside it, because "cert" (39 uses) has no talos entry. Watch the one
   substantive diff: talos's "unresolvable" rule.
4. **Facet** (`docs/desired-state/domain-model.md:466`). In-degree 27, out-degree 19.
   It is what grants name. Read sap's shorter version (`sap:docs/desired-state/domain-model.md:273`)
   first for the concept, then talos's for the closed set. Ignore sap's tail note on the
   talos set: it is wrong.
5. **Authorize** (`docs/desired-state/domain-model.md:617`). In-degree 17, out-degree
   16. Grant, Facet, Speak-as, Bundle, Group and Time meet here. Read sap's version
   (`sap:docs/desired-state/domain-model.md:429`) for the current inputs (pins).

Left out, with reasons. **Key** has the highest in-degree (45), but its definition uses
no other term, and Actor already introduces it. **Hub** (30) belongs to the deployment:
a protocol reader can skip it. **Speak-as** (17) is reached through Authorize step 2a.
**Envelope** (19, sap-native) is the next term for anyone reading sap.

## Surprises

- The "verbatim" copy holds for 3 of 12 matched entries. Nothing enforces it. No
  script, hook or CI job in either repo mentions the glossary. The rule's talos-side
  origin is ADR-0020 (`docs/technical/adrs/0020-monorepo-around-the-actor-protocol.md:108`).
  ADR-0052 superseded that ADR and says nothing about the glossary
  (`docs/technical/adrs/0052-the-protocol-lives-in-its-own-repo.md:8`).
- The drift runs both ways. The "authoritative" root is *behind* sap on Authorize (no
  pins) and Consent grant (still "today implicit"). Talos's Authorize is even behind
  talos's own Pin authority entry (`docs/desired-state/domain-model.md:853`).
- Sap's only contradiction sits in its provenance tail, not in the copied text: the
  talos facet set at `sap:docs/desired-state/domain-model.md:289`.
- Talos cites `verification/quint/authorize.qnt` (`docs/desired-state/domain-model.md:652`)
  and `clock.qnt` (`docs/desired-state/domain-model.md:674`). Neither file is in this
  repo now. They are `sap:verification/quint/authorize.qnt:70` and its sibling. The
  "Go `authorize()` in `0bc.1`" (`docs/desired-state/domain-model.md:653`) is
  `sap:protocol/cert/authorize.go:734`.
- The section after the glossary still points at `../../protocol/docs/sovereign-actor-protocol.md`
  and records the monorepo decision (`docs/desired-state/domain-model.md:1145`,
  `docs/desired-state/domain-model.md:1154`). Both have been stale since ADR-0052.
- Sap's **Identity** is "a short hash of the public key"
  (`sap:docs/desired-state/domain-model.md:471`). The code's `ed:` ids are the full
  64-hex Ed25519 public key (`sap:protocol/cert/cert.go:25`). Only `eth:` is a hash.
- The cert, the protocol's one primitive, has no talos glossary entry. Its tuple is
  defined in passing inside **Time** (`docs/desired-state/domain-model.md:659`).

## Open questions

- Is "verbatim" still the rule after ADR-0052? If yes, which side wins for Authorize and
  Consent grant, where sap is current and talos is stale? Settled by: an owner ruling,
  then a talos edit (pins, consent) and a sap edit (facet tail, `mesh-policy.yaml`).
- Is "unresolvable ⇒ no renewal" (`docs/desired-state/domain-model.md:450`) a protocol
  rule that sap dropped, or a hub rule that sap rightly left out? Settled by: finding
  where the renew path refuses a cert whose issuer's `speak-as` has expired. That would
  be the sap `actor` renew handler or `config-server/issuer`. I did not trace it.
- Should the eight sap-only "shared" terms move under "Protocol-native terms", or gain
  talos entries? Settled by: sap's README list (`sap:docs/README.md:45`), which already
  says 12.
- Do the zero-use talos terms (Signature distance, Workload plane, Volume robustness,
  Storage tier) name concepts that live on under other words? Settled by: reading the
  sections that introduced them. Usage counts cannot answer this.
- The graph's in-degrees are lexical. Would a hand-checked edge list change the top
  five? Settled by: reviewing `edges.txt` (scratch output) for false positives on Key,
  Group and Relay.

## How this was verified

- `python3 gloss.py drift` (Appendix A), run from the worktree root. Output: 3
  IDENTICAL, 9 DIFFER, 8 SAP-SHARED ONLY, 38 TALOS ONLY. The per-term opcode dumps
  behind the drift table are in `/tmp/swarm/x-glossary-map.work/drift.txt`.
- `python3 graph.py deg|edges|usage|mermaid 24` (Appendix B). The Mermaid block above
  is its verbatim output.
- I read every differing entry on both sides in full before writing its row.
- Code spot checks, read only, none executed: `config-server/policy/policy.go:97`
  (facet table), `config-server/nodeagent/agent.go:33` (self-signed consent),
  `sap:protocol/cert/authorize.go:41` (`Receiver.Pins`),
  `sap:protocol/cert/authorize.go:506` (wildcard consent refused),
  `sap:protocol/cert/actorid.go:12` (`ActorID` schemes),
  `sap:protocol/cert/rotation.go:399` (`Pin.Admits`).
- `rg -l -i "verbatim|glossary"` over both repos' `scripts/`, `.github/` and
  `.githooks/` returned nothing, so no enforcement exists.
- No tests were run. This method does not need them, and none of the claims depend on
  runtime behaviour.

## Appendix A: `gloss.py` (parse + drift)

```python
#!/usr/bin/env python3
"""Parse both glossaries, diff the shared vocabulary, build the term graph."""
import re, sys, json, difflib, os
T = "docs/desired-state/domain-model.md"
S = os.path.expanduser("~/git/sap/docs/desired-state/domain-model.md")

def parse(path, start, end):
    L = open(path).read().splitlines()
    out, cur = [], None
    for i in range(start - 1, end):
        l = L[i]; n = i + 1
        m = re.match(r'^- \*\*(.+?)\*\*', l)
        if m or l.startswith('#'):
            if cur: out.append(cur)
            cur = {"term": m.group(1), "line": n, "lines": [l]} if m else None
            continue
        if cur is not None:
            cur["lines"].append(l)
    if cur: out.append(cur)
    for e in out:
        while e["lines"] and not e["lines"][-1].strip(): e["lines"].pop()
        e["end"] = e["line"] + len(e["lines"]) - 1
        e["text"] = "\n".join(e["lines"])
    return out

tl = parse(T, 422, 1141)
sl_shared = parse(S, 224, 464)
sl_native = parse(S, 465, sum(1 for _ in open(S)))

def key(term):
    t = re.sub(r'`', '', term)
    t = re.sub(r'\s*\(.*?\)\s*', ' ', t)
    return t.strip().lower()

PROV = re.compile(r'\s*_\(root glossary:.*?\)_', re.S)
def norm(text, strip_prov=False):
    t = re.sub(r'\s+', ' ', text).strip()
    if strip_prov: t = PROV.sub('', t)
    return t

if __name__ == "__main__":
    mode = sys.argv[1] if len(sys.argv) > 1 else "drift"
    tk = {key(e["term"]): e for e in tl}
    if mode == "list":
        for name, es in (("talos", tl), ("sap-shared", sl_shared), ("sap-native", sl_native)):
            for e in es: print(name, e["line"], e["end"], key(e["term"]), "|", e["term"], sep="\t")
    if mode == "drift":
        for s in sl_shared:
            k = key(s["term"])
            t = tk.get(k)
            if not t:
                print(f"SAP-SHARED ONLY  sap:{s['line']}  {s['term']}"); continue
            a, b = norm(t["text"]), norm(s["text"], True)
            if a == b:
                print(f"IDENTICAL  talos:{t['line']} sap:{s['line']}  {s['term']}"); continue
            r = difflib.SequenceMatcher(None, a.split(), b.split())
            print(f"DIFFER  talos:{t['line']}-{t['end']} sap:{s['line']}-{s['end']}  {s['term']}  ratio={r.ratio():.2f}")
            aw, bw = a.split(), b.split()
            for op, i1, i2, j1, j2 in r.get_opcodes():
                if op != 'equal':
                    print(f"    {op}: T[{' '.join(aw[i1:i2])[:300]}]  S[{' '.join(bw[j1:j2])[:300]}]")
        sk = {key(s["term"]) for s in sl_shared}
        nk = {key(s["term"]) for s in sl_native}
        for e in tl:
            k = key(e["term"])
            tag = "also sap-native" if k in nk else ""
            if k not in sk: print(f"TALOS ONLY  talos:{e['line']}  {e['term']}  {tag}")
```

## Appendix B: `graph.py` (graph, usage, Mermaid)

```python
#!/usr/bin/env python3
"""Term graph (edge A->B: A's definition mentions B) and usage counts."""
import re, sys, os, subprocess, collections
sys.path.insert(0, os.path.dirname(__file__))
from gloss import tl, sl_shared, sl_native, key

# Aliases. CASE = match capitalised form only (common English words).
CASE = {"time / low-water mark", "pin / view", "identity", "policy", "reply", "transport"}
EXTRA = {
    "verb": ["verb", "verbs"], "time / low-water mark": ["low-water mark", "Time", "lw"],
    "authorize": ["Authorize"], "provisioner": ["provisioner"],
    "blocklist": ["blocklist"], "pin / view": ["Pin", "pins", "View"],
    "kms / disk encryption": ["KMS", "disk encryption"],
    "page / notifier": ["notifier"], "storage tier / data class": ["storage tier", "data class"],
    "sovereign / owner": ["sovereign", "Owner"], "stream facet / actor facet": ["stream facet", "actor facet"],
    "location record": ["location record"], "#birth facet": ["#birth"],
    "seq": ["seq"], "the agent product": ["agent product"],
    "cert classes and lifetimes": ["cert class", "cert classes"],
    "observability stack": ["observability stack"], "volume robustness": ["volume robustness"],
}
def aliases(term):
    k = key(term)
    if k in EXTRA: return EXTRA[k]
    parts = [p.strip() for p in k.split("/")]
    return [p for p in parts if p]

def pattern(term):
    k = key(term); al = aliases(term)
    flags = 0 if k in CASE else re.I
    alts = []
    for a in al:
        if k in CASE and k not in EXTRA and a[0].islower(): a = a[0].upper() + a[1:]
        alts.append(re.escape(a) + r"(?:s|es)?")
    return re.compile(r"(?<![\w-])(?:" + "|".join(alts) + r")(?![\w-])", flags)

def nodes():
    """Union: talos glossary first, then sap entries not keyed in talos."""
    out = collections.OrderedDict()
    for e in tl: out[key(e["term"])] = dict(e, side="talos")
    for e in sl_shared + sl_native:
        k = key(e["term"])
        if k in out: out[k].setdefault("sap", e)
        else: out[k] = dict(e, side="sap-shared" if e in sl_shared else "sap-native")
    # normalise provisioner(talos) vs sap provisioner: same key "provisioner"
    return out

def body(e):
    # drop the bold term itself so it does not match itself
    return re.sub(r"^- \*\*.+?\*\*", "", e["text"], count=1)

N = nodes()
P = {k: pattern(e["term"]) for k, e in N.items()}
# Longest alias first; a match masks its span so "Starter kit" is not also "Kit".
ORDER = sorted(N, key=lambda k: -max(len(a) for a in aliases(N[k]["term"])))
def mentions(text):
    found = set()
    for b in ORDER:
        if P[b].search(text):
            found.add(b); text = P[b].sub(lambda m: "\x00" * len(m.group(0)), text)
    return found
edges = collections.defaultdict(set)
for a, ea in N.items():
    texts = [body(ea)] + ([body(ea["sap"])] if "sap" in ea else [])
    for t in texts: edges[a] |= mentions(t) - {a}
indeg = collections.Counter(b for a in edges for b in edges[a])

def rg_count(pat, root, globs):
    r = subprocess.run(["rg", "-c", "--no-messages", *sum((["-g", g] for g in globs), []),
                        "-e", pat, root], capture_output=True, text=True)
    files = {}
    for l in r.stdout.splitlines():
        f, c = l.rsplit(":", 1); files[f] = int(c)
    return files

if __name__ == "__main__":
    mode = sys.argv[1]
    if mode == "deg":
        for k, e in sorted(N.items(), key=lambda kv: -(indeg[kv[0]] + len(edges[kv[0]]))):
            print(f"{indeg[k]:3d} in {len(edges[k]):3d} out  {e['side']:10s} {e['line']:5d}  {e['term']}")
    if mode == "edges":
        for a in N:
            print(a, "->", ", ".join(sorted(edges[a])))
    if mode == "usage":
        SAP = os.path.expanduser("~/git/sap")
        G = ["!docs/explorations/**", "!.beads/**", "!docs/desired-state/domain-model.md"]
        for k, e in N.items():
            pat = P[k].pattern; ci = P[k].flags & re.I
            pat = ("(?i)" if ci else "") + pat.replace("(?<![\\w-])", r"\b").replace("(?![\\w-])", r"\b")
            t = rg_count(pat, ".", G)
            tdoc = sum(c for f, c in t.items() if f.endswith(".md"))
            tcode = sum(c for f, c in t.items() if not f.endswith(".md"))
            s = rg_count(pat, SAP, ["!docs/desired-state/domain-model.md", "!verification/quint/tmp/**"])
            sdoc = sum(c for f, c in s.items() if f.endswith(".md"))
            scode = sum(c for f, c in s.items() if not f.endswith(".md"))
            # mentions inside the other glossary entries of the same model file
            dm = sum(1 for o, eo in N.items() if o != k and P[k].search(body(eo)))
            print(f"{e['side']:10s} {e['line']:5d} tdoc={tdoc:4d} tcode={tcode:4d} sdoc={sdoc:4d} scode={scode:4d} glossrefs={dm:3d}  {e['term']}")

def top(n):
    return sorted(N, key=lambda k: -(indeg[k] + len(edges[k])))[:n]

if __name__ == "__main__" and sys.argv[1] == "sub":
    n = int(sys.argv[2]); T = top(n); S = set(T)
    E = [(a, b) for a in T for b in sorted(edges[a]) if b in S]
    sub_in = collections.Counter(b for _, b in E)
    print(n, "nodes", len(E), "edges")
    for k in T: print(f"  {sub_in[k]:3d} in-sub  {k}")

if __name__ == "__main__" and sys.argv[1] == "mermaid":
    n = int(sys.argv[2]); T = top(n); S = set(T)
    nid = lambda k: re.sub(r"[^a-z0-9]", "_", k).strip("_")
    print("```mermaid\nflowchart LR")
    for k in T:
        e = N[k]; lab = re.sub(r"[`\"]", "", e["term"]).replace("(the per-connect check)", "").strip()
        print(f'  {nid(k)}["{lab} · {indeg[k]}"]:::{e["side"].replace("-", "")}')
    for a in T:
        tg = [nid(b) for b in sorted(edges[a]) if b in S]
        if tg: print(f"  {nid(a)} --> {' & '.join(tg)}")
    print("  classDef talos fill:#dbeafe,stroke:#1e40af")
    print("  classDef sapshared fill:#fef3c7,stroke:#92400e")
    print("  classDef sapnative fill:#dcfce7,stroke:#166534")
    print("```")
```
