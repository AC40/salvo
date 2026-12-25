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
	"github.com/AC40/salvo/internal/secrets"
)

// newTestEngine makes an engine on the fake cloud, with all files in a
// temporary folder.
func newTestEngine(t *testing.T) (*Engine, *[]Event) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("SALVO_CONFIG_DIR", filepath.Join(dir, "config"))
	t.Setenv("SALVO_STATE_DIR", filepath.Join(dir, "state"))
	t.Setenv("SALVO_SECRETS_FILE", filepath.Join(dir, "config", "secrets.json"))
	t.Setenv("SALVO_FAKE_STATE", filepath.Join(dir, "cloud.json"))
	t.Setenv("SALVO_FAKE_DELAY", "0")
	t.Setenv("HOME", dir)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	e := New(cfg, secrets.Open(config.Dir()), "test")
	var mu sync.Mutex
	events := &[]Event{}
	e.Report = func(ev Event) {
		mu.Lock()
		*events = append(*events, ev)
		mu.Unlock()
	}
	if _, err := e.Connect(context.Background(), "fake", provider.Fake, provider.Credentials{}, ""); err != nil {
		t.Fatal(err)
	}
	return e, events
}

func steps(events []Event, kind string) []string {
	var out []string
	for _, ev := range events {
		if ev.Kind == kind {
			out = append(out, ev.Step)
		}
	}
	return out
}

func has(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestUpDownCycle(t *testing.T) {
	e, events := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}

	// The first start does not wait for an image. The tools install on the
	// server, and the image is built by another process.
	var detached [][]string
	e.Detach = func(args ...string) error { detached = append(detached, args); return nil }
	res, err := e.Up(ctx, "ci", UpOptions{})
	if err != nil {
		t.Fatalf("first up: %v", err)
	}
	done := steps(*events, StepDone)
	for _, want := range []string{"volume", "server", "mount", "arm", "tools"} {
		if !has(done, want) {
			t.Errorf("first up: step %q did not run; ran %v", want, done)
		}
	}
	if has(done, "image.builder") || !has(steps(*events, StepSkip), "image") {
		t.Errorf("first up waited for an image: %v", done)
	}
	if len(steps(*events, Ready)) != 1 {
		t.Error("no ready event")
	}
	if len(detached) != 1 || strings.Join(detached[0], " ") != "bake --auto --provider fake --location demo1 --arch amd64" {
		t.Errorf("detached: %v", detached)
	}
	if res.AlreadyUp || !res.NewVolume || !res.ToolsInstalling || !res.ImageBuilding || !has(res.NeedLogin, "github") {
		t.Errorf("first up: %+v", res)
	}
	v := res.View
	if v.State != StateRunning || v.Type != "demo-8" || v.CPUs != 8 || v.Hourly != 0.025 {
		t.Errorf("first up: view %+v", v)
	}
	if v.Status == nil || !v.Status.Armed {
		t.Errorf("first up: the watchdog is not armed")
	}
	if err := e.WaitTools(ctx, "ci"); err != nil {
		t.Fatal(err)
	}

	// The build in the background, here in this process.
	if err := e.AutoBake(ctx, "fake", "demo1", "amd64"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"image.builder", "image.recipe", "image.capture", "image.cleanup"} {
		if !has(steps(*events, StepDone), want) {
			t.Errorf("the build: step %q did not run", want)
		}
	}
	if len(ImageBuilds()) != 0 {
		t.Errorf("a build that is done still shows: %+v", ImageBuilds())
	}
	inv, _ := fake.New(fake.StatePath()).Inventory(ctx)
	if len(inv.Servers) != 1 || inv.Servers[0].Role != provider.RoleServer {
		t.Fatalf("the cloud holds %d servers: %+v (the builder must be gone)", len(inv.Servers), inv.Servers)
	}
	if len(inv.Images) != 1 || inv.Images[0].Recipe != e.RecipeHash() {
		t.Errorf("images: %+v", inv.Images)
	}

	// A second up finds the machine running and changes nothing.
	*events = nil
	res, err = e.Up(ctx, "ci", UpOptions{})
	if err != nil {
		t.Fatalf("second up: %v", err)
	}
	if !res.AlreadyUp {
		t.Errorf("second up: AlreadyUp is false")
	}
	if done := steps(*events, StepDone); has(done, "server") || has(done, "tools") || has(done, "arm") {
		t.Errorf("second up did work again: %v", done)
	}

	// The list sees it.
	views := e.List(ctx, true)
	if len(views) != 1 || views[0].State != StateRunning || views[0].Status == nil {
		t.Fatalf("list: %+v", views[0])
	}

	// Down deletes the server, keeps the volume and writes the session.
	down, err := e.Down(ctx, "ci", DownOptions{Force: true})
	if err != nil {
		t.Fatalf("down: %v", err)
	}
	if down.WasOff || down.Session == nil || down.Session.BilledSeconds != 3600 || down.Session.Cost != 0.025 {
		t.Errorf("down: %+v session %+v", down, down.Session)
	}
	inv, _ = fake.New(fake.StatePath()).Inventory(ctx)
	if len(inv.Servers) != 0 || len(inv.Volumes) != 1 || inv.Volumes[0].Attached != "" {
		t.Errorf("after down: %d servers, volumes %+v", len(inv.Servers), inv.Volumes)
	}
	if l := Ledger(); len(l) != 1 || l[0].Machine != "ci" {
		t.Errorf("ledger: %+v", l)
	}
	if v, _ := e.View(ctx, "ci", true); v.State != StateOff || v.LastSession == nil {
		t.Errorf("view after down: %+v", v)
	}

	// Down again is not an error.
	if down, err = e.Down(ctx, "ci", DownOptions{}); err != nil || !down.WasOff {
		t.Errorf("second down: %+v %v", down, err)
	}

	// The next start reuses the image and the volume, and installs no tools.
	*events = nil
	res, err = e.Up(ctx, "ci", UpOptions{Size: "l"})
	if err != nil {
		t.Fatalf("third up: %v", err)
	}
	done = steps(*events, StepDone)
	if has(done, "image.recipe") || has(done, "tools") || res.NewVolume {
		t.Errorf("third up repeated first-time work: %v", done)
	}
	if res.View.Type != "demo-16" {
		t.Errorf("--size l picked %s", res.View.Type)
	}
	if len(detached) != 1 || res.View.Status.Bare {
		t.Errorf("third up did not use the image: %v", detached)
	}
}

