package agent

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

const existingDoc = `{"name":"desk","provider":"gcp","location":"europe-west3-b","user":"first.last","role":"existing","type":"n4d-standard-8","tools":["claude"]}`

func existingServer(t *testing.T) *testEnv {
	t.Helper()
	te := newTestEnv(t)
	te.write("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nfirst.last:x:1001:1002::/home/first.last:/usr/bin/zsh\n")
	te.write("/proc/mounts", "/dev/sda1 / ext4 rw 0 0\n")
	return te
}

func TestAttachWatchesOnly(t *testing.T) {
	te := existingServer(t)
	te.Stdin = strings.NewReader(existingDoc)
	if code := te.Run("salvo-agent", []string{"attach"}); code != 0 {
		t.Fatalf("attach: %d: %s", code, te.errOut)
	}
	m, err := te.loadMachine()
	if err != nil {
		t.Fatal(err)
	}
	if !m.Existing() || m.Home != "/home/first.last" || !m.Idle.Never {
		t.Errorf("machine: %+v", m)
	}
	unit := te.read(unitDir + "/" + watchUnit)
	if strings.Contains(unit, "salvo-prepare") {
		t.Error("the watch unit of an existing server must not need prepare")
	}
	for _, f := range []string{unitDir + "/" + prepareUnit, sshdConfig, sudoersFile} {
		if te.exists(f) {
			t.Errorf("attach wrote %s; it must leave the server's own setup alone", f)
		}
	}
	if te.chowns[agentapi.HoldsDir] != [2]int{1001, 1002} {
		t.Errorf("the holds folder must belong to the user: %v", te.chowns)
	}
	if info, err := os.Stat(te.P(agentapi.HoldsDir)); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("other people in the user's group must not write holds: %v %v", info, err)
	}
	if len(te.run.called("systemctl restart salvo-agent.service")) != 1 {
		t.Errorf("the watch must start: %v", te.run.calls)
	}

	// It never stops this server.
	if code := te.Run("salvo", []string{"down"}); code == 0 {
		t.Error("down must refuse on an existing server")
	}
	if !strings.Contains(te.errOut.String(), "never stops it") {
		t.Errorf("refusal: %q", te.errOut)
	}
}

func TestAttachRefusesASalvoServer(t *testing.T) {
	te := existingServer(t)
	te.write(agentapi.MachineFile, `{"name":"ci","user":"robin","role":"server"}`)
	te.Stdin = strings.NewReader(existingDoc)
	if code := te.Run("salvo-agent", []string{"attach"}); code == 0 {
		t.Fatal("attach must not turn a Salvo server into a watched one: it would stop deleting itself")
	}
}

func TestExistingStatusAndDecide(t *testing.T) {
	te := existingServer(t)
	te.write(agentapi.MachineFile, existingDoc)
	te.run.on("df", func(c Cmd) (Result, error) {
		return Result{Stdout: "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/root 202050000 4194304 197855696 3% /\n"}, nil
	})
	// Long after the boot, and idle for an hour: still no stop.
	te.write(bootedFile, "1797000000\n")
	s := te.Status()
	if !s.VolumeMounted || s.Idle.StopAt != nil || s.Type != "n4d-standard-8" {
		t.Errorf("status: mounted %v, stop %v, type %q", s.VolumeMounted, s.Idle.StopAt, s.Type)
	}
	for _, r := range s.Idle.Reasons {
		if r.Kind == agentapi.ReasonUnarmed {
			t.Error("an existing server is never armed, and must not say so")
		}
	}
	if !strings.Contains(s.Idle.Summary, "never stops it") {
		t.Errorf("summary: %q", s.Idle.Summary)
	}
	if s.System.HomeTotalGB < 190 {
		t.Errorf("home size from df of the home folder: %v", s.System.HomeTotalGB)
	}

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	d := Decide(DecideInput{Now: now, Existing: true, Policy: agentapi.IdlePolicy{Never: true}, LastActive: now.Add(-5 * time.Hour)})
	if d.Stop || d.Active {
		t.Errorf("decide: %+v", d)
	}
}

func TestDetachRemovesEverything(t *testing.T) {
	te := existingServer(t)
	te.Stdin = strings.NewReader(existingDoc)
	if code := te.Run("salvo-agent", []string{"attach"}); code != 0 {
		t.Fatalf("attach: %s", te.errOut)
	}
	te.write(agentapi.AgentPath, "bin")
	if err := os.Symlink(agentapi.AgentPath, te.P(friendlyBin)); err != nil {
		t.Fatal(err)
	}
	if code := te.Run("salvo-agent", []string{"detach"}); code != 0 {
		t.Fatalf("detach: %s", te.errOut)
	}
	for _, f := range []string{agentapi.MachineFile, unitDir + "/" + watchUnit, agentapi.AgentPath, friendlyBin} {
		if _, err := os.Lstat(te.P(f)); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
}
