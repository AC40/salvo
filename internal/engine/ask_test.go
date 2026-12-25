package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/fake"
	"github.com/AC40/salvo/internal/remote"
)

// slowCloud answers a question for a server when the test lets it.
type slowCloud struct {
	provider.Provider
	srv  *provider.Server
	err  error
	wait chan struct{}
}

func (c slowCloud) GetServer(context.Context, string, string) (*provider.Server, error) {
	<-c.wait
	return c.srv, c.err
}

func TestAskServer(t *testing.T) {
	old := &provider.Server{ID: "1", PublicIP: "203.0.113.1"}
	next := &provider.Server{ID: "2", PublicIP: "203.0.113.1"}
	again := &provider.Server{ID: "1", PublicIP: "203.0.113.1", Created: time.Now()}
	m := &config.Machine{}
	cases := []struct {
		name  string
		guess *provider.Server
		cloud *provider.Server
		err   error
		asked string
		want  string
	}{
		{"the same server is asked once", old, old, nil, "1", "from 1"},
		{"another server with the same address does not count", old, next, nil, "1 2", "from 2"},
		{"a new server with the ID of the old one does not count", old, again, nil, "1 1", "from 1"},
		{"no server any more", old, nil, provider.ErrNotFound, "1", ""},
		{"nothing remembered", nil, next, nil, "2", "from 2"},
	}
	for _, c := range cases {
		var mu sync.Mutex
		var asked []string
		cloud := slowCloud{srv: c.cloud, err: c.err, wait: make(chan struct{})}
		if c.guess == nil {
			close(cloud.wait)
		}
		known := 0
		_, got, fnErr, err := askServer(context.Background(), cloud, "x", m, c.guess, func(*provider.Server) { known++ }, func(ctx context.Context, srv *provider.Server) (string, error) {
			mu.Lock()
			asked = append(asked, srv.ID)
			first := len(asked) == 1
			mu.Unlock()
			if c.guess != nil && first {
				close(cloud.wait) // The server is asked before the cloud has answered.
				if c.cloud == nil {
					<-ctx.Done() // A server that is gone never answers.
					return "", ctx.Err()
				}
			}
			return "from " + srv.ID, nil
		})
		if !errors.Is(err, c.err) || got != c.want || strings.Join(asked, " ") != c.asked || (known == 1) != (c.err == nil) || fnErr != nil {
			t.Errorf("%s: %q asked %v known %d, %v %v", c.name, got, asked, known, fnErr, err)
		}
	}
}

// runningMachine makes a machine and starts it.
func runningMachine(t *testing.T) (*Engine, context.Context) {
	t.Helper()
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "ci", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	return e, ctx
}

func TestAServerThatWentAwayShowsAsOff(t *testing.T) {
	e, ctx := runningMachine(t)
	// The server deletes itself. This computer still remembers it.
	if err := fake.New(fake.StatePath()).DeleteServer(ctx, provider.ServerName("ci"), ""); err != nil {
		t.Fatal(err)
	}
	if LoadState("ci").Server == nil {
		t.Fatal("the test needs a remembered server")
	}
	var ue *config.UserError
	if err := e.Keep(ctx, "ci", "1h"); !errors.As(err, &ue) || ue.Code != config.CodeOff {
		t.Errorf("keep: %v", err)
	}
	if _, err := e.ToolState(ctx, "ci"); !errors.As(err, &ue) || ue.Code != config.CodeOff {
		t.Errorf("tools: %v", err)
	}
	if v, _ := e.View(ctx, "ci", true); v.State != StateOff || v.Server != nil || v.Status != nil {
		t.Errorf("view: %+v", v)
	}
	if LoadState("ci").Server != nil {
		t.Error("the server is still remembered")
	}
}

// slowBox answers for its status after a while.
type slowBox struct {
	Box
	wait time.Duration
}

func (b slowBox) Status(ctx context.Context) (*agentapi.Status, error) {
	time.Sleep(b.wait)
	return b.Box.Status(ctx)
}

func TestListSoonSaysHowOldItIs(t *testing.T) {
	e, ctx := runningMachine(t)
	real := e.Dial
	wait := 3 * soonGrace
	e.Dial = func(d DialSpec) Box { return slowBox{real(d), wait} }
	time.Sleep(20 * time.Millisecond)

	var early []*MachineView
	views := e.ListSoon(ctx, true, func(v []*MachineView) { early = v })
	if len(early) != 1 || early[0].State != StateRunning || early[0].StatusAge < 0.02 {
		t.Fatalf("the early list: %+v", early)
	}
	if len(views) != 1 || views[0].StatusAge != 0 || views[0].Status == nil {
		t.Errorf("the full list: %+v", views[0])
	}
	// A fast server needs no early list.
	wait, early = 0, nil
	if e.ListSoon(ctx, true, func(v []*MachineView) { early = v }); early != nil {
		t.Error("the early list came although the full one was there")
	}
	// Nothing is remembered: "Running." and no made-up status.
	UpdateState("ci", func(l *LocalState) { l.Server, l.Status = nil, nil })
	wait = 3 * soonGrace
	e.ListSoon(ctx, true, func(v []*MachineView) { early = v })
	if len(early) != 1 || early[0].Summary != "Running." || early[0].Status != nil {
		t.Errorf("%+v", early)
	}
}

