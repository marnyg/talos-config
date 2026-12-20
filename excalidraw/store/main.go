// Command excalidraw-store is the whole server side of Excalidraw's
// share links and collaboration persistence on this cluster (epic
// talos-config-oupr, bead oupr.3): it keeps opaque blobs on a directory
// and hands them back. The client's HTTP storage backend (patch 0001,
// excalidraw/patches) is written against exactly the table below, and
// the Ingress routes the `/api/v2` prefix here unrewritten, so the
// prefix is part of the contract and not a deployment detail.
//
//	POST /api/v2/scenes[/]    body -> 200 {"id":"<16 digits>"}
//	GET  /api/v2/scenes/<id>  200 application/octet-stream | 404
//	PUT  /api/v2/rooms/<id>   body -> 200 {"id":"<id>"}     (overwrite)
//	GET  /api/v2/rooms/<id>   200 | 404
//	PUT  /api/v2/files/<id>   body -> 200 {"id":"<id>"}     (overwrite)
//	GET  /api/v2/files/<id>   200 | 404
//	GET  /healthz             200
//
// What it replaces — two things we will not run: excalidraw's own
// `excalidraw-store` (a shim over Google Cloud Storage for scenes,
// beside Firebase for rooms and files) and
// `alswl/excalidraw-storage-backend` (NestJS + keyv, stale since 2023,
// in-memory unless told otherwise). The second is where the contract
// comes from; this is that contract and nothing else, in the shape of
// vmpower/: standard library only, no go.sum, nothing to vendor.
//
// Payloads are ciphertext. The browser encrypts every scene, room and
// file with a key that lives in the URL fragment and is never sent to
// any server; this process holds bytes it cannot read and never a key.
// That is why the body is stored whatever its Content-Type says (the
// client sends none) and returned byte for byte.
//
// Ids are capabilities. Knowing an id is the only authority there is:
// no auth here (reachability is the Ingress's group gate, ADR-0032),
// so there is no listing endpoint and there never will be one, and ids
// are kept out of the log. A scene id is 16 digits from crypto/rand —
// digits because the inherited contract says so ("front-end only
// support numeric id"; today's share-link parser takes
// [a-zA-Z0-9_-]+, of which digits are the safe subset) — and is
// created with link(2), so one is never handed out twice nor
// overwritten. Room and file ids are the client's (10 random bytes in
// hex; a SHA-1 in hex, or a 40-character nanoid when hashing fails:
// all within [A-Za-z0-9_-], 1..128); anything else is 400 before it
// gets near a path, which is the whole path-traversal story.
//
// Data plane (invariant 2's exception): this is workload payload on a
// Longhorn volume and nothing the control plane depends on lives here.
// It is not recomputable from git and is not meant to be. Losing the
// volume loses share links and the saved state of rooms; every drawing
// still open in a browser survives in that browser.
//
// One pod, one writer (RWO volume, strategy Recreate), so plain files
// are enough: a write goes to a temp file in the destination directory,
// is fsynced, then renamed over the old value. A reader — or a crash —
// sees the old blob or the new one, never a torn one; a half-received
// upload is never committed.
//
// Deliberately absent:
//   - Expiry. Nothing is ever deleted. A sweep by mtime would do for
//     scenes and rooms; files cannot be swept that way — which rooms
//     still reference a file is inside the ciphertext — so they need
//     last-read time or a client that says when it is done.
//   - Quota. The only bound is -max-body per request and the size of
//     the volume. Anyone past the group gate can fill it; a statfs
//     floor checked before staging a write is what would add one.
//   - Listing, delete, CORS (same origin as the client).
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	apiPrefix = "/api/v2/"

	// The three namespaces. Each is a directory under -data.
	scenes = "scenes" // share links: created once by POST, immutable
	rooms  = "rooms"  // collaboration rooms: overwritten on every save
	files  = "files"  // images embedded in a scene or room

	sceneIDLen = 16  // digits
	maxIDLen   = 128 // room and file ids, client-chosen

	// tmpPrefix marks a staged write. It starts with a byte no id may
	// contain, so a temp file can never be addressed as a blob.
	tmpPrefix = ".tmp-"

	defaultMaxBody = 50 << 20 // the fork's BODY_LIMIT default
)

var kinds = []string{scenes, rooms, files}

func isKind(s string) bool { return s == scenes || s == rooms || s == files }

