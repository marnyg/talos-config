//go:build iroh

package nodeagent

// The node agent runtime (talos-config-359.8.3.3): the first real
// member of the identity plane. One process on a Talos node that
//
//   - holds the NodeId (State.Key) and binds it on iroh, homed at the
//     hub's relay, outbound only;
//   - enrolls once: redeems the boot token for a Kit (ADR-0015) or loads
//     the persisted one;
//   - beats: learns the current hubkey from /.well-known (or its cache),
//     renews its member cert and beat grant when due or when the hub
//     rotated, fetches #bundle (grants, blocklist, name map), publishes
//     its own reach-me-at, persists everything. The beat is periodic,
//     and it is also the answer to evidence that the last one is stale:
//     a Dial that cannot reach a name, or a name the map lacks, re-beats
//     first (rate-limited) — a hub redeploy under a new key (ipt7), a
//     member enrolled or re-keyed since, are all one beat away. A node
//     that dials nothing between beats has two more kinds of evidence
//     (decision z2go): the pooled connection its last beat left to the
//     hub closing (iroh keep-alives it; ~30 s after the hub process
//     dies), and an admitted caller whose verified speak-as names a
//     hubkey newer than the one it beat against;
//   - serves stream facets: a caller connects under policy.ALPN(facet),
//     presents its bundle, and Authorize — rooted in this node's own
//     consent grant to the Owner — decides; admitted connections are
//     spliced to the loopback target (apid, kube-api).
//
// The node is a verifier: it reads no git, no registry, no network
// service to authorize (invariant 2, "git is compiler input, never
// verifier input"). The blocklist it applies is the one #bundle handed
// it; the consent it roots chains in is one it signed itself.
//
// The same runtime, with no facets to forward, is a caller-only member
// (irohup, talos-config-359.8.4): it enrolls (the caller hands it a
// Kit — a device's enrollment is wallet-signed, not a boot token),
// beats identically, and Dials other members by name with its bundle
// on connect (caller.go). The same runtime again, under Kind gateway
// with ingress-http served in-process, is the in-cluster gateway
// (config-server/gateway, talos-config-359.9.3). Members, machines and
// the gateway are one runtime; what differs is the accept table.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	irohtransport "github.com/marnyg/sap/iroh-transport"
	"github.com/marnyg/sap/protocol/actor"
	"github.com/marnyg/sap/protocol/cert"
	"github.com/marnyg/talos-config/config-server/issuer"
	"github.com/marnyg/talos-config/config-server/policy"
)

// Timing. Beat is the bundle refresh cadence — blocklist propagation
// latency and the name map's staleness bound; well inside GrantTTL.
// LocationTTL is the node's reach-me-at lifetime, one grant runway
// (hubseal.go's reasoning). ConsentTTL is the node's own root: refreshed
// on every beat attempt, hub or no hub, so it never lapses while the
// process runs.
// DefaultMinRebeat bounds how often staleness evidence (Dial failures,
// unknown names, Kick) may trigger a beat ahead of schedule, and is the
// flat retry against a sealed hub — up and waiting for the wallet, not
// broken, so the first beat after the unseal lands within one MinRebeat
// rather than at the tail of an exponential backoff; DefaultDialTimeout
// bounds one candidate dial, since a dial to a key nobody holds any
// more (the hub before a redeploy) otherwise hangs for iroh's idle
// timeout instead of failing.
const (
	DefaultBeat        = 6 * time.Hour
	LocationTTL        = issuer.GrantTTL
	ConsentTTL         = int64(24 * 60 * 60)
	DefaultMinRebeat   = time.Minute
	DefaultDialTimeout = 15 * time.Second
	minBackoff         = time.Minute
	maxBackoff         = 30 * time.Minute
	// graceBeats: flat MinRebeat polls allowed after evidence the hub
	// is in transition — a "sealed" answer, or a kick (lost connection,
	// newer speak-as, unknown name) — before a failure starts the
	// backoff. The hub's unseal→published→online window is seconds,
	// not an outage.
	graceBeats = 3
)

