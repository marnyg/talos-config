package main

import (
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/marnyg/talos-config/config-server/issuer"
)

// maxPresentation bounds a presentation: two certs and a signature are
// about 2 KiB.
const maxPresentation = 16 << 10

// handlePresent witnesses a member that cannot beat because the relay
// does not know it yet (nodeagent.PresentPath, issuer.Presentation,
// ADR-0056). Public like the rest of the enrollment surface, and it says
// yes or no only: what a yes buys is the relay, not a grant.
func (s *server) handlePresent(w http.ResponseWriter, r *http.Request) {
	if s.hub == nil {
		http.NotFound(w, r)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPresentation))
	if err != nil {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	switch err := s.hub.issuer.Present(raw); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, issuer.ErrSealed), errors.Is(err, issuer.ErrNag):
		http.Error(w, "sealed", http.StatusServiceUnavailable)
	default:
		log.Printf("present: %v", err)
		http.Error(w, "refused", http.StatusForbidden)
	}
}