// validID reports whether id is safe to use as a file name: 1..128 of
// [A-Za-z0-9_-]. No dot and no separator, so no "..", no nesting, no
// temp-file name.
func validID(id string) bool {
	if len(id) == 0 || len(id) > maxIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// newSceneID draws 16 decimal digits uniformly from crypto/rand
// (~53 bits). Leading zeros are kept: the id is a string everywhere.
func newSceneID() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1e16))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", sceneIDLen, n.Int64()), nil
}

// store is the directory. Layout: <dir>/{scenes,rooms,files}/<id>,
// one regular file per blob, plus transient .tmp-* beside them.
type store struct{ dir string }

// openStore creates the layout and removes what a crash mid-write left
// behind. Safe because there is one writer: a .tmp-* at startup belongs
// to nobody.
func openStore(dir string) (*store, error) {
	for _, k := range kinds {
		d := filepath.Join(dir, k)
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
		stale, err := filepath.Glob(filepath.Join(d, tmpPrefix+"*"))
		if err != nil {
			return nil, err
		}
		for _, p := range stale {
			if err := os.Remove(p); err != nil {
				return nil, err
			}
		}
	}
	return &store{dir: dir}, nil
}

// path is only ever called with a kind from kinds and an id that passed
// validID (or one we generated).
func (s *store) path(kind, id string) string { return filepath.Join(s.dir, kind, id) }

// stage writes r to a temp file in kind's directory and fsyncs it. The
// blob is not visible under any id until replace or create commits it;
// on error nothing is left behind.
func (s *store) stage(kind string, r io.Reader) (tmp string, n int64, err error) {
	f, err := os.CreateTemp(filepath.Join(s.dir, kind), tmpPrefix+"*")
	if err != nil {
		return "", 0, err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if n, err = io.Copy(f, r); err != nil {
		return "", n, err
	}
	if err = f.Sync(); err != nil {
		return "", n, err
	}
	if err = f.Close(); err != nil {
		return "", n, err
	}
	return f.Name(), n, nil
}

// replace commits a staged write as kind/id, atomically over whatever
// was there (rename(2)). Concurrent replaces of one id end with one of
// the values, whole.
func (s *store) replace(tmp, kind, id string) error {
	if err := os.Rename(tmp, s.path(kind, id)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncDir(filepath.Join(s.dir, kind))
}

// create commits a staged write as kind/id only if that id is free
// (link(2) fails with EEXIST; rename would overwrite). The temp file is
// consumed on success and still the caller's on error;
// errors.Is(err, fs.ErrExist) means: pick another id and try again.
func (s *store) create(tmp, kind, id string) error {
	err := os.Link(tmp, s.path(kind, id))
	if err != nil {
		return err
	}
	_ = os.Remove(tmp)
	return syncDir(filepath.Join(s.dir, kind))
}

// syncDir makes a rename or link durable: the new name is in the
// directory, which has its own fsync.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// open returns the blob and its size, or fs.ErrNotExist. The file is a
// complete value for as long as the caller holds it: writers replace
// the name, never the inode's contents.
func (s *store) open(kind, id string) (*os.File, int64, error) {
	f, err := os.Open(s.path(kind, id))
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, fs.ErrNotExist
	}
	return f, fi.Size(), nil
}

// bodyError tags a failure reading the request (client went away, sent
// less than it promised) apart from a failure writing the disk.
type bodyError struct{ err error }

func (e *bodyError) Error() string { return e.err.Error() }
func (e *bodyError) Unwrap() error { return e.err }

type bodyReader struct{ r io.Reader }

func (b bodyReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF {
		err = &bodyError{err}
	}
	return n, err
}

// scrub renders an error for the log without the path it happened on:
// the path ends in an id, and an id is a capability.
func scrub(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Op + ": " + pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Op + ": " + le.Err.Error()
	}
	return err.Error()
}

type server struct {
	store   *store
	maxBody int64
	newID   func() (string, error) // newSceneID; a test forces collisions
}

func newServer(st *store, maxBody int64) *server {
	return &server{store: st, maxBody: maxBody, newID: newSceneID}
}

