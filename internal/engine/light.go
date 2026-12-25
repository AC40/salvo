package engine

// A server that Salvo only watches (`salvo add --watch-only`).
//
// Salvo puts nothing on it but its SSH key: no agent, no tools, no sudo. Each
// look runs one short script as the user's own account, and Salvo makes the
// status of it that the agent would send. What only the agent can know is not
// there: coding agents, logins, and the hour before Salvo's first look.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/flock"
	"github.com/AC40/salvo/internal/provider"
)

// lightScript prints load and space as key=value lines, without root.
const lightScript = `exec 2>/dev/null
export LC_ALL=C
echo "hostname=$(hostname)"
echo "machine=$(uname -m)"
echo "uptime=$(cut -d' ' -f1 /proc/uptime)"
echo "load=$(cut -d' ' -f1 /proc/loadavg)"
echo "cpus=$(nproc)"
echo "cpu1=$(head -n1 /proc/stat)"
awk '/^MemTotal:/ {print "mem_total=" $2} /^MemAvailable:/ {print "mem_free=" $2}' /proc/meminfo
df -Pk "$HOME" | awk 'NR==2 {print "home_total=" $2; print "home_used=" $3}'
df -Pk / | awk 'NR==2 {print "root_total=" $2; print "root_used=" $3}'
echo "logins=$(who | wc -l)"
if command -v tailscale >/dev/null; then
  tailscale status --json --peers=false | sed -n 's/^  "BackendState": *"\([^"]*\)".*/ts_state=\1/p; s/^    "DNSName": *"\([^"]*\)".*/ts_name=\1/p' | head -n2
  echo "ts_ip=$(tailscale ip -4 | head -n1)"
fi
`

// lightPause gives the script a second reading of the processor times. A
// look that finds the reading of an earlier one does without the wait.
const lightPause = `sleep 0.4 || sleep 1
echo "cpu2=$(head -n1 /proc/stat)"
`

// cpuReading is the last reading of a server's processor times. It stays on
// this computer between two looks.
type cpuReading struct {
	At     time.Time `json:"at"`
	Uptime float64   `json:"uptime"`
	Line   string    `json:"line"`
}

// A reading counts for as long as the use since then still says something
// about now, and not before the numbers had time to move.
const (
	cpuReadingMin = 500 * time.Millisecond
	cpuReadingMax = 2 * time.Minute
)

func cpuFile(machine string) string {
	return filepath.Join(config.StateDir(), "machines", machine+".cpu")
}

// lightStatus looks at a server without the agent.
func (b *sshBox) lightStatus(ctx context.Context) (*agentapi.Status, error) {
	now := time.Now()
	var last cpuReading
	if data, err := os.ReadFile(cpuFile(b.machine)); err == nil {
		_ = json.Unmarshal(data, &last)
	}
	age := now.Sub(last.At)
	script := lightScript
	known := last.Line != "" && age >= cpuReadingMin && age <= cpuReadingMax
	if !known {
		script += lightPause
	}
	out, err := b.UserOutput(ctx, b.t.User, script)
	if err != nil {
		return nil, err
	}
	kv := lightValues(out)
	uptime, _ := strconv.ParseFloat(kv["uptime"], 64)
	if known {
		from := last.Line
		if uptime < last.Uptime {
			// It started again since then, and the counters with it. The use
			// since the start is the best answer.
			from = "cpu"
		}
		out += "cpu2=" + kv["cpu1"] + "\ncpu1=" + from + "\n"
	}
	st, err := parseLight(out, now)
	if err != nil {
		return nil, err
	}
	line := kv["cpu2"]
	if line == "" {
		line = kv["cpu1"]
	}
	if data, err := json.Marshal(cpuReading{At: now, Uptime: uptime, Line: line}); err == nil {
		_ = flock.WriteFile(cpuFile(b.machine), data, 0o600)
	}
	return st, nil
}

// lightValues reads the key=value lines. The last one of a key counts.
func lightValues(out string) map[string]string {
	kv := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			kv[k] = strings.TrimSpace(v)
		}
	}
	return kv
}

// cpuBetween is the use of the processors between two "cpu" lines of /proc/stat.
func cpuBetween(a, b string) float64 {
	read := func(line string) (total, idle float64) {
		f := strings.Fields(line)
		for i := 1; i < len(f) && i <= 8; i++ {
			n, _ := strconv.ParseFloat(f[i], 64)
			total += n
			if i == 4 || i == 5 {
				idle += n
			}
		}
		return total, idle
	}
	t1, i1 := read(a)
	t2, i2 := read(b)
	if t2 <= t1 {
		return 0
	}
	return math.Round(1000*(1-(i2-i1)/(t2-t1))) / 10
}

