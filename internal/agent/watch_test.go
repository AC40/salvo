package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// setCPU writes a fake /proc/stat with two processors.
func (te *testEnv) setCPU(busy, idle int) {
	te.write("/proc/stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0 0 0\ncpu0 %d 0 0 %d 0 0 0 0 0 0\ncpu1 %d 0 0 %d 0 0 0 0 0 0\n",
		busy, idle, busy/2, idle/2, busy/2, idle/2))
}

func TestWatchLoop(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Unix()))
	te.write("/proc/meminfo", "MemTotal: 8192000 kB\nMemAvailable: 6144000 kB\n")
	te.write("/proc/loadavg", "0.10 0.05 0.01 1/200 999\n")
	te.run.on("df", func(c Cmd) (Result, error) {
		return Result{Stdout: "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sdb 10485760 1048576 9437184 10% " + c.Args[1] + "\n"}, nil
	})
	who := ""
	te.run.on("who", func(Cmd) (Result, error) { return Result{Stdout: who}, nil })
	created := testStart.Add(-30 * time.Second)
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: created,
		Secrets: map[string]string{"token": fakeToken}})
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "7")
	deletes := 0
	te.web.route("DELETE https://api.hetzner.cloud/v1/servers/7", func(*http.Request) (int, string) { deletes++; return 200, "{}" })

	w := newWatcher(te.Env)
	busy, idle := 0, 0
	// step runs the loop for some minutes: 4 samples per minute.
	step := func(mins int, cpuShare float64) {
		for i := 0; i < mins*4; i++ {
			busy += int(1500 * cpuShare)
			idle += int(1500 * (1 - cpuShare))
			te.setCPU(busy, idle)
			w.tick()
			te.clock.Add(15 * time.Second)
		}
	}

	// Minute 0 to 9: the boot grace keeps the server.
	step(9, 0.02)
	st := te.Status()
	if !st.Idle.Active || len(st.Idle.Reasons) != 1 || st.Idle.Reasons[0].Kind != agentapi.ReasonBoot {
		t.Fatalf("after 9 min: %+v", st.Idle)
	}
	// Minute 9 to 20: somebody is logged in.
	who = "robin    pts/0        2026-12-16 12:09 (100.64.0.7)\n"
	step(11, 0.02)
	st = te.Status()
	if !st.Idle.Active || st.Idle.Reasons[0].Kind != agentapi.ReasonSSH || st.Idle.Summary != "Someone is logged in over SSH." {
		t.Fatalf("with a login: %+v", st.Idle)
	}
	if st.System.SSHSessions != 1 || st.System.CPUs != 2 || st.System.MemTotalMB != 8000 || st.System.MemUsedMB != 2000 || st.System.HomeTotalGB != 10 || st.System.HomeUsedGB != 1 {
		t.Errorf("system = %+v", st.System)
	}
	// Minute 20 to 30: nobody is there, but a build keeps the processors
	// busy.
	who = ""
	step(10, 0.60)
	st = te.Status()
	if !st.Idle.Active || st.Idle.Reasons[0].Kind != agentapi.ReasonCPU {
		t.Fatalf("with a busy CPU: %+v", st.Idle)
	}
	if st.System.CPUPercent < 59 || st.System.CPUPercent > 61 {
		t.Errorf("CPU = %v", st.System.CPUPercent)
	}
	// Minute 30 on: all quiet. The 5 minute average needs 5 minutes to
	// fall below the limit, so the idle time starts at about minute 35.
	step(10, 0.02)
	st = te.Status()
	if st.Idle.Active {
		t.Fatalf("still active at minute 40: %+v", st.Idle)
	}
	last := st.Idle.LastActive.Sub(created).Minutes()
	if last < 33 || last > 36 {
		t.Errorf("last active at minute %.1f, want about 35", last)
	}
	// Idle 30 minutes are over at about minute 65. That is in the second
	// paid hour, whose window opens at minute 111.
	if st.Idle.StopAt == nil || !st.Idle.StopAt.Equal(created.Add(111*time.Minute)) {
		t.Errorf("StopAt = %v, want minute 111", st.Idle.StopAt)
	}
	if !strings.Contains(st.Idle.Summary, "if it stays idle") {
		t.Errorf("summary = %q", st.Idle.Summary)
	}
	if st.Billing.Cost != 0.006 || st.Billing.PaidUntil == nil || !st.Billing.PaidUntil.Equal(created.Add(time.Hour)) {
		t.Errorf("billing = %+v", st.Billing)
	}

	// Up to minute 110 nothing happens.
	step(70, 0.02)
	if deletes != 0 {
		t.Fatalf("deleted at minute %v", te.clock.Now().Sub(created).Minutes())
	}
	if len(te.Status().History) != maxSamples {
		t.Errorf("history has %d samples, want %d", len(te.Status().History), maxSamples)
	}
	// In minute 111 the server stops and deletes itself.
	step(2, 0.02)
	if deletes != 1 {
		t.Fatalf("deletes = %d at minute %.1f", deletes, te.clock.Now().Sub(created).Minutes())
	}
	recs, _ := te.readSessions()
	if len(recs) != 1 || recs[0].BilledSeconds != 7200 || !strings.HasPrefix(recs[0].Reason, "idle ") {
		t.Errorf("sessions = %+v", recs)
	}
	// The loop goes on until the cloud takes the server away, and it does
	// not stop a second time.
	step(5, 0.02)
	if deletes != 1 || len(te.run.called("umount /home")) != 1 {
		t.Errorf("deletes = %d, unmounts = %d", deletes, len(te.run.called("umount /home")))
	}
	// 10 minutes after an accepted delete the server is still there: ask
	// again.
	step(7, 0.02)
	if deletes != 2 {
		t.Errorf("deletes = %d, want a second try", deletes)
	}
}

