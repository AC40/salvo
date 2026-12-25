package agent

import (
	"reflect"
	"testing"
	"time"
)

func TestParseProcStat(t *testing.T) {
	a := "cpu  1000 0 500 8000 500 0 0 0 0 0\ncpu0 500 0 250 4000 250 0 0 0 0 0\ncpu1 500 0 250 4000 250 0 0 0 0 0\nintr 1\n"
	b := "cpu  1300 0 600 8500 600 0 0 0 0 0\n"
	busyA, totalA, ok := parseProcStat(a)
	if !ok || busyA != 1500 || totalA != 10000 {
		t.Fatalf("a = %d %d %v", busyA, totalA, ok)
	}
	busyB, totalB, _ := parseProcStat(b)
	// 400 busy of 1000 ticks. Waiting for a disk (100) is not work.
	got := cpuPercent(cpuTimes{Busy: busyA, Total: totalA}, cpuTimes{Busy: busyB, Total: totalB})
	if got != 40 {
		t.Errorf("cpuPercent = %v, want 40", got)
	}
	if cpuPercent(cpuTimes{Busy: 5, Total: 10}, cpuTimes{Busy: 5, Total: 10}) != 0 {
		t.Error("no time passed must be 0")
	}
	if _, _, ok := parseProcStat("nothing\n"); ok {
		t.Error("want not ok")
	}
	// The guest times are part of user already and must not count twice.
	busy, total, _ := parseProcStat("cpu 100 0 0 900 0 0 0 0 50 0\n")
	if busy != 100 || total != 1000 {
		t.Errorf("guest: %d %d", busy, total)
	}
}

func TestParseMeminfo(t *testing.T) {
	total, used := parseMeminfo("MemTotal:       16384000 kB\nMemFree:         1000000 kB\nMemAvailable:   12288000 kB\nCached: 5 kB\n")
	if total != 16000 || used != 4000 {
		t.Errorf("meminfo = %d %d", total, used)
	}
}

func TestParseWho(t *testing.T) {
	out := `robin    pts/0        2026-12-16 10:01 (100.64.0.7)
robin    pts/1        2026-12-16 10:02 (tmux(1234).%0)
robin    pts/2        2026-12-16 10:03 (:pts/0:S.0)
root     pts/3        2026-12-16 10:04 (2a01:4f9::1)
robin    pts/4        2026-12-16 10:05 (192.0.2.5)
reboot   system boot  2026-12-16 09:59
robin    tty1         2026-12-16 10:00
`
	n, names := parseWho(out)
	if n != 3 || !reflect.DeepEqual(names, []string{"robin", "root"}) {
		t.Errorf("who = %d %v", n, names)
	}
	if n, names := parseWho(""); n != 0 || names != nil {
		t.Errorf("empty who = %d %v", n, names)
	}
}

func TestParseDf(t *testing.T) {
	out := "Filesystem     1024-blocks     Used Available Capacity Mounted on\n/dev/sdb          41152736 20576368  18453216      53% /home\n"
	total, used := parseDf(out)
	if total != 39.2 || used != 19.6 {
		t.Errorf("df = %v %v", total, used)
	}
	if a, b := parseDf(""); a != 0 || b != 0 {
		t.Error("empty df")
	}
}

func TestParseBlkid(t *testing.T) {
	p, err := parseBlkid(2, "")
	if err != nil || !p.Empty {
		t.Errorf("nothing found = %+v, %v", p, err)
	}
	p, err = parseBlkid(0, "DEVNAME=/dev/sdb\nLABEL=salvo-home\nUUID=1-2\nTYPE=ext4\nUSAGE=filesystem\n")
	if err != nil || p.Empty || p.FSType != "ext4" || p.Label != "salvo-home" {
		t.Errorf("ext4 = %+v, %v", p, err)
	}
	p, err = parseBlkid(0, "DEVNAME=/dev/sdb\nPTUUID=abcd\nPTTYPE=gpt\n")
	if err != nil || p.Empty || p.PTType != "gpt" || p.FSType != "" {
		t.Errorf("gpt = %+v, %v", p, err)
	}
	// Any tag at all means "not empty", even one we do not know.
	p, _ = parseBlkid(2, "SOMETHING=1\n")
	if p.Empty {
		t.Error("a tag with status 2 must not count as empty")
	}
	// Another status is an error, and never "empty".
	if p, err := parseBlkid(8, ""); err == nil || p.Empty {
		t.Errorf("status 8 = %+v, %v", p, err)
	}
	if p, err := parseBlkid(4, ""); err == nil || p.Empty {
		t.Errorf("status 4 = %+v, %v", p, err)
	}
}

