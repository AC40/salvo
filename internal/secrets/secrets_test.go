package secrets

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Two Salvo processes that save at the same time must not lose a secret, and
// only the user may read the file.
func TestFileStoreFromTwoSides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "salvo", "secrets.json")
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each has a store of its own, like a process.
			if err := (&fileStore{path: path}).Set(fmt.Sprint(i), "v"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	s := &fileStore{path: path}
	for i := range 12 {
		if v, err := s.Get(fmt.Sprint(i)); err != nil || v != "v" {
			t.Errorf("secret %d: %q %v", i, v, err)
		}
	}
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v %v", p, info, err)
		}
	}
	if err := s.Delete("3"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("3"); err != ErrMissing {
		t.Errorf("after the delete: %v", err)
	}
}