func TestWatchUnarmed(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Unix()))
	w := newWatcher(te.Env)
	for i := 0; i < 40*4; i++ {
		w.tick()
		te.clock.Add(15 * time.Second)
	}
	st := te.Status()
	if st.Armed || !st.Idle.Active || st.Idle.StopAt != nil {
		t.Errorf("unarmed: %+v", st.Idle)
	}
	if len(st.Idle.Reasons) != 1 || st.Idle.Reasons[0].Kind != agentapi.ReasonUnarmed {
		t.Errorf("reasons = %+v", st.Idle.Reasons)
	}
	// More than 30 minutes without the Arm document is a problem to
	// report, not a reason to delete.
	if len(st.Problems) != 1 || !strings.Contains(st.Problems[0], "has not armed") {
		t.Errorf("problems = %q", st.Problems)
	}
	if len(te.run.called("umount")) != 0 || len(te.web.requests) != 0 {
		t.Error("an unarmed server stopped")
	}
}

func TestWatchDryRunAndTuning(t *testing.T) {
	te := runningServer(t, "gcp")
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Unix()))
	te.write(tuningFile, "# test\nSALVO_BOOT_GRACE=30s\nSALVO_EVAL_EVERY=10s\nSALVO_SAMPLE_EVERY=5s\nSALVO_DRY_RUN=1\n")
	tun := te.tuning()
	if tun.BootGrace != 30*time.Second || tun.EvalEvery != 10*time.Second || tun.SampleEvery != 5*time.Second || !tun.DryRun {
		t.Fatalf("tuning = %+v", tun)
	}
	// The environment wins over the file.
	te.envs["SALVO_BOOT_GRACE"] = "20s"
	if te.tuning().BootGrace != 20*time.Second {
		t.Error("the environment did not win")
	}
	te.write(agentapi.MachineFile, `{"name":"ci","provider":"gcp","user":"robin","role":"server","idle":{"minutes":1}}`)
	te.arm(agentapi.Arm{Type: "e2", Hourly: 0.1, Currency: "USD", BillingUnit: "second", Created: testStart})
	w := newWatcher(te.Env)
	for i := 0; i < 60; i++ {
		w.tick()
		te.clock.Add(5 * time.Second)
	}
	if !strings.Contains(te.errOut.String(), "dry run: would stop now (idle") {
		t.Errorf("log:\n%s", te.errOut.String())
	}
	if len(te.run.called("umount")) != 0 || len(te.web.requests) != 0 {
		t.Error("a dry run stopped the server")
	}
}

