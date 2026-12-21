// Command excalidraw-client serves the Excalidraw web root that
// nix/default.nix builds (bead talos-config-oupr.2): static files, and
// the response headers that make "this page talks to its own origin
// only" something the browser enforces rather than something the bundle
// promises.
//
// The build takes Excalidraw's hosted backends and its analytics out of
// the app; what is left in the bundle that could still reach elsewhere —
// a font CDN named first in a stylesheet, Google Fonts for a scene that
// asks for one, esm.sh as the last resort for a font file, embeds of
// other sites — is refused by the Content-Security-Policy sent here. The
// store (/api/v2) and the relay (/socket.io) are the same origin by
// routing, not by anything in this process: it serves files and nothing
// else.
//
// Three rules, all decided when the root is read at start:
//
//   - Only files found then are served, by exact path. No directory
//     listing, no fallback to index.html (the app routes by #fragment),
//     nothing resolved against the disk per request.
//   - /assets/* is immutable for a year: the names carry a content hash.
//     Everything else is no-cache with an ETag of the content — never a
//     Last-Modified, which in a nix store is 1970 for every build and
//     would answer 304 to a browser holding last month's index.html.
//   - Inline scripts run only if they are the ones in index.html: their
//     hashes go into script-src, there is no 'unsafe-inline' for scripts.
//
// One path is not a file: GET /whoami answers {"name": …} with the mesh
// name the gateway put in X-Mesh-Name (it drops any the caller sent), so
// the app can sign a comment (excalidraw/patches/0004-comments). That is
// attribution, not authority: the name travels in scene data that any
// member of a room can write.
//
// Standard library only, like vmpower: no go.sum, nothing to vendor.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Content types by extension, for what a vite build of the app emits.
// Written out rather than asked of package mime, whose answer depends on
// which mime.types the Go toolchain was built to read. With nosniff an
// unlisted script or stylesheet would not run, so an extension missing
// here is served as bytes and is a visible bug, not a guess.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".webmanifest": "application/manifest+json",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".ico":         "image/x-icon",
	".woff2":       "font/woff2",
	".woff":        "font/woff",
	".ttf":         "font/ttf",
	".wasm":        "application/wasm",
	".txt":         "text/plain; charset=utf-8",
	".xml":         "application/xml",
}

const (
	cacheImmutable  = "public, max-age=31536000, immutable"
	cacheRevalidate = "no-cache"
)

// file is one servable path: where it is, and the headers that depend on
// what it is.
type file struct {
	disk  string
	ctype string
	etag  string
	cache string
}

// site is the web root as read at start.
type site struct {
	files map[string]file // by URL path, "/index.html"
	csp   string
}

