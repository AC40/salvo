package agent

// Tests for what must hold when somebody on the server is not friendly, and
// when a start or a stop was cut off.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// within fails the test when fn does not end: a watch loop that hangs never
// deletes its server.
func within(t *testing.T, d time.Duration, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("it hangs")
	}
}

func TestUserFilesCannotBlockOrFillTheAgent(t *testing.T) {
	te := newTestEnv(t)
	if err := te.makeRunDirs(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(te.P(runKeepFile), 0o644); err != nil {
		t.Skip("no named pipes here")
	}
	_ = syscall.Mkfifo(te.P(agentapi.HoldsDir+"/a.json"), 0o644)
	_ = os.Symlink("/dev/zero", te.P(agentapi.HoldsDir+"/b.json"))
	te.write("/etc/secret", "2099-01-01T00:00:00Z")
	within(t, 5*time.Second, func() {
		if te.keepUntil() != nil || len(te.readHolds()) != 0 {
			t.Error("a file that is no plain file counted")
		}
	})
	os.Remove(te.P(runKeepFile))
	_ = os.Symlink(te.P("/etc/secret"), te.P(runKeepFile))
	if te.keepUntil() != nil {
		t.Error("a link counted as the keep file")
	}
	os.Remove(te.P(runKeepFile))
	te.write(runKeepFile, testStart.Add(time.Hour).Format(time.RFC3339))
	if te.keepUntil() == nil {
		t.Error("the plain file does not count any more")
	}
	for i := 0; i < maxHolds+50; i++ {
		te.write(fmt.Sprintf("%s/h%d.json", agentapi.HoldsDir, i), fmt.Sprintf(`{"id":"h%d","pid":1}`, i))
	}
	if n := len(te.readHolds()); n != maxHolds {
		t.Errorf("%d holds", n)
	}
}

func TestWriteFileSetsTheMode(t *testing.T) {
	te := newTestEnv(t)
	if err := te.writeFile("/x/secret", []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(te.P("/x/secret")); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
}

// A script of the user that hangs or never stops writing ends with its time,
// together with its children.
func TestRunnerEndsChildrenAndLimitsOutput(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "alive")
	within(t, 20*time.Second, func() {
		_, err := execRunner{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", `sh -c 'sleep 0.7; touch "$0"' "$1"; :`, "x", mark}, Timeout: 300 * time.Millisecond})
		if err == nil {
			t.Error("no error at the end of the time")
		}
	})
	time.Sleep(time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Error("the child of the script went on")
	}
	res, _ := execRunner{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "head -c 9000000 /dev/zero"}, Timeout: 20 * time.Second})
	if len(res.Stdout) != maxOutput {
		t.Errorf("kept %d bytes", len(res.Stdout))
	}
}

func TestStateOfAnExistingServerIsPrivate(t *testing.T) {
	te := existingServer(t)
	te.write(agentapi.MachineFile, existingDoc)
	te.makeExistingRunDirs(&agentapi.Machine{User: "first.last"})
	newWatcher(te.Env).tick()
	info, err := os.Stat(te.P(stateFile))
	if err != nil || info.Mode().Perm() != 0o600 || te.chowns[stateFile] != [2]int{1001, 1002} {
		t.Errorf("state.json: %v %v, owner %v", info, err, te.chowns[stateFile])
	}
}