// Options configures Start.
type Options struct {
	Config Config
	State  State
	// Kind is the receiver kind this member presents itself as ("" ⇒
	// policy.KindNode). Informational since ADR-0048: the accept table
	// is Forward ∪ Serve, not the kind's vocabulary — a facet the hub's
	// recipe declares tomorrow is served today, and one the recipe never
	// names is advertised and accepted but reached by nobody (no grant
	// compiles for it).
	Kind policy.Kind
	// Forward is the accept table's other half: facet → loopback target
	// (glossary "Facet": ports exist only inside a facet definition).
	// Any facet name; exactly these ALPNs (with Serve's) are advertised
	// and accepted, and the member consents to the Owner for exactly
	// them. Empty, with Serve empty ⇒ a caller-only member: no ALPN
	// advertised, no consent signed, nothing accepted.
	// A target of `<host>:*` makes the facet take any port (ADR-0050):
	// each admitted stream names its port in a two-byte header
	// (ReadPort) and is spliced to <host>:<that port>. Whoever holds a
	// grant for the facet reaches every TCP service on host, loopback-
	// only ones included when host is 127.0.0.1.
	Forward map[string]string
	// Serve is the accept table's in-process half: facet → handler for
	// facets the member terminates itself instead of splicing (the
	// gateway's ingress-http: an HTTP server that injects the caller's
	// identity, facethttp). Same vocabulary and consent as Forward; a
	// facet in both is an error.
	Serve map[string]StreamHandler
	// BindAddr is the UDP socket; "" ⇒ all interfaces, ephemeral port.
	BindAddr string
	// Direct offers peers this member's public IPv4 address, learned from
	// the hub, so remote paths can leave the relay (direct.go, ADR-0055).
	// Both ends of a path need it. Members see the address in the
	// reach-me-at.
	Direct bool
	// HTTP is the client for the hub's WAN endpoints; nil ⇒ 30 s timeout.
	HTTP *http.Client
	// Log; nil ⇒ log.Default().
	Log *log.Logger
	// BeatEvery; 0 ⇒ DefaultBeat.
	BeatEvery time.Duration
	// DialTimeout bounds each candidate dial in Dial; 0 ⇒ DefaultDialTimeout.
	DialTimeout time.Duration
	// MinRebeat is the floor between beats triggered by staleness
	// evidence (Dial, Kick); 0 ⇒ DefaultMinRebeat.
	MinRebeat time.Duration
	// Clock is the local clock (tests); nil ⇒ time.Now.
	Clock func() int64
	// Enroll is how this member gets its Kit when it holds none; nil ⇒
	// redeem the boot token in Config (a machine, ADR-0015). A headless
	// device passes EnrollDevice (the gateway). Run retries a failure
	// with backoff (a sealed hub flat), and gives up on ErrTokenDead
	// and ErrEnrollDenied.
	Enroll func(ctx context.Context, node cert.ActorID) (issuer.Kit, error)
	// ConnMaxAge bounds an admitted facet connection: past it the
	// connection is closed and the caller redials, so Authorize runs
	// again and a cert's expiry has a ceiling on live access (domain
	// model: the gateway bounds stream lifetime, ≤ 1 h). 0 ⇒ unbounded.
	ConnMaxAge time.Duration
}

// Agent is a running node agent.
type Agent struct {
	o      Options
	log    *log.Logger
	http   *http.Client
	ep     *irohtransport.Endpoint
	signer cert.Signer
	actor  *actor.Actor
	accept map[string]string // ALPN → facet, restricted to Forward ∪ Serve
	facets []string          // sorted Forward ∪ Serve keys

	beats    atomic.Int64 // successful beats this process
	attempts atomic.Int64 // beats attempted this process (tests: a refused beat is still evidence acted on)

	// One beat at a time: the loop's and any rebeat serialize on beatMu;
	// lastBeat (unix nanos, wall clock) is when the last one was
	// attempted, the reference for MinRebeat. kick wakes the loop.
	beatMu   sync.Mutex
	lastBeat atomic.Int64
	kick     chan struct{}
	moved    chan struct{} // NetworkChanged, for direct.run
	knownAt  cert.ActorID  // the hubkey that has this member witnessed (beatMu)

	mu     sync.Mutex
	kit    *issuer.Kit
	hub    *HubRecord
	bundle *issuer.Bundle
	// pins are this node's commitments to the identities it consents
	// to (protocol ADR-0010): one per Owner address (kit.SpeakAs.Iss),
	// trivial until a #bundle carries the owner's rotations, which are
	// folded in (policy.FoldRotations, the hub's fold too) and handed to the actor as
	// Receiver.Pins. Values are replaced, never mutated, so an
	// in-flight Authorize never races a fold. In memory plus whatever
	// the persisted bundle carries: a restart re-folds the last
	// bundle's rotations, nothing older.
	pins map[cert.ActorID]*cert.Pin
}

