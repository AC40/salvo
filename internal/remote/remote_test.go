package remote

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// A line in the user's own SSH config must not lend their keys to a server.
func TestArgsNeverForward(t *testing.T) {
	for name, tg := range map[string]Target{
		"builder":       {Host: "203.0.113.7", User: "root"},
		"machine":       {Host: "203.0.113.7", User: "root", KnownHosts: "/x", HostKeyAlias: "salvo-dev"},
		"user's config": {Host: "lab", Config: true},
	} {
		for _, tty := range []bool{false, true} {
			args := strings.Join(tg.Args(tty), " ")
			for _, want := range []string{"ForwardAgent=no", "ForwardX11=no", "PermitLocalCommand=no"} {
				if !strings.Contains(args, want) {
					t.Errorf("%s: %s is missing: %s", name, want, args)
				}
			}
		}
	}
}

func TestPinnedTakesNoNewKey(t *testing.T) {
	tg := Target{Host: "h", KnownHosts: "/x", Pinned: true}
	if a := strings.Join(tg.Args(false), " "); !strings.Contains(a, "StrictHostKeyChecking=yes") {
		t.Error(a)
	}
}

func TestLimitedStopsAnEndlessServer(t *testing.T) {
	l := &limited{max: 1000}
	n, err := io.Copy(l, io.LimitReader(endless{}, 1<<20))
	if err == nil || n > 1000 || len(l.String()) > 1000 {
		t.Errorf("took %d bytes, %v", n, err)
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestErrorTextIsPlain(t *testing.T) {
	e := &Error{Err: io.EOF, Stderr: "bad\x1b]52;c;ZXZpbA==\x07 \x1b[2Jthing"}
	if s := e.Error(); strings.ContainsAny(s, "\x1b\x07") || !strings.HasSuffix(s, "bad thing") {
		t.Errorf("%q", s)
	}
}

func TestEnsureKeyFromTwoSides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "salvo", "id_ed25519")
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = EnsureKey(path, "salvo")
		}()
	}
	wg.Wait()
	for _, g := range got {
		if g == "" || g != got[0] {
			t.Fatalf("different keys: %q", got)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode of the key: %v %v", info, err)
	}
}