func TestStatusJSON(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.euid = 1000 // any user may ask
	te.write(bootedFile, fmt.Sprintf("%d\n", testStart.Add(-5*time.Minute).Unix()))
	if err := te.printStatus(true); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(te.out.Bytes(), &raw); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, te.out.String())
	}
	for _, key := range []string{"agent_version", "machine", "hostname", "provider", "type", "arch", "now", "booted", "created", "armed",
		"volume_mounted", "volume_new", "idle", "billing", "system", "agents", "network", "tools", "history"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("the status has no %q", key)
		}
	}
	// Lists are lists, never null, so that the app can loop over them.
	for _, key := range []string{"agents", "tools", "history"} {
		if strings.TrimSpace(string(raw[key])) != "[]" {
			t.Errorf("%s = %s, want []", key, raw[key])
		}
	}
	var st agentapi.Status
	if err := json.Unmarshal(te.out.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Machine != "ci" || st.Provider != "hetzner" || !st.VolumeMounted || st.Armed || st.Idle.Reasons == nil || st.Idle.Summary == "" || st.AgentVersion != Version {
		t.Errorf("status = %+v", st)
	}
	// The watch loop does not run on this fake server. That is a problem.
	if !strings.Contains(strings.Join(st.Problems, " "), "watch service does not run") {
		t.Errorf("problems = %q", st.Problems)
	}

	// A keep and a hold show at once, without the watch loop.
	if err := te.Keep("2h"); err != nil {
		t.Fatal(err)
	}
	te.write("/proc/77/stat", procStat(77, "make", "S", 5))
	b, _ := json.Marshal(holdFile{Hold: agentapi.Hold{ID: "h1", Reason: "build", PID: 77, Since: testStart}, StartTicks: 5})
	te.write(holdPath("h1"), string(b))
	st = te.Status()
	if st.Idle.KeepUntil == nil || !st.Idle.KeepUntil.Equal(testStart.Add(2*time.Hour)) || len(st.Idle.Holds) != 1 || st.Idle.Holds[0].ID != "h1" {
		t.Errorf("idle = %+v", st.Idle)
	}

	// The text form.
	te.out.Reset()
	if err := te.printStatus(false); err != nil {
		t.Fatal(err)
	}
	if out := te.out.String(); !strings.HasPrefix(out, "ci  (hetzner)\n") || !strings.Contains(out, "Problem: ") {
		t.Errorf("text:\n%s", out)
	}

	// A server without a machine config still answers with valid JSON.
	os.Remove(te.P(agentapi.MachineFile))
	te.out.Reset()
	if err := te.printStatus(true); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(te.out.Bytes(), &st); err != nil || len(st.Problems) == 0 {
		t.Errorf("no machine config: %v, %q", err, st.Problems)
	}
}

func TestBusyScripts(t *testing.T) {
	te := runningServer(t, "hetzner")
	dir := "/home/robin/.config/salvo/busy.d"
	te.write(dir+"/10-render", "#!/bin/sh\n")
	te.write(dir+"/20-quiet", "#!/bin/sh\n")
	te.write(dir+"/30-idle", "#!/bin/sh\n")
	te.write(dir+"/README", "not a script\n")
	for _, f := range []string{"10-render", "20-quiet", "30-idle"} {
		os.Chmod(te.P(dir+"/"+f), 0o755)
	}
	te.run.on("runuser", func(c Cmd) (Result, error) {
		// Scripts from the home folder never run as root.
		if c.Args[0] != "-u" || c.Args[1] != "robin" {
			t.Errorf("runuser %q", c.Args)
		}
		switch {
		case strings.HasSuffix(c.Args[3], "10-render"):
			return Result{Stdout: "a render job runs\nsecond line\n"}, nil
		case strings.HasSuffix(c.Args[3], "20-quiet"):
			return Result{}, nil
		}
		return Result{Code: 1}, nil
	})
	got := te.busyScripts("robin", userHome("robin"))
	if len(got) != 2 || got[0].Kind != agentapi.ReasonCustom || got[0].Detail != "a render job runs" || got[1].Detail != "the script busy.d/20-quiet says so" {
		t.Errorf("reasons = %+v", got)
	}
	if len(te.run.called("runuser")) != 3 {
		t.Errorf("calls = %q", te.run.calls)
	}
}