// Start binds the node's identity on iroh and loads its state. It
// neither enrolls nor beats — Run does. Close releases the endpoint.
func Start(o Options) (*Agent, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	rt, err := receiverTable(o.Kind, o.Forward, o.Serve)
	if err != nil {
		return nil, err
	}
	facets, accept, alpns, adverts := rt.facets, rt.accept, rt.alpns, rt.adverts

	priv, minted, err := o.State.Key()
	if err != nil {
		return nil, err
	}
	a := &Agent{o: o, log: o.Log, http: o.HTTP, accept: accept, facets: facets, kick: make(chan struct{}, 1), moved: make(chan struct{}, 1)}
	ep, err := irohtransport.Bind(priv, irohtransport.Options{BindAddr: o.BindAddr, Relay: o.Config.Relay, StreamALPNs: alpns, OnConnLost: a.connLost})
	if err != nil {
		return nil, err
	}
	a.ep = ep
	if a.log == nil {
		a.log = log.Default()
	}
	if a.http == nil {
		a.http = hubClient()
	}
	a.signer = cert.NewEdSigner(priv)
	a.actor = actor.New(a.signer, ep)
	a.actor.Clock = o.Clock
	// The reach-me-at advertises the facets served and their ports, so a
	// presentation reads this member's kind and its ports from the plane
	// (Zone, Target) — an advertisement, never authority: the consent
	// below is what admits.
	a.actor.Serves = adverts
	a.actor.RestoreLowWater(o.State.Mark())
	// The hub outlives the agent's restarts (reboot, upgrade) and keeps
	// its seq high-water mark for this node; seed from the clock so the
	// first beat after a restart is not a replay. Microseconds, not
	// nanoseconds: seq must stay exact under the wire's RFC 8785
	// doubles (envelope.MaxSeq).
	a.actor.SeqBase = func() int64 { return time.Now().UnixMicro() }
	a.log.Printf("member %s (key %s) relay %s facets %v", a.ID(), map[bool]string{true: "minted", false: "loaded"}[minted], o.Config.Relay, facets)

	if kit, ok, err := o.State.Kit(); err != nil {
		a.log.Printf("ignoring %s: %v", KitFile, err)
	} else if ok {
		if err := CheckKit(kit, a.ID()); err != nil {
			a.log.Printf("ignoring %s: %v", KitFile, err)
		} else if now := a.actor.Now(); kit.BeatGrant.Exp <= now || kit.Member.Exp <= now || kit.SpeakAs.Exp <= now {
			// The beat grant is the chain that authorises #renew: once it
			// (or the membership, or the speak-as that roots both — the
			// receiver judges the chain's effective expiry, the min over
			// every link and every speak-as used) has expired nothing
			// this kit holds can be presented, and beating with it would
			// be refused forever (talos-config-5hek; the speak-as leg was
			// missed until w1 came back 2026-10-03 after 12 d off with a
			// live member cert under a dead hubkey and looped on
			// ErrChainExpired instead of redeeming its fresh boot token).
			// Enroll again instead — a device prints its approval URL, a
			// machine needs a re-served config — and keep the file: a
			// clock that is merely ahead denies here and loads it fine
			// after the next restart.
			a.log.Printf("ignoring %s: beat grant until %s, member until %s, speak-as until %s, now %s — expired, enrolling again",
				KitFile, time.Unix(kit.BeatGrant.Exp, 0).UTC().Format(time.RFC3339),
				time.Unix(kit.Member.Exp, 0).UTC().Format(time.RFC3339), time.Unix(kit.SpeakAs.Exp, 0).UTC().Format(time.RFC3339),
				time.Unix(now, 0).UTC().Format(time.RFC3339))
		} else {
			a.kit = &kit
			a.log.Printf("member %q groups %v until %s (issuer %s)", kit.Member.Cav.Name, kit.Member.Cav.Groups, time.Unix(kit.Member.Exp, 0).UTC().Format(time.RFC3339), kit.Member.Iss)
		}
	}
	if b, ok, err := o.State.Bundle(); err != nil {
		a.log.Printf("ignoring %s: %v", BundleFile, err)
	} else if ok {
		a.bundle = &b
	}
	if h, ok, err := o.State.Hub(); err != nil {
		a.log.Printf("ignoring %s: %v", HubFile, err)
	} else if ok {
		a.hub = &h
	}
	a.installAuthority()
	return a, nil
}

// ID is the NodeId.
func (a *Agent) ID() cert.ActorID { return a.actor.ID() }

// Actor exposes the protocol actor (tests, diagnostics).
func (a *Agent) Actor() *actor.Actor { return a.actor }

// Endpoint exposes the iroh endpoint (tests: Endpoints() for hints).
func (a *Agent) Endpoint() *irohtransport.Endpoint { return a.ep }

// Kit returns the current Kit, nil before enrollment.
func (a *Agent) Kit() *issuer.Kit {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.kit
}

// Bundle returns the last bundle, nil before the first beat.
func (a *Agent) Bundle() *issuer.Bundle {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.bundle
}

// Beats counts successful beats since Start.
func (a *Agent) Beats() int64 { return a.beats.Load() }

// BeatAttempts counts beats attempted since Start, successful or not.
func (a *Agent) BeatAttempts() int64 { return a.attempts.Load() }

