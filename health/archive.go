package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// maxFile bounds one FIT file. A multi-hour activity with per-second
// records is a few MiB; this is room, not a target.
const maxFile = 32 << 20

// Entry is one line of index.jsonl: where a stored file came from. The
// path is the sender's name for it (the entry name inside the export
// zip) and is metadata only — it never names a file on this volume.
type Entry struct {
	SHA256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	Source     string    `json:"source"`
	Path       string    `json:"path"`
	ReceivedAt time.Time `json:"received_at"`
}

// Stats is what the archive says about itself.
type Stats struct {
	Files    int            `json:"files"`
	Bytes    int64          `json:"bytes"`
	Newest   *time.Time     `json:"newest_received_at,omitempty"`
	BySource map[string]int `json:"by_source"`
}

// Archive is a content-addressed, append-only store:
//
//	<dir>/fit/<aa>/<sha256>.fit   the bytes, written once
//	<dir>/index.jsonl             one Entry per stored file, appended
//
// A file is "had" once its index line is durable; the bytes are always
// written first. A crash between the two leaves bytes without a line,
// and the next Put of the same file adds the line.
type Archive struct {
	dir string

	mu      sync.Mutex
	index   *os.File
	indexed map[string]bool
	stats   Stats
}

// OpenArchive opens (creating if needed) the archive under dir.
func OpenArchive(dir string) (*Archive, error) {
	if err := os.MkdirAll(filepath.Join(dir, "fit"), 0o750); err != nil {
		return nil, err
	}
	a := &Archive{dir: dir, indexed: map[string]bool{}, stats: Stats{BySource: map[string]int{}}}
	path := filepath.Join(dir, "index.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		return nil, err
	}
	// Read every complete line. A crash mid-append can leave a torn
	// last line; cut the file back to the last newline so the next
	// append starts clean. A torn line in the middle is corruption and
	// is an error, not something to skip.
	var good int64
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err == io.EOF {
			break // line holds a partial tail, or nothing
		}
		if err != nil {
			f.Close()
			return nil, err
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			f.Close()
			return nil, fmt.Errorf("%s: bad line at byte %d: %w", path, good, err)
		}
		a.note(e)
		good += int64(len(line))
	}
	if err := f.Truncate(good); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(good, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	a.index = f
	return a, nil
}

func (a *Archive) Close() error { return a.index.Close() }

func (a *Archive) note(e Entry) {
	if a.indexed[e.SHA256] {
		return
	}
	a.indexed[e.SHA256] = true
	a.stats.Files++
	a.stats.Bytes += e.Size
	a.stats.BySource[e.Source]++
	if a.stats.Newest == nil || e.ReceivedAt.After(*a.stats.Newest) {
		t := e.ReceivedAt
		a.stats.Newest = &t
	}
}

// Has reports whether the file with this sha256 is stored and indexed.
func (a *Archive) Has(sum string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.indexed[sum]
}

// Stats returns a copy of the archive's counters.
func (a *Archive) Stats() Stats {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.stats
	s.BySource = make(map[string]int, len(a.stats.BySource))
	for k, v := range a.stats.BySource {
		s.BySource[k] = v
	}
	return s
}

var errSumMismatch = errors.New("body does not hash to the given sha256")

// Put stores body under sum. It reports whether the file was new. A
// file that is already stored is left exactly as it is.
func (a *Archive) Put(sum string, body []byte, source, path string, now time.Time) (bool, error) {
	got := sha256.Sum256(body)
	if hex.EncodeToString(got[:]) != sum {
		return false, errSumMismatch
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.indexed[sum] {
		return false, nil
	}
	dir := filepath.Join(a.dir, "fit", sum[:2])
	final := filepath.Join(dir, sum+".fit")
	if err := a.writeOnce(dir, final, body); err != nil {
		return false, err
	}
	e := Entry{SHA256: sum, Size: int64(len(body)), Source: source, Path: path, ReceivedAt: now.UTC().Truncate(time.Second)}
	line, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	if _, err := a.index.Write(append(line, '\n')); err != nil {
		return false, err
	}
	if err := a.index.Sync(); err != nil {
		return false, err
	}
	a.note(e)
	return true, nil
}

// writeOnce puts body at final unless a file is already there. An
// existing file must hold the same bytes: the name is the hash, so
// anything else is damage, and it is reported rather than repaired.
func (a *Archive) writeOnce(dir, final string, body []byte) error {
	if have, err := os.ReadFile(final); err == nil {
		if !bytes.Equal(have, body) {
			return fmt.Errorf("%s exists with different content", final)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".incoming-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o440); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
