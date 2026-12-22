//go:build iroh

// Package meshtun binds the fake-IP fiction (fakeip) to a member
// (nodeagent): the presentation every IP-speaking client of the
// identity plane gets, on a desktop utun (cmd/irohup -tun) or an
// Android VpnService (mobile). One shape, two links:
//
//	tun → fakeip.Stack → { UDP/53: fakeip.Resolver gated by the zone rule (nodeagent.Zone);
//	                       TCP to <fake IP>:<port>: nodeagent.Route → one stream on a
//	                                                 pooled connection to (member, facet),
//	                                                 the port named in it when the facet
//	                                                 takes any (ADR-0050);
//	                       TCP to <fake IP>:443:    meshtls.Front → TLS ends here, each request
//	                                                 one plain-HTTP round trip on the :80 facet }
//
// Extracted from cmd/irohup (359.9.6) for the Android app (359.9.4) so
// the two presentations cannot drift: the zone rule, the port
// vocabulary and the pool are read from one place.
package meshtun

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	irohtransport "github.com/marnyg/sap/iroh-transport"
	"github.com/marnyg/talos-config/config-server/nodeagent"
)

// Pool keeps one connection per (member, facet), shared by every local
// client of that pair and redialed when it is gone (the node rebooted,
// idle timeout). Both presentations use it: a bridge is one pair for
// the life of a listener, the tun is whatever pairs flows name.
//
// A pair with no live connection has at most one dial in flight, shared
// by every flow that wants the pair, and mu is never held across it: a
// member that does not answer costs its own callers one dial timeout
// and nobody else anything. (Until 2026-12-22 the dial ran under mu, so
// ssh retrying a sleeping laptop stalled every flow on the device.)
type Pool struct {
	a    *nodeagent.Agent
	log  *log.Logger
	dial func(ctx context.Context, name, facet string) (*irohtransport.Conn, error)

	// ctx bounds the dials: they outlive the flow that asked first (the
	// others still wait on them), not the pool.
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	conns   map[string]*irohtransport.Conn
	dialing map[string]*dialCall
}

// dialCall is one dial in flight; conn and err are set before done is
// closed and not written after.
type dialCall struct {
	done chan struct{}
	conn *irohtransport.Conn
	err  error
}

// NewPool wraps a's Dial. logger nil ⇒ log.Default().
func NewPool(a *nodeagent.Agent, logger *log.Logger) *Pool {
	if logger == nil {
		logger = log.Default()
	}
	return newPool(a, logger, func(ctx context.Context, name, facet string) (*irohtransport.Conn, error) {
		return dialMember(ctx, a, name, facet, logger)
	})
}

func newPool(a *nodeagent.Agent, logger *log.Logger, dial func(ctx context.Context, name, facet string) (*irohtransport.Conn, error)) *Pool {
	ctx, cancel := context.WithCancel(context.Background())
	return &Pool{
		a: a, log: logger, dial: dial, ctx: ctx, cancel: cancel,
		conns: map[string]*irohtransport.Conn{}, dialing: map[string]*dialCall{},
	}
}

// Open returns a fresh stream to name/facet: the cached connection if
// it is alive, else a redial. A stale connection (Alive but the peer is
// gone between Alive and Open) is dropped and dialed once more.
func (p *Pool) Open(ctx context.Context, name, facet string) (*irohtransport.Raw, error) {
	c, err := p.get(ctx, name, facet)
	if err != nil {
		return nil, err
	}
	raw, err := c.Open(ctx)
	if err == nil {
		return raw, nil
	}
	p.drop(name, facet, c)
	if c, err = p.get(ctx, name, facet); err != nil {
		return nil, err
	}
	return c.Open(ctx)
}

// OpenRoute is Open for what a flow means (nodeagent.Route): a stream
// to r.Member under r.Facet, with the port header written first when
// the facet takes any port (ADR-0050). The header is the stream's
// first bytes, so the caller's payload follows it untouched.
func (p *Pool) OpenRoute(ctx context.Context, r nodeagent.Route) (*irohtransport.Raw, error) {
	raw, err := p.Open(ctx, r.Member, r.Facet)
	if err != nil || r.Port == 0 {
		return raw, err
	}
	if err := nodeagent.WritePort(raw, r.Port); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return raw, nil
}

// Paths reports each live pooled connection as
// "<member>/<facet>: <path>[, <path>…]" (irohtransport.Conn.Paths),
// sorted: the evidence for whether media is riding a LAN-direct path
// or the relay.
func (p *Pool) Paths() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.conns))
	for k, c := range p.conns {
		if !c.Alive() {
			continue
		}
		out = append(out, k+": "+strings.Join(c.Paths(), ", "))
	}
	slices.Sort(out)
	return out
}

