// Command finance is the owner's bank record (spike talos-config-z7jp):
// what SpareBank 1 says about the owner's accounts, fetched through the
// bank's personal API and kept append-only on a backed-up volume, and
// the ledger read from it.
//
//	finance capture -data DIR -client-id-file F -client-secret-file F
//	                (-token-secret NS/NAME | -token-file F)
//	    the capturer. Every few hours it trades the stored refresh
//	    token for an access token, lists the accounts and their
//	    transactions, and appends what it has not seen before to
//	    DIR/log.jsonl. The first run walks each account's history back
//	    to its floor; later runs re-read the last 90 days. It makes GET
//	    requests only: the bank's token could move money, this binary
//	    has no code that asks it to.
//
//	finance read -data DIR -token-file F
//	    the read side. Beside the capturer in the same pod, the volume
//	    mounted read-only, no bank credential: follows the log, keeps
//	    the ledger in memory and serves it as JSON for Grafana and as
//	    NDJSON for DuckDB.
//
//	finance login -client-id-file F -client-secret-file F -token-file F
//	    the owner's part, once a year: a BankID login in a browser,
//	    ending in a refresh token in a file to hand to the capturer.
//
// Standard library only.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "capture":
		err = captureCmd(os.Args[2:])
	case "read":
		err = readCmd(os.Args[2:])
	case "login":
		err = loginCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "finance:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: finance capture -data DIR -client-id-file F -client-secret-file F (-token-secret NS/NAME | -token-file F) [-every 6h] [-once]")
	fmt.Fprintln(os.Stderr, "       finance read    -data DIR -token-file F [-listen :8081] [-tz Europe/Oslo]")
	fmt.Fprintln(os.Stderr, "       finance login   -client-id-file F -client-secret-file F -token-file F [-redirect-uri https://localhost]")
	os.Exit(2)
}