// A build that fails is visible, waits, and is tried again. A process that is
// gone counts as a failure.
func TestAutoBakeFailsAndTriesAgain(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	started := 0
	e.Detach = func(...string) error { started++; return nil }
	soldOut := func(types ...string) {
		_ = fake.New(fake.StatePath()).Update(func(w *fake.World) error { w.FailCreate = types; return nil })
	}
	soldOut("demo-2", "demo-4", "demo-8", "demo-16", "demo-32", "demo-d8", "demo-d16")
	if e.AutoBake(ctx, "fake", "demo1", "amd64") == nil {
		t.Fatal("the build worked without a server")
	}
	b := ImageBuilds()
	if len(b) != 1 || b[0].State != BuildFailed || b[0].Tries != 1 || b[0].Error == "" || b[0].NextTry == nil {
		t.Fatalf("builds: %+v", b)
	}
	if line := b[0].Line(time.Now()); !strings.Contains(line, "did not build") || !strings.Contains(line, "tries again") {
		t.Errorf("line: %s", line)
	}
	found := false
	for _, f := range e.Doctor(ctx) {
		found = found || (f.Level == "warn" && strings.Contains(f.Title, "system image"))
	}
	if !found {
		t.Error("salvo doctor does not show the failed build")
	}
	// Not before its time.
	if e.RetryBuilds(); started != 0 {
		t.Error("it did not wait")
	}
	now := time.Now().Add(3 * time.Minute)
	e.Now = func() time.Time { return now }
	if e.RetryBuilds(); started != 1 {
		t.Errorf("started %d builds after the wait", started)
	}
	soldOut()
	if err := e.AutoBake(ctx, "fake", "demo1", "amd64"); err != nil || len(ImageBuilds()) != 0 {
		t.Errorf("the second try: %v %+v", err, ImageBuilds())
	}

	(&ImageBuild{Account: "fake", Arch: "amd64", State: BuildRunning, PID: 1 << 30, Updated: now}).save()
	if b := ImageBuilds(); len(b) != 1 || b[0].State != BuildFailed || !strings.Contains(b[0].Error, "cut off") {
		t.Errorf("a dead build: %+v", b)
	}
}