func TestNeedsGrow(t *testing.T) {
	const gb = int64(1) << 30
	out := "tune2fs 1.47.0 (5-Feb-2023)\nFilesystem volume name:   salvo-home\nBlock count:              2621440\nBlock size:               4096\n"
	fs := parseTune2fs(out)
	if fs != 10*gb {
		t.Fatalf("parseTune2fs = %d", fs)
	}
	if needsGrow(10*gb, fs) {
		t.Error("same size must not grow")
	}
	if needsGrow(10*gb+4096, fs) {
		t.Error("a rounding step must not grow")
	}
	if !needsGrow(20*gb, fs) {
		t.Error("a larger disk must grow")
	}
	if needsGrow(5*gb, fs) || needsGrow(0, fs) || needsGrow(20*gb, 0) {
		t.Error("smaller or unknown must not grow")
	}
}

func TestParseTailscale(t *testing.T) {
	n := parseTailscale(`{"BackendState":"Running","Self":{"DNSName":"ci.tail1234.ts.net.","TailscaleIPs":["100.64.0.9","fd7a::9"]}}`)
	if n.TailscaleState != "Running" || n.TailscaleName != "ci.tail1234.ts.net" || n.TailscaleIP != "100.64.0.9" {
		t.Errorf("running = %+v", n)
	}
	n = parseTailscale(`{"BackendState":"NeedsLogin","Self":{"DNSName":"","TailscaleIPs":null}}`)
	if n.TailscaleState != "NeedsLogin" || n.TailscaleName != "" || n.TailscaleIP != "" {
		t.Errorf("needs login = %+v", n)
	}
	if n := parseTailscale("not json"); n.TailscaleState != "" {
		t.Errorf("garbage = %+v", n)
	}
}

func TestParseKeepDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"2h":    2 * time.Hour,
		"45m":   45 * time.Minute,
		"2h30m": 150 * time.Minute,
		"3":     3 * time.Hour,
		"0.5":   30 * time.Minute,
		"1d":    24 * time.Hour,
		" 2H ":  2 * time.Hour,
	} {
		got, err := parseKeepDuration(in)
		if err != nil || got != want {
			t.Errorf("parseKeepDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "soon", "-1h", "0", "2x", "100d"} {
		if _, err := parseKeepDuration(bad); err == nil {
			t.Errorf("parseKeepDuration(%q): no error", bad)
		}
	}
}

func TestMinutesAndClock(t *testing.T) {
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	for d, want := range map[time.Duration]string{
		20 * time.Second:  "less than 1 min",
		12 * time.Minute:  "12 min",
		119 * time.Minute: "119 min",
		150 * time.Minute: "2 h 30 min",
	} {
		if got := minutes(d); got != want {
			t.Errorf("minutes(%v) = %q, want %q", d, got, want)
		}
	}
	if got := clock(now.Add(52*time.Minute), now); got != "14:52 UTC" {
		t.Errorf("clock = %q", got)
	}
	if got := clock(now.Add(26*time.Hour), now); got != "Dec 17 16:00 UTC" {
		t.Errorf("clock on another day = %q", got)
	}
	berlin := time.FixedZone("CET", 3600)
	if got := clock(now.Add(52*time.Minute), now.In(berlin)); got != "15:52" {
		t.Errorf("clock in another zone = %q", got)
	}
	if shortHome("/home/robin/dev/app", "/home/robin") != "~/dev/app" || shortHome("/home/robin", "/home/robin") != "~" || shortHome("/srv/x", "/home/robin") != "/srv/x" {
		t.Error("shortHome")
	}
}
