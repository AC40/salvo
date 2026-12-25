package cli

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/provider/fake"
	"github.com/AC40/salvo/internal/tools"
)

// cmdDemoSeed fills the demo cloud with a believable setup: three machines,
// two of them running, and a month of sessions. It is for trying Salvo, for
// the app's previews and for screenshots.
func cmdDemoSeed() *cobra.Command {
	var reset bool
	c := &cobra.Command{
		Use:   "demo-seed",
		Short: "Fill the demo cloud with example machines and a month of history",
		Long: `Fill the demo cloud with example machines and a month of history. It works
only together with --demo, so it can never touch your real machines.`,
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !a.demo && os.Getenv("SALVO_DEMO") != "1" {
				return a.fail(config.Errf("Run: salvo --demo demo-seed", "This command works only with --demo."))
			}
			if err := a.load(); err != nil {
				return a.fail(err)
			}
			if reset {
				// This deletes two whole folders. They must be those of the demo.
				if !demoFoldersInUse() {
					return a.fail(config.Errf("", "The demo cloud does not use its own folders, so nothing was deleted."))
				}
				_ = os.RemoveAll(config.StateDir())
				_ = os.RemoveAll(config.Dir())
				a.eng, a.cfg = nil, nil
				if err := a.load(); err != nil {
					return a.fail(err)
				}
			}
			if err := seedDemo(cmd.Context()); err != nil {
				return a.fail(err)
			}
			if a.json {
				a.out.Result(map[string]any{"seeded": true, "machines": a.cfg.MachineNames()})
			} else {
				fmt.Println(" " + sOK.Render("✓") + " The demo cloud is ready. Try: " + sCode.Render("salvo --demo ls"))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&reset, "reset", false, "delete the demo cloud first")
	return c
}

func seedDemo(ctx context.Context) error {
	os.Setenv("SALVO_FAKE_DELAY", "0")
	defer os.Unsetenv("SALVO_FAKE_DELAY")
	if _, ok := a.cfg.Providers["demo"]; !ok {
		if _, err := a.eng.Connect(ctx, "demo", provider.Fake, provider.Credentials{}, "demo1"); err != nil {
			return err
		}
	}
	a.cfg.Settings.TaxPercent = 19
	type spec struct {
		name string
		m    config.Machine
		// up is how long ago the server started; 0 means off.
		up time.Duration
	}
	base := tools.Defaults()
	specs := []spec{
		{"dev", config.Machine{Size: "m", IdleMinutes: 30, Tools: base, Note: "daily work"}, 47 * time.Minute},
		{"studio", config.Machine{Size: "s", AlwaysOn: true, Tools: append(append([]string{}, base...), "herdr"), Note: "always there",
			Services: []string{"tailscaled", "uptimekuma"}, Alerts: true}, 53 * time.Hour},
		{"render", config.Machine{Size: "xl", IdleMinutes: 15, VolumeGB: 200, Tools: []string{"tailscale", "github"}, Note: "video jobs"}, 0},
	}
	for _, s := range specs {
		if _, ok := a.cfg.Machines[s.name]; ok {
			continue
		}
		s.m.Provider = "demo"
		s.m.User = "robin"
		if err := a.eng.NewMachine(s.name, s.m); err != nil {
			return err
		}
		// Its volume comes a few lines down.
		a.cfg.Machines[s.name].New = false
	}
	a.cfg.Settings.DefaultMachine = "dev"
	if err := a.cfg.Save(); err != nil {
		return err
	}

	now := time.Now()
	cloud := fake.New(fake.StatePath())
	offers, _ := a.eng.Offers(ctx, "demo", "demo1", 0)
	pick := func(size string) provider.Offer {
		c := engine.Candidates(provider.Fake, offers, engine.ParseSize(size), provider.ArchAMD64, false)
		return c[0]
	}
	if err := cloud.Update(func(w *fake.World) error {
		if len(w.Images) == 0 {
			w.Seq++
			id := fmt.Sprintf("img-%d", w.Seq)
			w.Images[id] = &provider.Image{ID: id, Name: provider.ImageName(provider.ArchAMD64, "demo"), Arch: provider.ArchAMD64,
				Recipe: a.eng.RecipeHash(), Created: now.Add(-9 * 24 * time.Hour), SizeGB: 3.4,
				Labels: provider.Labels("", provider.RoleImage, provider.LabelArch, provider.ArchAMD64)}
		}
		w.Prepared = []string{"demo1"}
		for _, s := range specs {
			m := a.cfg.Machines[s.name]
			vname := provider.VolumeName(s.name)
			if w.Volumes[vname] == nil {
				w.Seq++
				w.Volumes[vname] = &provider.Volume{ID: fmt.Sprintf("vol-%d", w.Seq), Name: vname, Location: "demo1", SizeGB: m.VolumeGB,
					Machine: s.name, Created: now.Add(-40 * 24 * time.Hour), Monthly: 0.044 * float64(m.VolumeGB),
					Labels: provider.Labels(s.name, provider.RoleVolume), DeviceHints: []string{"/dev/disk/by-id/fake-" + vname}}
			}
			sname := provider.ServerName(s.name)
			if s.up == 0 || w.Servers[sname] != nil {
				continue
			}
			o := pick(m.Size)
			w.Seq++
			srv := &provider.Server{ID: fmt.Sprintf("srv-%d", w.Seq), Name: sname, Machine: s.name, Role: provider.RoleServer, Location: "demo1",
				Type: o.Type, Arch: o.Arch, Status: provider.ServerRunning, PublicIP: fmt.Sprintf("203.0.113.%d", 10+w.Seq), Created: now.Add(-s.up),
				Labels: provider.Labels(s.name, provider.RoleServer), SSHUser: "root"}
			w.Servers[sname] = srv
			w.Volumes[vname].Attached = srv.ID
			w.Boxes[s.name] = &fake.BoxState{Armed: true, Hourly: o.Hourly, Currency: o.Currency, Type: o.Type}
			oo := o
			engine.UpdateState(s.name, func(st *engine.LocalState) {
				st.Server, st.Offer, st.ToolsReady, st.ToolsHash = srv, &oo, true, tools.HashOf(engine.ToolIDs(m))
				st.TailscaleName = s.name + ".tail-demo.ts.net"
				st.LastUp, st.LastUpSeconds = srv.Created, 31
			})
		}
		return nil
	}); err != nil {
		return err
	}
	for _, s := range specs {
		if s.up == 0 {
			engine.UpdateState(s.name, func(st *engine.LocalState) {
				st.ToolsReady, st.ToolsHash, st.TailscaleName = true, tools.HashOf(engine.ToolIDs(a.cfg.Machines[s.name])), s.name+".tail-demo.ts.net"
			})
		}
	}

	// A month of sessions: weekdays busier than weekends, a render now and then.
	if len(engine.Ledger()) == 0 {
		rng := rand.New(rand.NewSource(7))
		desc, _ := provider.Describe(provider.Fake)
		var recs []agentapi.SessionRecord
		add := func(machine, size string, start time.Time, dur time.Duration, reason string) {
			o := pick(size)
			end := start.Add(dur)
			if end.After(now) {
				return
			}
			billed, cost := engine.Billed(desc.Billing, start, end, o.Hourly)
			recs = append(recs, agentapi.SessionRecord{Machine: machine, Provider: "fake", Type: o.Type, Start: start, End: end,
				BilledSeconds: billed, Hourly: o.Hourly, Cost: cost, Currency: o.Currency, Reason: reason})
		}
		for d := 30; d >= 1; d-- {
			day := now.AddDate(0, 0, -d)
			morning := time.Date(day.Year(), day.Month(), day.Day(), 8, 30+rng.Intn(50), 0, 0, time.Local)
			weekend := day.Weekday() == time.Saturday || day.Weekday() == time.Sunday
			if !weekend || rng.Intn(3) == 0 {
				hours := 2 + rng.Intn(5)
				if weekend {
					hours = 1 + rng.Intn(2)
				}
				add("dev", "m", morning, time.Duration(hours)*time.Hour+time.Duration(rng.Intn(50))*time.Minute, "idle 30 min")
				if !weekend && rng.Intn(2) == 0 {
					add("dev", "l", morning.Add(7*time.Hour), time.Duration(1+rng.Intn(3))*time.Hour+time.Duration(rng.Intn(40))*time.Minute, "salvo down")
				}
			}
			if rng.Intn(6) == 0 {
				add("render", "xl", morning.Add(5*time.Hour), time.Duration(40+rng.Intn(110))*time.Minute, "idle 15 min")
			}
		}
		engine.MergeLedger(recs)
	}
	return engine.WriteSSHConfig(a.cfg)
}