// The computer went off between the create call and the first login. The server
// is there, without an agent. Nobody may take it for ready, the next start goes
// on with it, and a stop deletes it at once.
func TestAStartThatWasCutOff(t *testing.T) {
	ctx := context.Background()
	// "pending" is a crash while the cloud still made the server.
	for _, next := range []string{"up", "down", "pending"} {
		t.Run(next, func(t *testing.T) {
			e, events := newTestEngine(t)
			if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s"}); err != nil {
				t.Fatal(err)
			}
			real := e.Dial
			gone := true
			e.Dial = func(d DialSpec) Box { return cutBox{real(d), &gone} }
			cctx, cancel := context.WithCancel(ctx)
			e.Report = func(ev Event) {
				if ev.Step == "server" && ev.Kind == StepDone {
					cancel()
					// This process dies here, so there is no rollback.
					panic("gone")
				}
			}
			func() {
				defer func() { _ = recover() }()
				_, _ = e.Up(cctx, "dev", UpOptions{})
			}()
			e.Report = func(ev Event) { *events = append(*events, ev) }
			srv, err := fake.New(fake.StatePath()).GetServer(ctx, provider.ServerName("dev"), "")
			if err != nil {
				t.Fatal(err)
			}
			UpdateState("dev", func(st *LocalState) { st.Op, st.Server, st.Bootstrap = nil, srv, srv.ID })
			if next == "pending" {
				UpdateState("dev", func(st *LocalState) {
					st.Server, st.Bootstrap, st.BootstrapAt = nil, bootstrapPending, srv.Created.Add(-time.Second)
				})
			}

			for _, deep := range []bool{true, false} {
				v, err := e.View(ctx, "dev", deep)
				if err != nil || v.State != StateUnreachable || !v.CutOff || !strings.Contains(v.Hint, "salvo up dev") {
					t.Errorf("deep %v: %s, cut off %v, %q, %v", deep, v.State, v.CutOff, v.Summary, err)
				}
			}
			gone = next == "down"
			if next == "down" {
				if res, err := e.Down(ctx, "dev", DownOptions{}); err != nil || res.WasOff {
					t.Fatalf("down: %+v %v", res, err)
				}
				if LoadState("dev").Bootstrap != "" || has(steps(*events, StepDone), "stop") {
					t.Error("the stop did not see that the server was never ready")
				}
				return
			}
			res, err := e.Up(ctx, "dev", UpOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !res.AlreadyUp || !res.View.Status.Armed || !res.ToolsInstalling || LoadState("dev").Bootstrap != "" {
				t.Errorf("up: %+v", res)
			}
			if inv, _ := fake.New(fake.StatePath()).Inventory(ctx); len(inv.Servers) != 1 {
				t.Errorf("servers: %+v", inv.Servers)
			}
		})
	}
}

// The marker of a start that failed here says nothing about a server that
// another computer made later. That one gets a clean stop.
func TestAnOldMarkerDoesNotSkipTheCleanStop(t *testing.T) {
	ctx := context.Background()
	for _, marker := range []string{"srv-gone", bootstrapPending} {
		e, events := newTestEngine(t)
		if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
			t.Fatal(err)
		}
		UpdateState("dev", func(st *LocalState) { st.Bootstrap, st.BootstrapAt = marker, time.Now().Add(-time.Hour) })
		if _, err := e.Down(ctx, "dev", DownOptions{}); err != nil {
			t.Fatal(err)
		}
		if !has(steps(*events, StepDone), "stop") {
			t.Errorf("%s: the server was deleted without a clean stop", marker)
		}
	}
}

// The user built the image after a failure in the background. Salvo must not
// report the old failure, and must not pay for a second build.
func TestAutoBakeStopsWhenTheImageIsThere(t *testing.T) {
	e, events := newTestEngine(t)
	ctx := context.Background()
	failed := func() {
		(&ImageBuild{Account: "fake", Arch: "amd64", State: BuildFailed, Error: "x", Updated: time.Now()}).save()
	}
	failed()
	if _, err := e.Bake(ctx, "fake", "", ""); err != nil || len(ImageBuilds()) != 0 {
		t.Fatalf("%v, still listed: %+v", err, ImageBuilds())
	}
	failed()
	*events = nil
	if err := e.AutoBake(ctx, "fake", "demo1", "amd64"); err != nil || len(ImageBuilds()) != 0 || has(steps(*events, StepDone), "image.builder") {
		t.Errorf("it built again: %v %v", err, steps(*events, StepDone))
	}
	(&ImageBuild{Account: "fake", Arch: "amd64", State: BuildRunning, PID: os.Getpid(), Started: time.Now().Add(-2 * buildLimit)}).save()
	if b := ImageBuilds(); len(b) != 1 || b[0].State != BuildFailed {
		t.Errorf("a build of two hours still runs: %+v", b)
	}
}