// Close releases the endpoint.
func (a *Agent) Close() error { return a.ep.Close() }

// Run serves until ctx ends: the actor inbox, the stream facets (when
// any are forwarded), and the enroll-then-beat loop. It returns
// ErrTokenDead when the node cannot enroll and no fresh config will
// arrive by itself, ErrEnrollDenied when the Owner said no.
func (a *Agent) Run(ctx context.Context) error {
	go func() {
		if err := a.actor.Listen(ctx); err != nil && ctx.Err() == nil {
			a.log.Printf("actor inbox: %v", err)
		}
	}()
	if len(a.facets) > 0 {
		go a.serveConns(ctx)
	}
	if a.o.Direct {
		d := &direct{ep: a.ep.Raw(), http: addrClient(), url: strings.TrimRight(a.o.Config.Hub, "/") + AddrPath, logf: a.log.Printf}
		go d.run(ctx, a.moved)
	}

	backoff := minBackoff
	for a.Kit() == nil {
		err := a.enroll(ctx)
		if err == nil {
			break
		}
		if errors.Is(err, ErrTokenDead) || errors.Is(err, ErrEnrollDenied) {
			return err
		}
		wait := backoff
		if errors.Is(err, ErrHubSealed) {
			wait = a.minRebeat() // same as the beat: a sealed hub is polled flat
		} else {
			backoff = min(backoff*2, maxBackoff)
		}
		a.log.Printf("enroll: %v (retry in %s)", err, wait)
		if !sleep(ctx, wait) {
			return ctx.Err()
		}
	}

	every := a.o.BeatEvery
	if every <= 0 {
		every = DefaultBeat
	}
	backoff = minBackoff
	grace := 0
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			wait := every
			if err := a.Beat(ctx); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				switch {
				case errors.Is(err, ErrHubSealed):
					// Not an outage: the hub is up and waiting for the
					// wallet. Poll it flat so the unseal is one MinRebeat
					// from every member's beat; the backoff is untouched.
					wait = a.minRebeat()
					grace = graceBeats
				case grace > 0:
					// The hub answered "sealed" a moment ago, or this
					// beat was kicked, and it fails some other way: the
					// hub is coming up — unseal, reach-me-at, relay
					// registration are seconds apart, and a poll that
					// lands in between must not be charged a minute of
					// backoff (seen 2026-10-03: '#bundle: no reachable
					// endpoint … retry in 1m0s' right after the unseal).
					grace--
					wait = a.minRebeat()
				default:
					wait, backoff = backoff, min(backoff*2, maxBackoff)
				}
				a.log.Printf("beat: %v (retry in %s)", err, wait)
			} else {
				backoff, grace = minBackoff, 0
			}
			timer.Reset(wait)
		case <-a.kick:
			// Off-schedule: pull the timer in to the earliest moment the
			// rate limit allows (now, when the last attempt is MinRebeat
			// old). Never later than its date; a kick storm collapses
			// into one beat per MinRebeat. A kick is evidence of a hub
			// in transition, so the beat it schedules gets the grace.
			grace = graceBeats
			timer.Reset(a.untilRebeat())
		}
	}
}

// Kick asks the running loop to beat as soon as the rate limit allows —
// the asynchronous form of staleness evidence, for callers that cannot
// wait (a DNS answer, a lost connection, a newer speak-as on an admitted
// stream): the next lookup sees the fresh map. The beat is scheduled,
// not dropped, when one is more recent than MinRebeat.
func (a *Agent) Kick() {
	select {
	case a.kick <- struct{}{}:
	default:
	}
}

// NetworkChanged is the caller's word that the underlay moved (a phone
// going Wi-Fi ↔ cellular): the hub HTTPS pool is dropped so the kicked
// beat dials on the new network instead of reusing a connection whose
// path is gone. A pooled h2 connection survives the old network's
// disappearance silently — no RST when Wi-Fi is switched off — and
// every request on it runs to the client timeout (2026-09-20, ~3.5 min
// to the first beat ok on cellular). CloseIdleConnections reaches the
// x/net h2 transport hubTransport installs (net/http issue 22891); a
// request already in flight is not idle and is instead bounded by the
// transport's liveness pings.
func (a *Agent) NetworkChanged() {
	a.http.CloseIdleConnections()
	select {
	case a.moved <- struct{}{}:
	default:
	}
	a.Kick()
}

func (a *Agent) minRebeat() time.Duration {
	if a.o.MinRebeat > 0 {
		return a.o.MinRebeat
	}
	return DefaultMinRebeat
}

