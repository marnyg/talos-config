// Command health is the owner's health-data archive (spike
// talos-config-ujfj, task 5kpj): the FIT files a Garmin watch records,
// kept byte-for-byte and append-only on a backed-up volume.
//
// The files reach the cluster inside Gadgetbridge's export zip, which
// the phone drops into a Syncthing folder. That zip is a snapshot the
// phone overwrites, so it cannot be the record: a wiped phone would
// sync an empty one over every peer. This binary is the two halves of
// copying the files out of it:
//
//	health serve  -data DIR -listen :8080
//	    the archive. Accepts a FIT file under its sha256, stores it
//	    once, never replaces or deletes. It has no endpoint that
//	    returns a file: the Service is reachable by every pod in the
//	    cluster, so the receiver is write-only.
//
//	health ingest -src DIR -to URL -source NAME
//	    the courier. Runs beside the Syncthing volume (which no other
//	    namespace can mount), opens every zip and loose .fit under
//	    DIR and uploads what the archive does not have yet. It also
//	    reads Garmin's account export as it is downloaded: the FIT
//	    files there sit in zips inside the zip (-source garmin-export).
//
//	health read -data DIR -listen :8081 -token-file FILE
//	    the read side (task psv6). Beside the archive in the same pod,
//	    the volume mounted read-only: decodes every stored file into
//	    series held in memory and serves them as JSON for Grafana. It
//	    returns derived values, never a stored file or a position.
//
// serve and ingest import the standard library only; read brings the
// one dependency, a FIT decoder (fit.go).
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
	case "serve":
		err = serveCmd(os.Args[2:])
	case "ingest":
		err = ingestCmd(os.Args[2:])
	case "read":
		err = readCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "health:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: health serve -data DIR [-listen :8080]")
	fmt.Fprintln(os.Stderr, "       health ingest -src DIR -to URL [-source gadgetbridge]")
	fmt.Fprintln(os.Stderr, "       health read   -data DIR -token-file FILE [-listen :8081] [-tz Europe/Oslo]")
	os.Exit(2)
}
