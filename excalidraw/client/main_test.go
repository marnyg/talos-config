package main

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const indexHTML = `<!doctype html><html><head><script>window.name = "_excalidraw";</script>` +
	`<script type="module" crossorigin src="/assets/index-B74Cpb9m.js"></script>` +
	`<SCRIPT >try { theme() } catch (e) {}
</SCRIPT><script></script></head><body></body></html>`

// root lays out a web root the shape of a build, behind a symlink the way
// the image has it.
func root(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, "www", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(dir, "srv")
	if err := os.Symlink(filepath.Join(dir, "www"), link); err != nil {
		t.Fatal(err)
	}
	return link
}

func build(t *testing.T) *site {
	t.Helper()
	s, err := load(root(t, map[string]string{
		"index.html":                        indexHTML,
		"service-worker.js":                 "// sw",
		"sw.js":                             "// sw",
		"manifest.webmanifest":              "{}",
		"favicon.svg":                       "<svg/>",
		"_headers":                          "/*\n",
		"assets/index-B74Cpb9m.js":          "export {}",
		"assets/index-Cz0yrfUj.css":         "body{}",
		"assets/Assistant-Regular.woff2":    "wOF2",
		"fonts/Virgil/Virgil-Regular.woff2": "wOF2",
	}))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func get(s *site, method, target string, hdr ...string) *http.Response {
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Result()
}

func TestHeadersByPath(t *testing.T) {
	s := build(t)
	for _, c := range []struct {
		path, ctype, cache string
	}{
		{"/", "text/html; charset=utf-8", "no-cache"},
		{"/index.html", "text/html; charset=utf-8", "no-cache"},
		{"/service-worker.js", "text/javascript; charset=utf-8", "no-cache"},
		{"/sw.js", "text/javascript; charset=utf-8", "no-cache"},
		{"/manifest.webmanifest", "application/manifest+json", "no-cache"},
		{"/favicon.svg", "image/svg+xml", "no-cache"},
		{"/fonts/Virgil/Virgil-Regular.woff2", "font/woff2", "no-cache"},
		{"/_headers", "application/octet-stream", "no-cache"},
		{"/assets/index-B74Cpb9m.js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable"},
		{"/assets/index-Cz0yrfUj.css", "text/css; charset=utf-8", "public, max-age=31536000, immutable"},
		{"/assets/Assistant-Regular.woff2", "font/woff2", "public, max-age=31536000, immutable"},
	} {
		res := get(s, "GET", c.path)
		if res.StatusCode != 200 {
			t.Errorf("%s: status %d", c.path, res.StatusCode)
		}
		if got := res.Header.Get("Content-Type"); got != c.ctype {
			t.Errorf("%s: Content-Type %q, want %q", c.path, got, c.ctype)
		}
		if got := res.Header.Get("Cache-Control"); got != c.cache {
			t.Errorf("%s: Cache-Control %q, want %q", c.path, got, c.cache)
		}
		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options %q", c.path, got)
		}
		if got := res.Header.Get("Content-Security-Policy"); got != s.csp {
			t.Errorf("%s: Content-Security-Policy %q", c.path, got)
		}
		if res.Header.Get("ETag") == "" {
			t.Errorf("%s: no ETag", c.path)
		}
		// A nix store's mtime is the same for every build of the root.
		if got := res.Header.Get("Last-Modified"); got != "" {
			t.Errorf("%s: Last-Modified %q, want none", c.path, got)
		}
	}
}

// The ETag is the content: the same bytes revalidate, other bytes do not —
// whatever the clock on the files says.
func TestRevalidation(t *testing.T) {
	s := build(t)
	etag := get(s, "GET", "/").Header.Get("ETag")
	if res := get(s, "GET", "/", "If-None-Match", etag); res.StatusCode != http.StatusNotModified {
		t.Errorf("same ETag: status %d, want 304", res.StatusCode)
	}
	if res := get(s, "GET", "/", "If-Modified-Since", "Thu, 01 Jan 2099 00:00:00 GMT"); res.StatusCode != 200 {
		t.Errorf("If-Modified-Since alone: status %d, want 200", res.StatusCode)
	}
	other, err := load(root(t, map[string]string{"index.html": indexHTML + "<!-- next build -->"}))
	if err != nil {
		t.Fatal(err)
	}
	if res := get(other, "GET", "/", "If-None-Match", etag); res.StatusCode != 200 {
		t.Errorf("another build, old ETag: status %d, want 200", res.StatusCode)
	}
}