// untilRebeat is how long the rate limit still holds: zero when the
// last attempt is MinRebeat old or older.
func (a *Agent) untilRebeat() time.Duration {
	return max(0, a.minRebeat()-time.Since(time.Unix(0, a.lastBeat.Load())))
}

func (a *Agent) rebeatDue() bool { return a.untilRebeat() == 0 }

// connLost is the transport's word that a pooled connection ended
// (irohtransport.Options.OnConnLost). When the peer is the hub, the
// process this member beat against is gone — a redeploy, most likely,
// under a key that will differ — and this is the only evidence a node
// that dials nothing between beats ever sees (decision z2go).
func (a *Agent) connLost(peer cert.ActorID) {
	a.mu.Lock()
	h := a.hub
	a.mu.Unlock()
	if h == nil || h.ID() != peer {
		return
	}
	a.log.Printf("connection to hub %s lost; beating", peer)
	a.Kick()
}

// noticeRotation is the receiver-side evidence (decision z2go): an
// admitted caller carried a wallet-signed speak-as for a hubkey this
// member has not beaten against, issued after the one it holds — the
// caller has seen a newer hub. Only rooted certs are consulted
// (Result.Verified: signature provenance to this node's own consent),
// and only on admission: a refused stranger schedules nothing (5qt).
func (a *Agent) noticeRotation(res cert.Result) {
	if !res.OK {
		return
	}
	a.mu.Lock()
	h, kit := a.hub, a.kit
	a.mu.Unlock()
	if h == nil || kit == nil {
		return
	}
	for _, c := range res.Verified {
		// >= not >: two unseals within one second are a rotation too, and
		// what the comparison must exclude is a caller with an OLDER hub.
		if c.Can == cert.VerbSpeakAs && c.Iss == kit.SpeakAs.Iss && cert.ActorID(c.Aud) != h.ID() && c.Iat >= h.SpeakAs.Iat {
			a.log.Printf("caller presented hub %s (speak-as iat %d > ours %d); beating", c.Aud, c.Iat, h.SpeakAs.Iat)
			a.Kick()
			return
		}
	}
}

// rebeat beats now unless one was attempted within MinRebeat, and
// reports whether it did. The synchronous form: Dial retries on the
// fresh directory once it returns. A failed rebeat is logged, not
// returned — the caller's own error is the one that matters.
func (a *Agent) rebeat(ctx context.Context) bool {
	a.beatMu.Lock()
	defer a.beatMu.Unlock()
	if !a.rebeatDue() {
		return false
	}
	if err := a.beat(ctx); err != nil && ctx.Err() == nil {
		a.log.Printf("rebeat: %v", err)
	}
	return true
}

func sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// enroll obtains the Kit: Options.Enroll, or the boot token.
func (a *Agent) enroll(ctx context.Context) error {
	var kit issuer.Kit
	var err error
	if a.o.Enroll != nil {
		kit, err = a.o.Enroll(ctx, a.ID())
	} else if a.o.Config.Token == "" {
		return fmt.Errorf("%w: no kit and no token in config", ErrTokenDead)
	} else {
		kit, err = Enroll(ctx, a.http, a.o.Config.Hub, a.ID(), a.o.Config.Token)
	}
	if err != nil {
		return err
	}
	if err := a.o.State.SaveKit(kit); err != nil {
		return err
	}
	a.mu.Lock()
	a.kit = &kit
	a.mu.Unlock()
	a.installAuthority()
	a.log.Printf("enrolled: member %q groups %v (issuer %s)", kit.Member.Cav.Name, kit.Member.Cav.Groups, kit.Member.Iss)
	return nil
}

// installAuthority (re)signs the node's consent grant to the Owner — the
// root every caller chain must reach — for exactly the forwarded facets,
// and installs it as the actor's authority. Before enrollment there is
// no Owner to consent to, and a caller-only member serves nothing: in
// both cases the inbox refuses everything.
func (a *Agent) installAuthority() {
	kit := a.Kit()
	if kit == nil || len(a.facets) == 0 {
		a.actor.Hold(nil, nil)
		a.actor.HoldPins(nil)
		return
	}
	a.holdPins(kit.SpeakAs.Iss)
	now := a.actor.Now()
	consent, err := cert.Sign(cert.Cert{
		Aud: string(kit.SpeakAs.Iss),
		Can: cert.VerbInvoke,
		Cav: cert.Caveats{Target: []cert.ActorID{a.ID()}, Facet: slices.Clone(a.facets), Delegable: true},
		Iat: now,
		Exp: now + ConsentTTL,
	}, a.actor.Signer)
	if err != nil {
		a.log.Printf("signing consent: %v", err)
		return
	}
	a.actor.Hold([]cert.Cert{consent}, nil)
}

