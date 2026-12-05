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

func (c *courier) zipFile(t *tally, path string) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		// Also what a zip still being written looks like; the Job's
		// retry is what tells a transient one from a broken one.
		return fmt.Errorf("%s: %w", path, err)
	}
	defer zr.Close()
	t.zips++
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !isFITName(f.Name) {
			continue
		}
		if f.UncompressedSize64 > maxFile {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: %d bytes exceeds the %d limit", path, f.Name, f.UncompressedSize64, maxFile))
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: %w", path, f.Name, err))
			continue
		}
		body, err := io.ReadAll(io.LimitReader(rc, maxFile+1))
		rc.Close()
		if err != nil {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: %w", path, f.Name, err))
			continue
		}
		if len(body) > maxFile {
			t.errs = append(t.errs, fmt.Errorf("%s!%s: larger than its header says", path, f.Name))
			continue
		}
		if err := c.offer(t, f.Name, body); err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				return unreachable{err}
			}
			t.errs = append(t.errs, err)
		}
	}
	return nil
}

// run walks src: every *.zip is opened for its .fit entries, every
// loose *.fit is offered as it is. Dot-names are skipped — Syncthing's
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
		case strings.EqualFold(filepath.Ext(name), ".zip"):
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
