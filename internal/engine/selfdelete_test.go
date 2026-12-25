package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/provider"
)

// roleCloud is a cloud where a server needs a role to delete itself.
type roleCloud struct {
	provider.Provider
	ready bool
	err   error
}

func (c roleCloud) SelfDestructReady(context.Context, string) (bool, string, error) {
	if c.err != nil {
		return false, "", c.err
	}
	if !c.ready {
		return false, "The identity has no role.", nil
	}
	return true, "", nil
}

func TestUpSaysWhenAServerCannotDeleteItself(t *testing.T) {
	for _, c := range []struct {
		name     string
		ready    bool
		err      error
		alwaysOn bool
		warns    bool
	}{
		{"no role", false, nil, false, true},
		{"the role is there", true, nil, false, false},
		{"the check fails", false, errors.New("no answer"), false, false},
		{"an always-on machine stops only by hand", false, nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, events := newTestEngine(t)
			ctx := context.Background()
			if err := e.NewMachine("dev", config.Machine{Provider: "fake", Size: "s", AlwaysOn: c.alwaysOn}); err != nil {
				t.Fatal(err)
			}
			m, _, p, err := e.Machine("dev")
			if err != nil {
				t.Fatal(err)
			}
			e.providers["fake"] = roleCloud{Provider: p, ready: c.ready, err: c.err}
			// The second time the machine runs already. The money still runs too.
			for _, state := range []string{"start", "already up"} {
				*events = nil
				if _, err := e.Up(ctx, "dev", UpOptions{}); err != nil {
					t.Fatal(err)
				}
				warned, promised := false, false
				for _, ev := range *events {
					if ev.Kind == Warn && strings.Contains(ev.Detail, "cannot delete itself") {
						warned = strings.Contains(ev.Detail, "The identity has no role.") && strings.Contains(ev.Hint, "salvo down dev")
					}
					if ev.Step == "arm" && strings.Contains(ev.Detail, "stops after") {
						promised = true
					}
				}
				if warned != c.warns {
					t.Errorf("%s: warned %v, want %v", state, warned, c.warns)
				}
				if c.warns && promised {
					t.Errorf("%s: it promised a stop that cannot happen", state)
				}
			}
			if !c.alwaysOn && e.prepared("fake", m.Location) == c.warns {
				t.Errorf("prepared stays %v, so the next start does not try the role as it must", !c.warns)
			}
		})
	}
}
