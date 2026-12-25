// Command bench measures how long a person waits for Salvo. It needs no
// account, touches no real machine and takes about a minute:
//
//	go run ./scripts/bench                      # bin/salvo, alone
//	go run ./scripts/bench -before old/salvo    # next to an older program
//
// With -before, the two programs take turns, so that a computer that is busy
// with something else slows both of them down alike.
//
// It runs the salvo program against two pretend worlds in a temporary folder:
//
//   - The demo cloud, where each API call and each SSH command takes one
//     round trip (-trip, 80 ms). Calls that run one after the other add up,
//     as they do with a real cloud.
//   - Two servers of the user's own behind a stand-in for the ssh program.
//     A new connection takes five round trips and a command one, and the
//     stand-in keeps a shared connection as ssh does. So the reuse of
//     connections shows up.
//
// Each number is the median of several runs. The best run comes next to it: it
// says more when the computer is busy with other work.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

type result struct {
	Name string  `json:"name"`
	Unit string  `json:"unit"`
	Med  float64 `json:"median"`
	Min  float64 `json:"min"`
	Max  float64 `json:"max"`
	Runs int     `json:"runs"`
	// Before is the median of the older program (-before).
	Before    float64 `json:"before,omitempty"`
	BeforeMin float64 `json:"before_min,omitempty"`
}

type report struct {
	Trip    string   `json:"trip"`
	Load    string   `json:"load"`
	Results []result `json:"results"`
}

type bench struct {
	bin, old, work string
	trip           time.Duration
	runs           int
	only           string
	rep            report
}

