package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net/http"
	"os/signal"
	"regexp"
	"syscall"
	"time"
	"unicode"
)

var (
	sumRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	sourceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

// isFIT checks the FIT header: a 12- or 14-byte header whose bytes
// 8..11 are ".FIT". It is a sanity gate against arbitrary uploads, not
// a parse.
func isFIT(b []byte) bool {
	return len(b) >= 12 && (b[0] == 12 || b[0] == 14) && string(b[8:12]) == ".FIT"
}

func validPath(p string) bool {
	if len(p) == 0 || len(p) > 512 {
		return false
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// handler is the archive's whole surface. There is deliberately no
// route that returns a stored file.
func handler(a *Archive, now func() time.Time) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /v1/stats", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(a.Stats())
	})
	mux.HandleFunc("HEAD /v1/fit/{sum}", func(w http.ResponseWriter, r *http.Request) {
		sum := r.PathValue("sum")
		if !sumRe.MatchString(sum) {
			http.Error(w, "bad sha256", http.StatusBadRequest)
			return
		}
		if !a.Has(sum) {
			w.WriteHeader(http.StatusNotFound)
		}
	})
	mux.HandleFunc("PUT /v1/fit/{sum}", func(w http.ResponseWriter, r *http.Request) {
		sum := r.PathValue("sum")
		source, path := r.URL.Query().Get("source"), r.URL.Query().Get("path")
		switch {
		case !sumRe.MatchString(sum):
			http.Error(w, "bad sha256", http.StatusBadRequest)
			return
		case !sourceRe.MatchString(source):
			http.Error(w, "bad source", http.StatusBadRequest)
			return
		case !validPath(path):
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFile))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "reading body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if !isFIT(body) {
			http.Error(w, "not a FIT file", http.StatusUnprocessableEntity)
			return
		}
		created, err := a.Put(sum, body, source, path, now())
		switch {
		case errors.Is(err, errSumMismatch):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case err != nil:
			log.Printf("put %s: %v", sum, err)
			http.Error(w, "store failed", http.StatusInternalServerError)
		case created:
			log.Printf("stored %s %d bytes source=%s path=%q", sum[:12], len(body), source, path)
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(http.StatusOK)
		}
	})
	return mux
}

func serveCmd(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	data := fs.String("data", "", "archive directory (required)")
	listen := fs.String("listen", ":8080", "listen address")
	fs.Parse(args)
	if *data == "" {
		return errors.New("serve: -data is required")
	}
	a, err := OpenArchive(*data)
	if err != nil {
		return err
	}
	defer a.Close()
	s := a.Stats()
	log.Printf("archive %s: %d files, %d bytes", *data, s.Files, s.Bytes)

	srv := &http.Server{
		Addr:              *listen,
		Handler:           handler(a, time.Now),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("listening on %s", *listen)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return srv.Shutdown(shut)
}