// silentBox is a server that does not let Salvo in.
type silentBox struct{ Box }

func (silentBox) Status(context.Context) (*agentapi.Status, error) {
	return nil, errors.New("timed out")
}

func TestAQuickViewDoesNotHideASilentServer(t *testing.T) {
	e, ctx := runningMachine(t)
	real := e.Dial
	e.Dial = func(d DialSpec) Box { return silentBox{real(d)} }
	if v, _ := e.View(ctx, "ci", true); v.State != StateUnreachable {
		t.Fatalf("state: %s", v.State)
	}
	if v, _ := e.View(ctx, "ci", false); v.State != StateUnreachable {
		t.Errorf("the quick view says %s %q", v.State, v.Summary)
	}
	e.Dial = real
	if v, _ := e.View(ctx, "ci", true); v.State != StateRunning {
		t.Errorf("it answers again: %s", v.State)
	}
	if v, _ := e.View(ctx, "ci", false); v.State != StateRunning {
		t.Errorf("the quick view after that: %s", v.State)
	}
}

func TestACutOffLookSaysNothing(t *testing.T) {
	e, ctx := runningMachine(t)
	real := e.Dial
	cctx, cancel := context.WithCancel(ctx)
	e.Dial = func(d DialSpec) Box { cancel(); return silentBox{real(d)} }
	_, _ = e.View(cctx, "ci", true)
	if l := LoadState("ci"); !l.Silent.IsZero() {
		t.Error("a look that the user cut off counts as a silent server")
	}
}

// lateWork is a server that is idle at the first question and works at the next.
type lateWork struct {
	Box
	asked *int
}

func (b lateWork) Status(ctx context.Context) (*agentapi.Status, error) {
	st, err := b.Box.Status(ctx)
	if *b.asked++; err == nil && *b.asked > 1 {
		st.Idle.Reasons = []agentapi.Reason{{Kind: agentapi.ReasonHold, Detail: "render"}}
	}
	return st, err
}

type lateCloud struct{ provider.Provider }

func (c lateCloud) GetServer(ctx context.Context, name, location string) (*provider.Server, error) {
	time.Sleep(2 * busyCheckAge)
	return c.Provider.GetServer(ctx, name, location)
}

func TestDownAsksAgainWhenTheCloudIsSlow(t *testing.T) {
	e, ctx := runningMachine(t)
	old := busyCheckAge
	busyCheckAge = 50 * time.Millisecond
	t.Cleanup(func() { busyCheckAge = old })
	real := e.Dial
	asked := 0
	e.Dial = func(d DialSpec) Box { return lateWork{real(d), &asked} }
	e.providers["fake"] = lateCloud{e.providers["fake"]}
	var ue *config.UserError
	if _, err := e.Down(ctx, "ci", DownOptions{}); !errors.As(err, &ue) || ue.Code != config.CodeBusy {
		t.Errorf("down: %v (asked %d times)", err, asked)
	}
}

func TestStatusWithToolsInOneLook(t *testing.T) {
	e, ctx := runningMachine(t)
	v, err := e.ViewWith(ctx, "ci", Look{Deep: true, Tools: true})
	if err != nil || len(v.Status.Tools) == 0 {
		t.Fatalf("%v %+v", err, v)
	}
	if len(LoadState("ci").Status.Tools) != len(v.Status.Tools) {
		t.Error("the tools were not remembered")
	}
	// A plain look carries the last known tools over.
	if v, _ = e.View(ctx, "ci", true); len(v.Status.Tools) == 0 {
		t.Error("the tools are gone after a plain look")
	}
}

func TestALateLookDoesNotUndoAStop(t *testing.T) {
	e, _ := runningMachine(t)
	m := e.Cfg.Machines["ci"]
	began := time.Now()
	srv := LoadState("ci").Server
	UpdateState("ci", func(l *LocalState) { l.Server, l.Status, l.LastDown = nil, nil, time.Now() })
	e.keepLook("ci", m, srv, glance{status: &agentapi.Status{}}, began)
	if l := LoadState("ci"); l.Server != nil || l.Status != nil {
		t.Errorf("%+v", l)
	}
}

