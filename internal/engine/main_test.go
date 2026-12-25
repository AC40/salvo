package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain gives every test an empty home folder. No test may read or change
// the real config, keys or state of the person who runs it.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "salvo-test-home")
	if err != nil {
		panic(err)
	}
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "XDG_") || k == "SALVO_CONFIG_DIR" || k == "SALVO_STATE_DIR" ||
			k == "SALVO_SECRETS_FILE" || k == "SALVO_USER_SSH_CONFIG" || k == "SALVO_AGENT_HOME" || k == "SALVO_DEMO" || k == "SALVO_DEMO_DIR" {
			os.Unsetenv(k)
		}
	}
	os.Setenv("HOME", home)
	os.Setenv("SALVO_SECRETS_FILE", filepath.Join(home, "secrets.json"))
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