// parseLight makes a status from the answer of lightScript.
func parseLight(out string, now time.Time) (*agentapi.Status, error) {
	kv := lightValues(out)
	num := func(k string) float64 {
		n, _ := strconv.ParseFloat(kv[k], 64)
		return n
	}
	if num("uptime") <= 0 {
		return nil, errors.New("the server gave an answer that Salvo cannot read")
	}
	gb := func(k string) float64 { return math.Round(num(k)/1024/1024*10) / 10 }
	up := time.Duration(num("uptime") * float64(time.Second))
	booted := now.Add(-up).Truncate(time.Second)
	st := &agentapi.Status{
		Hostname: kv["hostname"], Now: now, Booted: booted, Created: booted, VolumeMounted: true,
		Agents: []agentapi.Session{}, Tools: []agentapi.Tool{}, History: []agentapi.Sample{},
		System: agentapi.System{
			CPUs: int(num("cpus")), Load1: num("load"), CPUPercent: cpuBetween(kv["cpu1"], kv["cpu2"]),
			MemTotalMB: int(num("mem_total") / 1024), MemUsedMB: int((num("mem_total") - num("mem_free")) / 1024),
			HomeTotalGB: gb("home_total"), HomeUsedGB: gb("home_used"), RootTotalGB: gb("root_total"), RootUsedGB: gb("root_used"),
			SSHSessions: int(num("logins")),
		},
		Network: agentapi.Network{TailscaleState: kv["ts_state"]},
		Idle: agentapi.Idle{Reasons: []agentapi.Reason{}, Policy: agentapi.IdlePolicy{Never: true}, LastActive: now,
			Summary: "Up for " + longSpan(up) + "."},
	}
	if kv["ts_state"] == "Running" {
		st.Network.TailscaleName, st.Network.TailscaleIP = strings.TrimSuffix(kv["ts_name"], "."), kv["ts_ip"]
	}
	return st, nil
}

// longSpan is Span with days: "12 days", "3 h 10 min".
func longSpan(d time.Duration) string {
	if days := int(d.Hours() / 24); days >= 2 {
		return fmt.Sprintf("%d days", days)
	}
	return Span(d)
}

// addSample adds the load of now to the history, one sample per minute, for
// one hour.
func addSample(history []agentapi.Sample, st *agentapi.Status, now time.Time) []agentapi.Sample {
	out := []agentapi.Sample{}
	for _, s := range history {
		if s.T > now.Add(-time.Hour).Unix() && s.T <= now.Unix() {
			out = append(out, s)
		}
	}
	if n := len(out); n > 0 && now.Unix()-out[n-1].T < 55 {
		return out
	}
	mem := 0.0
	if st.System.MemTotalMB > 0 {
		mem = math.Round(float64(st.System.MemUsedMB)/float64(st.System.MemTotalMB)*1000) / 10
	}
	return append(out, agentapi.Sample{T: now.Unix(), CPU: st.System.CPUPercent, MemPct: mem})
}

// finishLight is the end of `salvo up` on a server that Salvo only watches:
// one look, and nothing to install.
func (e *Engine) finishLight(ctx context.Context, name string, m *config.Machine, box Box, srv *provider.Server, res *UpResult, start time.Time) (*UpResult, error) {
	status, err := box.Status(ctx)
	if err != nil {
		return nil, config.Errf("Look at it: salvo ssh "+name, "Salvo could not read the load of %s: %v", name, err)
	}
	status.History = addSample(nil, status, e.Now())
	services, err := e.lookServices(ctx, box, m)
	if err != nil {
		services = unknownServices(m.Services)
	}
	UpdateState(name, func(st *LocalState) {
		st.Op = nil
		st.Server, st.Status, st.StatusAt, st.LastUp = srv, status, e.Now(), e.Now()
		st.Services, st.ToolsReady = services, true
		if status.Network.TailscaleName != "" {
			st.TailscaleName = status.Network.TailscaleName
		}
		st.LastUpSeconds = e.Now().Sub(start).Seconds()
	})
	if err := WriteSSHConfig(e.Cfg); err != nil {
		e.warn(name, "", "The SSH config was not written: %v", err)
	}
	res.View = e.buildView(name, m, &config.Account{Kind: provider.Existing}, srv, status, nil)
	res.View.Services = servicesSeen(m, services)
	res.Seconds = e.Now().Sub(start).Seconds()
	return res, nil
}

var tailnet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0).To4(), Mask: net.CIDRMask(10, 32)}

// isTailnet reports whether an address is in a tailnet.
func isTailnet(address string) bool {
	ip := net.ParseIP(address)
	return strings.HasSuffix(address, ".ts.net") || (ip != nil && tailnet.Contains(ip))
}

// lanAddress is the server's address on its local network, when Salvo
// connects at another one.
func lanAddress(p *Probe) string {
	ip, _, err := net.ParseCIDR(p.LAN)
	if err != nil || !ip.IsPrivate() || p.Cloud != "" || ip.String() == p.Address {
		return ""
	}
	return ip.String()
}

// onNetworkOf reports whether this computer is on a network with the address.
func onNetworkOf(address string, nets []*net.IPNet) bool {
	ip := net.ParseIP(address)
	for _, n := range nets {
		if ip != nil && ip.IsPrivate() && n.Contains(ip) {
			return true
		}
	}
	return false
}
