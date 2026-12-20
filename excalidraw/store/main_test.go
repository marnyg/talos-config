package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

var sceneIDRe = regexp.MustCompile(`^[0-9]{16}$`)

func TestMain(m *testing.M) {
	log.SetOutput(io.Discard) // one line per write; the tests make thousands
	os.Exit(m.Run())
}

// fixture is a store on a temp dir behind a real listener. The data dir
// sits one level down so a test can plant a file "outside" it.
type fixture struct {
	t    *testing.T
	root string // parent of the data dir
	dir  string // the data dir
	st   *store
	srv  *server
	ts   *httptest.Server
}

func newFixture(t *testing.T, maxBody int64) *fixture {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "data")
	st, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := newServer(st, maxBody)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &fixture{t: t, root: root, dir: dir, st: st, srv: srv, ts: ts}
}

// do sends one request through net/http and returns status, body, header.
func (f *fixture) do(method, path string, body io.Reader, hdr ...string) (int, []byte, http.Header) {
	f.t.Helper()
	req, err := http.NewRequest(method, f.ts.URL+path, body)
	if err != nil {
		f.t.Fatal(err)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := f.ts.Client().Do(req)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		f.t.Fatalf("%s %s: read: %v", method, path, err)
	}
	return res.StatusCode, b, res.Header
}

// raw writes the request line verbatim — no client-side cleaning or
// re-escaping of target — and returns the status and body.
func (f *fixture) raw(method, target, body string) (int, string) {
	f.t.Helper()
	conn, err := net.Dial("tcp", f.ts.Listener.Addr().String())
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: store\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s",
		method, target, len(body), body)
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// tree lists every path under root, relative, sorted.
func tree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			out = append(out, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(out)
	return out
}

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func idOf(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("response %q is not {\"id\":…}: %v", body, err)
	}
	return v.ID
}

// Every row of the contract table, round trip.
func TestContract(t *testing.T) {
	f := newFixture(t, defaultMaxBody)

	t.Run("healthz", func(t *testing.T) {
		if code, _, _ := f.do("GET", "/healthz", nil); code != 200 {
			t.Fatalf("GET /healthz = %d", code)
		}
	})

	for _, post := range []string{"/api/v2/scenes/", "/api/v2/scenes"} {
		t.Run("POST "+post, func(t *testing.T) {
			want := randBytes(t, 4096)
			code, body, hdr := f.do("POST", post, bytes.NewReader(want))
			if code != 200 {
				t.Fatalf("POST = %d %s", code, body)
			}
			if ct := hdr.Get("Content-Type"); ct != "application/json" {
				t.Errorf("POST Content-Type = %q", ct)
			}
			id := idOf(t, body)
			if !sceneIDRe.MatchString(id) {
				t.Fatalf("scene id %q is not 16 digits", id)
			}
			code, got, hdr := f.do("GET", "/api/v2/scenes/"+id, nil)
			if code != 200 || !bytes.Equal(got, want) {
				t.Fatalf("GET scene = %d, %d bytes; want 200, %d bytes equal", code, len(got), len(want))
			}
			if ct := hdr.Get("Content-Type"); ct != "application/octet-stream" {
				t.Errorf("GET Content-Type = %q", ct)
			}
			if hdr.Get("X-Content-Type-Options") != "nosniff" {
				t.Errorf("GET without nosniff")
			}
		})
	}

	// Ids as the client makes them: a room id is 10 random bytes in hex,
	// a file id a SHA-1 in hex, or nanoid(40) when hashing fails.
	for _, c := range []struct{ kind, id string }{
		{"rooms", "3f9c0a7be21d4455a0b1"},
		{"files", "da39a3ee5e6b4b0d3255bfef95601890afd80709"},
		{"files", "V1StGXR8_Z5jdHi6B-myTV1StGXR8_Z5jdHi6B-m"},
		{"rooms", strings.Repeat("a", maxIDLen)},
	} {
		t.Run("PUT "+c.kind, func(t *testing.T) {
			path := "/api/v2/" + c.kind + "/" + c.id
			if code, _, _ := f.do("GET", path, nil); code != 404 {
				t.Fatalf("GET before PUT = %d, want 404", code)
			}
			want := randBytes(t, 4096)
			code, body, _ := f.do("PUT", path, bytes.NewReader(want))
			if code != 200 || idOf(t, body) != c.id {
				t.Fatalf("PUT = %d %s", code, body)
			}
			code, got, hdr := f.do("GET", path, nil)
			if code != 200 || !bytes.Equal(got, want) {
				t.Fatalf("GET = %d, %d bytes; want 200, %d bytes equal", code, len(got), len(want))
			}
			if ct := hdr.Get("Content-Type"); ct != "application/octet-stream" {
				t.Errorf("GET Content-Type = %q", ct)
			}
		})
	}

	t.Run("missing", func(t *testing.T) {
		for _, p := range []string{"/api/v2/scenes/0000000000000000", "/api/v2/rooms/nope", "/api/v2/files/nope"} {
			if code, _, _ := f.do("GET", p, nil); code != 404 {
				t.Errorf("GET %s = %d, want 404", p, code)
			}
		}
	})

	t.Run("namespaces are separate", func(t *testing.T) {
		f.do("PUT", "/api/v2/rooms/shared", strings.NewReader("room"))
		if code, _, _ := f.do("GET", "/api/v2/files/shared", nil); code != 404 {
			t.Errorf("a room id answered under files: %d", code)
		}
	})
}

