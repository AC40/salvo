package remote

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPinned(t *testing.T) {
	file := filepath.Join(t.TempDir(), "known_hosts")
	// The third line is `ssh-keygen -H` of the name salvo-hashed.
	text := "# salvo-comment ssh-ed25519 AAAA\nsalvo-dev,203.0.113.7 ssh-ed25519 AAAA\n" +
		"|1|c2FsdHNhbHRzYWx0c2FsdHNhbHQ=|Xiw846dwap5prqC7hQoTo3KhvBo= ssh-ed25519 AAAA\n@revoked salvo-old ssh-ed25519 AAAA\n"
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	for alias, want := range map[string]bool{"salvo-dev": true, "203.0.113.7": true, "salvo-de": false, "salvo-comment": false, "salvo-old": false, "salvo-hashed": true, "": false} {
		if got := Pinned(file, alias); got != want {
			t.Errorf("%q: %v", alias, got)
		}
	}
	if Pinned(file+".missing", "salvo-dev") {
		t.Error("no file, no key")
	}
}