// cutBox is a server without an agent, for as long as gone is true.
type cutBox struct {
	Box
	gone *bool
}

func (b cutBox) Status(ctx context.Context) (*agentapi.Status, error) {
	if *b.gone {
		return nil, errors.New("salvo-agent: not found")
	}
	return b.Box.Status(ctx)
}

// A stop while the tools install would leave half of them on the volume.
func TestDownWaitsForTheInstall(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	t.Setenv("SALVO_FAKE_DELAY", "200")
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := e.Down(ctx, "dev", DownOptions{})
	var ue *config.UserError
	if !errors.As(err, &ue) || ue.Code != config.CodeBusy || !strings.Contains(ue.Message, "installing your tools") {
		t.Errorf("down during the install: %v", err)
	}
}

func TestPlanFirst(t *testing.T) {
	e, _ := newTestEngine(t)
	p, err := e.PlanFirst(context.Background(), "fake", "dev", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if p.Size != "m" || p.Type != "demo-8" || p.Hourly != 0.025 || p.Location != "demo1" || p.City != "Helsinki" || p.IdleMinutes != 30 || p.VolumeMonthly <= 0 || p.SoldOut {
		t.Errorf("plan: %+v", p)
	}
	if err := e.NewMachine(p.Name, p.Machine()); err != nil {
		t.Errorf("the plan is not a machine: %v", err)
	}
	if inv, _ := fake.New(fake.StatePath()).Inventory(context.Background()); len(inv.Servers)+len(inv.Volumes) != 0 {
		t.Error("a plan made something")
	}
}

func TestParseOpened(t *testing.T) {
	at := parseOpened("#salvo version\n1.2\n#salvo status\n{\n \"machine\": \"ci\", \"volume_mounted\": true\n}\n#salvo sessions\n[]\n")
	if at.agentVersion != "1.2" || at.status == nil || at.status.Machine != "ci" || !at.status.VolumeMounted || at.statusErr != nil {
		t.Errorf("%+v", at)
	}
	at = parseOpened("#salvo version\n#salvo status\nsh: 1: /usr/local/bin/salvo-agent: not found\n#salvo sessions\n")
	if at.status != nil || at.statusErr == nil || !strings.Contains(at.statusErr.Error(), "not found") {
		t.Errorf("%+v", at)
	}
}

func TestUpFallsBackWhenSoldOut(t *testing.T) {
	e, events := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "m"}); err != nil {
		t.Fatal(err)
	}
	// The offer list says demo-8 has stock, but the create fails.
	if err := fake.New(fake.StatePath()).Update(func(w *fake.World) error {
		w.FailCreate = []string{"demo-8"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.Up(ctx, "ci", UpOptions{})
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	if res.View.Type != "demo-16" {
		t.Errorf("picked %s, want the next type demo-16", res.View.Type)
	}
	logged := false
	for _, ev := range *events {
		if ev.Kind == LogLine && strings.Contains(ev.Detail, "sold out") {
			logged = true
		}
	}
	if !logged {
		t.Error("the fallback was not shown to the user")
	}
}

func TestUpAllSoldOut(t *testing.T) {
	e, _ := newTestEngine(t)
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "xl"}); err != nil {
		t.Fatal(err)
	}
	_ = fake.New(fake.StatePath()).Update(func(w *fake.World) error {
		w.SoldOut = []string{"demo-32", "demo-d16"}
		return nil
	})
	_, err := e.Up(context.Background(), "ci", UpOptions{})
	var ue *config.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "sold out") || ue.Hint == "" {
		t.Fatalf("want a sold-out error with a hint, got %v", err)
	}
	inv, _ := fake.New(fake.StatePath()).Inventory(context.Background())
	if len(inv.Servers) != 0 {
		t.Errorf("a server was left behind: %+v", inv.Servers)
	}
}

