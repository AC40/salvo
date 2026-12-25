package engine

// Tests for starts that go wrong in ways that cost money or lose work.

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/fake"
)

// cloudOf puts a wrapper around the fake cloud of an engine.
func cloudOf(t *testing.T, e *Engine, wrap func(provider.Provider) provider.Provider) {
	t.Helper()
	_, p, err := e.Account("fake")
	if err != nil {
		t.Fatal(err)
	}
	e.providers["fake"] = wrap(p)
}

// lostAnswer makes the server, but its answer never arrives.
type lostAnswer struct {
	provider.Provider
	provider.StockStarter
}

func (l lostAnswer) CreateServer(ctx context.Context, s provider.ServerSpec) (*provider.Server, error) {
	if _, err := l.Provider.CreateServer(ctx, s); err != nil {
		return nil, err
	}
	return nil, errors.New("connection reset by peer")
}

func TestAServerWhoseAnswerGotLostIsFinishedLater(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	var real provider.Provider
	cloudOf(t, e, func(p provider.Provider) provider.Provider {
		real = p
		return lostAnswer{p, p.(provider.StockStarter)}
	})
	if _, err := e.Up(ctx, "dev", UpOptions{}); err == nil {
		t.Fatal("the start did not fail")
	}
	srv, err := real.GetServer(ctx, provider.ServerName("dev"), "")
	if err != nil {
		t.Fatal(err)
	}
	if st := LoadState("dev"); !st.unfinished(srv) || !st.NeedsUp(srv) {
		t.Errorf("the next start does not know that this server is not finished: %+v", st)
	}
	e.providers["fake"] = real
	res, err := e.Up(ctx, "dev", UpOptions{})
	if err != nil || !res.AlreadyUp || !res.View.Status.Armed {
		t.Fatalf("second up: %+v, %v", res, err)
	}
	if LoadState("dev").NeedsUp(srv) {
		t.Error("a finished machine still needs a start")
	}
}

// While this computer slept, its server went away and another computer
// started the machine again. The late clean-up must leave that server alone.
func TestRollbackLeavesTheServerOfAnotherComputer(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	real := e.Dial
	e.Dial = func(d DialSpec) Box { return takenOverBox{real(d)} }
	if _, err := e.Up(ctx, "dev", UpOptions{}); err == nil {
		t.Fatal("the start did not fail")
	}
	srv, err := fake.New(fake.StatePath()).GetServer(ctx, provider.ServerName("dev"), "")
	if err != nil || srv.ID != "srv-other" {
		t.Errorf("the server of the other computer is gone: %+v, %v", srv, err)
	}
}

// takenOverBox fails to arm, and by then the server is another one.
type takenOverBox struct{ Box }

func (takenOverBox) Arm(context.Context, agentapi.Arm) error {
	_ = fake.New(fake.StatePath()).Update(func(w *fake.World) error {
		s := w.Servers[provider.ServerName("dev")]
		s.ID, s.Created = "srv-other", s.Created.Add(time.Hour)
		return nil
	})
	return errors.New("the connection broke")
}

// The token of another project must not lead to an empty home.
func TestAMissingVolumeIsNotReplaced(t *testing.T) {
	e, _ := newTestEngine(t)
	ctx := context.Background()
	if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Down(ctx, "dev", DownOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	cloud := fake.New(fake.StatePath())
	if err := cloud.Update(func(w *fake.World) error { clear(w.Volumes); return nil }); err != nil {
		t.Fatal(err)
	}
	_, err := e.Up(ctx, "dev", UpOptions{})
	if err == nil || !strings.Contains(err.Error(), "has no volume for it now") {
		t.Fatalf("up gave %v", err)
	}
	if _, err := cloud.GetVolume(ctx, provider.VolumeName("dev"), ""); !errors.Is(err, provider.ErrNotFound) {
		t.Errorf("an empty volume was made: %v", err)
	}
}

func TestAnOldOperationDoesNotBlock(t *testing.T) {
	e, _ := newTestEngine(t)
	// Process 1 always runs, as a program that got the number of a dead Salvo.
	put := func(age time.Duration) {
		st := &LocalState{Name: "dev", Op: &Op{Kind: "up", PID: 1, Started: time.Now().Add(-age)}}
		st.Save()
	}
	put(time.Minute)
	if _, err := e.beginOp("dev", "down"); err == nil {
		t.Error("two commands work on one machine")
	}
	put(2 * time.Hour)
	done, err := e.beginOp("dev", "down")
	if err != nil {
		t.Fatal(err)
	}
	if op := LoadState("dev").Op; op == nil || op.PID != os.Getpid() {
		t.Errorf("op: %+v", op)
	}
	done()
}

func TestNeedsUp(t *testing.T) {
	srv := &provider.Server{ID: "srv-1", Created: time.Now()}
	armed, bare := &agentapi.Status{Armed: true}, &agentapi.Status{}
	for name, c := range map[string]struct {
		st   LocalState
		want bool
	}{
		"ready":         {LocalState{Status: armed}, false},
		"not proven":    {LocalState{Status: armed, HostProof: "x"}, true},
		"not finished":  {LocalState{Status: armed, Bootstrap: "srv-1"}, true},
		"older server":  {LocalState{Status: armed, Bootstrap: "srv-0"}, false},
		"not armed":     {LocalState{Status: bare}, true},
		"never asked":   {LocalState{}, true},
		"start goes on": {LocalState{Op: &Op{}}, false},
	} {
		if got := c.st.NeedsUp(srv); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
