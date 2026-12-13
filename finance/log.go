package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The kinds of line in log.jsonl.
const (
	kindAccount     = "account"     // observation: one account as /accounts returned it
	kindTransaction = "transaction" // observation: one row of /transactions
	kindClassified  = "classified"  // observation: one row of /transactions/classified
	kindFetch       = "fetch"       // one request to the bank and what it returned
	kindMark        = "mark"        // "this account's history has been walked to its floor"
)

// Record is one line of log.jsonl.
//
// An observation (account, transaction, classified) is one element of
// a bank response, kept as the bank sent it, the first time this
// software saw that content. Its SHA256 is over the canonical form
// (see canonical), so the same content arriving again — every run
// re-reads the last weeks — adds no line.
//
// A fetch says what one request returned: for which account and dates,
// the bank's own errors list, and Seq — the short hashes of every
// element in the bank's order. Seq is what lets a reader tell which
// observations a response contained, including the ones that were not
// new and therefore have no line of their own at that time.
type Record struct {
	Kind    string          `json:"kind"`
	At      time.Time       `json:"at"`
	SHA256  string          `json:"sha256,omitempty"`
	Account string          `json:"account,omitempty"` // the bank's accountKey
	Raw     json.RawMessage `json:"raw,omitempty"`

	What   string          `json:"what,omitempty"` // fetch: accounts | transactions | classified
	From   string          `json:"from,omitempty"` // fetch: first day asked for, YYYY-MM-DD
	To     string          `json:"to,omitempty"`   // fetch: last day asked for
	Seq    []string        `json:"seq,omitempty"`  // fetch: short hashes, the bank's order
	New    int             `json:"new,omitempty"`  // fetch: how many of Seq were new observations
	Errors json.RawMessage `json:"errors,omitempty"`
}

// shortLen is how much of a hash a fetch's Seq carries: 64 bits, which
// is far more than tens of thousands of observations need and a
// quarter of the bytes.
const shortLen = 16

func short(sum string) string { return sum[:shortLen] }

// volatile lists, per kind, the fields the bank fills differently on
// every call for the same underlying thing (measured 2026-12-13: two
// identical requests two seconds apart differed in exactly these).
// They are left out of the hash and stay in Raw.
var volatile = map[string][][]string{
	kindAccount:     {{"owner", "ssnKey"}},
	kindTransaction: {{"id"}, {"detailsUrl"}, {"classificationInput", "id"}},
	kindClassified: {
		{"transaction", "id"}, {"transaction", "detailsUrl"},
		{"transaction", "classificationInput", "id"},
	},
}

// canonical is raw with the kind's volatile fields removed and object
// keys sorted. Numbers keep the digits the bank wrote.
func canonical(kind string, raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	for _, path := range volatile[kind] {
		drop(v, path)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func drop(v any, path []string) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	if len(path) == 1 {
		delete(m, path[0])
		return
	}
	drop(m[path[0]], path[1:])
}

// sumOf is the identity of an observation: the kind and its canonical
// content.
func sumOf(kind string, raw []byte) (string, error) {
	c, err := canonical(kind, raw)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte{'\n'})
	h.Write(c)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Log is the archive: one append-only file. A line is never changed or
// removed by this software; what the file says is what the bank said,
// and when.
type Log struct {
	mu   sync.Mutex
	f    *os.File
	seen map[string]bool      // sha256 of every observation held
	done map[string]bool      // accountKey → history walked
	last map[string]time.Time // accountKey → last complete transactions fetch
}

// OpenLog opens (creating if needed) dir/log.jsonl for appending.
func OpenLog(dir string) (*Log, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "log.jsonl")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		return nil, err
	}
	l := &Log{f: f, seen: map[string]bool{}, done: map[string]bool{}, last: map[string]time.Time{}}
	// Read every complete line. A crash mid-append can leave a torn
	// last line; cut the file back to the last newline so the next
	// append starts clean. A bad line in the middle is corruption and
	// is an error, not something to skip.
	good, err := scanLog(f, 0, func(r Record) { l.note(r) })
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := f.Truncate(good); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(good, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return l, nil
}

// scanLog calls fn for every complete line of r starting at offset and
// returns the offset after the last one.
func scanLog(r io.ReadSeeker, offset int64, fn func(Record)) (int64, error) {
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		return offset, err
	}
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if err == io.EOF {
			return offset, nil // line holds a partial tail, or nothing
		}
		if err != nil {
			return offset, err
		}
		var rec Record
		if err := json.Unmarshal(line, &rec); err != nil {
			return offset, fmt.Errorf("bad line at byte %d: %w", offset, err)
		}
		fn(rec)
		offset += int64(len(line))
	}
}

func (l *Log) Close() error { return l.f.Close() }

func (l *Log) note(r Record) {
	switch r.Kind {
	case kindAccount, kindTransaction, kindClassified:
		l.seen[r.SHA256] = true
	case kindMark:
		l.done[r.Account] = true
	case kindFetch:
		if r.What == "transactions" && r.Errors == nil {
			l.last[r.Account] = r.At
		}
	}
}

// Has reports whether an observation with this hash is held.
func (l *Log) Has(sum string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[sum]
}

// Walked reports whether the account's history has been read to its
// floor.
func (l *Log) Walked(account string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.done[account]
}

// LastRead is when the account's transactions were last read without
// the bank reporting an error; the zero time if never.
func (l *Log) LastRead(account string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last[account]
}

// Append writes the records as one durable batch. The caller puts
// observations before the fetch that names them, so a fetch line never
// refers to something that is not on disk.
func (l *Log) Append(recs ...Record) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // Raw stays as the bank wrote it
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, err := l.f.Write(buf.Bytes()); err != nil {
		return err
	}
	if err := l.f.Sync(); err != nil {
		return err
	}
	for _, r := range recs {
		l.note(r)
	}
	return nil
}