// The client sends no Content-Type; some proxies add one. Neither may
// change a byte of what is stored — including a body that happens to
// parse as JSON, and an empty one.
func TestBodyStoredVerbatim(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	bodies := map[string][]byte{
		"binary": randBytes(t, 70000),
		"json":   []byte(`{"id": "not ours",  "a":[1,2 ,3]}` + "\n"),
		"nul":    {0, 0, 0, 0},
		"empty":  {},
	}
	headers := map[string][]string{
		"none": nil,
		"json": {"Content-Type", "application/json"},
		"form": {"Content-Type", "application/x-www-form-urlencoded"},
	}
	for bn, want := range bodies {
		for hn, hdr := range headers {
			t.Run(bn+"/"+hn, func(t *testing.T) {
				path := "/api/v2/rooms/" + bn + "-" + hn
				if code, b, _ := f.do("PUT", path, bytes.NewReader(want), hdr...); code != 200 {
					t.Fatalf("PUT = %d %s", code, b)
				}
				if code, got, _ := f.do("GET", path, nil); code != 200 || !bytes.Equal(got, want) {
					t.Fatalf("GET = %d, %q; want %q", code, got, want)
				}
				code, b, _ := f.do("POST", "/api/v2/scenes/", bytes.NewReader(want), hdr...)
				if code != 200 {
					t.Fatalf("POST = %d %s", code, b)
				}
				if code, got, _ := f.do("GET", "/api/v2/scenes/"+idOf(t, b), nil); code != 200 || !bytes.Equal(got, want) {
					t.Fatalf("GET scene = %d, %d bytes; want %d", code, len(got), len(want))
				}
			})
		}
	}
}

func TestOverwriteRoom(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	const path = "/api/v2/rooms/r1"
	for _, want := range []string{"first, the longer value", "second", ""} {
		if code, _, _ := f.do("PUT", path, strings.NewReader(want)); code != 200 {
			t.Fatalf("PUT %q = %d", want, code)
		}
		if code, got, _ := f.do("GET", path, nil); code != 200 || string(got) != want {
			t.Fatalf("GET = %d %q, want %q", code, got, want)
		}
	}
	if got := tree(t, f.dir); len(got) != 1 || got[0] != "rooms/r1" {
		t.Fatalf("data dir after three PUTs to one room: %v", got)
	}
}

