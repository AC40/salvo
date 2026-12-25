// Package secrets stores credentials. On macOS they go into the login
// keychain, on Linux into the Secret Service when one runs, and into a file
// that only the user can read when none does.
package secrets

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/zalando/go-keyring"

	"github.com/AC40/salvo/internal/flock"
)

const service = "salvo"

// Store saves and reads secrets by key.
type Store interface {
	Get(key string) (string, error)
	Set(key, value string) error
	Delete(key string) error
	// Where says, for people, where the secrets are kept.
	Where() string
}

// ErrMissing is returned by Get for a key that was never set.
var ErrMissing = errors.New("secret not found")

// ProviderKey is the key of one secret field of one connected account.
func ProviderKey(account, field string) string { return "provider/" + account + "/" + field }

// Open returns the store for this computer. dir is Salvo's config folder.
// The environment variable SALVO_SECRETS_FILE forces the file store, for
// tests and for servers without a keychain.
func Open(dir string) Store {
	if f := os.Getenv("SALVO_SECRETS_FILE"); f != "" {
		return &fileStore{path: f}
	}
	return &systemStore{file: &fileStore{path: filepath.Join(dir, "secrets.json")}}
}

// systemStore is the keychain of the system, or the file when there is none.
// To find out takes a call to the keychain, which starts a program on macOS.
// So the store does not ask before somebody needs a secret, and then the
// first answer for a real key settles it.
type systemStore struct{ file *fileStore }

func (s *systemStore) store() Store {
	if keyringWorks() {
		return keyringStore{}
	}
	if _, err := os.Stat(s.file.path); err != nil && runtime.GOOS == "darwin" {
		// Every Mac has a keychain. When it does not answer now, for example
		// because it is locked, the user gets that error. A file in clear
		// text in its place would be a surprise.
		return keyringStore{}
	}
	return s.file
}

func (s *systemStore) Get(key string) (string, error) {
	if !probed.Load() {
		v, err := keyringStore{}.Get(key)
		if err == nil || errors.Is(err, ErrMissing) {
			probeOnce.Do(func() { probeOK = true })
			probed.Store(true)
			return v, err
		}
		// The keychain refused this one key, or there is no keychain.
		if keyringWorks() {
			return "", err
		}
	}
	return s.store().Get(key)
}
func (s *systemStore) Set(key, value string) error { return s.store().Set(key, value) }
func (s *systemStore) Delete(key string) error     { return s.store().Delete(key) }
func (s *systemStore) Where() string               { return s.store().Where() }

var (
	probeOnce sync.Once
	probeOK   bool
	probed    atomic.Bool
)

func keyringWorks() bool {
	probeOnce.Do(func() {
		_, err := keyring.Get(service, "probe")
		probeOK = err == nil || errors.Is(err, keyring.ErrNotFound)
		probed.Store(true)
	})
	return probeOK
}

type keyringStore struct{}

func (keyringStore) Get(key string) (string, error) {
	v, err := keyring.Get(service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrMissing
	}
	return v, err
}
func (keyringStore) Set(key, value string) error { return keyring.Set(service, key, value) }
func (keyringStore) Delete(key string) error {
	err := keyring.Delete(service, key)
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
func (keyringStore) Where() string { return "the system keychain" }

type fileStore struct {
	path string
	mu   sync.Mutex
}

func (f *fileStore) load() (map[string]string, error) {
	m := map[string]string{}
	data, err := os.ReadFile(f.path)
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return m, nil
	}
	return m, json.Unmarshal(data, &m)
}

func (f *fileStore) save(m map[string]string) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return flock.WriteFile(f.path, data, 0o600)
}

func (f *fileStore) Get(key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, err := f.load()
	if err != nil {
		return "", err
	}
	v, ok := m[key]
	if !ok {
		return "", ErrMissing
	}
	return v, nil
}

func (f *fileStore) Set(key, value string) error {
	return f.change(func(m map[string]string) { m[key] = value })
}

func (f *fileStore) Delete(key string) error {
	return f.change(func(m map[string]string) { delete(m, key) })
}

// change loads, changes and saves the file, while no other Salvo process does.
func (f *fileStore) change(fn func(m map[string]string)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return flock.With(f.path, func() error {
		m, err := f.load()
		if err != nil {
			return err
		}
		fn(m)
		return f.save(m)
	})
}

func (f *fileStore) Where() string {
	path := f.path
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(path, home+"/") {
		path = "~" + strings.TrimPrefix(path, home)
	}
	return path + " (readable by you only)"
}
