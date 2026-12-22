//go:build iroh

package meshtun

import (
	"context"
	"errors"
	"io"
	"log"
	"sync/atomic"
	"testing"
	"time"

	irohtransport "github.com/marnyg/sap/iroh-transport"
)

var errDialed = errors.New("dialed")

// stuckPool dials "dead" until release is closed (or the pool closes)
// and answers errDialed at once for any other member.
func stuckPool(t *testing.T) (p *Pool, dials *atomic.Int64, release chan struct{}) {
	t.Helper()
	dials, release = new(atomic.Int64), make(chan struct{})
	p = newPool(nil, log.New(io.Discard, "", 0), func(ctx context.Context, name, _ string) (*irohtransport.Conn, error) {
		if name != "dead" {
			return nil, errDialed
		}
		dials.Add(1)
		select {
		case <-release:
			return nil, errDialed
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	t.Cleanup(p.Close)
	return p, dials, release
}

func waitErr(t *testing.T, ch <-chan error, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: still blocked", what)
		return nil
	}
}

func openAsync(ctx context.Context, p *Pool, name, facet string) <-chan error {
	ch := make(chan error, 1)
	go func() { _, err := p.Open(ctx, name, facet); ch <- err }()
	return ch
}

func waitDials(t *testing.T, dials *atomic.Int64) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); dials.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no dial started")
		}
	}
}

// A member that does not answer must not stall flows to the others, nor
// the status surface (2026-12-22: ssh retrying a sleeping laptop froze
// every flow on the device, one 15 s dial at a time).
func TestDeadMemberDoesNotBlockOthers(t *testing.T) {
	p, dials, _ := stuckPool(t)
	dead := openAsync(t.Context(), p, "dead", "ssh")
	waitDials(t, dials)

	if err := waitErr(t, openAsync(t.Context(), p, "gw", "ingress-http"), "open to another member"); !errors.Is(err, errDialed) {
		t.Errorf("other member: %v, want its own dial's answer", err)
	}
	paths := make(chan error, 1)
	go func() { p.Paths(); paths <- nil }()
	_ = waitErr(t, paths, "Paths")
	select {
	case err := <-dead:
		t.Fatalf("dead member answered early: %v", err)
	default:
	}
}

// Flows to one pair share a dial and its outcome, so N retries against a
// dead member cost one timeout, not N in a row; a caller that gives up
// leaves without ending the dial for the rest.
func TestFlowsShareOneDial(t *testing.T) {
	p, dials, release := stuckPool(t)
	first := openAsync(t.Context(), p, "dead", "ssh")
	waitDials(t, dials)

	ctx, cancel := context.WithCancel(t.Context())
	quitter := openAsync(ctx, p, "dead", "ssh")
	cancel()
	if err := waitErr(t, quitter, "cancelled caller"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled caller: %v", err)
	}

	const n = 20
	waiting := make([]<-chan error, n)
	for i := range waiting {
		waiting[i] = openAsync(t.Context(), p, "dead", "ssh")
	}
	time.Sleep(50 * time.Millisecond) // let them reach the wait
	if got := dials.Load(); got != 1 {
		t.Errorf("%d dials in flight for one pair, want 1", got)
	}
	close(release)
	for _, ch := range append(waiting, first) {
		if err := waitErr(t, ch, "sharer"); !errors.Is(err, errDialed) {
			t.Errorf("sharer: %v", err)
		}
	}
	// A failure is not cached: the next flow dials again.
	before := dials.Load()
	_ = waitErr(t, openAsync(t.Context(), p, "dead", "ssh"), "after failure")
	if got := dials.Load(); got != before+1 {
		t.Errorf("dials after a failure = %d, want %d", got, before+1)
	}
}

// Close ends the dials in flight.
func TestCloseAbandonsDials(t *testing.T) {
	p, dials, _ := stuckPool(t)
	ch := openAsync(t.Context(), p, "dead", "ssh")
	waitDials(t, dials)
	p.Close()
	if err := waitErr(t, ch, "open across Close"); !errors.Is(err, context.Canceled) {
		t.Errorf("open across Close: %v", err)
	}
}

// TestCopyCountedIsLive is the property the status surface needs: the
// counter moves while the copy is still running. Accounting at the end
// of a flow read as zero throughput for a whole movie (359.9.4.4).
func TestCopyCountedIsLive(t *testing.T) {
	var n atomic.Int64
	pr, pw := io.Pipe()
	done := make(chan int64, 1)
	go func() { done <- copyCounted(io.Discard, pr, &n) }()

	if _, err := pw.Write(make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	// The write above is synchronous with a read on the other side, but
	// the counter is added to just after that read returns.
	deadline := time.Now().Add(2 * time.Second)
	for n.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := n.Load(); got != 1000 {
		t.Fatalf("counter mid-copy = %d, want 1000 (counted only at close?)", got)
	}

	if _, err := pw.Write(make([]byte, 500)); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	total := <-done
	if total != 1500 {
		t.Errorf("copied = %d, want 1500", total)
	}
	if got := n.Load(); got != total {
		t.Errorf("counter = %d, want %d (same bytes, counted once)", got, total)
	}
}

// A nil counter is the bridge's case (cmd/irohup): still copies, still
// reports its total, accounts for nothing.
func TestCopyCountedNilCounter(t *testing.T) {
	pr, pw := io.Pipe()
	done := make(chan int64, 1)
	go func() { done <- copyCounted(io.Discard, pr, nil) }()
	if _, err := pw.Write(make([]byte, 64)); err != nil {
		t.Fatal(err)
	}
	_ = pw.Close()
	if total := <-done; total != 64 {
		t.Errorf("copied = %d, want 64", total)
	}
}

// Counters' accessors tolerate a nil receiver, so Pipe can take nil.
func TestNilCountersAccessors(t *testing.T) {
	var c *Counters
	if c.in() != nil || c.out() != nil {
		t.Error("nil *Counters should yield nil counters")
	}
	empty := &Counters{}
	if empty.in() != nil || empty.out() != nil {
		t.Error("empty Counters should yield nil counters")
	}
}