// Close drops every pooled connection and abandons the dials in flight;
// a pool is not usable after it.
func (p *Pool) Close() {
	p.cancel()
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, c := range p.conns {
		_ = c.Close()
		delete(p.conns, k)
	}
}

// get is the pair's live connection, or the outcome of the one dial in
// flight for it — started here if there is none. ctx bounds this
// caller's wait, not the dial.
func (p *Pool) get(ctx context.Context, name, facet string) (*irohtransport.Conn, error) {
	key := name + "/" + facet
	p.mu.Lock()
	if c := p.conns[key]; c != nil {
		if c.Alive() {
			p.mu.Unlock()
			return c, nil
		}
		p.log.Printf("%s: connection gone — redialing", key)
		_ = c.Close()
		delete(p.conns, key)
	}
	d := p.dialing[key]
	if d == nil {
		d = &dialCall{done: make(chan struct{})}
		p.dialing[key] = d
		go p.run(d, key, name, facet)
	}
	p.mu.Unlock()
	select {
	case <-d.done:
		return d.conn, d.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// run performs d and files its connection, in one step with retiring d,
// so a caller sees the dial or its result and never starts a second.
func (p *Pool) run(d *dialCall, key, name, facet string) {
	conn, err := p.dial(p.ctx, name, facet)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err == nil && p.ctx.Err() != nil { // Close ran and will not see conn
		_ = conn.Close()
		conn, err = nil, p.ctx.Err()
	}
	if err == nil {
		p.conns[key] = conn
	}
	d.conn, d.err = conn, err
	delete(p.dialing, key)
	close(d.done)
}

func (p *Pool) drop(name, facet string, c *irohtransport.Conn) {
	key := name + "/" + facet
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.conns[key] == c {
		_ = c.Close()
		delete(p.conns, key)
	}
}

// dialMember waits out the first beat (the name map arrives with it)
// and connects with the bundle; ErrNotBeaten is a wait, anything else
// is the answer.
func dialMember(ctx context.Context, a *nodeagent.Agent, name, facet string, logger *log.Logger) (*irohtransport.Conn, error) {
	deadline := time.Now().Add(90 * time.Second)
	for {
		t0 := time.Now()
		c, err := a.Dial(ctx, name, facet)
		if err == nil {
			logger.Printf("%s/%s: connected to %s in %s", name, facet, c.Peer(), time.Since(t0).Round(time.Millisecond))
			return c, nil
		}
		if !errors.Is(err, nodeagent.ErrNotBeaten) || time.Now().After(deadline) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// HalfCloser is a local TCP-like connection whose write side can be
// shut independently: *net.TCPConn, and the netstack's *gonet.TCPConn
// (fakeip.Conn).
type HalfCloser interface {
	net.Conn
	CloseWrite() error
}

// Counters are the two directions of a Pipe, incremented as the bytes
// move rather than when the flow ends: a status surface read during a
// long-lived stream (a movie) must not report zero for it. Either
// field may be nil, and a nil *Counters accounts for nothing.
type Counters struct {
	In  *atomic.Int64 // member → client
	Out *atomic.Int64 // client → member
}

func (c *Counters) in() *atomic.Int64 {
	if c == nil {
		return nil
	}
	return c.In
}

func (c *Counters) out() *atomic.Int64 {
	if c == nil {
		return nil
	}
	return c.Out
}

// countWriter adds what it wrote to n before returning. Wrapping the
// destination hides any ReadFrom fast path, so copyCounted pairs it
// with a buffer of its own rather than leaving io.Copy's 32 KiB one.
type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 && c.n != nil {
		c.n.Add(int64(n))
	}
	return n, err
}

func copyCounted(dst io.Writer, src io.Reader, n *atomic.Int64) int64 {
	if n == nil {
		copied, _ := io.Copy(dst, src)
		return copied
	}
	copied, _ := io.CopyBuffer(countWriter{w: dst, n: n}, src, make([]byte, copyBufSize))
	return copied
}

// copyBufSize is the buffer a counted copy uses; io.Copy's default is
// 32 KiB and a stream carrying video is happier with more.
const copyBufSize = 64 << 10

// Pipe splices local ↔ raw until both directions are done; half-closes
// propagate. Returns bytes from the peer and bytes sent to it, and — if
// c is non-nil — adds them to c as they move, not at the end.
func Pipe(raw *irohtransport.Raw, local HalfCloser, c *Counters) (in, out int64) {
	defer raw.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		out = copyCounted(raw, local, c.out())
		_ = raw.CloseWrite()
	}()
	in = copyCounted(local, raw, c.in())
	_ = local.CloseWrite()
	<-done
	return in, out
}
