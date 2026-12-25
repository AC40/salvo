package config

import (
	"path/filepath"
	"testing"

	"github.com/AC40/salvo/internal/provider"
)

// Two commands work at the same time: one waits for a token while the app
// makes a machine and starts it. Neither may undo the other's change.
func TestSaveKeepsWhatOthersChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	load := func() *Config {
		t.Helper()
		c, err := LoadFrom(path)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	save := func(c *Config) {
		t.Helper()
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
	}
	first := load()
	first.Providers["one"] = &Account{Kind: provider.Fake}
	first.Machines["dev"] = &Machine{Provider: "one", Size: "m", New: true, Tools: []string{"claude"}}
	first.Machines["lab"] = &Machine{Provider: "one", Size: "s"}
	first.Machines["pi"] = &Machine{Provider: "one", Size: "s"}
	save(first)

	slow, app := load(), load()
	held := slow.Machines["dev"]

	app.Providers["two"] = &Account{Kind: provider.Fake, Location: "demo1"}
	app.Machines["tower"] = &Machine{Provider: "two", Size: "l"}
	app.Machines["dev"].New = false
	app.Settings.TaxPercent = 19
	delete(app.Machines, "lab")
	delete(app.Machines, "pi")
	save(app)

	slow.Providers["three"] = &Account{Kind: provider.Fake}
	slow.Machines["dev"].Size = "xl"
	slow.Machines["pi"].Size = "l"
	slow.Settings.DefaultMachine = "dev"
	save(slow)

	for name, c := range map[string]*Config{"file": load(), "memory": slow} {
		if len(c.Providers) != 3 || c.Providers["two"].Location != "demo1" {
			t.Errorf("%s: accounts %v", name, c.AccountNames())
		}
		if got := c.MachineNames(); len(got) != 2 || got[0] != "dev" || got[1] != "tower" {
			t.Fatalf("%s: machines %v", name, got)
		}
		if d := c.Machines["dev"]; d.New || d.Size != "xl" || len(d.Tools) != 1 {
			t.Errorf("%s: dev is %+v", name, d)
		}
		if c.Settings.TaxPercent != 19 || c.Settings.DefaultMachine != "dev" {
			t.Errorf("%s: settings %+v", name, c.Settings)
		}
	}
	if slow.Machines["dev"] != held {
		t.Error("the entry of a machine moved while a caller held it")
	}

	// A value that went away stays away, and a second save changes nothing.
	slow.Settings.TaxPercent = 0
	delete(slow.Machines, "tower")
	save(slow)
	save(app)
	if c := load(); c.Settings.TaxPercent != 0 || c.Machines["tower"] != nil || c.Machines["dev"].Size != "xl" {
		t.Errorf("after the second round: %+v, %v", c.Settings, c.MachineNames())
	}
}