// An id outside [A-Za-z0-9_-]{1,128} is 400 and touches nothing: not a
// file outside the data dir, not another namespace, not another id.
func TestBadIDsCannotEscapeOrCollide(t *testing.T) {
	f := newFixture(t, defaultMaxBody)

	secret := filepath.Join(f.root, "secret")
	if err := os.WriteFile(secret, []byte("outside the data dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.do("PUT", "/api/v2/rooms/victim", strings.NewReader("victim"))
	f.do("PUT", "/api/v2/files/victim", strings.NewReader("victim-file"))
	before := tree(t, f.root)

	bad := []string{
		"",                         // empty id
		"..",                       // parent
		".",                        //
		"%2e%2e",                   // parent, escaped
		"../rooms/victim",          // sibling namespace
		"..%2frooms%2fvictim",      // …escaped
		"..%2Frooms%2Fvictim",      //
		"../../secret",             // out of the data dir
		"..%2f..%2fsecret",         //
		"%2e%2e%2f%2e%2e%2fsecret", //
		"a/b",                      // nesting
		"a%2fb",                    //
		"x/../victim",              // collide after cleaning
		"x%2f..%2fvictim",          //
		"/",                        // lone separators
		"%2f",                      //
		"victim/",                  // trailing slash is not the same id
		"victim%2f",                //
		"victim%00",                // NUL
		"victim.",                  // dot
		"a.b",                      //
		"a%5cb",                    // backslash
		"a%20b",                    // space
		"%c3%a5",                   // non-ASCII
		"%76ictim",                 // an escaped letter is still a '%'
		".tmp-1",                   // a staged write's name
		strings.Repeat("a", maxIDLen+1),
	}
	for _, kind := range []string{"rooms", "files", "scenes"} {
		for _, id := range bad {
			target := "/api/v2/" + kind + "/" + id
			for _, method := range []string{"GET", "PUT"} {
				code, body := f.raw(method, target, "evil")
				if code != 400 {
					t.Errorf("%s %s = %d %q, want 400", method, target, code, body)
				}
				if strings.Contains(body, "victim") || strings.Contains(body, "outside") {
					t.Errorf("%s %s leaked %q", method, target, body)
				}
			}
		}
	}
	// The collection without its slash is an empty id too.
	for _, target := range []string{"/api/v2/rooms", "/api/v2/files"} {
		if code, _ := f.raw("PUT", target, "evil"); code != 400 {
			t.Errorf("PUT %s = %d, want 400", target, code)
		}
	}
	// Prefix games never reach the store at all.
	for _, target := range []string{
		"/api/v2/../v2/rooms/victim", "/api/v2/%2e%2e/secret", "/api/v2//rooms/victim",
		"/api/v2/rooms%2fvictim", "/api/v2/%72ooms/victim", "/api/v1/rooms/victim",
		"//api/v2/rooms/victim", "/rooms/victim", "/api%2fv2/rooms/victim",
	} {
		if code, body := f.raw("PUT", target, "evil"); code != 404 {
			t.Errorf("PUT %s = %d %q, want 404", target, code, body)
		}
	}

	if after := tree(t, f.root); !equal(before, after) {
		t.Errorf("files changed:\nbefore %v\nafter  %v", before, after)
	}
	if b, _ := os.ReadFile(secret); string(b) != "outside the data dir" {
		t.Errorf("file outside the data dir is now %q", b)
	}
	if _, got, _ := f.do("GET", "/api/v2/rooms/victim", nil); string(got) != "victim" {
		t.Errorf("rooms/victim is now %q", got)
	}
	if _, got, _ := f.do("GET", "/api/v2/files/victim", nil); string(got) != "victim-file" {
		t.Errorf("files/victim is now %q", got)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestValidID(t *testing.T) {
	for _, id := range []string{"a", "0", "A-b_9", strings.Repeat("Z", maxIDLen)} {
		if !validID(id) {
			t.Errorf("validID(%q) = false", id)
		}
	}
	for _, id := range []string{"", ".", "..", "a/b", `a\b`, "a b", "a.b", "a\x00", "å", "a\n", strings.Repeat("Z", maxIDLen+1)} {
		if validID(id) {
			t.Errorf("validID(%q) = true", id)
		}
	}
}

// No listing, no delete, no CORS; a scene is written once.
func TestAbsent(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	_, b, _ := f.do("POST", "/api/v2/scenes/", strings.NewReader("scene"))
	scene := idOf(t, b)
	f.do("PUT", "/api/v2/rooms/r1", strings.NewReader("room"))

	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/api/v2/scenes/", 400}, // not a listing
		{"GET", "/api/v2/scenes", 400},
		{"GET", "/api/v2/rooms/", 400},
		{"GET", "/api/v2/files/", 400},
		{"GET", "/api/v2/", 404},
		{"GET", "/api/v2", 404},
		{"GET", "/", 404},
		{"GET", "/api/v2/other/x", 404},
		{"GET", "/healthz/x", 404},
		{"DELETE", "/api/v2/rooms/r1", 405},
		{"DELETE", "/api/v2/scenes/" + scene, 405},
		{"POST", "/api/v2/rooms/r1", 405},
		{"POST", "/api/v2/rooms/", 400},
		{"PATCH", "/api/v2/files/f1", 405},
		{"PUT", "/api/v2/scenes/" + scene, 405}, // immutable
		{"PUT", "/api/v2/scenes/1234567890123456", 405},
		{"POST", "/api/v2/scenes/" + scene, 405},
		{"OPTIONS", "/api/v2/rooms/r1", 405}, // no preflight answer
	} {
		code, _, hdr := f.do(c.method, c.path, strings.NewReader("x"), "Origin", "https://elsewhere.example")
		if code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, code, c.want)
		}
		for k := range hdr {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("%s %s: CORS header %s", c.method, c.path, k)
			}
		}
	}
	if _, got, _ := f.do("GET", "/api/v2/scenes/"+scene, nil); string(got) != "scene" {
		t.Errorf("scene is now %q", got)
	}
	if _, got, _ := f.do("GET", "/api/v2/rooms/r1", nil); string(got) != "room" {
		t.Errorf("room is now %q", got)
	}
	// HEAD is GET without the body.
	code, body, hdr := f.do("HEAD", "/api/v2/rooms/r1", nil)
	if code != 200 || len(body) != 0 || hdr.Get("Content-Length") != "4" {
		t.Errorf("HEAD = %d, %d bytes, Content-Length %q", code, len(body), hdr.Get("Content-Length"))
	}
}

