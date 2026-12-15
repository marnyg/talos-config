// Command devbridge stands in for the mesh gateway and the identity
// bridge on a laptop, so a local homeostat has a person to write as.
// It listens on loopback only and is never deployed: in the cluster the
// gateway signs X-Mesh-Token and siwe-oidc's /authz checks it, and
// authz.Bridge stays the only way the homeostat makes a Human
// (invariant 2). Here /authz says yes to everything with one fixed
// device name, and every other path is proxied to the homeostat with a
// dummy token added, as the gateway would. See README.md.
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
)

func main() {
	port := flag.String("port", "8099", "loopback port to listen on")
	name := flag.String("name", "dev-laptop", "device name every request is vouched for as")
	to := flag.String("to", "http://127.0.0.1:8080", "the local homeostat")
	flag.Parse()
	u, err := url.Parse(*to)
	if err != nil {
		log.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	http.HandleFunc("/authz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Auth-Request-Preferred-Username", *name)
	})
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Mesh-Token", "dev")
		proxy.ServeHTTP(w, r)
	})
	log.Printf("devbridge: http://127.0.0.1:%s → %s as %q", *port, *to, *name)
	log.Fatal(http.ListenAndServe("127.0.0.1:"+*port, nil))
}