// load reads root: every regular file, hashed once.
func load(root string) (*site, error) {
	// The image's root is a symlink into the nix store; WalkDir does not
	// follow one given as its starting point.
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	s := &site{files: map[string]file{}}
	var index []byte
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		url := "/" + filepath.ToSlash(rel)
		sum := sha256.Sum256(b)
		f := file{
			disk:  p,
			ctype: contentTypes[strings.ToLower(path.Ext(url))],
			etag:  `"` + hex.EncodeToString(sum[:16]) + `"`,
			cache: cacheRevalidate,
		}
		if f.ctype == "" {
			f.ctype = "application/octet-stream"
		}
		if strings.HasPrefix(url, "/assets/") {
			f.cache = cacheImmutable
		}
		s.files[url] = f
		if url == "/index.html" {
			index = b
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if index == nil {
		return nil, fmt.Errorf("%s: no index.html — not a web root", root)
	}
	s.csp = policy(inlineScripts(index))
	return s, nil
}

// An inline <script>: no src attribute, a body. Go's regexp has no
// lookahead, so the attribute test is in inlineScripts.
var scriptTag = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
var srcAttr = regexp.MustCompile(`(?i)(^|\s)src\s*=`)

// inlineScripts returns the CSP hash source of every inline script in an
// HTML document: 'sha256-<base64>' over the bytes between the tags, which
// is what a browser hashes (the build emits UTF-8 with LF line ends; a
// CRLF in a script would be normalised by the parser and miss).
func inlineScripts(html []byte) []string {
	var out []string
	for _, m := range scriptTag.FindAllSubmatch(html, -1) {
		if srcAttr.Match(m[1]) || len(m[2]) == 0 {
			continue
		}
		sum := sha256.Sum256(m[2])
		out = append(out, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	return out
}

// policy is the Content-Security-Policy of every response. Same origin
// for everything that goes over the network; the non-network schemes the
// app uses on itself (data: and blob: for images, fonts, exports and its
// workers) are named where it uses them.
//
//   - connect-src 'self' covers fetch/XHR to /api/v2 and the socket.io
//     WebSocket to /socket.io: in CSP3 'self' matches ws: (wss:) on the
//     page's own host and port, so no wss://host form is needed. Checked
//     2026-12-20 on Chromium 146 and Firefox 162, page on http: the
//     upgrade reaches the server and no violation fires, while a socket to
//     another host is refused. data: and blob: are not the network.
//   - 'wasm-unsafe-eval' lets WebAssembly compile and nothing else; there
//     is no 'unsafe-eval'. One thing in the app wants it: SVG export cuts
//     an embedded font down to the glyphs used with a woff2 codec built on
//     embind, which makes its call stubs with new Function. Refused, the
//     export falls back (upstream's own path) to embedding the whole font
//     file — a larger SVG, one console error, a second's wait on the first
//     export of a page load. 'unsafe-eval' would buy that back, for every
//     script that ever gets onto the page; it is not worth that here.
//   - style-src needs 'unsafe-inline': the editor positions things with
//     style attributes and injects @font-face rules.
//   - frame-src is default-src, so 'self': embedding another site in a
//     scene (YouTube, Figma, …) shows an empty frame. On purpose.
func policy(scriptHashes []string) string {
	script := "script-src 'self' 'wasm-unsafe-eval'"
	if len(scriptHashes) > 0 {
		script += " " + strings.Join(scriptHashes, " ")
	}
	return strings.Join([]string{
		"default-src 'self'",
		script,
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob:",
		"font-src 'self' data:",
		"connect-src 'self' data: blob:",
		"worker-src 'self' blob:",
		"object-src 'none'",
		"base-uri 'self'",
		"form-action 'self'",
		"frame-ancestors 'self'",
	}, "; ")
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path == "/healthz" {
		h.Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, "ok\n")
		return
	}
	// On every response, not only the document: a worker takes its policy
	// from its own script, and an SVG opened by URL is a document too.
	h.Set("Content-Security-Policy", s.csp)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Path
	if p == "/whoami" {
		whoami(w, r)
		return
	}
	if p == "/" {
		p = "/index.html"
	}
	f, ok := s.files[p]
	if !ok {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	fh, err := os.Open(f.disk)
	if err != nil {
		log.Printf("excalidraw-client: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer fh.Close()
	h.Set("Content-Type", f.ctype)
	h.Set("Cache-Control", f.cache)
	h.Set("ETag", f.etag)
	// The zero time: no Last-Modified, the ETag alone decides a 304.
	http.ServeContent(w, r, "", time.Time{}, fh)
}

// meshNameHeader is set by the gateway on every request it proxies
// (config-server/gateway: HeaderName), from the caller's member cert.
const meshNameHeader = "X-Mesh-Name"

// whoami tells the app who the gateway says is asking: the mesh name, or
// "" when there is none (a request that did not come through the
// gateway, e.g. a port-forward or a local run).
func whoami(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	// per caller: no cache may hand one member's name to another
	h.Set("Cache-Control", "no-store")
	b, _ := json.Marshal(struct {
		Name string `json:"name"`
	}{r.Header.Get(meshNameHeader)})
	_, _ = w.Write(append(b, '\n'))
}

func main() {
	listen := flag.String("listen", ":8080", "listen address")
	root := flag.String("root", "/srv/excalidraw", "the web root (the output of nix build .#excalidraw-client)")
	flag.Parse()

	s, err := load(*root)
	if err != nil {
		log.Fatalf("excalidraw-client: %v", err)
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		// The largest file is the 2 MB bundle; a minute is a slow phone on
		// the relay, not a stuck peer.
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	// A rollout sends SIGTERM: stop accepting, let downloads finish.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		sd, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sd)
	}()

	log.Printf("excalidraw-client: %d files from %s, listening on %s", len(s.files), *root, *listen)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("excalidraw-client: %v", err)
	}
	<-drained
}