// chunked hides its length from the client, so the request goes out
// with Transfer-Encoding: chunked and no Content-Length.
type chunked struct{ io.Reader }

func TestBodyCap(t *testing.T) {
	const max = 1024
	f := newFixture(t, max)
	f.do("PUT", "/api/v2/rooms/r1", strings.NewReader("old"))

	at := bytes.Repeat([]byte{'a'}, max)
	over := bytes.Repeat([]byte{'b'}, max+1)

	for _, c := range []struct {
		name string
		body func(b []byte) io.Reader
	}{
		{"content-length", func(b []byte) io.Reader { return bytes.NewReader(b) }},
		{"chunked", func(b []byte) io.Reader { return chunked{bytes.NewReader(b)} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			if code, _, _ := f.do("PUT", "/api/v2/rooms/r1", c.body(over)); code != 413 {
				t.Errorf("PUT room over cap = %d, want 413", code)
			}
			if _, got, _ := f.do("GET", "/api/v2/rooms/r1", nil); string(got) != "old" {
				t.Errorf("room after a refused PUT = %d bytes, want the old value", len(got))
			}
			if code, _, _ := f.do("PUT", "/api/v2/files/big", c.body(over)); code != 413 {
				t.Errorf("PUT file over cap = %d, want 413", code)
			}
			if code, _, _ := f.do("GET", "/api/v2/files/big", nil); code != 404 {
				t.Errorf("refused file exists: %d", code)
			}
			if code, _, _ := f.do("POST", "/api/v2/scenes/", c.body(over)); code != 413 {
				t.Errorf("POST scene over cap = %d, want 413", code)
			}
			if code, _, _ := f.do("PUT", "/api/v2/files/fits", c.body(at)); code != 200 {
				t.Errorf("PUT exactly at cap = %d, want 200", code)
			}
			if _, got, _ := f.do("GET", "/api/v2/files/fits", nil); !bytes.Equal(got, at) {
				t.Errorf("file at cap came back as %d bytes", len(got))
			}
		})
	}
	if got, want := tree(t, f.dir), []string{"files/fits", "rooms/r1"}; !equal(got, want) {
		t.Errorf("data dir = %v, want %v (no scene, no leftovers)", got, want)
	}
}

