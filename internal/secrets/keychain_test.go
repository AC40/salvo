package secrets

import (
	"errors"
	"runtime"
	"sync"
	"testing"

	"github.com/zalando/go-keyring"
)

func fresh(t *testing.T) Store {
	t.Helper()
	t.Setenv("SALVO_SECRETS_FILE", "")
	reset := func() { probeOnce, probeOK = sync.Once{}, false; probed.Store(false) }
	reset()
	t.Cleanup(reset)
	return Open(t.TempDir())
}

func TestKeychain(t *testing.T) {
	keyring.MockInit()
	s := fresh(t)
	if _, err := s.Get("a"); !errors.Is(err, ErrMissing) {
		t.Errorf("a key that is not there: %v", err)
	}
	if err := s.Set("a", "1"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get("a"); v != "1" || err != nil {
		t.Errorf("%q %v", v, err)
	}
	if s.Where() != "the system keychain" {
		t.Errorf("where: %s", s.Where())
	}
}

func TestFileWithoutAKeychain(t *testing.T) {
	keyring.MockInitWithError(errors.New("no secret service"))
	defer keyring.MockInit()
	s := fresh(t)
	if runtime.GOOS == "darwin" {
		// A Mac has a keychain. When it does not answer, that is an error, and
		// nothing goes into a file in clear text.
		if _, err := s.Get("a"); err == nil || errors.Is(err, ErrMissing) {
			t.Errorf("get: %v", err)
		}
		if err := s.Set("a", "1"); err == nil {
			t.Error("the secret went somewhere else")
		}
		if s.Where() != "the system keychain" {
			t.Errorf("where: %s", s.Where())
		}
		return
	}
	if _, err := s.Get("a"); !errors.Is(err, ErrMissing) {
		t.Errorf("the file has no such key: %v", err)
	}
	if err := s.Set("a", "1"); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get("a"); v != "1" || err != nil {
		t.Errorf("%q %v", v, err)
	}
	if s.Where() == "the system keychain" {
		t.Error("the secrets are in a file")
	}
}
