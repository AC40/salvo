// Package flock keeps two Salvo processes from changing one file at the same
// time. The app always has `salvo watch` running, so a second process is the
// normal case, not the rare one.
package flock

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// With runs fn while this process holds the lock for path. Another process
// that calls With for the same path waits until fn is done. When the lock
// cannot be taken (a file system without locks), fn runs anyway: a rare lost
// update is better than a command that does not work.
func With(path string, fn func() error) error {
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fn()
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err == nil {
		defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}
	return fn()
}

// WriteFile writes data to path through a temporary file of its own name, so
// that a reader never sees half a file and two writers never share one
// temporary file.
func WriteFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, mode)
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("cannot write %s: %w", path, werr)
	}
	return nil
}
