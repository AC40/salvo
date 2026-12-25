package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

const (
	// cpuBusyPercent is the average use of all processors above which the
	// server counts as busy.
	cpuBusyPercent = 15.0
	// cpuBusyCores is the second test: this much of one processor, on
	// average. A job with one thread on a server with 16 processors is
	// only 6 % of all of them, and it must still keep the server up.
	cpuBusyCores = 0.7
	// cpuWindow is the time over which the use is averaged.
	cpuWindow = 5 * time.Minute
)

// cpuTimes is one reading of the first line of /proc/stat.
type cpuTimes struct {
	At    time.Time
	Busy  uint64
	Total uint64
}

// parseProcStat reads the summed processor times. Waiting for a disk does
// not count as work.
func parseProcStat(data string) (busy, total uint64, ok bool) {
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "cpu" {
			continue
		}
		var vals []uint64
		for _, s := range f[1:] {
			n, err := strconv.ParseUint(s, 10, 64)
			if err != nil {
				return 0, 0, false
			}
			vals = append(vals, n)
		}
		// user nice system idle iowait irq softirq steal guest guest_nice.
		// The guest times are part of user and nice already.
		if len(vals) > 8 {
			vals = vals[:8]
		}
		for i, v := range vals {
			total += v
			if i != 3 && i != 4 {
				busy += v
			}
		}
		return busy, total, true
	}
	return 0, 0, false
}

// cpuPercent is the share of busy time between two readings, 0 to 100.
func cpuPercent(a, b cpuTimes) float64 {
	if b.Total <= a.Total || b.Busy < a.Busy {
		return 0
	}
	return float64(b.Busy-a.Busy) / float64(b.Total-a.Total) * 100
}

// cpuBusy applies the processor rule to the average use of the last 5
// minutes. The server is busy when more than 15 % of all processors were in
// use, or when at least about 0.7 of one processor was.
func cpuBusy(avgPercent float64, cpus int) (bool, string) {
	if cpus < 1 {
		cpus = 1
	}
	cores := avgPercent / 100 * float64(cpus)
	switch {
	case avgPercent > cpuBusyPercent:
		return true, fmt.Sprintf("the processors are %.0f %% busy", avgPercent)
	case cores >= cpuBusyCores:
		return true, fmt.Sprintf("a job keeps %.1f of the %d processors busy", cores, cpus)
	}
	return false, ""
}

func (e *Env) readCPU() (cpuTimes, bool) {
	b, err := os.ReadFile(e.P("/proc/stat"))
	if err != nil {
		return cpuTimes{}, false
	}
	// The sum is the first line. The rest is long on a server with many
	// processors and interrupts.
	if i := bytes.IndexByte(b, '\n'); i > 0 && bytes.HasPrefix(b, []byte("cpu ")) {
		b = b[:i]
	}
	busy, total, ok := parseProcStat(string(b))
	return cpuTimes{At: e.Now(), Busy: busy, Total: total}, ok
}

// parseMeminfo returns the total and the used memory in MB. Used means not
// available: caches that the kernel gives back do not count.
func parseMeminfo(data string) (totalMB, usedMB int) {
	var total, avail int64
	for _, line := range strings.Split(data, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, _ := strconv.ParseInt(f[0], 10, 64)
		switch k {
		case "MemTotal":
			total = n
		case "MemAvailable":
			avail = n
		}
	}
	if total <= 0 {
		return 0, 0
	}
	return int(total / 1024), int((total - avail) / 1024)
}

// parseWho counts the logins over SSH with a terminal and names the people.
// tmux and screen write their own lines for each window; those are not
// logins, and a detached tmux must not keep the server up.
func parseWho(out string) (count int, names []string) {
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasPrefix(f[1], "pts/") {
			continue
		}
		host := ""
		if i := strings.Index(line, "("); i >= 0 && strings.HasSuffix(strings.TrimSpace(line), ")") {
			host = strings.TrimSuffix(strings.TrimSpace(line[i+1:]), ")")
		}
		if host == "" || strings.HasPrefix(host, "tmux") || strings.HasPrefix(host, ":") || strings.Contains(host, ":S.") {
			continue
		}
		count++
		if !seen[f[0]] {
			seen[f[0]] = true
			names = append(names, f[0])
		}
	}
	return count, names
}

// parseDf reads `df -Pk <path>` and returns the total and the used space in
// GB.
func parseDf(out string) (totalGB, usedGB float64) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) < 2 {
		return 0, 0
	}
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 4 {
		return 0, 0
	}
	total, _ := strconv.ParseFloat(f[1], 64)
	used, _ := strconv.ParseFloat(f[2], 64)
	round := func(kb float64) float64 { return float64(int64(kb/1024/1024*10+0.5)) / 10 }
	return round(total), round(used)
}

// quick runs a program that must answer fast and returns its output, or ""
// when it failed.
func (e *Env) quick(name string, args ...string) string {
	res, err := e.Runner.Run(context.Background(), Cmd{Name: name, Args: args, Timeout: 8 * time.Second})
	if err != nil || res.Code != 0 {
		return ""
	}
	return res.Stdout
}

// collectSystem takes a snapshot of load and space. cpu is the last reading
// of the watch loop, because one reading of /proc/stat gives no percentage.
func (e *Env) collectSystem(cpu float64) agentapi.System {
	s, _ := e.systemAndLogins(cpu)
	return s
}

