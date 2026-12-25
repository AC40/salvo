package agent

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeRunner records every program call and answers from a table.
type fakeRunner struct {
	mu       sync.Mutex
	calls    []string
	handlers map[string]func(c Cmd) (Result, error)
}

func (f *fakeRunner) Run(_ context.Context, c Cmd) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, strings.TrimSpace(c.Name+" "+strings.Join(c.Args, " ")))
	h := f.handlers[c.Name]
	f.mu.Unlock()
	if h != nil {
		return h(c)
	}
	return Result{}, nil
}

func (f *fakeRunner) on(name string, h func(c Cmd) (Result, error)) {
	if f.handlers == nil {
		f.handlers = map[string]func(c Cmd) (Result, error){}
	}
	f.handlers[name] = h
}

// called returns the calls that start with the prefix.
func (f *fakeRunner) called(prefix string) []string {
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// fakeHTTP answers requests from a table keyed by "METHOD URL".
type fakeHTTP struct {
	mu       sync.Mutex
	routes   map[string]func(r *http.Request) (int, string)
	requests []string
}

func (f *fakeHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	key := r.Method + " " + r.URL.String()
	f.mu.Lock()
	f.requests = append(f.requests, key)
	h := f.routes[key]
	f.mu.Unlock()
	if h == nil {
		return nil, &fakeNetError{"no route to " + r.URL.Host}
	}
	status, body := h(r)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

func (f *fakeHTTP) route(key string, h func(r *http.Request) (int, string)) {
	if f.routes == nil {
		f.routes = map[string]func(r *http.Request) (int, string){}
	}
	f.routes[key] = h
}

func (f *fakeHTTP) text(key string, status int, body string) {
	f.route(key, func(*http.Request) (int, string) { return status, body })
}

type fakeNetError struct{ msg string }

func (e *fakeNetError) Error() string { return e.msg }

// fakeClock is a clock that tests move by hand. Sleep moves it too.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeProc is a process that ends at once with a fixed status.
type fakeProc struct {
	pid  int
	code int
	hook func()
}

func (p *fakeProc) Pid() int { return p.pid }
func (p *fakeProc) Wait() int {
	if p.hook != nil {
		p.hook()
	}
	return p.code
}
func (p *fakeProc) Signal(os.Signal) {}

type testEnv struct {
	*Env
	t      testing.TB
	run    *fakeRunner
	web    *fakeHTTP
	clock  *fakeClock
	out    *bytes.Buffer
	errOut *bytes.Buffer
	chowns map[string][2]int
	euid   int
	envs   map[string]string
}

var testStart = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func newTestEnv(t testing.TB) *testEnv {
	t.Helper()
	te := &testEnv{
		t:      t,
		run:    &fakeRunner{},
		web:    &fakeHTTP{},
		clock:  &fakeClock{t: testStart},
		out:    &bytes.Buffer{},
		errOut: &bytes.Buffer{},
		chowns: map[string][2]int{},
		envs:   map[string]string{},
	}
	root := t.TempDir()
	te.Env = &Env{
		Root:   root,
		Runner: te.run,
		HTTP:   &http.Client{Transport: te.web},
		Now:    te.clock.Now,
		Sleep:  te.clock.Add,
		Euid:   func() int { return te.euid },
		Chown: func(path string, uid, gid int) error {
			rel, _ := filepath.Rel(root, path)
			te.chowns["/"+filepath.ToSlash(rel)] = [2]int{uid, gid}
			return nil
		},
		IsBlockDevice: func(path string) bool {
			fi, err := os.Stat(path)
			return err == nil && fi.Mode().IsRegular()
		},
		Getenv: func(k string) string { return te.envs[k] },
		Start: func(argv []string) (Process, error) {
			return &fakeProc{pid: 4242}, nil
		},
		Stdin:  strings.NewReader(""),
		Stdout: te.out,
		Stderr: te.errOut,
	}
	return te
}

// write puts a file below the test root.
func (te *testEnv) write(path, content string) {
	te.t.Helper()
	full := te.P(path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		te.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		te.t.Fatal(err)
	}
}

// writeAt puts a file below the test root and sets its time of change.
func (te *testEnv) writeAt(path, content string, mod time.Time) {
	te.t.Helper()
	te.write(path, content)
	if err := os.Chtimes(te.P(path), mod, mod); err != nil {
		te.t.Fatal(err)
	}
}

func (te *testEnv) read(path string) string {
	te.t.Helper()
	b, err := os.ReadFile(te.P(path))
	if err != nil {
		te.t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// mount adds a line to the fake /proc/mounts.
func (te *testEnv) mount(device, point string) {
	old, _ := os.ReadFile(te.P("/proc/mounts"))
	te.write("/proc/mounts", string(old)+device+" "+point+" ext4 rw 0 0\n")
}

// unmount removes a mount point from the fake /proc/mounts.
func (te *testEnv) unmount(point string) {
	old, _ := os.ReadFile(te.P("/proc/mounts"))
	var keep []string
	for _, line := range strings.Split(string(old), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[1] != point {
			keep = append(keep, line)
		}
	}
	text := strings.Join(keep, "\n")
	if text != "" {
		text += "\n"
	}
	te.write("/proc/mounts", text)
}

// fakeMounts makes the fake `mount` and `umount` programs keep the fake
// /proc/mounts up to date.
func (te *testEnv) fakeMounts() {
	te.run.on("mount", func(c Cmd) (Result, error) {
		if len(c.Args) >= 2 {
			te.mount(c.Args[len(c.Args)-2], c.Args[len(c.Args)-1])
		}
		return Result{}, nil
	})
	te.run.on("umount", func(c Cmd) (Result, error) {
		te.unmount(c.Args[len(c.Args)-1])
		return Result{}, nil
	})
}

const passwdSalvo = "root:x:0:0:root:/root:/bin/bash\nsalvo:x:1000:1000::/home/salvo:/bin/bash\n"
const groupSalvo = "root:x:0:\nsudo:x:27:salvo\ndocker:x:110:salvo\nsalvo:x:1000:\n"