// brokenBox is a server whose volume never mounts.
type brokenBox struct{ Box }

func (b brokenBox) Status(ctx context.Context) (*agentapi.Status, error) {
	return &agentapi.Status{VolumeMounted: false, Problems: []string{"no volume attached"}}, nil
}

func TestUpRollsBackWhenTheVolumeDoesNotMount(t *testing.T) {
	e, events := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	real := e.Dial
	e.Dial = func(d DialSpec) Box {
		if d.Builder {
			return real(d)
		}
		return brokenBox{real(d)}
	}
	// Make the wait short: each call jumps over the whole time for the mount.
	base := time.Now()
	calls := 0
	e.Now = func() time.Time { calls++; return base.Add(time.Duration(calls) * 3 * time.Minute) }

	_, err := e.Up(ctx, "ci", UpOptions{})
	if err == nil {
		t.Fatal("up worked with a volume that does not mount")
	}
	if !Reported(err) {
		t.Errorf("the failure was not shown as a step: %v", err)
	}
	if !has(steps(*events, StepDone), "rollback") {
		t.Errorf("no rollback step: %v", steps(*events, StepDone))
	}
	inv, _ := fake.New(fake.StatePath()).Inventory(ctx)
	if len(inv.Servers) != 0 {
		t.Errorf("the server was not deleted after the failure: %+v", inv.Servers)
	}
	if len(inv.Volumes) != 1 || inv.Volumes[0].Attached != "" {
		t.Errorf("the volume must stay and be free: %+v", inv.Volumes)
	}
}

func TestDownRefusesWhileWorking(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "ci", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	real := e.Dial
	e.Dial = func(d DialSpec) Box { return workingBox{real(d)} }
	_, err := e.Down(ctx, "ci", DownOptions{})
	var ue *config.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "is working") || !strings.Contains(ue.Hint, "--force") {
		t.Fatalf("want a refusal that names the work, got %v", err)
	}
	if _, err := e.Down(ctx, "ci", DownOptions{Force: true}); err != nil {
		t.Fatalf("down --force: %v", err)
	}
}

type workingBox struct{ Box }

func (b workingBox) Status(ctx context.Context) (*agentapi.Status, error) {
	st, err := b.Box.Status(ctx)
	if err != nil {
		return nil, err
	}
	st.Idle.Active = true
	st.Idle.Reasons = []agentapi.Reason{{Kind: agentapi.ReasonAgent, Detail: "Claude Code is working in ~/dev/app"}}
	return st, nil
}