// The crash window: a write that was staged (written, fsynced) but died
// before its rename. The old value is what every reader sees, and the
// next start removes the orphan.
func TestStagedWriteIsInvisibleUntilCommitted(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	f.do("PUT", "/api/v2/rooms/r1", strings.NewReader("old"))

	tmp, n, err := f.st.stage(rooms, strings.NewReader("new, never renamed"))
	if err != nil || n != 18 {
		t.Fatalf("stage = %d, %v", n, err)
	}
	if _, got, _ := f.do("GET", "/api/v2/rooms/r1", nil); string(got) != "old" {
		t.Fatalf("staged write is visible: %q", got)
	}
	// Its name is not an id: it cannot be fetched or overwritten.
	name := filepath.Base(tmp)
	if !strings.HasPrefix(name, tmpPrefix) || validID(name) {
		t.Fatalf("temp name %q could be an id", name)
	}
	if code, _ := f.raw("GET", "/api/v2/rooms/"+name, ""); code != 400 {
		t.Errorf("GET of the temp file = %d, want 400", code)
	}

	// "Restart".
	st, err := openStore(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := tree(t, f.dir), []string{"rooms/r1"}; !equal(got, want) {
		t.Fatalf("after reopen: %v, want %v", got, want)
	}
	fh, size, err := st.open(rooms, "r1")
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if b, _ := io.ReadAll(fh); string(b) != "old" || size != 3 {
		t.Fatalf("after reopen r1 = %q (%d)", b, size)
	}

	// And the other half of the path: the rename is what publishes.
	tmp, _, err = st.stage(rooms, strings.NewReader("new"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.replace(tmp, rooms, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, got, _ := f.do("GET", "/api/v2/rooms/r1", nil); string(got) != "new" {
		t.Fatalf("after rename: %q", got)
	}
}

// The same window from the network side: a client that promises 100
// bytes and hangs up after 10 has not written anything.
func TestTruncatedUploadIsNotCommitted(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	f.do("PUT", "/api/v2/rooms/r1", strings.NewReader("old"))

	for _, req := range []string{
		"PUT /api/v2/rooms/r1 HTTP/1.1\r\nHost: store\r\nContent-Length: 100\r\n\r\n0123456789",
		"PUT /api/v2/rooms/r1 HTTP/1.1\r\nHost: store\r\nTransfer-Encoding: chunked\r\n\r\na\r\n0123456789\r\n",
		"POST /api/v2/scenes/ HTTP/1.1\r\nHost: store\r\nContent-Length: 100\r\n\r\n0123456789",
	} {
		conn, err := net.Dial("tcp", f.ts.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, req); err != nil {
			t.Fatal(err)
		}
		// Half-close: the server sees EOF mid-body, and we can still
		// read its answer — which is how we know the handler is done.
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatalf("no answer to a truncated upload: %v", err)
		}
		res.Body.Close()
		conn.Close()
		if res.StatusCode != 400 {
			t.Errorf("truncated upload = %d, want 400", res.StatusCode)
		}
	}
	if _, got, _ := f.do("GET", "/api/v2/rooms/r1", nil); string(got) != "old" {
		t.Fatalf("room after truncated uploads = %q, want the old value", got)
	}
	if got, want := tree(t, f.dir), []string{"rooms/r1"}; !equal(got, want) {
		t.Fatalf("data dir = %v, want %v", got, want)
	}
}

// Concurrent PUTs to one id: every reader, during and after, sees one
// writer's complete value — never a mix, never a prefix.
func TestConcurrentPutsLeaveOneCompleteValue(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	const (
		writers = 16
		rounds  = 4
		size    = 256 << 10
		path    = "/api/v2/rooms/contended"
	)
	// Writer i sends `size+i` copies of byte 'A'+i: a torn or mixed
	// value has the wrong length for its first byte, or two bytes.
	value := func(i int) []byte { return bytes.Repeat([]byte{byte('A' + i)}, size+i) }
	whole := func(b []byte) error {
		if len(b) == 0 {
			return fmt.Errorf("empty")
		}
		i := int(b[0] - 'A')
		if i < 0 || i >= writers {
			return fmt.Errorf("first byte %q", b[0])
		}
		if !bytes.Equal(b, value(i)) {
			return fmt.Errorf("%d bytes starting %q: not writer %d's value (%d bytes)", len(b), b[0], i, size+i)
		}
		return nil
	}

	f.do("PUT", path, bytes.NewReader(value(0)))

	var wg sync.WaitGroup
	done := make(chan struct{})
	errs := make(chan error, writers*rounds+8)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				req, _ := http.NewRequest("PUT", f.ts.URL+path, bytes.NewReader(value(i)))
				res, err := f.ts.Client().Do(req)
				if err != nil {
					errs <- err
					return
				}
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
				if res.StatusCode != 200 {
					errs <- fmt.Errorf("PUT = %d", res.StatusCode)
				}
			}
		}()
	}
	var rg sync.WaitGroup
	for range 4 {
		rg.Add(1)
		go func() {
			defer rg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				res, err := f.ts.Client().Get(f.ts.URL + path)
				if err != nil {
					errs <- err
					return
				}
				b, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != 200 {
					errs <- fmt.Errorf("GET during writes = %d, %v", res.StatusCode, err)
					return
				}
				if err := whole(b); err != nil {
					errs <- fmt.Errorf("GET during writes: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(done)
	rg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	_, got, _ := f.do("GET", path, nil)
	if err := whole(got); err != nil {
		t.Fatalf("final value: %v", err)
	}
	if got, want := tree(t, f.dir), []string{"rooms/contended"}; !equal(got, want) {
		t.Fatalf("data dir = %v, want %v (no temp files left)", got, want)
	}
}

// "Never reused": if the generator repeats itself the scene already
// stored under that id stays, and the new one gets another id.
func TestSceneIDCollision(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	seq := []string{"1111111111111111", "1111111111111111", "1111111111111111", "2222222222222222"}
	f.srv.newID = func() (string, error) {
		id := seq[0]
		seq = seq[1:]
		return id, nil
	}
	_, b, _ := f.do("POST", "/api/v2/scenes/", strings.NewReader("first"))
	if id := idOf(t, b); id != "1111111111111111" {
		t.Fatalf("first id = %q", id)
	}
	code, b, _ := f.do("POST", "/api/v2/scenes/", strings.NewReader("second"))
	if id := idOf(t, b); code != 200 || id != "2222222222222222" {
		t.Fatalf("second POST = %d, id %q; want a fresh id", code, id)
	}
	if _, got, _ := f.do("GET", "/api/v2/scenes/1111111111111111", nil); string(got) != "first" {
		t.Errorf("first scene is now %q", got)
	}
	if _, got, _ := f.do("GET", "/api/v2/scenes/2222222222222222", nil); string(got) != "second" {
		t.Errorf("second scene = %q", got)
	}

	// A generator that never finds a free id: an error, not an overwrite.
	f.srv.newID = func() (string, error) { return "1111111111111111", nil }
	if code, _, _ := f.do("POST", "/api/v2/scenes/", strings.NewReader("third")); code != 500 {
		t.Errorf("POST with no free id = %d, want 500", code)
	}
	if _, got, _ := f.do("GET", "/api/v2/scenes/1111111111111111", nil); string(got) != "first" {
		t.Errorf("first scene is now %q", got)
	}
	want := []string{"scenes/1111111111111111", "scenes/2222222222222222"}
	if got := tree(t, f.dir); !equal(got, want) {
		t.Errorf("data dir = %v, want %v", got, want)
	}
}

func TestSceneIDs(t *testing.T) {
	seen := map[string]bool{}
	var digits [10]int
	for range 2000 {
		id, err := newSceneID()
		if err != nil {
			t.Fatal(err)
		}
		if !sceneIDRe.MatchString(id) || !validID(id) {
			t.Fatalf("scene id %q", id)
		}
		if seen[id] {
			t.Fatalf("scene id %q drawn twice in 2000", id)
		}
		seen[id] = true
		for _, c := range id {
			digits[c-'0']++
		}
	}
	// 32000 digits, 3200 expected of each; a generator stuck on a
	// narrow range (a lost leading zero, a short modulus) is far
	// outside these bounds; a fair one is ~9 sigma inside them.
	for d, n := range digits {
		if n < 2700 || n > 3700 {
			t.Errorf("digit %d appears %d times in 32000", d, n)
		}
	}
}

// Blobs and directories are the owner's only: the volume may be mounted
// into a debug pod, and ids are capabilities.
func TestPermissions(t *testing.T) {
	f := newFixture(t, defaultMaxBody)
	f.do("PUT", "/api/v2/rooms/r1", strings.NewReader("x"))
	_, b, _ := f.do("POST", "/api/v2/scenes/", strings.NewReader("x"))
	for _, p := range []string{"rooms/r1", "scenes/" + idOf(t, b)} {
		fi, err := os.Stat(filepath.Join(f.dir, p))
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s mode %o, want 600", p, perm)
		}
	}
}
