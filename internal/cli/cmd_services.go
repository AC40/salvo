package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
)

func detailOf(s engine.Service) string {
	d := ""
	if s.Detail != "" {
		d = ": " + s.Detail
	}
	if s.Since != nil {
		d += "  · " + engine.Ago(*s.Since, time.Now())
	}
	return d
}

func serviceTable(list []engine.Service) string {
	var rows [][]string
	for _, s := range list {
		mark, note := sFaint.Render("○"), "not known"
		switch s.State {
		case engine.ServiceUp:
			mark, note = sOK.Render("●"), "runs"
			if s.Since != nil {
				note += ", started " + engine.Ago(*s.Since, time.Now())
			}
		case engine.ServiceStarting:
			mark, note = sWarn.Render("●"), "starting"
		case engine.ServiceDown, engine.ServiceMissing:
			mark, note = sErr.Render("✗"), orText(s.Detail, "down")
			if s.Since != nil {
				note += ", " + engine.Ago(*s.Since, time.Now())
			}
		}
		id := ""
		if s.ID != s.Title {
			id = sFaint.Render(s.ID)
		}
		rows = append(rows, []string{"   " + mark, s.Title, sDim.Render(note), id})
	}
	return table(rows, 2)
}

// cmdServices shows and changes the services that Salvo watches on a machine.
func cmdServices() *cobra.Command {
	c := &cobra.Command{
		Use:   "services [machine]",
		Short: "Watch services on a machine, and hear when one goes down",
		Long: `Watch services on a machine: systemd services and Docker containers. Salvo looks
at them with every look at the machine, and tells you when one goes down and
when it is back.

  tailscaled     a systemd service (.service can be left out)
  user:rex       a systemd service of your own account (systemctl --user)
  docker:redis   a Docker container

The macOS app shows each alert as a notification. To get alerts elsewhere, for
example on your phone, give Salvo a command: salvo config notify_command '...'.
Alerts come while the app or ` + "`salvo watch`" + ` runs and this computer is awake.
Turn them on and off for each machine: salvo set <machine> alerts=off`,
		Example: `  salvo services lab
  salvo services ls lab                      # what the server has
  salvo services add lab tailscale docker:redis
  salvo services rm lab docker:redis`,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			res, err := a.eng.Services(ctx, name)
			if err != nil {
				return err
			}
			return printServices(res)
		}),
	}
	c.AddCommand(&cobra.Command{
		Use:               "add <machine> <service>...",
		Short:             "Watch services",
		Args:              cobra.MinimumNArgs(2),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			res, err := a.eng.WatchServices(ctx, args[0], splitList(args[1:]))
			if err != nil {
				return err
			}
			return printServices(res)
		}),
	})
	c.AddCommand(&cobra.Command{
		Use:               "rm <machine> <service>...",
		Short:             "Stop watching services",
		Args:              cobra.MinimumNArgs(2),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if err := a.eng.UnwatchServices(args[0], splitList(args[1:])); err != nil {
				return err
			}
			res, err := a.eng.Services(ctx, args[0])
			if err != nil {
				return err
			}
			return printServices(res)
		}),
	})
	var all bool
	ls := &cobra.Command{
		Use:               "ls [machine]",
		Short:             "List the services that a machine has",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			list, err := a.eng.AvailableServices(ctx, name)
			if err != nil {
				return err
			}
			shown := []engine.AvailableService{}
			for _, s := range list {
				if all || !s.System || s.Watched {
					shown = append(shown, s)
				}
			}
			if a.json {
				a.out.Result(map[string]any{"machine": name, "available": shown})
				return nil
			}
			var rows [][]string
			for _, s := range shown {
				mark := sOK.Render("●")
				if s.Broken() {
					mark = sErr.Render("✗")
				} else if s.State != engine.ServiceUp {
					mark = sWarn.Render("●")
				}
				watched := ""
				if s.Watched {
					watched = sAccent.Render("watched")
				}
				rows = append(rows, []string{" " + mark, sBold.Render(s.ID), sDim.Render(clip(s.About, 60)), watched})
			}
			fmt.Print(table(rows, 2))
			fmt.Println("\n " + sDim.Render("Watch one: ") + sCode.Render("salvo services add "+name+" <service>"))
			return nil
		}),
	}
	ls.Flags().BoolVar(&all, "all", false, "also the parts of the system")
	c.AddCommand(ls)
	return c
}

// splitList takes "a b" and "a,b".
func splitList(args []string) []string {
	var out []string
	for _, arg := range args {
		for _, s := range strings.Split(arg, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func printServices(res *engine.ServiceChange) error {
	if a.json {
		a.out.Result(res)
		return nil
	}
	a.out.Close()
	if len(res.Services) == 0 {
		fmt.Println(" Salvo watches no service on " + sBold.Render(res.Machine) + ". See what it has: " + sCode.Render("salvo services ls "+res.Machine))
	} else {
		fmt.Println(" " + sBold.Render(res.Machine))
		fmt.Print(serviceTable(res.Services))
	}
	if res.Alerts {
		fmt.Println("   " + sDim.Render("Alerts are on, for the server and its services. Turn them off: ") + sCode.Render("salvo set "+res.Machine+" alerts=off"))
	} else {
		fmt.Println("   " + sDim.Render("Alerts are off. Turn them on: ") + sCode.Render("salvo set "+res.Machine+" alerts=on"))
	}
	return nil
}

// cmdAlerts shows the last alerts, and tests the way to the user.
func cmdAlerts() *cobra.Command {
	c := &cobra.Command{
		Use:   "alerts",
		Short: "Show the last alerts about servers and services",
		Args:  cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			list := engine.RecentAlerts(20)
			if a.json {
				a.out.Result(map[string]any{"alerts": list})
				return nil
			}
			if len(list) == 0 {
				fmt.Println(" No alert yet. Watch something: " + sCode.Render("salvo services add <machine> <service>"))
				return nil
			}
			var rows [][]string
			for _, al := range list {
				sent := ""
				switch al.Command {
				case "sent":
					sent = sDim.Render("sent")
				case "failed", "waiting":
					sent = sWarn.Render(strings.TrimSpace("not sent " + clip(al.Error, 60)))
				}
				rows = append(rows, []string{" " + sDim.Render(al.Time.Local().Format("2 Jan 15:04")), sBold.Render(al.Title), al.Text, sent})
			}
			fmt.Print(table(rows, 2))
			return nil
		}),
	}
	c.AddCommand(&cobra.Command{
		Use:   "test",
		Short: "Send a test alert: to the app, and through your notify command",
		Args:  cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			test := a.eng.TestAlert()
			a.eng.SendAlerts(ctx)
			for _, al := range engine.RecentAlerts(50) {
				if al.ID == test.ID {
					test = al
				}
			}
			if test.Command == "failed" || test.Command == "waiting" {
				return config.Errf("Change it: salvo config notify_command '...'", "Your notify command did not work: %s", orText(test.Error, "it gave no answer."))
			}
			if a.json {
				a.out.Result(map[string]any{"alert": test})
				return nil
			}
			fmt.Println(" " + sOK.Render("✓") + " Sent a test alert to the app, when it runs.")
			if test.Command == "sent" {
				fmt.Println(" " + sOK.Render("✓") + " Your notify command worked.")
			} else {
				fmt.Println("   " + sDim.Render("To get alerts elsewhere too: ") + sCode.Render("salvo config notify_command '...'"))
			}
			return nil
		}),
	})
	return c
}
