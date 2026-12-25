package config

import (
	"os"
	"path/filepath"
	"testing"
)

// The sockets of shared SSH connections go only into a folder that is the
// user's own. Whoever owns the socket answers in place of the server.
func TestPrivateDir(t *testing.T) {
	base := t.TempDir()
	good := filepath.Join(base, "good")
	_ = os.Mkdir(good, 0o700)
	open := filepath.Join(base, "open")
	_ = os.Mkdir(open, 0o700)
	_ = os.Chmod(open, 0o777)
	link := filepath.Join(base, "link")
	_ = os.Symlink(good, link)
	file := filepath.Join(base, "file")
	_ = os.WriteFile(file, nil, 0o600)
	if !privateDir(good) {
		t.Error("the user's own folder was refused")
	}
	for _, d := range []string{open, link, file, filepath.Join(base, "none"), "/usr"} {
		if privateDir(d) {
			t.Errorf("%s was taken", d)
		}
	}
	t.Setenv("SALVO_STATE_DIR", filepath.Join(base, "s"))
	if len(base) < 45 && ControlDir() == "" {
		t.Error("no folder for the sockets")
	}
}
