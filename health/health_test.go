package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fit returns a minimal body that passes isFIT, distinct per tag.
func fit(tag string) []byte {
	h := []byte{14, 0x20, 0, 0, 0, 0, 0, 0, '.', 'F', 'I', 'T', 0, 0}
	return append(h, tag...)
}

func sumOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

var t0 = time.Date(2026, 12, 5, 16, 0, 0, 0, time.UTC)

func open(t *testing.T, dir string) *Archive {
	t.Helper()
	a, err := OpenArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

func TestArchivePutIsOnceAndSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	a := open(t, dir)
	body := fit("a")
	sum := sumOf(body)

	if a.Has(sum) {
		t.Fatal("empty archive has the file")
	}
	created, err := a.Put(sum, body, "gadgetbridge", "files/x/MONITOR/2026/a.fit", t0)
	if err != nil || !created {
		t.Fatalf("first put: created=%v err=%v", created, err)
	}
	created, err = a.Put(sum, body, "other", "elsewhere.fit", t0.Add(time.Hour))
	if err != nil || created {
		t.Fatalf("second put: created=%v err=%v", created, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "fit", sum[:2], sum+".fit"))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("stored bytes differ: %v", err)
	}
	a.Close()

	b := open(t, dir)
	s := b.Stats()
	if !b.Has(sum) || s.Files != 1 || s.Bytes != int64(len(body)) || s.BySource["gadgetbridge"] != 1 || !s.Newest.Equal(t0) {
		t.Fatalf("after reopen: has=%v stats=%+v", b.Has(sum), s)
	}
}

func TestArchiveRejectsWrongSum(t *testing.T) {
	a := open(t, t.TempDir())
	if _, err := a.Put(sumOf(fit("a")), fit("b"), "s", "p", t0); err != errSumMismatch {
		t.Fatalf("err = %v, want errSumMismatch", err)
	}
	if a.Stats().Files != 0 {
		t.Fatal("a mismatched put was stored")
	}
}

// A crash after the bytes land but before the index line: the file is
// not "had", and the next Put completes it without rewriting the bytes.
func TestArchiveIndexesBytesLeftByACrash(t *testing.T) {
	dir := t.TempDir()
	body := fit("a")
	sum := sumOf(body)
	blob := filepath.Join(dir, "fit", sum[:2], sum+".fit")
	os.MkdirAll(filepath.Dir(blob), 0o750)
	if err := os.WriteFile(blob, body, 0o440); err != nil {
		t.Fatal(err)
	}
	a := open(t, dir)
	if a.Has(sum) {
		t.Fatal("unindexed bytes count as had")
	}
	if created, err := a.Put(sum, body, "s", "p", t0); err != nil || !created {
		t.Fatalf("put: created=%v err=%v", created, err)
	}
	if !a.Has(sum) {
		t.Fatal("not had after put")
	}
}

func TestArchiveRefusesDamagedBytes(t *testing.T) {
	dir := t.TempDir()
	body := fit("a")
	sum := sumOf(body)
	blob := filepath.Join(dir, "fit", sum[:2], sum+".fit")
	os.MkdirAll(filepath.Dir(blob), 0o750)
	os.WriteFile(blob, fit("damaged"), 0o640)
	a := open(t, dir)
	if _, err := a.Put(sum, body, "s", "p", t0); err == nil {
		t.Fatal("put over different bytes succeeded")
	}
	if got, _ := os.ReadFile(blob); !bytes.Equal(got, fit("damaged")) {
		t.Fatal("existing bytes were replaced")
	}
}

func TestArchiveCutsATornLastIndexLine(t *testing.T) {
	dir := t.TempDir()
	a := open(t, dir)
	one, two := fit("one"), fit("two")
	a.Put(sumOf(one), one, "s", "one.fit", t0)
	a.Close()

	idx := filepath.Join(dir, "index.jsonl")
	f, _ := os.OpenFile(idx, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"sha256":"dead`)
	f.Close()

	b := open(t, dir)
	if s := b.Stats(); s.Files != 1 {
		t.Fatalf("files = %d, want 1", s.Files)
	}
	if _, err := b.Put(sumOf(two), two, "s", "two.fit", t0); err != nil {
		t.Fatal(err)
	}
	b.Close()
	raw, _ := os.ReadFile(idx)
	if n := strings.Count(string(raw), "\n"); n != 2 || strings.Contains(string(raw), "dead") {
		t.Fatalf("index after repair:\n%s", raw)
	}
	if c := open(t, dir); c.Stats().Files != 2 {
		t.Fatalf("files after reopen = %d, want 2", c.Stats().Files)
	}
}

func TestArchiveFailsOnAGarbledMiddleLine(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "index.jsonl"), []byte("not json\n"), 0o640)
	if _, err := OpenArchive(dir); err == nil {
		t.Fatal("opened an archive with a garbled index line")
	}
}