// holdPins (re)installs the node's pin for identity, with the current
// bundle's rotations folded in, as the actor's Receiver.Pins. The pin
// is kept across beats and kits so a rotation once folded stays
// folded for the process's life (the hub re-sends its history on
// every beat anyway). Nil identity ⇒ no pins.
func (a *Agent) holdPins(identity cert.ActorID) {
	if identity == "" {
		a.actor.HoldPins(nil)
		return
	}
	a.mu.Lock()
	if a.pins == nil {
		a.pins = map[cert.ActorID]*cert.Pin{}
	}
	pin := a.pins[identity]
	if pin == nil {
		pin = trivialPin(identity)
	}
	var rotations [][]cert.Cert
	if a.bundle != nil {
		rotations = a.bundle.Rotations
	}
	a.mu.Unlock()
	if len(rotations) > 0 || len(pin.Held()) > 0 {
		pin = foldRotations(pin, rotations, a.actor.Now(), func(err error) { a.log.Printf("pins: %v", err) })
		if v := pin.View(); v.Dead {
			a.log.Printf("pins: identity %s is DEAD at epoch %d (equivocation); nothing under it verifies until re-pinned", identity, v.Epoch+1)
		} else if v.Epoch > 0 {
			a.log.Printf("pins: identity %s at epoch %d, root %s", identity, v.Epoch, v.Policy.Root)
		}
	}
	a.mu.Lock()
	a.pins[identity] = pin
	a.mu.Unlock()
	a.actor.HoldPins([]*cert.Pin{pin})
}

// Beat is one renewal beat against the hub.
func (a *Agent) Beat(ctx context.Context) error {
	a.beatMu.Lock()
	defer a.beatMu.Unlock()
	return a.beat(ctx)
}

func (a *Agent) beat(ctx context.Context) error {
	a.lastBeat.Store(time.Now().UnixNano())
	a.attempts.Add(1)
	a.installAuthority()
	kit := a.Kit()
	if kit == nil {
		return errors.New("nodeagent: not enrolled")
	}
	hub, err := a.locateHub(ctx, kit)
	if err != nil {
		return err
	}
	if err := a.actor.UpdateLocation(hub.ID(), &hub.ReachMeAt); err != nil {
		return fmt.Errorf("nodeagent: hub location: %w", err)
	}
	a.introduce(ctx, kit, hub)
	a.grantBeat(kit, hub)
	if _, err := a.actor.PublishLocation(LocationTTL); err != nil {
		return err
	}

	now := a.actor.Now()
	if a.renewDue(kit, hub.ID(), now) {
		renewed, err := a.renew(ctx, kit, hub)
		if err != nil {
			a.log.Printf("renew: %v (beating with the held certs)", err)
		} else {
			kit = renewed
			a.grantBeat(kit, hub)
		}
	}

	req, err := issuer.EncodeBundleRequest(kit.Member)
	if err != nil {
		return err
	}
	rep, err := a.send(ctx, hub.ID(), issuer.FacetBundle, req)
	if err != nil {
		return fmt.Errorf("nodeagent: #bundle: %w", err)
	}
	b, err := issuer.DecodeBundle(rep.Payload)
	if err != nil {
		return err
	}
	b.NameMap = a.mergeNames(b)
	if err := a.o.State.SaveBundle(b); err != nil {
		return err
	}
	a.mu.Lock()
	a.bundle = &b
	a.mu.Unlock()
	if len(b.Rotations) > 0 {
		a.holdPins(kit.SpeakAs.Iss)
	}
	if err := a.o.State.SaveMark(a.actor.LowWater()); err != nil {
		a.log.Printf("persisting mark: %v", err)
	}
	a.knownAt = hub.ID()
	a.beats.Add(1)
	a.log.Printf("beat ok: %d grants, %d blocked, %d names, hub %s", len(b.Grants), len(b.Blocklist), len(b.NameMap), hub.ID())
	return nil
}

// introduce makes this member known to a hub it has not beaten at yet
// (ADR-0056). Such a hub may refuse it the relay, which is the only way
// to beat, so it is told over HTTPS first; the relay client is then
// between retries, and the beat waits for it as long as for a dial.
// Failure is only logged: the beat may get through regardless (a relay
// that is open, or a hub that knows this member from elsewhere).
func (a *Agent) introduce(ctx context.Context, kit *issuer.Kit, hub HubRecord) {
	if a.knownAt == hub.ID() {
		return
	}
	body, err := issuer.EncodePresentation(*kit, hub.ID(), a.signer)
	if err == nil {
		err = present(ctx, a.http, strings.TrimRight(a.o.Config.Hub, "/"), body)
	}
	if err != nil {
		a.log.Printf("introduce: %v", err)
		return
	}
	a.knownAt = hub.ID()
	octx, cancel := context.WithTimeout(ctx, a.dialTimeout())
	defer cancel()
	_ = a.ep.Online(octx)
}

