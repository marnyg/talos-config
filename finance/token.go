package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// TokenStore is where the one long-lived secret lives between runs:
// the current refresh token. The bank replaces it on every use, so the
// store is written as often as it is read.
type TokenStore interface {
	Load(ctx context.Context) (string, error)
	Save(ctx context.Context, refresh string) error
}

// fileStore keeps the token in a file: local runs, and where `finance
// login` leaves a fresh one.
type fileStore struct{ path string }

func (s fileStore) Load(context.Context) (string, error) {
	b, err := os.ReadFile(s.path)
	if err != nil {
		return "", err
	}
	if t := strings.TrimSpace(string(b)); t != "" {
		return t, nil
	}
	return "", fmt.Errorf("%s is empty", s.path)
}

func (s fileStore) Save(_ context.Context, refresh string) error {
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(refresh + "\n"); err != nil {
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
	return os.Rename(tmp.Name(), s.path)
}

// kubeStore keeps the token in one key of one Kubernetes Secret, read
// and patched through the API with the pod's ServiceAccount. Like
// vmpower's client it is net/http only: no client-go, nothing to
// vendor. The Role that goes with it names this one Secret and grants
// get and patch, nothing else.
//
// The Secret is not in git and not ArgoCD's: it is created by the
// owner after a BankID login and rewritten here on every run.
type kubeStore struct {
	base, namespace, name, key string
	tokenFile                  string
	hc                         *http.Client
}

func newKubeStore(base, namespace, name, key, tokenFile, caFile string) (*kubeStore, error) {
	ca, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read kube CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("%s holds no certificate", caFile)
	}
	return &kubeStore{
		base: strings.TrimSuffix(base, "/"), namespace: namespace, name: name, key: key,
		tokenFile: tokenFile,
		hc: &http.Client{
			Timeout:   20 * time.Second,
			Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		},
	}, nil
}

// do re-reads the ServiceAccount token every call: kubelet rotates the
// projected volume and a cached one expires after roughly an hour.
func (s *kubeStore) do(ctx context.Context, method string, patch any) (int, []byte, error) {
	tok, err := os.ReadFile(s.tokenFile)
	if err != nil {
		return 0, nil, fmt.Errorf("read ServiceAccount token: %w", err)
	}
	var body io.Reader
	if patch != nil {
		b, err := json.Marshal(patch)
		if err != nil {
			return 0, nil, err
		}
		body = strings.NewReader(string(b))
	}
	u := fmt.Sprintf("%s/api/v1/namespaces/%s/secrets/%s", s.base, s.namespace, s.name)
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	req.Header.Set("Accept", "application/json")
	if patch != nil {
		req.Header.Set("Content-Type", "application/merge-patch+json")
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, err
}

func (s *kubeStore) Load(ctx context.Context) (string, error) {
	code, body, err := s.do(ctx, http.MethodGet, nil)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK {
		// The body of a failed GET is a Status object, never the Secret.
		return "", fmt.Errorf("get secret %s/%s: HTTP %d: %s", s.namespace, s.name, code, snippet(body))
	}
	var sec struct {
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal(body, &sec); err != nil {
		return "", fmt.Errorf("decode secret: %w", err)
	}
	raw, err := base64.StdEncoding.DecodeString(sec.Data[s.key])
	if err != nil {
		return "", fmt.Errorf("secret key %q: %w", s.key, err)
	}
	if t := strings.TrimSpace(string(raw)); t != "" {
		return t, nil
	}
	return "", fmt.Errorf("secret %s/%s has no %q", s.namespace, s.name, s.key)
}

func (s *kubeStore) Save(ctx context.Context, refresh string) error {
	patch := map[string]any{"data": map[string]string{s.key: base64.StdEncoding.EncodeToString([]byte(refresh))}}
	code, _, err := s.do(ctx, http.MethodPatch, patch)
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		// The answer to a PATCH is the Secret itself on success and may
		// echo the request on failure: neither is repeated here.
		return fmt.Errorf("patch secret %s/%s: HTTP %d", s.namespace, s.name, code)
	}
	return nil
}

var errNoStore = errors.New("one of -token-file or -token-secret is required")