func TestRemoveDeletesEverything(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "ci", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Bake(ctx, "fake", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := e.Remove(ctx, "ci"); err != nil {
		t.Fatal(err)
	}
	inv, _ := fake.New(fake.StatePath()).Inventory(ctx)
	if len(inv.Servers) != 0 || len(inv.Volumes) != 0 {
		t.Errorf("left behind: %+v", inv)
	}
	if _, ok := e.Cfg.Machines["ci"]; ok {
		t.Error("the machine is still in the config")
	}
	// The image is shared between machines and stays.
	if len(inv.Images) != 1 {
		t.Errorf("images: %+v", inv.Images)
	}
}

func TestSecondOperationIsRefused(t *testing.T) {
	e, _ := newTestEngine(t)
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	// Another live process (the test runner's parent) holds the machine.
	UpdateState("ci", func(st *LocalState) {
		st.Op = &Op{Kind: "up", PID: os.Getppid(), Title: "Starting the server", Started: time.Now()}
	})
	_, err := e.Up(context.Background(), "ci", UpOptions{})
	var ue *config.UserError
	if !errors.As(err, &ue) || !strings.Contains(ue.Message, "is starting") {
		t.Fatalf("want a refusal, got %v", err)
	}
	// A dead process does not block.
	UpdateState("ci", func(st *LocalState) { st.Op.PID = 1 << 30 })
	if LoadState("ci").Op != nil {
		t.Error("the operation of a dead process still counts")
	}
}

func TestCandidates(t *testing.T) {
	offers := []provider.Offer{
		{Type: "small", Arch: "amd64", CPUs: 2, MemGB: 4, Hourly: 0.01, Available: true},
		{Type: "mid", Arch: "amd64", CPUs: 8, MemGB: 15.6, Hourly: 0.05, Available: true},
		{Type: "mid-arm", Arch: "arm64", CPUs: 8, MemGB: 16, Hourly: 0.03, Available: true},
		{Type: "mid-gone", Arch: "amd64", CPUs: 8, MemGB: 16, Hourly: 0.02, Available: false},
		{Type: "mid-gpu", Arch: "amd64", CPUs: 8, MemGB: 16, Hourly: 0.04, Available: true, GPU: "T4"},
		{Type: "big", Arch: "amd64", CPUs: 16, MemGB: 32, Hourly: 0.09, Available: true, SpotHourly: 0.02},
		{Type: "huge", Arch: "amd64", CPUs: 64, MemGB: 256, Hourly: 0.90, Available: true},
		{Type: "Standard_B8ms", Family: "Bms", Arch: "amd64", CPUs: 8, MemGB: 32, Hourly: 0.01, Available: true},
	}
	names := func(o []provider.Offer) string {
		var n []string
		for _, x := range o {
			n = append(n, x.Type)
		}
		return strings.Join(n, ",")
	}
	cases := []struct {
		name string
		kind provider.Kind
		size string
		arch string
		spot bool
		want string
	}{
		{"cheapest that fits, 15.6 GB counts as 16", provider.Hetzner, "m", "amd64", false, "Standard_B8ms,mid"},
		{"no burstable types on Azure", provider.Azure, "m", "amd64", false, "mid,big"},
		{"the next family may cost four times as much", provider.Azure, "8x15", "amd64", false, "mid,big"},
		{"arm", provider.Hetzner, "m", "arm64", false, "mid-arm"},
		{"spot only where a spot price exists", provider.Hetzner, "m", "amd64", true, "big"},
		{"an exact type, even when sold out", provider.Hetzner, "mid-gone", "amd64", false, "mid-gone"},
		{"cpus x gb", provider.Hetzner, "16x32", "amd64", false, "big"},
		{"nothing far above the best price", provider.Azure, "l", "amd64", false, "big"},
	}
	for _, c := range cases {
		got := names(Candidates(c.kind, offers, ParseSize(c.size), c.arch, c.spot))
		if got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestBilled(t *testing.T) {
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	hour := provider.Billing{Unit: provider.BillHour, MinSeconds: 3600}
	sec := provider.Billing{Unit: provider.BillSecond, MinSeconds: 60}
	cases := []struct {
		b        provider.Billing
		dur      time.Duration
		wantSecs int
		wantCost float64
	}{
		{hour, 10 * time.Second, 3600, 0.10},
		{hour, 60 * time.Minute, 3600, 0.10},
		{hour, 61 * time.Minute, 7200, 0.20},
		{sec, 10 * time.Second, 60, 0.10 / 60},
		{sec, 90 * time.Minute, 5400, 0.15},
	}
	for _, c := range cases {
		secs, cost := Billed(c.b, start, start.Add(c.dur), 0.10)
		if secs != c.wantSecs || cost < c.wantCost-1e-9 || cost > c.wantCost+1e-9 {
			t.Errorf("%s for %s: got %d s and %.5f, want %d s and %.5f", c.b.Unit, c.dur, secs, cost, c.wantSecs, c.wantCost)
		}
	}
}

func TestMergeLedgerSkipsTheSameSession(t *testing.T) {
	newTestEngine(t)
	start := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	rec := agentapi.SessionRecord{Machine: "ci", Start: start, End: start.Add(time.Hour), Cost: 0.1}
	if n := MergeLedger([]agentapi.SessionRecord{rec}); n != 1 {
		t.Fatalf("first merge added %d", n)
	}
	// The agent's record of the same session starts some seconds later.
	twin := rec
	twin.Start = start.Add(40 * time.Second)
	other := rec
	other.Machine = "big"
	later := rec
	later.Start = start.Add(2 * time.Hour)
	if n := MergeLedger([]agentapi.SessionRecord{twin, other, later, later}); n != 2 {
		t.Errorf("second merge added %d, want 2 (another machine, and a later session once)", n)
	}
	if l := Ledger(); len(l) != 3 {
		t.Errorf("ledger has %d records", len(l))
	}
}

func TestCost(t *testing.T) {
	e, _ := newTestEngine(t)
	now := e.Now()
	e.Cfg.Settings.TaxPercent = 19
	MergeLedger([]agentapi.SessionRecord{
		{Machine: "ci", Start: now.Add(-50 * time.Hour), End: now.Add(-48 * time.Hour), BilledSeconds: 7200, Hourly: 0.10, Cost: 0.20, Currency: "EUR"},
		{Machine: "ci", Start: now.Add(-5 * time.Hour), End: now.Add(-4 * time.Hour), BilledSeconds: 3600, Hourly: 0.10, Cost: 0.10, Currency: "EUR"},
		{Machine: "old", Start: now.Add(-90 * 24 * time.Hour), End: now.Add(-89 * 24 * time.Hour), BilledSeconds: 86400, Hourly: 1, Cost: 24, Currency: "EUR"},
	})
	sum := e.Cost(30)
	if sum.Sessions != 2 || sum.Currency != "EUR" {
		t.Fatalf("summary: %+v", sum)
	}
	if want := 0.30 * 1.19; sum.Total < want-1e-9 || sum.Total > want+1e-9 {
		t.Errorf("total %.4f, want %.4f", sum.Total, want)
	}
	// Always on: 50 hours at 0.119.
	if want := 50 * 0.119; sum.AlwaysOn < want-0.01 || sum.AlwaysOn > want+0.01 {
		t.Errorf("always on %.3f, want about %.3f", sum.AlwaysOn, want)
	}
	if sum.Saved <= 0 || len(sum.Days) != 30 {
		t.Errorf("saved %.3f, %d days", sum.Saved, len(sum.Days))
	}
}

// A machine that runs now has no ledger record yet. Its cost so far must
// still count, or the month reads € 0.00 while money is spent.
func TestCostCountsTheRunningSession(t *testing.T) {
	e, _ := newTestEngine(t)
	now := e.Now()
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	created := now.Add(-70 * time.Minute)
	UpdateState("ci", func(st *LocalState) {
		st.Server = &provider.Server{ID: "1", Machine: "ci", Type: "cpx42"}
		st.Status = &agentapi.Status{Provider: "fake", Type: "cpx42", Created: created, Now: now,
			Billing: agentapi.Billing{Hourly: 0.1, Currency: "EUR", Unit: "hour", Cost: 0.2}}
		st.StatusAt = now
	})
	sum := e.Cost(30)
	if sum.Sessions != 1 || sum.Currency != "EUR" || sum.Total < 0.2-1e-9 || sum.Total > 0.2+1e-9 {
		t.Fatalf("summary: total %.4f, %d sessions, %q", sum.Total, sum.Sessions, sum.Currency)
	}
	if sum.Month.Total < 0.2-1e-9 || len(sum.Recent) != 1 || sum.Recent[0].Reason != RunningReason {
		t.Errorf("month %.4f, recent %+v", sum.Month.Total, sum.Recent)
	}
	// Once the agent's record of the session is in the ledger, it counts once.
	MergeLedger([]agentapi.SessionRecord{{Machine: "ci", Start: created.Add(30 * time.Second), End: now,
		BilledSeconds: 7200, Hourly: 0.1, Cost: 0.2, Currency: "EUR"}})
	if sum := e.Cost(30); sum.Sessions != 1 || sum.Total > 0.2+1e-9 {
		t.Errorf("counted twice: total %.4f, %d sessions", sum.Total, sum.Sessions)
	}
}

func TestSSHConfig(t *testing.T) {
	e, _ := newTestEngine(t)
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Size: "s", User: "robin"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(config.SSHConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Host ci salvo-ci", "User robin", "HostKeyAlias salvo-ci", "proxy ci"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("ssh config lacks %q:\n%s", want, data)
		}
	}
	// The Include line goes to the top of the user's file and comes out again.
	userCfg := filepath.Join(os.Getenv("HOME"), ".ssh", "config")
	_ = os.MkdirAll(filepath.Dir(userCfg), 0o700)
	_ = os.WriteFile(userCfg, []byte("Host old\n    HostName example.com\n"), 0o600)
	if err := IncludeSSH(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(userCfg)
	if !SSHIncluded() || !strings.HasPrefix(string(got), includeMarker+"\nInclude ") || !strings.Contains(string(got), "Host old") {
		t.Errorf("after include:\n%s", got)
	}
	if err := IncludeSSH(); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(userCfg); string(again) != string(got) {
		t.Error("a second include changed the file")
	}
	if err := ExcludeSSH(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(userCfg); string(got) != "Host old\n    HostName example.com\n" {
		t.Errorf("after exclude:\n%q", got)
	}
}

func TestSetAndValidation(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("Bad Name", config.Machine{Provider: "fake"}); err == nil {
		t.Error("a bad name was accepted")
	}
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", Tools: []string{"claude", "nonsense"}}); err == nil {
		t.Error("an unknown tool was accepted")
	}
	if err := e.NewMachine("ci", config.Machine{Provider: "fake", User: "root"}); err == nil {
		t.Error("the user root was accepted")
	}
	if err := e.NewMachine("ci", config.Machine{Provider: "fake"}); err != nil {
		t.Fatal(err)
	}
	if err := e.NewMachine("ci", config.Machine{Provider: "fake"}); err == nil {
		t.Error("a second machine with the same name was accepted")
	}
	if _, err := e.Set(ctx, "ci", "tools", "+herdr,-codex"); err != nil {
		t.Fatal(err)
	}
	tl := strings.Join(e.Cfg.Machines["ci"].Tools, ",")
	if !strings.Contains(tl, "herdr") || strings.Contains(tl, "codex") || !strings.Contains(tl, "docker") {
		t.Errorf("tools after set: %s", tl)
	}
	if _, err := e.Set(ctx, "ci", "idle", "2"); err == nil {
		t.Error("an idle time of 2 minutes was accepted")
	}
	if _, err := e.Set(ctx, "ci", "location", "demo2"); err != nil {
		t.Errorf("location before the first up: %v", err)
	}
	if _, err := e.Up(ctx, "ci", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Set(ctx, "ci", "location", "demo3"); err == nil {
		t.Error("the location changed after the volume was made")
	}
	if _, err := e.Set(ctx, "ci", "volume_gb", "80"); err == nil {
		t.Error("the volume grew while the machine runs")
	}
	if _, err := e.Down(ctx, "ci", DownOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Set(ctx, "ci", "volume_gb", "80"); err != nil {
		t.Fatal(err)
	}
	v, _ := fake.New(fake.StatePath()).GetVolume(ctx, provider.VolumeName("ci"), "")
	if v.SizeGB != 80 {
		t.Errorf("the volume has %d GB", v.SizeGB)
	}
	// The config on disk is what a new process reads.
	cfg, err := config.Load()
	if err != nil || cfg.Machines["ci"].VolumeGB != 80 {
		t.Errorf("config on disk: %+v %v", cfg.Machines["ci"], err)
	}
}

func TestDoctorFindsALeftoverBuilder(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	_ = fake.New(fake.StatePath()).Update(func(w *fake.World) error {
		w.Servers["salvo-builder-amd64"] = &provider.Server{ID: "srv-99", Name: "salvo-builder-amd64", Role: provider.RoleBuilder,
			Created: time.Now().Add(-3 * time.Hour), Status: provider.ServerRunning, Labels: provider.Labels("", provider.RoleBuilder)}
		w.Volumes["salvo-ghost-home"] = &provider.Volume{ID: "vol-99", Name: "salvo-ghost-home", Machine: "ghost", SizeGB: 40, Location: "demo1"}
		return nil
	})
	var builder, ghost bool
	for _, f := range e.Doctor(ctx) {
		builder = builder || (f.Level == "fail" && strings.Contains(f.Title, "build server"))
		ghost = ghost || (f.Level == "warn" && strings.Contains(f.Detail, "ghost"))
	}
	if !builder || !ghost {
		t.Errorf("doctor: builder=%v ghost=%v", builder, ghost)
	}
	if fixed := e.Fix(ctx); len(fixed) != 1 {
		t.Errorf("fix: %v", fixed)
	}
	inv, _ := fake.New(fake.StatePath()).Inventory(ctx)
	if len(inv.Servers) != 0 || len(inv.Volumes) != 1 {
		t.Errorf("fix must delete the builder and keep the volume: %+v", inv)
	}
	// The ghost can be adopted.
	if o := e.Adoptable(ctx); len(o) != 1 || o[0].Machine != "ghost" {
		t.Fatalf("adoptable: %+v", o)
	}
	if err := e.Adopt(ctx, "fake", "ghost", ""); err != nil {
		t.Fatal(err)
	}
	if m := e.Cfg.Machines["ghost"]; m == nil || m.VolumeGB != 40 {
		t.Errorf("adopted: %+v", m)
	}
}
