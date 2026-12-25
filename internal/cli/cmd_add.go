package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
)

// askPower shows the start and stop commands that Salvo made from what a
// server says about itself. They run on this computer, so the user decides.
func askPower(p engine.Power) (bool, error) {
	a.out.Close()
	var lines []string
	if p.Up != "" {
		lines = append(lines, "Start it: "+p.Up)
	}
	if p.Down != "" {
		lines = append(lines, "Stop it: "+p.Down)
	}
	return confirm("May Salvo use these commands on this computer?",
		"They come from what the server says about itself. Check that they name this server.\n"+strings.Join(lines, "\n"), true)
}

func cmdAdd() *cobra.Command {
	var name, toolList, note, services string
	var list, noTools, noLogin, watchOnly bool
	c := &cobra.Command{
		Use:   "add <ssh host>",
		Short: "Add a server you have already, to watch it and set up its tools",
		Long: `Add a server that Salvo did not make: a cloud server that runs all the time,
a box under your desk, anything with Linux and systemd that you reach over SSH.

Salvo logs in the way ` + "`ssh <host>`" + ` does, adds its own key for the same
account, and installs its agent. Then the server shows up next to your Salvo
machines, with its load, its coding agents and its logins, and Salvo sets up
the tools that are missing. It leaves alone the tools that are there already.

Salvo never deletes a server of your own. When its SSH port does not answer,
Salvo takes it to be off. ` + "`salvo up`" + ` starts it with its start command, and
` + "`salvo down`" + ` turns it off. Salvo proposes the commands from what the server
says about itself: the gcloud, az or hcloud command for a cloud server,
` + "`salvo wol`" + ` for a computer on a local network. Change them with
` + "`salvo set <name> up=... down=...`" + `. ` + "`salvo rm`" + ` takes the agent and the key off again.

The account needs sudo without a password. Without it, use --watch-only: Salvo
then puts nothing on the server but its key. It shows the load, watches the
services you name (` + "`salvo services`" + `) and tells you when something goes down.`,
		Example: `  salvo add lab                     # a host from ~/.ssh/config
  salvo add me@203.0.113.7 --name desk
  salvo add pi --watch-only --services tailscale,nginx
  salvo add lab --tools claude,codex,github
  salvo set lab up='salvo wol 00:00:5e:00:53:01 --via pi'
  salvo add --list                  # the hosts of your SSH config`,
		Args: cobra.MaximumNArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if list || len(args) == 0 {
				cands := a.eng.SSHCandidates()
				if a.json {
					a.out.Result(map[string]any{"hosts": cands})
					return nil
				}
				a.out.Close()
				if len(cands) == 0 {
					fmt.Println(" Your SSH config has no hosts. Add one by its address: " + sCode.Render("salvo add me@203.0.113.7 --name desk"))
					return nil
				}
				var rows [][]string
				for _, c := range cands {
					where := c.Address
					if c.User != "" {
						where = c.User + "@" + where
					}
					state := sCode.Render("salvo add " + c.Host)
					if c.Machine != "" {
						state = sDim.Render("added as " + c.Machine)
					}
					rows = append(rows, []string{" " + sBold.Render(c.Host), sDim.Render(where), state})
				}
				fmt.Println(" The hosts of your SSH config:")
				fmt.Println(table(rows, 2))
				return nil
			}
			host := args[0]
			if name == "" {
				name = engine.SuggestName(host)
			}
			opts := engine.AddOptions{Note: note}
			switch {
			case watchOnly && toolList != "":
				return config.Errf("Leave out one of the two.", "With --watch-only Salvo installs no tools, so --tools does not fit.")
			case watchOnly:
				opts.WatchOnly = true
			case noTools:
				opts.Tools = []string{}
			case toolList != "":
				opts.Tools = strings.Split(toolList, ",")
			}
			if !a.json && isTTY(os.Stdin) {
				opts.AskPower = askPower
			}
			res, err := a.eng.AddExisting(ctx, name, host, opts)
			if err != nil {
				return err
			}
			if services != "" {
				ch, err := a.eng.WatchServices(ctx, name, strings.Split(services, ","))
				if err != nil {
					return err
				}
				res.View.Config, res.View.Services = *a.cfg.Machines[name], ch.Services
			}
			if a.json {
				a.out.Result(res)
				return nil
			}
			a.out.Close()
			fmt.Println()
			fmt.Println(" " + stateDot(engine.StateRunning) + " " + sBold.Render(name) + " is added" + sDim.Render("  · Salvo watches it"))
			fmt.Println("   " + sCode.Render("salvo ssh "+name) + sFaint.Render("  ·  ") + sCode.Render("salvo status "+name))
			if noLogin || !isTTY(os.Stdin) {
				if res.ToolsInstalling {
					fmt.Println("   " + sDim.Render("The missing tools install there now. See how far they are: salvo status "+name))
				}
				if len(res.NeedLogin) > 0 {
					fmt.Println("   " + sDim.Render("Open logins: "+strings.Join(res.NeedLogin, ", ")+". Do them with: salvo login "+name))
				}
			}
			return afterUp(ctx, res, noLogin)
		}),
	}
	c.Flags().StringVar(&name, "name", "", "the machine name in Salvo (default: from the host)")
	c.Flags().StringVar(&toolList, "tools", "", "the tools to have, comma separated (default: what is there, and the usual ones)")
	c.Flags().BoolVar(&watchOnly, "watch-only", false, "install nothing on the server; no sudo needed")
	c.Flags().StringVar(&services, "services", "", "services to watch, comma separated, for example tailscale,docker:redis")
	c.Flags().BoolVar(&noTools, "no-tools", false, "install the agent, but no tools")
	c.Flags().StringVar(&note, "note", "", "a free line that shows in lists")
	c.Flags().BoolVar(&list, "list", false, "list the hosts of your SSH config")
	c.Flags().BoolVar(&noLogin, "no-login", false, "do not start the logins that are still open")
	return c
}
