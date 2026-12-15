// DirSecrets is the system's reach (invariant 4): its errors must say
// which way a name failed, and never what a file holds.
package sensor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirSecretsTellsMissingFromUnreadable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte(" s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := DirSecrets(dir)
	if v, err := d.Secret("token"); err != nil || v != "s3cret" {
		t.Fatalf("token: %q %v", v, err)
	}
	for name, want := range map[string]string{
		"absent":   `secret "absent": not mounted`,
		"adir":     `secret "adir": unreadable`,
		"../token": `not a plain name`,
		".hidden":  `not a plain name`,
	} {
		_, err := d.Secret(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
		if err != nil && strings.Contains(err.Error(), dir) {
			t.Errorf("%s: error names the mount path: %v", name, err)
		}
	}
}
