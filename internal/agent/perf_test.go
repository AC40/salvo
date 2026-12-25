package agent

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// busyHome is a home folder with months of coding agent sessions: 1500 of
// Claude Code, some of them with subagents, and 600 of Codex.
func busyHome(b *testing.B) *testEnv {
	te := newTestEnv(b)
	te.write("/proc/stat", "cpu  100 0 100 9000 0 0 0 0 0 0\ncpu0 100 0 100 9000 0 0 0 0 0 0\nintr "+strings.Repeat("0 ", 2000)+"\n")
	te.write("/proc/meminfo", "MemTotal: 16000000 kB\nMemAvailable: 9000000 kB\n")
	te.write(agentapi.MachineFile, `{"name":"lab","user":"robin","provider":"hetzner","role":"server","idle":{"minutes":30}}`)
	te.write("/run/docker.sock", "")
	te.write("/usr/bin/tailscale", "")
	line := `{"type":"user","cwd":"/home/robin/dev/app","message":"` + strings.Repeat("work ", 100) + `"}` + "\n"
	now := te.clock.Now()
	for i := range 1500 {
		body := line
		if i < 20 {
			body = strings.Repeat(line, 600) // The newest ones are long.
		}
		te.writeAt(fmt.Sprintf("/home/robin/.claude/projects/-home-robin-dev-p%d/s%d.jsonl", i%60, i), body, now.Add(-time.Duration(i)*time.Hour))
		if i%5 == 0 {
			te.writeAt(fmt.Sprintf("/home/robin/.claude/projects/-home-robin-dev-p%d/s%d/subagents/a.jsonl", i%60, i), line, now.Add(-time.Duration(i)*time.Hour))
		}
	}
	for i := range 600 {
		te.writeAt(fmt.Sprintf("/home/robin/.codex/sessions/2026/%02d/%02d/rollout-%d.jsonl", 1+i%12, 1+i%28, i), line, now.Add(-time.Duration(i)*24*time.Hour))
	}
	return te
}

// BenchmarkWatchMinute is what the agent does once per minute. procs/op
// counts the programs that it starts for that.
func BenchmarkWatchMinute(b *testing.B) {
	te := busyHome(b)
	w := newWatcher(te.Env)
	w.tick()
	te.run.calls = nil
	b.ReportAllocs()
	for b.Loop() {
		te.clock.Add(time.Minute)
		w.tick()
	}
	b.ReportMetric(float64(len(te.run.calls))/float64(b.N), "procs/op")
}

// BenchmarkSample is the reading between two decisions, every 15 seconds.
func BenchmarkSample(b *testing.B) {
	te := busyHome(b)
	b.ReportAllocs()
	for b.Loop() {
		te.readCPU()
	}
}

// BenchmarkStatus is one `salvo-agent status`, with programs that take as
// long as they do on a small server.
func BenchmarkStatus(b *testing.B) {
	te := busyHome(b)
	newWatcher(te.Env).tick()
	slow := func(d time.Duration, out string) func(Cmd) (Result, error) {
		return func(Cmd) (Result, error) { time.Sleep(d); return Result{Stdout: out}, nil }
	}
	te.run.on("df", slow(3*time.Millisecond, "Filesystem\n/dev/sda1 1000000 500000 500000 50% /\n"))
	te.run.on("who", slow(3*time.Millisecond, ""))
	te.run.on("docker", slow(40*time.Millisecond, "a\nb\n"))
	b.ResetTimer()
	for b.Loop() {
		te.Status()
	}
}

func TestContainersComeFromTheSocket(t *testing.T) {
	te := newTestEnv(t)
	// The path of a socket must be short, and that of a test folder is not.
	root, err := os.MkdirTemp("/tmp", "salvo")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(root)
	te.Root = root
	te.run.on("docker", func(Cmd) (Result, error) { return Result{Stdout: "a\n"}, nil })
	te.write(dockerSocket, "")
	if n := te.containerCount(); n != 1 {
		t.Errorf("without an answer from the socket the program counts: %d", n)
	}
	if err := os.Remove(te.P(dockerSocket)); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", te.P(dockerSocket))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/containers/json" {
			t.Errorf("asked for %s", r.URL)
		}
		_, _ = w.Write([]byte(`[{"Id":"a"},{"Id":"b"},{"Id":"c"}]`))
	})}
	go srv.Serve(l)
	defer srv.Close()
	te.run.calls = nil
	if n := te.containerCount(); n != 3 || len(te.run.called("docker")) != 0 {
		t.Errorf("containers = %d, programs: %v", n, te.run.calls)
	}
}

func TestProjectsAreRemembered(t *testing.T) {
	te := newTestEnv(t)
	now := te.clock.Now()
	file := "/home/robin/.claude/projects/-x/s.jsonl"
	project := func(at time.Time) string { return te.findSessions("/home/robin", at)[0].Project }
	te.writeAt(file, `{"type":"summary"}`+"\n", now)
	if p := project(now); p != "" {
		t.Errorf("no folder yet: %q", p)
	}
	// A guess from the name of the folder does not outlive the file's word.
	te.write("/x/keep", "")
	te.writeAt(file, `{"type":"summary"}`+"\n\n", now.Add(time.Second))
	if p := project(now); p != "/x" {
		t.Errorf("the guess: %q", p)
	}
	// The file grew: it names its folder now, far behind the first bytes.
	te.writeAt(file, `{"text":"`+strings.Repeat("x", 100<<10)+`"}`+"\n"+`{"cwd":"/home/robin/dev/app"}`+"\n", now.Add(time.Minute))
	if p := project(now); p != "/home/robin/dev/app" {
		t.Errorf("project = %q", p)
	}
	// A scan forgets the files that are not in the list any more.
	if err := os.Remove(te.P(file)); err != nil {
		t.Fatal(err)
	}
	if s := te.findSessions("/home/robin", now); len(s) != 0 || len(te.projects) != 0 {
		t.Errorf("%v %v", s, te.projects)
	}
}

func TestStopWaitsOnlyWhileTheUserHasPrograms(t *testing.T) {
	te := newTestEnv(t)
	left := 3
	te.run.on("pgrep", func(Cmd) (Result, error) {
		if left--; left < 0 {
			return Result{Code: 1}, nil
		}
		return Result{Stdout: "4242\n"}, nil
	})
	start := te.clock.Now()
	te.waitForNobody("robin", 2*time.Second)
	if d := te.clock.Now().Sub(start); d != 300*time.Millisecond {
		t.Errorf("waited %s", d)
	}
	left = 1000
	start = te.clock.Now()
	te.waitForNobody("robin", 2*time.Second)
	if d := te.clock.Now().Sub(start); d != 2*time.Second {
		t.Errorf("waited %s for a program that does not end", d)
	}
}