func server(t *testing.T) (*Archive, *httptest.Server) {
	t.Helper()
	a := open(t, t.TempDir())
	srv := httptest.NewServer(handler(a, func() time.Time { return t0 }))
	t.Cleanup(srv.Close)
	return a, srv
}

func do(t *testing.T, method, u string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func TestServerSurface(t *testing.T) {
	a, srv := server(t)
	body := fit("a")
	sum := sumOf(body)
	q := "?" + url.Values{"source": {"gadgetbridge"}, "path": {"files/x/a.fit"}}.Encode()
	at := srv.URL + "/v1/fit/" + sum

	cases := []struct {
		name, method, url string
		body              []byte
		want              int
	}{
		{"head before", "HEAD", at, nil, 404},
		{"put", "PUT", at + q, body, 201},
		{"put again", "PUT", at + q, body, 200},
		{"head after", "HEAD", at, nil, 200},
		{"no way to read a file back", "GET", at, nil, 405},
		{"no way to delete", "DELETE", at, nil, 405},
		{"sum of other bytes", "PUT", srv.URL + "/v1/fit/" + sumOf(fit("b")) + q, body, 400},
		{"malformed sum", "PUT", srv.URL + "/v1/fit/abc" + q, body, 400},
		{"not FIT", "PUT", srv.URL + "/v1/fit/" + sumOf([]byte("hello world!!")) + q, []byte("hello world!!"), 422},
		{"missing source", "PUT", at + "?path=a.fit", body, 400},
		{"bad source", "PUT", at + "?source=Bad%20One&path=a.fit", body, 400},
		{"missing path", "PUT", at + "?source=s", body, 400},
		{"control char in path", "PUT", at + "?source=s&path=a%0Ab", body, 400},
		{"healthz", "GET", srv.URL + "/healthz", nil, 200},
		{"stats", "GET", srv.URL + "/v1/stats", nil, 200},
		{"no listing", "GET", srv.URL + "/v1/fit/", nil, 404},
	}
	for _, c := range cases {
		if got := do(t, c.method, c.url, c.body).StatusCode; got != c.want {
			t.Errorf("%s: %s → %d, want %d", c.name, c.method, got, c.want)
		}
	}
	if s := a.Stats(); s.Files != 1 {
		t.Errorf("files = %d, want 1", s.Files)
	}
}

func TestServerRejectsOversize(t *testing.T) {
	a, srv := server(t)
	big := append(fit(""), make([]byte, maxFile)...)
	q := "?source=s&path=big.fit"
	if got := do(t, "PUT", srv.URL+"/v1/fit/"+sumOf(big)+q, big).StatusCode; got != 413 {
		t.Fatalf("status = %d, want 413", got)
	}
	if a.Stats().Files != 0 {
		t.Fatal("oversize file stored")
	}
}

func writeZip(t *testing.T, path string, files map[string][]byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o640); err != nil {
		t.Fatal(err)
	}
}

func TestIngestUploadsOnceAndSkipsWhatIsNotFIT(t *testing.T) {
	a, srv := server(t)
	src := t.TempDir()
	writeZip(t, filepath.Join(src, "gadgetbridge.zip"), map[string][]byte{
		"files/AA:BB/MONITOR/2026/m1.fit":  fit("m1"),
		"files/AA:BB/ACTIVITY/2026/a1.FIT": fit("a1"),
		"database/Gadgetbridge":            []byte("sqlite"),
		"files/gadgetbridge.log":           []byte("log"),
	})
	os.WriteFile(filepath.Join(src, "loose.fit"), fit("loose"), 0o640)
	// What Syncthing keeps in the folder: none of it is read.
	os.MkdirAll(filepath.Join(src, ".stversions"), 0o750)
	writeZip(t, filepath.Join(src, ".stversions", "old.zip"), map[string][]byte{"old.fit": fit("old")})
	os.WriteFile(filepath.Join(src, ".syncthing.gadgetbridge.zip.tmp"), []byte("PK partial"), 0o640)

	c := &courier{base: srv.URL, source: "gadgetbridge", http: srv.Client()}
	tl, err := c.run(src)
	if err != nil || len(tl.errs) != 0 {
		t.Fatalf("first run: %v %v", err, tl.errs)
	}
	if tl.zips != 1 || tl.seen != 3 || tl.stored != 3 || tl.had != 0 {
		t.Fatalf("first run: %s", tl)
	}
	for _, tag := range []string{"m1", "a1", "loose"} {
		if !a.Has(sumOf(fit(tag))) {
			t.Errorf("%s not archived", tag)
		}
	}
	if a.Has(sumOf(fit("old"))) {
		t.Error(".stversions was read")
	}

	// The phone exports again with one more file: only that one moves.
	writeZip(t, filepath.Join(src, "gadgetbridge.zip"), map[string][]byte{
		"files/AA:BB/MONITOR/2026/m1.fit": fit("m1"),
		"files/AA:BB/MONITOR/2026/m2.fit": fit("m2"),
	})
	tl, err = c.run(src)
	if err != nil || tl.stored != 1 || tl.had != 2 {
		t.Fatalf("second run: %s (%v)", tl, err)
	}
	// A wiped phone exports an empty zip: nothing leaves the archive.
	writeZip(t, filepath.Join(src, "gadgetbridge.zip"), map[string][]byte{"database/Gadgetbridge": nil})
	if tl, err = c.run(src); err != nil || tl.stored != 0 {
		t.Fatalf("third run: %s (%v)", tl, err)
	}
	if s := a.Stats(); s.Files != 4 {
		t.Fatalf("files = %d, want 4", s.Files)
	}
}

