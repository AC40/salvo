package fake

import (
	"path/filepath"
	"sync"
	"testing"
)

// Several salvo processes share the state file of the demo cloud: the app's
// `salvo watch` runs while a terminal starts a machine. Each Cloud value here
// stands for one process, because the file lock is per open file.
func TestUpdateFromSeveralProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloud.json")
	const writers, rounds = 8, 25
	var wg sync.WaitGroup
	errs := make(chan error, writers*rounds)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := New(path)
			for j := 0; j < rounds; j++ {
				if err := c.Update(func(w *World) error { w.Seq++; return nil }); err != nil {
					errs <- err
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("an update failed: %v", err)
	}
	var got int
	_ = New(path).Update(func(w *World) error { got = w.Seq; return nil })
	if got != writers*rounds {
		t.Fatalf("lost updates: the counter is %d, want %d", got, writers*rounds)
	}
}