// ServeHTTP routes by hand, on the path as it came off the wire. Not
// through http.ServeMux: the mux cleans "..", redirects and unescapes
// on its own schedule. Nothing here is ever unescaped — no id needs
// it — so "%2f" is not a separator and not a slash, it is a '%', and
// '%' is not in the alphabet.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	if path == "/healthz" {
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	rest, ok := strings.CutPrefix(path, apiPrefix)
	if !ok {
		http.NotFound(w, r)
		return
	}
	kind, id, _ := strings.Cut(rest, "/")
	if !isKind(kind) {
		http.NotFound(w, r)
		return
	}
	if kind == scenes && id == "" && r.Method == http.MethodPost {
		s.createScene(w, r)
		return
	}
	if !validID(id) {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	switch {
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		s.get(w, r, kind, id)
	case r.Method == http.MethodPut && kind != scenes:
		s.put(w, r, kind, id)
	default:
		allow := "GET, HEAD, PUT"
		if kind == scenes {
			allow = "GET, HEAD" // a scene is written once, by POST to the collection
		}
		w.Header().Set("Allow", allow)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *server) get(w http.ResponseWriter, r *http.Request, kind, id string) {
	f, size, err := s.store.open(kind, id)
	if errors.Is(err, fs.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("excalidraw-store: GET %s: %s", kind, scrub(err))
		http.Error(w, "storage error", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", fmt.Sprint(size))
	// These bytes are whatever a caller uploaded, served from the
	// client's own origin: never let a browser guess a type for them.
	h.Set("X-Content-Type-Options", "nosniff")
	// A room is overwritten in place; a cached copy is an older scene
	// the client would then reconcile against.
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, f)
}

// receive stages the request body under the cap. ok=false means the
// response has been written.
func (s *server) receive(w http.ResponseWriter, r *http.Request, kind string) (tmp string, n int64, ok bool) {
	if r.ContentLength > s.maxBody {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return "", 0, false
	}
	tmp, n, err := s.store.stage(kind, bodyReader{http.MaxBytesReader(w, r.Body, s.maxBody)})
	if err == nil {
		return tmp, n, true
	}
	var tooBig *http.MaxBytesError
	var body *bodyError
	switch {
	case errors.As(err, &tooBig):
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
	case errors.As(err, &body):
		// Truncated or aborted upload: nothing was committed.
		http.Error(w, "incomplete body", http.StatusBadRequest)
	default:
		s.fail(w, r, kind, err)
	}
	return "", 0, false
}

func (s *server) fail(w http.ResponseWriter, r *http.Request, kind string, err error) {
	log.Printf("excalidraw-store: %s %s: %s", r.Method, kind, scrub(err))
	http.Error(w, "storage error", http.StatusInternalServerError)
}

func (s *server) put(w http.ResponseWriter, r *http.Request, kind, id string) {
	tmp, n, ok := s.receive(w, r, kind)
	if !ok {
		return
	}
	if err := s.store.replace(tmp, kind, id); err != nil {
		s.fail(w, r, kind, err)
		return
	}
	log.Printf("excalidraw-store: PUT %s %d bytes", kind, n)
	writeID(w, id)
}

func (s *server) createScene(w http.ResponseWriter, r *http.Request) {
	tmp, n, ok := s.receive(w, r, scenes)
	if !ok {
		return
	}
	// 10^16 ids: a collision is not expected in this cluster's lifetime,
	// but "never reused" is the filesystem's promise, not probability's.
	err := errors.New("no free scene id")
	for range 8 {
		var id string
		if id, err = s.newID(); err != nil {
			break
		}
		if err = s.store.create(tmp, scenes, id); err == nil {
			log.Printf("excalidraw-store: POST %s %d bytes", scenes, n)
			writeID(w, id)
			return
		}
		if !errors.Is(err, fs.ErrExist) {
			break
		}
	}
	_ = os.Remove(tmp)
	s.fail(w, r, scenes, err)
}

func writeID(w http.ResponseWriter, id string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		ID string `json:"id"`
	}{id})
}

func main() {
	listen := flag.String("listen", ":8080", "listen address")
	data := flag.String("data", "/var/lib/excalidraw-store", "directory the blobs live in (the volume)")
	maxBody := flag.Int64("max-body", defaultMaxBody, "largest accepted request body, bytes (413 above)")
	flag.Parse()

	st, err := openStore(*data)
	if err != nil {
		log.Fatalf("excalidraw-store: %v", err)
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           newServer(st, *maxBody),
		ReadHeaderTimeout: 5 * time.Second,
		// A body may be 50 MiB over a relayed mobile link; five minutes
		// is 1.4 Mbit/s for the largest one, and bounds a stalled peer.
		ReadTimeout:  5 * time.Minute,
		WriteTimeout: 5 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}

	// SIGTERM (a rollout): finish the uploads in flight. Not needed for
	// integrity — a killed write is a temp file openStore removes — only
	// so a save in progress is not answered with a reset.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()

	log.Printf("excalidraw-store: %s, listening on %s, max body %d", *data, *listen, *maxBody)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("excalidraw-store: %v", err)
	}
	<-drained // ListenAndServe returns as Shutdown begins, not when it is done
}