// dialTimeout bounds one dial: DialTimeout or its default.
func (a *Agent) dialTimeout() time.Duration {
	if a.o.DialTimeout > 0 {
		return a.o.DialTimeout
	}
	return DefaultDialTimeout
}

// send is one beat invocation, bounded by DialTimeout like every
// candidate dial in Dial: a hub record that names a dead key (the
// well-known answered before the URL moved) otherwise holds the beat —
// and beatMu with it — for iroh's own connect timeout.
func (a *Agent) send(ctx context.Context, to cert.ActorID, facet string, payload []byte) (*actor.Reply, error) {
	sctx, cancel := context.WithTimeout(ctx, a.dialTimeout())
	defer cancel()
	rep, err := a.actor.Send(sctx, to, facet, payload)
	if err != nil && sctx.Err() != nil && ctx.Err() == nil {
		err = fmt.Errorf("%w: no answer in %s", actor.ErrUnreachable, a.dialTimeout())
	}
	return rep, err
}

// locateHub fetches the hub's current speak-as + reach-me-at, pinned to
// the wallet the Kit names; on a WAN failure the cached record serves
// while its certs are live.
func (a *Agent) locateHub(ctx context.Context, kit *issuer.Kit) (HubRecord, error) {
	h, err := FetchHub(ctx, a.http, a.o.Config.Hub, kit.SpeakAs.Iss)
	if errors.Is(err, ErrHubSealed) {
		// The hub answered: it holds no speak-as yet. Whatever the
		// cache names is a dead key or a sealed one; dialing it only
		// turns "sealed" into a 15 s "unreachable".
		return HubRecord{}, err
	}
	if err == nil {
		if err := a.o.State.SaveHub(h); err != nil {
			a.log.Printf("persisting hub record: %v", err)
		}
		a.mu.Lock()
		a.hub = &h
		a.mu.Unlock()
		return h, nil
	}
	a.mu.Lock()
	cached := a.hub
	a.mu.Unlock()
	now := a.actor.Now()
	if cached != nil && cached.SpeakAs.Iss == kit.SpeakAs.Iss && cached.SpeakAs.Exp > now && cached.ReachMeAt.Exp > now {
		a.log.Printf("hub fetch: %v (using cached record for %s)", err, cached.ID())
		return *cached, nil
	}
	return HubRecord{}, err
}

// grantBeat installs the caller-held chains for #renew and #bundle at
// the current hubkey: the beat grant plus every speak-as that may be
// needed to resolve its issuer (the Kit's, and the hub's current one
// after a rotation).
func (a *Agent) grantBeat(kit *issuer.Kit, hub HubRecord) {
	chain := []cert.Cert{kit.BeatGrant, kit.SpeakAs}
	if hub.SpeakAs.Aud != kit.SpeakAs.Aud {
		chain = append(chain, hub.SpeakAs)
	}
	for _, f := range issuer.BeatFacets {
		a.actor.Grant(hub.ID(), f, chain...)
	}
}

// renewDue: a Kit cert is renewed when it is past half its lifetime, or
// when the hub rotated (what the dead key signed renews at the live one
// while the dead key's speak-as still resolves it).
func (a *Agent) renewDue(kit *issuer.Kit, hubID cert.ActorID, now int64) bool {
	for _, c := range []cert.Cert{kit.Member, kit.BeatGrant} {
		if c.Iss != hubID || c.Exp-now < (c.Exp-c.Iat)/2 {
			return true
		}
	}
	return false
}

// renew re-signs the member cert and beat grant at the current hubkey
// and persists the new Kit, whose speak-as is now the hub's current one.
func (a *Agent) renew(ctx context.Context, kit *issuer.Kit, hub HubRecord) (*issuer.Kit, error) {
	req, err := actor.EncodeRenewRequest([]cert.Cert{kit.Member, kit.BeatGrant}, nil)
	if err != nil {
		return nil, err
	}
	rep, err := a.send(ctx, hub.ID(), actor.FacetRenew, req)
	if err != nil {
		return nil, err
	}
	certs, errs, err := actor.DecodeRenewResponse(rep.Payload)
	if err != nil {
		return nil, err
	}
	if len(certs) != 2 || errs[0] != nil || errs[1] != nil {
		return nil, fmt.Errorf("refused: %v", errs)
	}
	renewed := issuer.Kit{Member: certs[0], BeatGrant: certs[1], SpeakAs: hub.SpeakAs}
	if err := CheckKit(renewed, a.ID()); err != nil {
		return nil, err
	}
	if err := a.o.State.SaveKit(renewed); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.kit = &renewed
	a.mu.Unlock()
	a.log.Printf("renewed: member until %s at %s", time.Unix(renewed.Member.Exp, 0).UTC().Format(time.RFC3339), renewed.Member.Iss)
	return &renewed, nil
}

