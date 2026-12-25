package cli

import (
	"testing"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/provider"
)

func TestNeedsArming(t *testing.T) {
	now := time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC)
	leftOver := func() *engine.MachineView {
		return &engine.MachineView{
			Name: "studio", State: engine.StateRunning,
			Server: &provider.Server{ID: "1", Created: now.Add(-2 * time.Hour)},
			Status: &agentapi.Status{Armed: false},
		}
	}
	if !needsArming(leftOver(), now) {
		t.Fatal("a server that runs unarmed for two hours with no command on it must be armed")
	}
	cases := map[string]func(v *engine.MachineView){
		"armed":             func(v *engine.MachineView) { v.Status.Armed = true },
		"a start runs":      func(v *engine.MachineView) { v.Op = &engine.Op{Kind: "up"} },
		"a server of yours": func(v *engine.MachineView) { v.Existing = true },
		"just made":         func(v *engine.MachineView) { v.Server.Created = now.Add(-time.Minute) },
		"no answer":         func(v *engine.MachineView) { v.Status = nil },
		"off":               func(v *engine.MachineView) { v.State, v.Server = engine.StateOff, nil },
	}
	for name, change := range cases {
		v := leftOver()
		change(v)
		if needsArming(v, now) {
			t.Errorf("%s: the watch must leave it alone", name)
		}
	}
}