func TestOnlyTheFilesOfTheRoot(t *testing.T) {
	s := build(t)
	for _, p := range []string{
		"/nope", "/assets", "/assets/", "/fonts/Virgil/", "/index.html/", "//index.html",
		"/assets/../index.html", "/../../etc/passwd", "/excalidraw-plus-export",
	} {
		res := get(s, "GET", "http://x"+p)
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", p, res.StatusCode)
		}
		if got := res.Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q, want no-store", p, got)
		}
		if res.Header.Get("Content-Security-Policy") == "" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: a 404 without the policy headers", p)
		}
	}
	if res := get(s, "POST", "/"); res.StatusCode != http.StatusMethodNotAllowed || res.Header.Get("Allow") != "GET, HEAD" {
		t.Errorf("POST /: status %d, Allow %q", res.StatusCode, res.Header.Get("Allow"))
	}
	if res := get(s, "HEAD", "/assets/index-B74Cpb9m.js"); res.StatusCode != 200 || res.ContentLength != int64(len("export {}")) {
		t.Errorf("HEAD: status %d, length %d", res.StatusCode, res.ContentLength)
	}
}

func TestHealthz(t *testing.T) {
	res := get(build(t), "GET", "/healthz")
	if res.StatusCode != 200 {
		t.Errorf("status %d", res.StatusCode)
	}
}

func TestNotAWebRoot(t *testing.T) {
	if _, err := load(root(t, map[string]string{"assets/a.js": ""})); err == nil {
		t.Error("a root without index.html loaded")
	}
}

// The inline scripts of index.html, and only those, are in script-src.
func TestPolicy(t *testing.T) {
	s := build(t)
	hash := func(body string) string {
		sum := sha256.Sum256([]byte(body))
		return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	}
	want := "script-src 'self' 'wasm-unsafe-eval' " +
		hash(`window.name = "_excalidraw";`) + " " +
		hash("try { theme() } catch (e) {}\n")
	var script string
	for _, d := range strings.Split(s.csp, "; ") {
		if strings.HasPrefix(d, "script-src ") {
			script = d
		}
	}
	if script != want {
		t.Errorf("script-src:\n got %s\nwant %s", script, want)
	}
	for _, d := range []string{"default-src 'self'", "connect-src 'self' data: blob:", "object-src 'none'", "frame-ancestors 'self'"} {
		if !strings.Contains("; "+s.csp+"; ", "; "+d+"; ") {
			t.Errorf("policy lacks %q: %s", d, s.csp)
		}
	}
	for _, bad := range []string{"unsafe-eval' ", "'unsafe-eval'", "http:", "https:", "ws:", "wss:", "*"} {
		if strings.Contains(strings.ReplaceAll(s.csp, "'wasm-unsafe-eval'", ""), bad) {
			t.Errorf("policy contains %q: %s", bad, s.csp)
		}
	}
	if strings.Contains(script, "'unsafe-inline'") {
		t.Errorf("script-src allows inline: %s", script)
	}
}

// /whoami says what the gateway said, as JSON, never cached, with the
// headers every response has.
func TestWhoami(t *testing.T) {
	s := build(t)
	for _, c := range []struct {
		hdr  []string
		want string
	}{
		{[]string{"X-Mesh-Name", "alice"}, `{"name":"alice"}`},
		{[]string{"X-Mesh-Name", `bob "the" <builder>`}, `{"name":"bob \"the\" \u003cbuilder\u003e"}`},
		{nil, `{"name":""}`},
	} {
		res := get(s, "GET", "/whoami", c.hdr...)
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 || strings.TrimSpace(string(body)) != c.want {
			t.Errorf("%v: status %d, body %q, want %s", c.hdr, res.StatusCode, body, c.want)
		}
		for h, want := range map[string]string{
			"Content-Type":            "application/json",
			"Cache-Control":           "no-store",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": s.csp,
		} {
			if got := res.Header.Get(h); got != want {
				t.Errorf("%v: %s %q, want %q", c.hdr, h, got, want)
			}
		}
		if res.Header.Get("ETag") != "" {
			t.Errorf("%v: an ETag on a per-caller answer", c.hdr)
		}
	}
	if res := get(s, "POST", "/whoami", "X-Mesh-Name", "alice"); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /whoami: status %d", res.StatusCode)
	}
}
