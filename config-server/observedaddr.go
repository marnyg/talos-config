package main

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
)

// flyClientIP is where fly's proxy puts the address it accepted the
// connection from; RemoteAddr is the proxy's own.
const flyClientIP = "Fly-Client-IP"

// handleObservedAddr tells the caller the address it reached the hub
// from (nodeagent.AddrPath, ADR-0055): what a member behind a NAT cannot
// see for itself and must tell its peers for a remote hole punch. The
// hub introduces, the packets go between the members. Stateless,
// unauthenticated and answered while sealed: it says nothing the caller
// did not bring, and a forged header lies only to its own sender.
func (s *server) handleObservedAddr(w http.ResponseWriter, r *http.Request) {
	host := r.Header.Get(flyClientIP)
	if host == "" {
		host, _, _ = net.SplitHostPort(r.RemoteAddr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		http.Error(w, "address unknown", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintln(w, ip.Unmap())
}
