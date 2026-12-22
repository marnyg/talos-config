package nodeagent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// Direct remote paths (ADR-0055). iroh punches between any two addresses
// it knows, but the relay offers no address discovery (ADR-0022), so a
// member behind a NAT offers its peers nothing but LAN addresses and
// every remote path stays on the relay. The missing fact is one IP: the
// member asks the hub, over the HTTPS it already speaks, what address it
// is seen from, and offers <that IP>:<its own UDP port>. That is right
// exactly when the NAT keeps the source port and maps it the same way
// for every destination, as home routers commonly do; behind any other
// NAT it is a candidate that never answers and the relay carries the
// path as before.

// AddrPath is where the hub answers with the address it sees the caller
// at (observedaddr.go).
const AddrPath = "/mesh/addr"

// addrEvery is how stale the offered address may be when nothing said
// the network moved: a desktop daemon has no such signal, and a roamed
// laptop is back on direct paths within one interval.
const addrEvery = 2 * time.Minute

// externalAddrs is the part of the iroh endpoint that direct paths use.
type externalAddrs interface {
	BoundSockets() []string
	AddExternalAddr(addr string) error
	RemoveExternalAddr(addr string) (bool, error)
}

// direct keeps the endpoint's external address current.
type direct struct {
	ep    externalAddrs
	http  *http.Client
	url   string
	logf  func(format string, args ...any)
	addr  string // offered now; "" none
	quiet bool   // the last fetch failed and was logged
}

// addrClient is an HTTP client that only speaks IPv4: the answer must be
// the address of the IPv4 NAT, and a global IPv6 address needs no
// discovery (iroh reads it off the interface). No keep-alive, so each
// answer is about the network as it is now.
func addrClient() *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp4", addr)
		},
	}}
}

// run refreshes until ctx ends: now, every addrEvery, and on moved.
func (d *direct) run(ctx context.Context, moved <-chan struct{}) {
	t := time.NewTicker(addrEvery)
	defer t.Stop()
	for {
		err := d.refresh(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !d.quiet {
			d.logf("direct paths: %v (remote peers stay on the relay until this works)", err)
		}
		d.quiet = err != nil
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-moved:
		}
	}
}

// refresh asks the hub and offers the answer in place of the last one. A
// failed fetch leaves the last one standing: a hub that is redeploying
// says nothing about this member's address.
func (d *direct) refresh(ctx context.Context) error {
	ip, err := d.fetch(ctx)
	if err != nil {
		return err
	}
	port := v4Port(d.ep.BoundSockets())
	if port == "" {
		return errors.New("no IPv4 socket bound")
	}
	addr := net.JoinHostPort(ip.String(), port)
	if addr == d.addr {
		return nil
	}
	if d.addr != "" {
		if _, err := d.ep.RemoveExternalAddr(d.addr); err != nil {
			d.logf("direct paths: withdrawing %s: %v", d.addr, err)
		}
		d.addr = ""
	}
	if err := d.ep.AddExternalAddr(addr); err != nil {
		return fmt.Errorf("offering %s: %w", addr, err)
	}
	d.addr = addr
	d.logf("direct paths: offering %s to peers", addr)
	return nil
}

func (d *direct) fetch(ctx context.Context) (netip.Addr, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return netip.Addr{}, err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return netip.Addr{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256))
	if err != nil {
		return netip.Addr{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return netip.Addr{}, fmt.Errorf("%s: %s", d.url, resp.Status)
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(string(body)))
	if err != nil || !ip.Is4() {
		return netip.Addr{}, fmt.Errorf("%s: %q is not an IPv4 address", d.url, body)
	}
	return ip, nil
}

// v4Port is the port of the bound IPv4 socket, "" if there is none.
func v4Port(socks []string) string {
	for _, s := range socks {
		if ap, err := netip.ParseAddrPort(s); err == nil && ap.Addr().Is4() {
			return fmt.Sprint(ap.Port())
		}
	}
	return ""
}
