package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marnyg/talos-config/config-server/nodeagent"
)

func TestObservedAddr(t *testing.T) {
	for _, tc := range []struct {
		name, remote, header, want string
		code                       int
	}{
		{"behind fly", "172.16.0.1:4", "203.0.113.7", "203.0.113.7", 200},
		{"no proxy", "203.0.113.8:4", "", "203.0.113.8", 200},
		{"mapped v4", "172.16.0.1:4", "::ffff:203.0.113.9", "203.0.113.9", 200},
		{"garbage", "172.16.0.1:4", "<script>", "", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, nodeagent.AddrPath, nil)
			r.RemoteAddr = tc.remote
			if tc.header != "" {
				r.Header.Set(flyClientIP, tc.header)
			}
			w := httptest.NewRecorder()
			(&server{}).handleObservedAddr(w, r)
			if w.Code != tc.code {
				t.Fatalf("code = %d, want %d", w.Code, tc.code)
			}
			if got := strings.TrimSpace(w.Body.String()); tc.code == 200 && got != tc.want {
				t.Errorf("addr = %q, want %q", got, tc.want)
			}
		})
	}
}
