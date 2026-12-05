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
//	    cluster, so the receiver is write-only and the read side is a
//	    later decision (psv6).
//
//	health ingest -src DIR -to URL -source NAME
//	    the courier. Runs beside the Syncthing volume (which no other
//	    namespace can mount), opens every zip and loose .fit under
//	    DIR and uploads what the archive does not have yet. It also
//	    reads Garmin's account export as it is downloaded: the FIT
//	    files there sit in zips inside the zip (-source garmin-export).
//
// Standard library only: no go.sum, nothing to vendor (vmpower's shape).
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
	os.Exit(2)
}