func TestIngestReportsABrokenZipAndAMislabelledFile(t *testing.T) {
	_, srv := server(t)
	src := t.TempDir()
	os.WriteFile(filepath.Join(src, "broken.zip"), []byte("PK\x03\x04 cut short"), 0o640)
	writeZip(t, filepath.Join(src, "ok.zip"), map[string][]byte{
		"good.fit":    fit("good"),
		"notreal.fit": []byte("this is not a FIT file"),
	})
	c := &courier{base: srv.URL, source: "gadgetbridge", http: srv.Client()}
	tl, err := c.run(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(tl.errs) != 2 || tl.stored != 1 {
		t.Fatalf("%s: %v", tl, tl.errs)
	}
}

func TestIngestStopsWhenTheArchiveIsUnreachable(t *testing.T) {
	_, srv := server(t)
	src := t.TempDir()
	writeZip(t, filepath.Join(src, "a.zip"), map[string][]byte{"1.fit": fit("1"), "2.fit": fit("2"), "3.fit": fit("3")})
	c := &courier{base: srv.URL, source: "gadgetbridge", http: srv.Client()}
	srv.Close()
	tl, err := c.run(src)
	if err == nil {
		t.Fatal("no error with the archive down")
	}
	if tl.seen != 1 {
		t.Fatalf("tried %d files against a dead archive, want 1", tl.seen)
	}
}

// zipBytes builds a zip in memory; method applies to every entry.
func zipBytes(t *testing.T, method uint16, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		w.Write(body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Garmin's account export: the watch's files are in zips inside the
// zip. Both ways such a part can be stored are read, and nothing is
// opened two levels down.
func TestIngestReadsZipsInsideAZip(t *testing.T) {
	for _, c := range []struct {
		name   string
		method uint16
	}{{"stored", zip.Store}, {"deflated", zip.Deflate}} {
		t.Run(c.name, func(t *testing.T) {
			a, srv := server(t)
			src := t.TempDir()
			deep := zipBytes(t, zip.Deflate, map[string][]byte{"deep.fit": fit("deep")})
			part1 := zipBytes(t, zip.Deflate, map[string][]byte{
				"owner@example.org_1.fit": fit("u1"),
				"owner@example.org_2.fit": fit("u2"),
				"again.zip":               deep,
			})
			part2 := zipBytes(t, zip.Deflate, map[string][]byte{"owner@example.org_3.fit": fit("u3")})
			export := zipBytes(t, c.method, map[string][]byte{
				"DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_0-_Part1.zip": part1,
				"DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_0-_Part2.zip": part2,
				"DI_CONNECT/DI-Connect-Wellness/1_sleepData.json":                 []byte("{}"),
				"DI_CONNECT/broken.zip": []byte("PK not a zip"),
			})
			if err := os.WriteFile(filepath.Join(src, "export.zip"), export, 0o640); err != nil {
				t.Fatal(err)
			}
			cr := &courier{base: srv.URL, source: "garmin-export", http: srv.Client()}
			tl, err := cr.run(src)
			if err != nil {
				t.Fatal(err)
			}
			if tl.stored != 3 || tl.zips != 3 || len(tl.errs) != 1 {
				t.Fatalf("%s: %v", tl, tl.errs)
			}
			if !strings.Contains(tl.errs[0].Error(), "broken.zip") {
				t.Fatalf("error does not name the broken part: %v", tl.errs[0])
			}
			for _, tag := range []string{"u1", "u2", "u3"} {
				if !a.Has(sumOf(fit(tag))) {
					t.Errorf("%s not archived", tag)
				}
			}
			if a.Has(sumOf(fit("deep"))) {
				t.Error("a zip two levels down was opened")
			}
			if s := a.Stats(); s.BySource["garmin-export"] != 3 {
				t.Errorf("by_source = %v", s.BySource)
			}
			if tl, err = cr.run(src); err != nil || tl.stored != 0 || tl.had != 3 {
				t.Fatalf("second run: %s (%v)", tl, err)
			}
		})
	}
}
