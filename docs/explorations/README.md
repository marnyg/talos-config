# Explorations

Twenty explanations of this deployment and of the sovereign-actor protocol
([sap](https://github.com/marnyg/sap)), each by a different method. Written
2026-12-18 by a swarm of twenty fresh agents (epic `talos-config-8fc9`), one
concept and one artifact each, read against talos-config `a82bdbe` and sap
`9f064ec`.

These are **dated readings, not maintained docs**. `docs/desired-state/` and
the ADRs stay authoritative; where an exploration disagrees with them, it says
so under "Surprises". Citations are `path:line` for this repo and
`sap:path:line` for sap, and resolved at the commits above; they decay.

Read [`x-factcheck.md`](x-factcheck.md) before relying on any single claim:
it cross-examines the other eighteen against the code and lists what is wrong
or imprecise in them.

## Start here

| if you want | read |
|---|---|
| the protocol's one idea, no jargon | [x-feynman](x-feynman.md) |
| the same idea with real bytes | [x-byhand](x-byhand.md) |
| the same idea as 48 lines of Go | [x-runnable](x-runnable.md) |
| how it compares to what you know | [x-contrast](x-contrast.md) |
| to test yourself | [x-quizdeck](x-quizdeck.md) |

## By method

| artifact | method | concept | scope |
|---|---|---|---|
| [x-feynman](x-feynman.md) | plain-language explanation at three zoom levels | the one primitive: a signed delegation cert verified as a chain | sap |
| [x-byhand](x-byhand.md) | worked example by hand from the conformance vectors | building and verifying a cert chain (spec 01, 02) | sap |
| [x-runnable](x-runnable.md) | smallest runnable program, then deletions | two actors exchanging one authorised envelope | sap |
| [x-mutate](x-mutate.md) | mutation probing: 78 mutants of the verifier | what each check in `protocol/cert` defends | sap |
| [x-spec-vs-code](x-spec-vs-code.md) | conformance reading, sentence by sentence | spec 03 (envelope) and 04 (mandated facets) vs `protocol/` | sap |
| [x-contrast](x-contrast.md) | analogy and where it breaks | sap beside SPIFFE, UCAN, macaroons, Tailscale, OIDC | sap |
| [x-trace](x-trace.md) | end-to-end trace, ten hops | a browser request through the gateway and the group gate | both |
| [x-sequence](x-sequence.md) | sequence diagrams | blank metal to cluster member; reinstall | talos |
| [x-secret-life](x-secret-life.md) | follow one datum through its life | the wallet seed: unseal, derivation, sealed state | talos |
| [x-attacker](x-attacker.md) | threat model, one key compromised at a time | authority: sovereign, hot key, pins, rotation | both |
| [x-failure](x-failure.md) | failure walk, eight scenarios | hub restart, relay down, key lost, clock rollback, ... | both |
| [x-invariants](x-invariants.md) | invariant to enforcement audit | every invariant in both repos | both |
| [x-quint](x-quint.md) | run the formal models, narrate traces | the eight Quint models | both |
| [x-adr-history](x-adr-history.md) | decision archaeology | wg0, nebula, iroh, the protocol in its own repo | both |
| [x-glossary-map](x-glossary-map.md) | concept graph and term-drift diff | the two glossaries | both |
| [x-imports](x-imports.md) | architecture from the import graph | package layers and the hub/protocol seam | both |
| [x-hickey](x-hickey.md) | simplicity lens (`/skill:hickey`) | hub actors "cut by key, not by module" (ADR-0024) | talos |
| [x-lowy](x-lowy.md) | volatility lens (`/skill:lowy`) | the talos-config / sap repo boundary (ADR-0052) | both |
| [x-factcheck](x-factcheck.md) | adversarial cross-examination | the eighteen artifacts above | both |
| [x-quizdeck](x-quizdeck.md) | graded quiz deck, levels 0-5 | everything above | both |

Every artifact has the same closing sections: **Surprises** (where docs and
code disagree), **Open questions**, **How this was verified** (what was run,
what was only read).
