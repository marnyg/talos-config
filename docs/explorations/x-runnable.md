# Two actors exchanging one authorised envelope — the smallest runnable program, then deletions

> Method: write the smallest Go test in which one actor sends another one authorised envelope, then delete lines one at a time and record what breaks. Scope: `protocol/actor` over the in-memory transport, one 1-link chain (the receiver's own consent), one `invoke` on one facet; no postage, speak-as, grants, pins, location records or iroh. Read against talos-config a82bdbe and sap 9f064ec.

## Method

I wrote one test, `protocol/xrunnable/example_test.go`, in a scratch worktree of sap at 9f064ec.
It uses only exported API from `protocol/actor` and `protocol/cert` and copies no helper from
`sap:protocol/actor/actor_test.go:180` (the two-actor handshake that is the nearest existing pattern).
I kept removing lines until removing any more either broke the build or broke the test.
I then removed each remaining line, or its smallest meaningful part, on its own. For each removal I
ran `go test -count=1 -timeout 8s ./xrunnable/` and `go vet ./xrunnable/`, recorded the output,
and restored the file before the next one. A Python script did the edit, the run and the restore
(`/tmp/swarm/x-runnable.work/exp.py`). After each run, `diff` against the saved original was empty.

What the method can show:

- Which inputs the runtime needs. Each line either survives deletion (it is optional), breaks the
  build (Go needs it), or produces a specific protocol status. The status names the check that failed.
- The order of the receiver's checks. Deleting a line shows which check fails first, for example
  `unknown-facet` only after the chain verified.
- How little authority has to travel in the minimal case. The envelope's proof is empty
  (see "What the envelope carried").

What it cannot show:

- Anything about a line whose failure condition never occurs. Deleting the error check after
  `cert.Sign` leaves the test green (E16), because Ed25519 signing does not fail here. Deletion
  cannot tell a dead check from a guard against a condition this program never hits.
- Anything that is not in the minimal program: postage, speak-as, multi-link chains, replay,
  location records, mailbox overflow, the iroh transport. A minimal program has no lines for these,
  so there is nothing to delete.
- Whether the in-memory transport behaves like iroh. E1 hangs on an unbuffered channel. A real dial
  to a peer that is not listening fails differently.
- Concurrency defects. I ran the green test under `-race -count=3`, but one exchange gives the race
  detector almost nothing to work with.

## The program

The file, verbatim (48 lines). It passes under `go test -count=1 ./xrunnable/` and under
`go test -race -count=3 ./xrunnable/`.

```go
package xrunnable

import (
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/marnyg/sap/protocol/actor"
	"github.com/marnyg/sap/protocol/cert"
)

func TestOneAuthorisedEnvelope(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, keyA, _ := ed25519.GenerateKey(nil)
	_, keyB, _ := ed25519.GenerateKey(nil)
	signerA, signerB := cert.NewEdSigner(keyA), cert.NewEdSigner(keyB)

	wire := actor.NewMemoryNetwork()
	endA, _ := wire.Bind(signerA.ActorID(), "a")
	endB, _ := wire.Bind(signerB.ActorID(), "b")
	a, b := actor.New(signerA, endA), actor.New(signerB, endB)

	b.AcceptTable["echo"] = func(_ context.Context, inv *actor.Invocation) ([]byte, error) {
		return inv.Envelope.Payload, nil
	}
	consent, err := cert.Sign(cert.Cert{
		Aud: string(a.ID()),
		Can: cert.VerbInvoke,
		Cav: cert.Caveats{Target: []cert.ActorID{b.ID()}, Facet: []string{"echo"}},
		Exp: time.Now().Unix() + 60,
	}, signerB)
	if err != nil {
		t.Fatal(err)
	}
	b.Consents = []cert.Cert{consent}
	go b.Listen(ctx)

	rep, err := a.Send(ctx, b.ID(), "echo", []byte("hi"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rep.Payload) != "hi" {
		t.Fatalf("payload %q, want %q", rep.Payload, "hi")
	}
}
```

```mermaid
sequenceDiagram
    participant A as a (caller, never Listens)
    participant N as MemoryNetwork
    participant B as b (Listen)
    A->>A: Send: seq=1, proof=[], sign envelope
    A->>N: Dial(b.ID()) via endA
    N->>B: Accept → stream, peer = a
    B->>B: serve: decode, VerifySig, to.target == me
    B->>B: loop: seq mark, VerifyChain([consent]), handler "echo"
    B-->>A: signed Reply {code: ok, body: "hi"}
    A->>A: VerifyReply, DecodeStatus
```

## Line by line

The line numbers below are those of the file above.

| Line(s) | Code | Why it is there |
|---|---|---|
| 1 | `package xrunnable` | A new package outside `actor` keeps the test from reaching unexported fields. Everything used below is public API. |
| 3–11 | imports | Two protocol packages. `actor` is the runtime and `cert` the one primitive. `envelope` is never imported: `Send` builds, signs and encodes the envelope itself (`sap:protocol/actor/actor.go:784`). |
| 13 | `func TestOneAuthorisedEnvelope` | The one test. |
| 14 | `context.WithTimeout(..., 2*time.Second)` | Turns a hang into a failure. Without it, E1 becomes a `go test` panic after the global timeout (E1b). |
| 15 | `defer cancel()` | Stops `b.Listen` when the test returns. Deleting it breaks the build (E12), not the protocol. |
| 17–18 | `ed25519.GenerateKey(nil)` | One key per actor. A `nil` reader means `crypto/rand`. The public key is discarded because the signer derives the id from the private key. |
| 19 | `cert.NewEdSigner` | Wraps a key as a `cert.Signer`. The actor id is `ed:<hex pubkey>` (`sap:protocol/cert/sign.go:28`). The id is the key: no registry assigns it. |
| 21 | `actor.NewMemoryNetwork()` | The in-process wire, the reference `Transport` (`sap:protocol/actor/memory.go:17` and on). |
| 22–23 | `wire.Bind(id, name)` | Gives each actor an endpoint. `Bind` rejects a duplicate name or id (`sap:protocol/actor/memory.go:47`). The program discards that error, and E14 shows what that costs. |
| 24 | `actor.New(signer, endpoint)` | Two actors. `New` allocates the maps and pre-registers `#renew` (`sap:protocol/actor/actor.go:244`). |
| 26–28 | `b.AcceptTable["echo"] = ...` | The facet: a handler on the receiver's side, keyed by name. Without it, b replies `unknown-facet` (E3). |
| 29 | `cert.Sign(cert.Cert{...}, signerB)` | The consent. `Sign` sets `Iss` to the signer's id (`sap:protocol/cert/sign.go:61`), so the signer chosen here *is* the issuer. It must be b (E11). |
| 30 | `Aud: string(a.ID())` | Names the caller. The chain's last link must bind the envelope's signer (`sap:protocol/cert/authorize.go:668`). Deleting it gives E5. |
| 31 | `Can: cert.VerbInvoke` | An inbound envelope is an invocation. Only consents whose `can` equals the facet's verb are roots (`sap:protocol/cert/authorize.go:588`). Deleting it gives E6. |
| 32 | `Target: ...{b.ID()}` | The consent must name its receiver concretely (`sap:protocol/cert/authorize.go:647`). Deleting it gives E7. |
| 32 | `Facet: []string{"echo"}` | Must contain `to.facet` (`sap:protocol/cert/authorize.go:649`). Deleting it gives E8, and `"*"` does not work either (E17). |
| 33 | `Exp: time.Now().Unix() + 60` | Every link must be live (`sap:protocol/cert/authorize.go:655`). Deleting it gives E4. `Iat` is absent and nothing breaks: it only feeds the clock low-water mark (`sap:protocol/cert/cert.go:180`). |
| 34 | `}, signerB)` | Who signs decides whose authority this is (E11). |
| 35–37 | `if err != nil { t.Fatal(err) }` | Deleting it changes nothing (E16). Deletion cannot justify this line; see Method. |
| 38 | `b.Consents = []cert.Cert{consent}` | The receiver holds the root of every chain that may reach it. Deleting the line breaks the build (E2). Keeping the cert but not installing it gives `unauthorized` (E2b). |
| 39 | `go b.Listen(ctx)` | Runs b's mailbox loop and accept loop (`sap:protocol/actor/actor.go:461`). Without it, or without the `go`, a's dial never completes (E1, E15). |
| 41 | `a.Send(ctx, b.ID(), "echo", []byte("hi"))` | Builds, signs, dials, waits for the reply and verifies it (`sap:protocol/actor/actor.go:744`). a never calls `Listen`: the reply returns on the stream a dialled. |
| 42–44 | `if err != nil` | A non-ok status comes back as `*RemoteError` (`sap:protocol/actor/actor.go:830`). Every experiment below that reaches the receiver fails here. |
| 45–47 | payload check | Proves the handler ran and its body travelled back. Deleting it breaks the build, because `rep` is then unused (E13). |

### What the envelope carried

I added one temporary `println` in the handler. This was an observation, not a deletion, and the
file was restored afterwards. It printed:

```
proof 0 seq 1 loc false from==peer true eff.aud==from true eff.iss true
```

So the one authorised envelope carries **no certificate at all**. a holds no grant, and `proofFor`
assembles the proof from held grants plus speak-as certs naming a (`sap:protocol/actor/actor.go:710`
to 719). Both are empty. `Grants` documents this: "Empty is legal: the consented principal itself"
(`sap:protocol/actor/actor.go:144`). Authority comes entirely from what b already holds: the
verifier puts the receiver's own consent first, then folds in the caller's links, here none
(`sap:protocol/cert/authorize.go:549`). The envelope's signature names a. The consent's `aud` names a.
That match is the whole authorisation. This is sap invariant 2 at its smallest: "A valid chain's
first link is signed by the receiver itself" (`sap:docs/desired-state/invariants.md:14`).

## Remove this and see

Each experiment starts from the file above and makes one deletion, or one deletion plus the minimum
needed for it to compile. Error text is copied from the test output, without its file:line prefix.

| # | Removed (or changed) | Result | Where the verdict is made |
|---|---|---|---|
| E1 | line 39 `go b.Listen(ctx)` | `context deadline exceeded` after 2.00 s | `Dial` blocks on b's unbuffered accept channel (`sap:protocol/actor/memory.go:56`, `sap:protocol/actor/memory.go:143`) |
| E1b | E1 plus `WithTimeout` → `WithCancel` | `panic: test timed out after 8s`; stack in `(*MemoryEndpoint).Dial` ← `(*Actor).Send` | same |
| E2 | line 38 `b.Consents = ...` | build fails: `declared and not used: consent` | Go compiler |
| E2b | line 38 → `_ = consent` | `actor: remote replied unauthorized: envelope: proof chain rejected: cert: no receiver-signed consent roots the chain` | `sap:protocol/cert/authorize.go:602` |
| E3 | lines 26–28 (handler) | `actor: remote replied unknown-facet: echo` | `sap:protocol/actor/actor.go:667` |
| E4 | line 33 `Exp:` | `... unauthorized: ... cert: effective chain is expired` | `sap:protocol/cert/authorize.go:655` |
| E5 | line 30 `Aud:` | `... unauthorized: ... cert: last link audience does not bind the presenting signer` | `sap:protocol/cert/authorize.go:671` |
| E6 | line 31 `Can:` | `... unauthorized: ... cert: no receiver-signed consent roots the chain` | `sap:protocol/cert/authorize.go:588` |
| E7 | `Target:` caveat on line 32 | `... unauthorized: ... cert: effective target omits the receiver and every principal it speaks for` | `sap:protocol/cert/authorize.go:647` |
| E8 | `Facet:` caveat on line 32 | `... unauthorized: ... cert: effective facet omits the requested facet` | `sap:protocol/cert/authorize.go:649` |
| E9 | line 22; a built on `endB` | **passes** | see below |
| E10 | line 22; a built with `nil` transport | `actor: no transport` | `sap:protocol/actor/actor.go:746` |
| E11 | line 34 `signerB` → `signerA` | `... unauthorized: ... cert: no receiver-signed consent roots the chain` | `sap:protocol/cert/authorize.go:588` |
| E12 | line 15 `defer cancel()` | build fails: `declared and not used: cancel` | Go compiler |
| E13 | lines 45–47 | build fails: `declared and not used: rep` | Go compiler |
| E14 | line 23 name `"b"` → `"a"` (a name collision) | `actor: no reachable endpoint for actor: ed:…` | `sap:protocol/actor/memory.go:86` |
| E15 | line 39 without `go` | `context deadline exceeded` after 2.00 s, at `Send` | `Listen` blocks until ctx ends; Send then has a dead ctx |
| E16 | lines 35–37 | **passes** | nothing; the check guards a failure that does not occur |
| E17 | `Facet: {"echo"}` → `{"*"}` | `... unauthorized: ... cert: effective facet omits the requested facet` | `sap:protocol/cert/authorize.go:649` (`slices.Contains`, no wildcard) |

What each teaches:

- **E2b, E6, E11: three ways to have no root.** Signer wrong, verb wrong, or consent not installed:
  all three give the same message, because rule 1 filters candidates silently
  (`sap:protocol/cert/authorize.go:588`). Nothing tells the operator *which* condition removed the
  consent. Spec 02 says the same thing as a rule: no candidate means "unrooted — unverifiable, not
  denied" (`sap:docs/spec/02-verification.md:94`).
- **E4, E5, E7, E8: a root existed, and the fold rejected it.** These give sharper messages, because
  `verifyChain` reports the failure of the consent that got furthest (`rank`). The receiver's own
  consent is judged like any other link. Rooting is the only thing special about it.
- **E3: authorisation comes before dispatch.** `unknown-facet` arrives only after the chain verified,
  matching the spec's check order: chain is step 7, handler lookup step 9
  (`sap:docs/spec/03-envelope.md:78`, `sap:docs/spec/03-envelope.md:80`). An actor pays a full chain
  verification for a facet it does not serve, as long as some consent names that facet.
- **E1, E15: an actor that does not Listen cannot be reached.** Sending does not need `Listen`
  (a never calls it). Being reached does. `Listen` is the accept loop plus the one serial mailbox
  goroutine (`sap:protocol/actor/actor.go:469`, `sap:protocol/actor/actor.go:489`).
- **E9: the transport peer is not the authority.** With a dialling through b's own endpoint, the
  invocation's `Peer` is b while `From` is a. The test still passes, because the chain binds the
  envelope's *signer*. `Invocation.Peer` is documented as "may differ from From"
  (`sap:protocol/actor/actor.go:100`). The in-memory network lets a hold another actor's endpoint.
  That stands in for "a holds b's transport key", which iroh would make a key-custody question.
- **E10, E14: plumbing failures surface at Send, far from their cause.** E14's real error
  (`memory endpoint "a" already bound`) is discarded on line 23, and the symptom shows up two calls
  later as "no reachable endpoint". This is a cost of the smallest program, not of the protocol.
- **E12, E13, E2: Go's unused-variable rule keeps some lines.** These deletions never reach the
  protocol. The method cannot get past them without editing a second line, which E2b does.
- **E16: deletion is silent about guards.** See Method.

## The receiver's path, as exercised

Every non-compiler failure above maps onto one step of b's pipeline. The order, in code:

1. Transport goroutine (`sap:protocol/actor/actor.go:495`): decode; `VerifySig` and close the stream
   unanswered on failure (`sap:protocol/actor/actor.go:505`); `to.target == me`
   (`sap:protocol/actor/actor.go:512`); enqueue. None of my deletions reached these. `Send` always
   produces a well-formed envelope signed by a to b, so this method cannot exercise them from the
   exported surface.
2. Mailbox loop (`sap:protocol/actor/actor.go:558`), `process` (`sap:protocol/actor/actor.go:634`):
   `VerifyAuthenticated` (`sap:protocol/actor/actor.go:641`), which checks seq against the high-water
   mark (`sap:protocol/envelope/envelope.go:599`) and then the chain. Then the clock observation
   (`sap:protocol/actor/actor.go:652`), postage (`sap:protocol/actor/actor.go:662`), the accept table
   (`sap:protocol/actor/actor.go:665`), the handler, and `StatusOK`
   (`sap:protocol/actor/actor.go:674`).
3. Chain failures become `unauthorized` (`sap:protocol/actor/actor.go:689`) and reach a as
   `*RemoteError` after a has verified the reply (`sap:protocol/envelope/envelope.go:622`).

## Surprises

- **The glossary's consent shape does not exist in code.** The Consent grant entry says the
  receiver grants `invoke {target: self, facet: *}` (`sap:docs/desired-state/domain-model.md:268`,
  copied verbatim from `docs/desired-state/domain-model.md:461`). The verifier has no facet wildcard.
  `Facet: ["*"]` rejects `echo` with `effective facet omits the requested facet` (E17;
  `sap:protocol/cert/authorize.go:649`). Either `*` in the glossary means "every facet, listed", or
  the glossary is wrong. A reader who copies it builds a consent that admits nothing. ADR-0004 defines
  a wildcard only for `target`.
- **The minimal authorised envelope carries no certificate.** I expected to have to put the consent
  in the proof. I did not. It lives only in `b.Consents`.
- **`cert.Sign` signs a cert whose verb is outside the closed set.** E6 signed a consent with
  `can: ""` without error. The verb check is on decode (`sap:protocol/cert/decode.go:64`), not in
  `Sign` (`sap:protocol/cert/sign.go:60`). In-process, that consent sits in `Consents` and is skipped
  silently. Invariant 4's closed set is enforced on the receiving side only.
- **"Unverifiable, not denied" and "denied" share one status.** Spec 02 and invariant 2
  (`sap:docs/desired-state/invariants.md:14`) separate an unrooted chain (unverifiable) from a
  rejected one. On the wire both are `unauthorized`, since every `ErrChain` maps to one code
  (`sap:protocol/actor/actor.go:689`). Only the free-text `msg` differs (E2b vs E4).
- **A caller needs no `Listen`.** a is a full `Actor` that never runs its mailbox. The reply is the
  second half of the stream it dialled. That fits invariant 12's "the only reliable message is the
  reply" (`sap:docs/desired-state/invariants.md:98`).

## Open questions

- Is `facet: *` in the Consent grant glossary entry intended as notation for "every facet", or as a
  literal value the verifier should accept? To settle it, the owner rules on it, then either the
  glossary in both repos changes or `cert` gains a facet wildcard rule (and an ADR, since ADR-0004
  scoped wildcards to `target`).
- Should `cert.Sign` refuse an unknown verb, matching decode? I did not check whether any caller
  depends on signing arbitrary verbs, for example tests that construct malformed certs on purpose.
  `rg 'Can: *""|Verb\("' protocol` would show it.
- Should the wire status separate unrooted from rejected, given invariant 2's wording? The spec's
  status table (`sap:docs/spec/03-envelope.md:78`) says `unauthorized` for both, so the code matches
  the spec. The open question is whether the invariant's distinction is meant to be observable.
- E1's behaviour (dial blocks until ctx ends) belongs to `MemoryNetwork`. I did not check what the
  iroh transport does when the peer exists but is not accepting. The iroh-tagged tests in sap would
  show it.

## How this was verified

Run, in `/tmp/swarm/sap-x-runnable/protocol` (detached sap worktree at 9f064ec, nothing committed there):

- `go test -count=1 -v ./xrunnable/` → `--- PASS: TestOneAuthorisedEnvelope (0.00s)`.
- `go test -race -count=3 ./xrunnable/` → `ok`.
- `go vet ./xrunnable/` → clean.
- E1–E17 via `/tmp/swarm/x-runnable.work/exp.py`. For each: apply one textual edit, run
  `go test -count=1 -timeout 8s ./xrunnable/` and `go vet ./xrunnable/`, record the output, restore.
  After each batch, `diff /tmp/swarm/x-runnable.work/orig.go xrunnable/example_test.go` was empty.
- The "What the envelope carried" line came from a temporary `println` in the handler, removed
  afterwards (same diff check).

Only read, not executed: the receiver pipeline and verifier code paths cited above, spec 02 and 03,
sap invariants 2 and 12, both glossaries' Consent grant entry. Claims about *why* a status arises are
from reading the cited lines. The statuses and messages are from execution.