func TestHostProof(t *testing.T) {
	doc := strings.Replace(serverMachine(), `{"name"`, `{"host_proof":"n0nce","name"`, 1)
	te := prepareEnv(t, doc)
	te.write(testDevice, string(make([]byte, 4<<20)))
	te.run.on("blkid", func(Cmd) (Result, error) { return Result{Code: 2}, nil })
	if err := te.Prepare(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(te.read(agentapi.MachineFile), "n0nce") {
		t.Error("the number is in a file that everybody on the server can read")
	}
	if code := te.Run("salvo-agent", []string{"host-proof"}); code != 0 {
		t.Fatalf("host-proof: %s", te.errOut)
	}
	if got, want := strings.TrimSpace(te.out.String()), agentapi.HostProof("n0nce", "ssh-ed25519 HOSTKEY"); !strings.HasSuffix(got, want) {
		t.Errorf("proof %q, want %q", got, want)
	}
	te.euid = 1000
	if code := te.Run("salvo-agent", []string{"host-proof"}); code == 0 {
		t.Error("only root may ask for the proof")
	}
}

func TestMetadataGuard(t *testing.T) {
	for cloud, want := range map[string]int{"azure": 2, "gcp": 2, "hetzner": 0} {
		te := newTestEnv(t)
		te.run.on("iptables", func(c Cmd) (Result, error) {
			if strings.Contains(strings.Join(c.Args, " "), " -C ") {
				return Result{Code: 1}, nil
			}
			return Result{}, nil
		})
		te.guardMetadata(&agentapi.Machine{Provider: cloud})
		rules := 0
		for _, c := range te.run.called("iptables") {
			if !strings.Contains(c, " -I ") {
				continue
			}
			rules++
			if !strings.Contains(c, "-d 169.254.169.254/32 -p tcp --dport 80") {
				t.Errorf("rule: %s", c)
			}
			if strings.Contains(c, "OUTPUT") && !strings.Contains(c, "! --uid-owner 0") {
				t.Errorf("root must reach the service, or the server cannot delete itself: %s", c)
			}
		}
		if rules != want {
			t.Errorf("%s: %d rules, want %d: %v", cloud, rules, want, te.run.calls)
		}
	}
	// A second run at the same boot adds nothing.
	te := newTestEnv(t)
	te.guardMetadata(&agentapi.Machine{Provider: "azure"})
	if n := len(te.run.called("iptables -w 10 -t filter -I")) + len(te.run.called("iptables -w 10 -t raw -I")); n != 0 {
		t.Errorf("%d rules twice", n)
	}
}

// A server whose start was cut off is never armed. When it may delete itself
// with an identity of its cloud, it does so after some quiet hours.
func TestAnUnarmedServerDoesNotRunForGood(t *testing.T) {
	now := testStart
	in := DecideInput{Now: now, Booted: now.Add(-9 * time.Hour), BootGrace: 10 * time.Minute, CanDelete: true, QuietSince: now.Add(-3 * time.Hour)}
	if d := Decide(in); !d.Stop || d.StopReason != "never armed" {
		t.Errorf("quiet for 3 hours: %+v", d)
	}
	for name, change := range map[string]func(*DecideInput){
		"quiet for one hour": func(i *DecideInput) { i.QuietSince = now.Add(-time.Hour) },
		"somebody works":     func(i *DecideInput) { i.Observed = []agentapi.Reason{{Kind: agentapi.ReasonAgent}} },
		"a keep":             func(i *DecideInput) { u := now.Add(time.Hour); i.KeepUntil = &u },
		"always on":          func(i *DecideInput) { i.Policy.Never = true },
		"a long idle time":   func(i *DecideInput) { i.Policy.Minutes = 300 },
		"no right to delete": func(i *DecideInput) { i.CanDelete = false },
		"not Salvo's":        func(i *DecideInput) { i.Existing = true },
		"first look":         func(i *DecideInput) { i.QuietSince = time.Time{} },
	} {
		c := in
		change(&c)
		if d := Decide(c); d.Stop {
			t.Errorf("%s: it stopped", name)
		}
	}
	busy := in
	busy.Observed = []agentapi.Reason{{Kind: agentapi.ReasonSSH}}
	if d := Decide(busy); !d.QuietSince.IsZero() {
		t.Error("work must start the quiet time again")
	}
}

// A stop whose process died half way leaves a server that does nothing and
// costs the full price.
func TestAnInterruptedStopGoesOn(t *testing.T) {
	te := runningServer(t, "hetzner")
	te.arm(agentapi.Arm{Type: "cx23", Hourly: 0.006, Currency: "EUR", BillingUnit: "hour", Created: testStart.Add(-time.Hour),
		Secrets: map[string]string{"token": fakeToken}})
	te.web.text("GET http://169.254.169.254/hetzner/v1/metadata/instance-id", 200, "7")
	deletes := 0
	te.web.route("DELETE https://api.hetzner.cloud/v1/servers/7", func(*http.Request) (int, string) { deletes++; return 200, "{}" })
	st := stopState{Phase: phaseRunning, Reason: "salvo down", Started: testStart, Updated: testStart, NoDelete: true, PID: 777}
	data, _ := json.Marshal(st)
	te.write(stopFile, string(data))
	te.write("/proc/777/stat", procStat(777, "salvo-agent", "S", 5))
	w := newWatcher(te.Env)

	te.clock.Add(5 * time.Minute)
	w.afterStop(st, te.Now())
	if deletes != 0 {
		t.Fatal("the stop still runs, and the watch cut in")
	}
	if err := os.RemoveAll(te.P("/proc/777")); err != nil {
		t.Fatal(err)
	}
	w.afterStop(st, te.Now())
	if deletes != 1 {
		t.Errorf("deletes = %d, want 1\n%s", deletes, te.errOut)
	}
}