// systemAndLogins is collectSystem with the names of the people who are
// logged in over SSH. The programs that it asks run at the same time.
func (e *Env) systemAndLogins(cpu float64) (agentapi.System, []string) {
	s := agentapi.System{CPUs: e.cpuCount(), CPUPercent: round1(cpu)}
	if f := strings.Fields(e.readTrim("/proc/loadavg")); len(f) > 0 {
		s.Load1, _ = strconv.ParseFloat(f[0], 64)
	}
	if b, err := os.ReadFile(e.P("/proc/meminfo")); err == nil {
		s.MemTotalMB, s.MemUsedMB = parseMeminfo(string(b))
	}
	var names []string
	var wg sync.WaitGroup
	if e.volumeMounted() {
		wg.Go(func() { s.HomeTotalGB, s.HomeUsedGB = parseDf(e.quick("df", "-Pk", homeDir)) })
	}
	wg.Go(func() { s.RootTotalGB, s.RootUsedGB = parseDf(e.quick("df", "-Pk", "/")) })
	if e.exists(dockerSocket) {
		wg.Go(func() { s.Containers = e.containerCount() })
	}
	wg.Go(func() { s.SSHSessions, names = parseWho(e.quick("who")) })
	wg.Wait()
	return s, names
}

const dockerSocket = "/run/docker.sock"

// containerCount counts the containers that run. It asks Docker's socket:
// the docker program takes more processor time to start than all the rest of
// a look. Without an answer there, it asks the program.
func (e *Env) containerCount() int {
	c := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", e.P(dockerSocket))
		},
	}}
	res, err := c.Get("http://docker/containers/json")
	if os.IsTimeout(err) {
		// Docker hangs. The program would hang as well, and a status that
		// comes too late makes the whole server look dead.
		return 0
	}
	if err == nil {
		defer res.Body.Close()
		var list []struct{}
		if res.StatusCode == http.StatusOK && json.NewDecoder(res.Body).Decode(&list) == nil {
			return len(list)
		}
	}
	return len(strings.Fields(e.quick("docker", "ps", "-q")))
}

// cpuCount counts the processors in /proc/stat. On a computer without that
// file (a test on macOS) it asks the Go runtime.
func (e *Env) cpuCount() int {
	b, err := os.ReadFile(e.P("/proc/stat"))
	if err != nil {
		return runtime.NumCPU()
	}
	n := 0
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "cpu") && len(line) > 3 && line[3] >= '0' && line[3] <= '9' {
			n++
		}
	}
	if n == 0 {
		return runtime.NumCPU()
	}
	return n
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// parseTailscale reads `tailscale status --json`.
func parseTailscale(out string) agentapi.Network {
	var st struct {
		BackendState string
		Self         struct {
			DNSName      string
			TailscaleIPs []string
		}
	}
	if json.Unmarshal([]byte(out), &st) != nil {
		return agentapi.Network{}
	}
	n := agentapi.Network{TailscaleState: st.BackendState}
	if st.BackendState == "Running" {
		n.TailscaleName = strings.TrimSuffix(st.Self.DNSName, ".")
		if len(st.Self.TailscaleIPs) > 0 {
			n.TailscaleIP = st.Self.TailscaleIPs[0]
		}
	}
	return n
}

// collectNetwork asks Tailscale how to reach the server.
func (e *Env) collectNetwork() agentapi.Network {
	if !e.exists("/usr/bin/tailscale") && !e.exists("/usr/sbin/tailscale") && !e.exists("/usr/local/bin/tailscale") {
		return agentapi.Network{}
	}
	// Without the peers: a large tailnet makes a long answer.
	out := e.quick("tailscale", "status", "--json", "--peers=false")
	if out == "" {
		// Installed, but the service does not answer.
		return agentapi.Network{TailscaleState: "Stopped"}
	}
	return parseTailscale(out)
}

// busyScripts runs the scripts in ~/.config/salvo/busy.d as the user. A
// script that ends with status 0 says "the server is busy". The first line
// that it prints is the detail.
func (e *Env) busyScripts(user, home string) []agentapi.Reason {
	dir := home + "/.config/salvo/busy.d"
	entries, err := os.ReadDir(e.P(dir))
	if err != nil {
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []agentapi.Reason
	for i, ent := range entries {
		if i >= 20 {
			break
		}
		info, err := os.Stat(e.P(dir + "/" + ent.Name()))
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		script := filepath.Join(dir, ent.Name())
		c := Cmd{Name: script, Timeout: 10 * time.Second}
		if e.isRoot() {
			// Never run a file from the user's home as root.
			c = Cmd{Name: "runuser", Args: []string{"-u", user, "--", script}, Timeout: 10 * time.Second}
		}
		res, err := e.Runner.Run(context.Background(), c)
		if err != nil || res.Code != 0 {
			continue
		}
		detail := strings.TrimSpace(strings.SplitN(strings.TrimSpace(res.Stdout), "\n", 2)[0])
		if len(detail) > 120 {
			detail = detail[:120]
		}
		if detail == "" {
			detail = fmt.Sprintf("the script busy.d/%s says so", ent.Name())
		}
		out = append(out, agentapi.Reason{Kind: agentapi.ReasonCustom, Detail: detail})
	}
	return out
}