// mergeNames folds the member's own last name map into the one the hub
// just sent (mergeNameMaps).
func (a *Agent) mergeNames(fresh issuer.Bundle) []issuer.NameEntry {
	a.mu.Lock()
	prev := a.bundle
	a.mu.Unlock()
	if prev == nil {
		return fresh.NameMap
	}
	return mergeNameMaps(prev.NameMap, fresh, a.actor.Now())
}

// blocklist is the receiver-side copy from the last bundle.
func (a *Agent) blocklist() map[cert.ActorID]bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bundle == nil {
		return nil
	}
	m := make(map[cert.ActorID]bool, len(a.bundle.Blocklist))
	for _, id := range a.bundle.Blocklist {
		m[id] = true
	}
	return m
}

// serveConns accepts stream-facet connections for the life of ctx.
func (a *Agent) serveConns(ctx context.Context) {
	for {
		c, err := a.ep.AcceptConn(ctx)
		if err != nil {
			return
		}
		go a.handleConn(ctx, c)
	}
}

// Authorize runs the receiver's decision for one connection: the
// caller's bundle against this node's consent, accept table and
// blocklist, at the effective clock. Exposed for tests.
func (a *Agent) Authorize(alpn string, peer cert.ActorID, b cert.Bundle) cert.Result {
	consents, speakAs := a.actor.Authority()
	res := cert.Authorize(cert.Input{
		Receiver:    cert.Receiver{ID: a.ID(), Consents: consents, SpeakAs: speakAs, Pins: a.actor.Pins()},
		AcceptTable: a.accept,
		Blocklist:   a.blocklist(),
		Now:         a.actor.Now(),
		ALPN:        alpn,
		Peer:        peer,
		Bundle:      b,
	})
	a.actor.Observe(res.Verified)
	return res
}

func (a *Agent) handleConn(ctx context.Context, c *irohtransport.Conn) {
	defer c.Close()
	pre, err := c.Preamble(ctx)
	if err != nil {
		return
	}
	b, err := cert.DecodeBundle(pre)
	if err != nil {
		_ = c.Refuse(ctx, "malformed bundle")
		return
	}
	res := a.Authorize(c.ALPN(), c.Peer(), b)
	if !res.OK {
		a.log.Printf("refused %s on %s", c.Peer(), c.ALPN())
		_ = c.Refuse(ctx, "not authorized")
		return
	}
	a.noticeRotation(res)
	facet := a.accept[c.ALPN()]
	target := a.o.Forward[facet]
	handler := a.o.Serve[facet]
	anyHost, anyPort := anyPortHost(target)
	if err := c.Admit(ctx); err != nil {
		return
	}
	if handler != nil {
		a.log.Printf("admitted %q %v (%s) → %s", res.Identity.Name, res.Identity.Groups, c.Peer(), facet)
	} else {
		a.log.Printf("admitted %q %v (%s) → %s %s", res.Identity.Name, res.Identity.Groups, c.Peer(), facet, target)
	}
	if a.o.ConnMaxAge > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, a.o.ConnMaxAge)
		defer cancel()
	}
	for {
		raw, err := c.Accept(ctx)
		if err != nil {
			return
		}
		switch {
		case handler != nil:
			go handler(ctx, raw, res.Identity, c.Peer())
		case anyPort:
			go a.spliceAny(raw, facet, anyHost, res.Identity.Name)
		default:
			go splice(raw, target)
		}
	}
}

// spliceAny runs one stream of a facet that takes any port (ADR-0050):
// the caller's two-byte port header, then splice to host:port. One log
// line per stream — which port a caller reached is the only record of
// it anywhere, the grant and the admission name the facet alone. A
// stream that ends before its header, or names port 0, is dropped.
func (a *Agent) spliceAny(raw *irohtransport.Raw, facet, host, caller string) {
	port, err := ReadPort(raw)
	if err != nil {
		_ = raw.Close()
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(int(port)))
	a.log.Printf("%s: %q → %s", facet, caller, target)
	splice(raw, target)
}

// splice pipes one forward stream to a fresh TCP connection to target,
// half-closes propagating both ways.
func splice(raw *irohtransport.Raw, target string) {
	defer raw.Close()
	tcp, err := net.DialTimeout("tcp", target, 5*time.Second)
	if err != nil {
		return
	}
	defer tcp.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(tcp, raw)
		_ = tcp.(*net.TCPConn).CloseWrite()
	}()
	_, _ = io.Copy(raw, tcp)
	_ = raw.CloseWrite()
	<-done
}
