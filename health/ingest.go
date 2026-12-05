package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// tally is what one ingest run did.
type tally struct {
	zips, seen, stored, had int
	storedBytes             int64
	errs                    []error
}

func (t *tally) String() string {
	return fmt.Sprintf("%d zip(s), %d FIT file(s): %d new (%d bytes), %d already archived, %d error(s)",
		t.zips, t.seen, t.stored, t.storedBytes, t.had, len(t.errs))
}

type courier struct {
	base   string
	source string
	http   *http.Client
}

// offer uploads body unless the archive already has it.
func (c *courier) offer(t *tally, name string, body []byte) error {
	t.seen++
	if !isFIT(body) {
		return fmt.Errorf("%s: named .fit but has no FIT header", name)
	}
	raw := sha256.Sum256(body)
	sum := hex.EncodeToString(raw[:])
	u := c.base + "/v1/fit/" + sum

	head, err := c.http.Head(u)
	if err != nil {
		return err
	}
	head.Body.Close()
	switch head.StatusCode {
	case http.StatusOK:
		t.had++
		return nil
	case http.StatusNotFound:
	default:
		return fmt.Errorf("HEAD %s: %s", name, head.Status)
	}

	q := url.Values{"source": {c.source}, "path": {name}}
	req, err := http.NewRequest(http.MethodPut, u+"?"+q.Encode(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusCreated:
		t.stored++
		t.storedBytes += int64(len(body))
	case http.StatusOK: // stored by someone else since the HEAD
		t.had++
	default:
		return fmt.Errorf("PUT %s: %s: %s", name, resp.Status, strings.TrimSpace(string(msg)))
	}
	return nil
}

func isFITName(name string) bool { return strings.EqualFold(filepath.Ext(name), ".fit") }

// unreachable marks an error that will repeat for every file, so the
// run stops instead of failing once per file.
type unreachable struct{ error }

// maxNested bounds a zip found inside a zip when it has to be spooled
// to a temporary file first (Garmin's export splits years of uploads
// into parts of this kind).
const maxNested = 8 << 30

func isZipName(name string) bool { return strings.EqualFold(filepath.Ext(name), ".zip") }

func (c *courier) zipFile(t *tally, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		// Also what a zip still being written looks like; the Job's
		// retry is what tells a transient one from a broken one.
		return fmt.Errorf("%s: %w", path, err)
	}
	t.zips++
	return c.entries(t, path, "", zr.File, f, true)
}

// entries offers every .fit entry of an opened zip. With nest set, a
// zip entry is opened one level down as well: Garmin's account export
// keeps the watch's files in DI-Connect-Uploaded-Files/*.zip inside the
// export zip. where names the zip for error messages; prefix is put in
// front of the entry name that the archive records.
func (c *courier) entries(t *tally, where, prefix string, files []*zip.File, backing io.ReaderAt, nest bool) error {
	for _, f := range files {
		if f.FileInfo().IsDir() {
			continue
		}
		if nest && isZipName(f.Name) {
			if err := c.nested(t, where, f, backing); err != nil {
				var u unreachable
				if errors.As(err, &u) {
					return err
				}
				t.errs = append(t.errs, err)
			}
			continue
		}
		if !isFITName(f.Name) {
			continue
		}
		if f.UncompressedSize64 > maxFile {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: %d bytes exceeds the %d limit", where, f.Name, f.UncompressedSize64, maxFile))
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: %w", where, f.Name, err))
			continue
		}
		body, err := io.ReadAll(io.LimitReader(rc, maxFile+1))
		rc.Close()
		if err != nil {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: %w", where, f.Name, err))
			continue
		}
		if len(body) > maxFile {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: larger than its header says", where, f.Name))
			continue
		}
		if err := c.offer(t, prefix+f.Name, body); err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				return unreachable{err}
			}
			t.errs = append(t.errs, err)
		}
	}
	return nil
}

// nested opens a zip stored as an entry of another. Stored without
// compression (the usual case for a zip in a zip) it is read in place;
// otherwise it is spooled to a temporary file, because a zip is read
// from its end and an entry is only a forward stream.
func (c *courier) nested(t *tally, where string, f *zip.File, backing io.ReaderAt) error {
	at := where + "!" + f.Name
	var (
		ra   io.ReaderAt
		size int64
	)
	if f.Method == zip.Store {
		off, err := f.DataOffset()
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		size = int64(f.CompressedSize64)
		ra = io.NewSectionReader(backing, off, size)
	} else {
		if f.UncompressedSize64 > maxNested {
			return fmt.Errorf("%s: %d bytes exceeds the %d limit for a nested zip", at, f.UncompressedSize64, maxNested)
		}
		tmp, err := os.CreateTemp("", "health-nested-*.zip")
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		size, err = io.Copy(tmp, io.LimitReader(rc, maxNested+1))
		rc.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		if size > maxNested {
			return fmt.Errorf("%s: larger than its header says", at)
		}
		ra = tmp
	}
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return fmt.Errorf("%s: %w", at, err)
	}
	t.zips++
	return c.entries(t, at, f.Name+"!", zr.File, ra, false)
}

// run walks src: every *.zip is opened for its .fit entries (and for
// the zips inside it, one level down), every loose *.fit is offered as
// it is. Dot-names are skipped — Syncthing's
// .stfolder, .stversions and .syncthing.*.tmp live there, and a
// half-received file must not be read.
func (c *courier) run(src string) (*tally, error) {
	t := &tally{}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if path != src && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~syncthing~")) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		switch {
		case isZipName(name):
			if err := c.zipFile(t, path); err != nil {
				var u unreachable
				if errors.As(err, &u) {
					return err
				}
				t.errs = append(t.errs, err)
			}
		case isFITName(name):
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.Size() > maxFile {
				t.errs = append(t.errs, fmt.Errorf("%s: %d bytes exceeds the %d limit", path, info.Size(), maxFile))
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, path)
			if err := c.offer(t, filepath.ToSlash(rel), body); err != nil {
				var ue *url.Error
				if errors.As(err, &ue) {
					return unreachable{err}
				}
				t.errs = append(t.errs, err)
			}
		}
		return nil
	})
	return t, err
}

func ingestCmd(args []string) error {
	fl := flag.NewFlagSet("ingest", flag.ExitOnError)
	src := fl.String("src", "", "directory holding export zips and/or .fit files (required)")
	to := fl.String("to", "", "archive base URL, e.g. http://health.health.svc:8080 (required)")
	source := fl.String("source", "gadgetbridge", "name recorded as the files' origin")
	fl.Parse(args)
	if *src == "" || *to == "" {
		return errors.New("ingest: -src and -to are required")
	}
	if !sourceRe.MatchString(*source) {
		return fmt.Errorf("ingest: -source %q: want lowercase letters, digits, dashes", *source)
	}
	c := &courier{base: strings.TrimRight(*to, "/"), source: *source, http: &http.Client{Timeout: time.Minute}}
	t, err := c.run(*src)
	log.Printf("ingest %s → %s: %s", *src, c.base, t)
	for _, e := range t.errs {
		log.Printf("error: %v", e)
	}
	if err != nil {
		return err
	}
	if len(t.errs) > 0 {
		return fmt.Errorf("ingest: %d error(s)", len(t.errs))
	}
	return nil
}
