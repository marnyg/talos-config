// Package sensor is the contract for reading the world. A sensor kind
// is code; what a loop reads with it is the loop's SensorBinding
// (homeostat invariant 4). Kinds live in sub-packages — sensor/httpjson,
// sensor/prom, and sensor/self (the "internal" kind; not sensor/internal,
// which cmd/homeostat could not import) — and are put in a Registry by
// cmd/homeostat.
//
// A sensor returns one number. It extracts that number here, inside
// the cluster: the payload it read from is not returned, stored or
// logged (invariant 6).
package sensor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/marnyg/talos-config/homeostat/model"
)

// Sensor reads one value for a binding. Secrets resolves the name in
// b.Params["secret"], if the kind uses one.
type Sensor interface {
	Read(ctx context.Context, b model.SensorBinding, s model.Secrets) (float64, error)
}

// Registry maps a kind name to its implementation.
type Registry map[string]Sensor

// ErrUnknownKind is returned for a binding whose kind is not built in.
var ErrUnknownKind = errors.New("sensor: unknown kind")

// Read dispatches on the binding's kind.
func (r Registry) Read(ctx context.Context, b model.SensorBinding, s model.Secrets) (float64, error) {
	k, ok := r[b.Kind]
	if !ok {
		return 0, fmt.Errorf("%w %q", ErrUnknownKind, b.Kind)
	}
	return k.Read(ctx, b, s)
}

// SelfReport is the kind name of a loop only a human reports on. It
// has no implementation: the engine never polls it.
const SelfReport = "self-report"

// SelfReportDoc is the self-report kind as the chat and the Integrity
// page describe it.
var SelfReportDoc = model.KindDoc{
	Name:   SelfReport,
	Doc:    "the owner reports the value (a Done tap or a form); never polled",
	Params: map[string]string{"done_value": "the value a Done tap reports (default 0)"},
}

// DirSecrets resolves a secret name to the contents of the file of
// that name in a directory — how Kubernetes mounts a Secret. The set
// of files is the system's reach (invariant 4).
type DirSecrets string

func (d DirSecrets) Secret(name string) (string, error) {
	if name == "" || name != filepath.Base(name) || strings.HasPrefix(name, ".") {
		return "", fmt.Errorf("secret %q: not a plain name", name)
	}
	b, err := os.ReadFile(filepath.Join(string(d), name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("secret %q: not mounted", name)
	}
	if err != nil {
		// Mounted but not readable (mode, a directory): a manifest bug,
		// not a missing grant. The cause names no content.
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("secret %q: unreadable: %w", name, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// Names lists what is mounted, for the Integrity page.
func (d DirSecrets) Names() []string {
	es, err := os.ReadDir(string(d))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range es {
		if n := e.Name(); !strings.HasPrefix(n, ".") && !e.IsDir() {
			out = append(out, n)
		}
	}
	return out
}