func main() {
	if filepath.Base(os.Args[0]) == "ssh" {
		os.Exit(pretendSSH(os.Args[1:]))
	}
	b := &bench{}
	flag.StringVar(&b.bin, "salvo", "bin/salvo", "the program to measure")
	flag.DurationVar(&b.trip, "trip", 80*time.Millisecond, "one round trip to the cloud or to a server")
	flag.IntVar(&b.runs, "runs", 5, "runs per number")
	flag.StringVar(&b.only, "only", "", "measure only the names that hold this text")
	out := flag.String("out", "", "write the numbers to this file")
	flag.StringVar(&b.old, "before", "", "an older program to compare with")
	flag.Parse()
	if err := b.run(); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
	if *out != "" {
		data, _ := json.MarshalIndent(b.rep, "", "  ")
		if err := os.WriteFile(*out, append(data, '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "bench:", err)
			os.Exit(1)
		}
	}
	fmt.Printf("\nround trip %s, load %s\n\n", b.rep.Trip, b.rep.Load)
	for _, r := range b.rep.Results {
		line := fmt.Sprintf("%-34s %8.1f %-3s (best %.1f)", r.Name, r.Med, r.Unit, r.Min)
		if r.Before > 0 {
			line = fmt.Sprintf("%-34s %8.1f -> %8.1f %-3s %+4.0f %%   (best %.1f -> %.1f, %+.0f %%)", r.Name,
				r.Before, r.Med, r.Unit, (r.Med/r.Before-1)*100, r.BeforeMin, r.Min, (r.Min/r.BeforeMin-1)*100)
		}
		fmt.Println(line)
	}
}

func load() string {
	out, _ := exec.Command("uptime").Output()
	_, l, _ := strings.Cut(string(out), "average")
	return strings.TrimSpace(strings.TrimLeft(l, "s:"))
}

func (b *bench) add(name, unit string, values, old []float64) {
	sort.Float64s(values)
	r := result{Name: name, Unit: unit, Med: values[len(values)/2], Min: values[0], Max: values[len(values)-1], Runs: len(values)}
	if len(old) > 0 {
		sort.Float64s(old)
		r.Before, r.BeforeMin = old[len(old)/2], old[0]
	}
	b.rep.Results = append(b.rep.Results, r)
	fmt.Fprintf(os.Stderr, "  %-34s %9.1f %s\n", name, r.Med, unit)
}

func (b *bench) skip(name string) bool { return !strings.Contains(name, b.only) }

// world is one set of environment variables: a config, a state and a network.
type world struct{ env []string }

// programs are the older program, when there is one, and the one to measure.
func (b *bench) programs() []string {
	if b.old == "" {
		return []string{b.bin}
	}
	return []string{b.old, b.bin}
}

func (b *bench) cmd(w world, args ...string) *exec.Cmd { return b.cmdOf(b.bin, w, args...) }

func (b *bench) cmdOf(bin string, w world, args ...string) *exec.Cmd {
	c := exec.Command(bin, args...)
	// Each program has its own shared connections: what one of them closes
	// must not slow down the other.
	c.Env = append(w.env[:len(w.env):len(w.env)], "SALVO_BENCH_PROGRAM="+bin)
	return c
}

func (b *bench) must(w world, args ...string) error {
	if out, err := b.cmd(w, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("salvo %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return nil
}

// time measures a command from its start to its end.
func (b *bench) time(name string, w world, before func(bin string) error, args ...string) error {
	if b.skip(name) {
		return nil
	}
	ms := map[string][]float64{}
	for range b.runs {
		for _, bin := range b.programs() {
			if before != nil {
				if err := before(bin); err != nil {
					return err
				}
			}
			start := time.Now()
			if out, err := b.cmdOf(bin, w, args...).CombinedOutput(); err != nil {
				return fmt.Errorf("salvo %s: %w: %s", strings.Join(args, " "), err, out)
			}
			ms[bin] = append(ms[bin], float64(time.Since(start).Microseconds())/1000)
		}
	}
	b.add(name, "ms", ms[b.bin], ms[b.old])
	return nil
}

func (b *bench) run() error {
	b.rep.Trip, b.rep.Load = b.trip.String(), load()
	var err error
	for _, p := range []*string{&b.bin, &b.old} {
		if *p == "" {
			continue
		}
		if *p, err = filepath.Abs(*p); err != nil {
			return err
		}
	}
	if b.work, err = os.MkdirTemp("", "salvo-bench-"); err != nil {
		return err
	}
	defer os.RemoveAll(b.work)

	// No variable of the user's own Salvo reaches the program.
	var base []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SALVO_") && !strings.HasPrefix(kv, "XDG_") {
			base = append(base, kv)
		}
	}
	demoWorld := func(delay time.Duration, extra ...string) world {
		env := append(append([]string{}, base...), "SALVO_DEMO=1", "SALVO_DEMO_DIR="+filepath.Join(b.work, "demo"),
			fmt.Sprintf("SALVO_FAKE_DELAY=%d", delay.Milliseconds()), "SALVO_NO_OPEN=1", "SALVO_FAKE_TRIPS=1")
		return world{append(env, extra...)}
	}
	local, far := demoWorld(0), demoWorld(b.trip)
	if err := b.must(local, "demo-seed", "--reset"); err != nil {
		return err
	}

	// What the computer itself needs, without any network.
	_ = b.must(local, "--help") // The first start of a new program is slow on macOS.
	steps := []func() error{
		func() error { return b.time("cold start (--help)", local, nil, "--help") },
		func() error { return b.time("ls, no network time", local, nil, "ls", "--json") },
		func() error { return b.time("cost", far, nil, "cost", "--json") },
		func() error { return b.time("ls", far, nil, "ls", "--json") },
		func() error { return b.time("status", far, nil, "status", "dev", "--json") },
		func() error { return b.time("tools", far, nil, "tools", "dev", "--json") },
		func() error { return b.time("services", far, nil, "services", "ci", "--json") },
		func() error {
			return b.time("services add", far, func(string) error { _ = b.must(local, "services", "rm", "ci", "docker:redis"); return nil },
				"services", "add", "ci", "docker:redis", "--json")
		},
		func() error { return b.time("keep", far, nil, "keep", "dev", "2h", "--json") },
		func() error {
			forget := func(string) error { return os.RemoveAll(filepath.Join(b.work, "demo", "state", "offers")) }
			return b.time("sizes, first time", far, forget, "sizes", "--json")
		},
		func() error { return b.time("sizes, again", far, nil, "sizes", "--json") },
		func() error { return b.time("doctor", far, nil, "doctor", "--json") },
		func() error { return b.time("catalog", far, nil, "catalog", "--json") },
		func() error {
			return b.time("down", far, func(string) error { return b.must(local, "up", "render", "--json") }, "down", "render", "--json")
		},
		func() error { return b.watch(far) },
		func() error { return b.ownServers(base) },
		func() error { return b.sizesOfFiles() },
	}
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}

// watch measures `salvo watch`: the wait for the first line, and what one
// look costs this computer when it goes on.
func (b *bench) watch(w world) error {
	if b.skip("watch") {
		return nil
	}
	first, fresh, cpu := map[string][]float64{}, map[string][]float64{}, map[string][]float64{}
	for range b.runs {
		for _, bin := range b.programs() {
			f, d, _, err := b.watchOnce(bin, w, "10s", 0)
			if err != nil {
				return err
			}
			first[bin], fresh[bin] = append(first[bin], f), append(fresh[bin], d)
		}
	}
	for range 2 {
		for _, bin := range b.programs() {
			_, _, c, err := b.watchOnce(bin, w, "200ms", 12)
			if err != nil {
				return err
			}
			cpu[bin] = append(cpu[bin], c)
		}
	}
	b.add("watch, first line", "ms", first[b.bin], first[b.old])
	b.add("watch, first line with a look", "ms", fresh[b.bin], fresh[b.old])
	b.add("watch, processor time per look", "ms", cpu[b.bin], cpu[b.old])
	return nil
}

func (b *bench) watchOnce(bin string, w world, interval string, looks int) (first, fresh, cpu float64, err error) {
	c := b.cmdOf(bin, w, "watch", "--json", "--interval", interval)
	out, err := c.StdoutPipe()
	if err != nil {
		return 0, 0, 0, err
	}
	start := time.Now()
	if err := c.Start(); err != nil {
		return 0, 0, 0, err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(nil, 8<<20)
	n := 0
	for sc.Scan() {
		ms := float64(time.Since(start).Microseconds()) / 1000
		if n == 0 {
			first = ms
		}
		n++
		var f struct {
			Machines []struct {
				State string  `json:"state"`
				Age   float64 `json:"status_age"`
			} `json:"machines"`
		}
		if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
			return 0, 0, 0, err
		}
		old := false
		for _, m := range f.Machines {
			old = old || m.State == "running" && m.Age > 0
		}
		if fresh == 0 && !old {
			fresh = ms
		}
		if fresh > 0 && n >= looks {
			break
		}
	}
	_ = c.Process.Signal(syscall.SIGTERM)
	_, _ = io.Copy(io.Discard, out)
	_ = c.Wait()
	if n == 0 {
		return 0, 0, 0, fmt.Errorf("salvo watch printed nothing")
	}
	ps := c.ProcessState
	return first, fresh, float64((ps.UserTime() + ps.SystemTime()).Microseconds()) / 1000 / float64(n), nil
}

// ownServers measures two servers of the user's own: one with the agent and
// one that Salvo only watches.
func (b *bench) ownServers(base []string) error {
	if b.skip("own server") {
		return nil
	}
	dir := filepath.Join(b.work, "own")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{bin, filepath.Join(dir, "config"), filepath.Join(dir, "state")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Symlink(self, filepath.Join(bin, "ssh")); err != nil {
		return err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	cfg := "version = 1\n"
	for _, m := range []struct{ name, more string }{{"lab", ""}, {"pi", "watch_only = true\n"}} {
		cfg += fmt.Sprintf("[machines.%s]\nuser = \"robin\"\nsize = \"\"\nprovider = \"\"\nlocation = \"\"\nvolume_gb = 0\nidle_minutes = 0\ntools = [\"github\", \"claude\"]\n"+
			"services = [\"cron\"]\n[machines.%s.existing]\nssh_host = %q\naddress = \"127.0.0.1\"\nport = %d\narch = \"amd64\"\n%s", m.name, m.name, m.name, port, m.more)
	}
	if err := os.WriteFile(filepath.Join(dir, "config", "config.toml"), []byte(cfg), 0o600); err != nil {
		return err
	}
	pins := "salvo-lab ssh-ed25519 AAAA\nsalvo-pi ssh-ed25519 AAAA\n"
	if err := os.WriteFile(filepath.Join(dir, "config", "known_hosts"), []byte(pins), 0o600); err != nil {
		return err
	}
	conns := filepath.Join(dir, "conns")
	env := []string{}
	for _, kv := range base {
		if !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+bin+":"+os.Getenv("PATH"), "SALVO_CONFIG_DIR="+filepath.Join(dir, "config"), "SALVO_STATE_DIR="+filepath.Join(dir, "state"),
		"SALVO_SECRETS_FILE="+filepath.Join(dir, "config", "secrets.json"), "SALVO_USER_SSH_CONFIG="+filepath.Join(dir, "ssh_config"),
		"SALVO_BENCH_CONNS="+conns, "SALVO_BENCH_TRIP="+b.trip.String())
	w := world{env}
	hangUp := func(string) error {
		_ = os.RemoveAll(conns)
		return os.MkdirAll(conns, 0o755)
	}
	if err := hangUp(""); err != nil {
		return err
	}
	if err := b.must(w, "ls", "--json"); err != nil {
		return err
	}
	if err := b.time("own servers: ls, new connection", w, hangUp, "ls", "--json"); err != nil {
		return err
	}
	// Nobody looks twice in half a second.
	rest := func(string) error { time.Sleep(600 * time.Millisecond); return nil }
	if err := b.time("own servers: ls, again", w, rest, "ls", "--json"); err != nil {
		return err
	}
	if err := b.time("own server: status", w, nil, "status", "lab", "--json"); err != nil {
		return err
	}
	// A look at the tools must not cost the next command its connection.
	return b.time("own server: ls after tools", w, func(bin string) error {
		if err := b.cmdOf(bin, w, "tools", "lab", "--json").Run(); err != nil {
			return err
		}
		return rest(bin)
	}, "ls", "--json")
}

// pretendSSH stands in for the ssh program: it takes the time that ssh would
// take, keeps shared connections, and answers Salvo's own commands.
func pretendSSH(args []string) int {
	trip, _ := time.ParseDuration(os.Getenv("SALVO_BENCH_TRIP"))
	i := 0
	exit, shared := false, false
	for ; i < len(args); i++ {
		switch a := args[i]; a {
		case "-o", "-i", "-p", "-O":
			i++
			shared = shared || strings.HasPrefix(args[i], "ControlPath=")
			exit = exit || a == "-O"
			continue
		default:
			if strings.HasPrefix(a, "-") {
				continue
			}
		}
		break
	}
	dest, cmd := args[i], strings.Join(args[i+1:], " ")
	alias := ""
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "HostKeyAlias="); ok {
			alias = v
		}
	}
	conn := filepath.Join(os.Getenv("SALVO_BENCH_CONNS"), strings.ReplaceAll(os.Getenv("SALVO_BENCH_PROGRAM")+alias+dest, "/", "_"))
	if exit {
		_ = os.Remove(conn)
		return 0
	}
	st, err := os.Stat(conn)
	if !shared || err != nil || time.Since(st.ModTime()) > time.Minute {
		// TCP, the version and the keys, then the login.
		time.Sleep(5 * trip)
	}
	if shared {
		_ = os.WriteFile(conn, nil, 0o600)
	}
	time.Sleep(trip)
	body, _ := io.ReadAll(os.Stdin)
	switch script := string(body); {
	case strings.Contains(cmd, "salvo-agent status"):
		now := time.Now().UTC().Format(time.RFC3339)
		fmt.Printf(`{"machine":"lab","hostname":"lab","now":%q,"booted":"2026-01-01T00:00:00Z","created":"2026-01-01T00:00:00Z","volume_mounted":true,"idle":{"active":false,"summary":"Idle."},"system":{"cpus":4,"mem_total_mb":8000,"mem_used_mb":2000}}`+"\n", now)
	case strings.Contains(script, "MemTotal"):
		if strings.Contains(script, "sleep 0.4") {
			time.Sleep(400 * time.Millisecond)
		}
		fmt.Println("hostname=pi\nuptime=90000.5\nload=0.10\ncpus=4\ncpu1=cpu  100 0 100 9000 0 0 0 0\nmem_total=8000000\nmem_free=6000000\ncpu2=cpu  110 0 110 9400 0 0 0 0")
	case strings.Contains(script, "Uptime="):
		fmt.Println("Uptime=90000.5\n# cron\nLoadState=loaded\nActiveState=active\nSubState=running")
	case strings.Contains(script, "# github"):
		fmt.Println("# github\ninstalled=1\nversion=2.8\nlogged_in=1\n# claude\ninstalled=1\nversion=2.4\nlogged_in=1")
	}
	return 0
}

// sizesOfFiles measures the program itself and how long the agent inside it
// takes to unpack.
func (b *bench) sizesOfFiles() error {
	if b.skip("size of salvo") {
		return nil
	}
	mb := map[string][]float64{}
	for _, bin := range b.programs() {
		st, err := os.Stat(bin)
		if err != nil {
			return err
		}
		mb[bin] = []float64{float64(st.Size()) / 1e6}
	}
	b.add("size of salvo ("+runtime.GOOS+"/"+runtime.GOARCH+")", "MB", mb[b.bin], mb[b.old])
	return nil
}