func TestLedgerCacheSeesNewSessions(t *testing.T) {
	newTestEngine(t)
	start := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	rec := func(h int) agentapi.SessionRecord {
		return agentapi.SessionRecord{Machine: "ci", Start: start.Add(time.Duration(h) * time.Hour), End: start.Add(time.Duration(h+1) * time.Hour)}
	}
	MergeLedger([]agentapi.SessionRecord{rec(5)})
	first := Ledger()
	first[0].Machine = "changed"
	if n := MergeLedger([]agentapi.SessionRecord{rec(1), rec(5)}); n != 1 {
		t.Errorf("new sessions: %d", n)
	}
	if l := Ledger(); len(l) != 2 || !l[0].Start.Equal(rec(1).Start) || l[1].Machine != "ci" {
		t.Errorf("%+v", l)
	}
	if err := os.Remove(filepath.Join(config.StateDir(), "ledger.jsonl")); err != nil {
		t.Fatal(err)
	}
	if l := Ledger(); l != nil {
		t.Errorf("the file is gone: %+v", l)
	}
}

func TestLightLookNeedsNoPauseTheSecondTime(t *testing.T) {
	newTestEngine(t)
	// A stand-in for ssh: it keeps the script and answers like the server.
	dir := t.TempDir()
	answer := filepath.Join(dir, "answer")
	script := "#!/bin/sh\ncat >" + dir + "/script\ncat " + answer + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	look := func(uptime, cpu1, cpu2 string) (float64, string) {
		text := "uptime=" + uptime + "\ncpu1=cpu " + cpu1 + "\n"
		if cpu2 != "" {
			text += "cpu2=cpu " + cpu2 + "\n"
		}
		if err := os.WriteFile(answer, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := (&sshBox{t: remote.Target{Host: "pi", User: "robin"}, light: true, machine: "pi"}).Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		sent, _ := os.ReadFile(filepath.Join(dir, "script"))
		return st.System.CPUPercent, string(sent)
	}
	if cpu, sent := look("1000", "100 0 0 900", "150 0 0 950"); cpu != 50 || !strings.Contains(sent, "sleep") {
		t.Errorf("the first look: %v", cpu)
	}
	age := func(d time.Duration) {
		at := `{"at":"` + time.Now().Add(-d).Format(time.RFC3339Nano) + `","uptime":1000,"line":"cpu 150 0 0 950"}`
		if err := os.WriteFile(cpuFile("pi"), []byte(at), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	age(10 * time.Second)
	if cpu, sent := look("1010", "160 0 0 980", ""); cpu != 25 || strings.Contains(sent, "sleep") {
		t.Errorf("the second look: %v %v", cpu, strings.Contains(sent, "sleep"))
	}
	age(10 * time.Second)
	if cpu, _ := look("5", "30 0 0 70", ""); cpu != 30 {
		t.Errorf("after a restart the use since the start counts: %v", cpu)
	}
	age(time.Hour)
	if _, sent := look("5000", "100 0 0 900", "150 0 0 950"); !strings.Contains(sent, "sleep") {
		t.Error("an old reading says nothing about now")
	}
}

func TestNoEarlyQuestionWithoutAProvenKey(t *testing.T) {
	e, _ := runningMachine(t)
	m := *e.Cfg.Machines["ci"]
	if e.remembered("ci", &m, provider.Fake) == nil {
		t.Fatal("the test needs a remembered server")
	}
	UpdateState("ci", func(l *LocalState) { l.HostProof = "" })
	if e.remembered("ci", &m, provider.Hetzner) != nil {
		t.Error("it would ask a server without a pinned key")
	}
	if err := pinHostKey("ci", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
		t.Fatal(err)
	}
	if e.remembered("ci", &m, provider.Hetzner) == nil {
		t.Error("with the pinned key it may ask")
	}
	b := e.dialDefault(DialSpec{Kind: provider.Hetzner, Machine: "ci", Server: LoadState("ci").Server})
	if args := strings.Join(b.Target().Args(false), " "); !strings.Contains(args, "StrictHostKeyChecking=yes") {
		t.Errorf("args: %s", args)
	}
	UpdateState("ci", func(l *LocalState) { l.HostProof = "open" })
	if e.remembered("ci", &m, provider.Hetzner) != nil {
		t.Error("the key of a first contact was not proven yet")
	}
	UpdateState("ci", func(l *LocalState) { l.HostProof = "" })
	m.New = true
	if e.remembered("ci", &m, provider.Hetzner) != nil {
		t.Error("a server of that name is somebody else's")
	}
}

func TestAServerOfSomebodyElseIsNeverAsked(t *testing.T) {
	e, ctx := runningMachine(t)
	e.Cfg.Machines["ci"].New = true
	e.Dial = func(DialSpec) Box { t.Error("it connected"); return nil }
	if v, err := e.ViewWith(ctx, "ci", Look{Deep: true, Tools: true}); err != nil || v.State != StateOff {
		t.Errorf("%+v %v", v, err)
	}
	if err := e.Keep(ctx, "ci", "1h"); err == nil {
		t.Error("keep went through")
	}
	if _, err := e.ToolState(ctx, "ci"); err == nil {
		t.Error("tools went through")
	}
}
