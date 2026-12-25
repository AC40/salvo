package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/provider"
	"github.com/AC40/salvo/internal/remote"
	"github.com/AC40/salvo/internal/tools"
)

func cmdUp() *cobra.Command {
	var size string
	var spot, noSpot, noLogin, wait bool
	c := &cobra.Command{
		Use:   "up [machine]",
		Short: "Start a machine",
		Long: `Start a machine. Salvo makes a server from the image, attaches the machine's
volume as /home and turns on the idle watch. The machine comes back with the
same name, the same logins and the same files as last time.

Without a name, salvo starts the default machine.`,
		Example: `  salvo up
  salvo up dev
  salvo up dev --size l    # more power, for this session only`,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			opts := engine.UpOptions{Size: size}
			if spot || noSpot {
				v := spot
				opts.Spot = &v
			}
			res, err := a.eng.Up(ctx, name, opts)
			if err != nil {
				return err
			}
			if wait && res.ToolsInstalling {
				if err := a.eng.WaitTools(ctx, name); err != nil {
					return err
				}
				state, err := a.eng.ToolState(ctx, name)
				if err != nil {
					return err
				}
				res.ToolsInstalling, res.NeedLogin = false, tools.NeedLogin(state)
				if res.View.Status != nil {
					res.View.Status.Tools = state
				}
			}
			if a.json {
				a.out.Result(res)
				return nil
			}
			a.out.Close()
			printUp(res)
			return afterUp(ctx, res, noLogin)
		}),
	}
	c.Flags().StringVar(&size, "size", "", "size for this session: xs, s, m, l, xl, CPUsxGB, or a server type")
	c.Flags().BoolVar(&spot, "spot", false, "use cheaper spot compute for this session")
	c.Flags().BoolVar(&noSpot, "no-spot", false, "do not use spot compute for this session")
	c.Flags().BoolVar(&noLogin, "no-login", false, "do not start the logins that are still open")
	c.Flags().BoolVar(&wait, "wait", false, "also wait until the tools are installed (first start only)")
	return c
}

// connectLine lists the ways to reach a machine, shortest first.
func connectLine(v *engine.MachineView) string {
	parts := []string{sCode.Render("salvo ssh " + v.Name)}
	if engine.SSHIncluded() {
		parts[0] = sCode.Render("ssh " + v.Name)
	}
	if v.TailscaleName != "" {
		parts = append(parts, v.TailscaleName)
	}
	return strings.Join(parts, sFaint.Render("  ·  "))
}

func printUp(res *engine.UpResult) {
	v := res.View
	fmt.Println()
	head := " " + stateDot(engine.StateRunning) + " " + sBold.Render(v.Name) + " is up"
	if res.AlreadyUp && v.Existing {
		head = " " + stateDot(engine.StateRunning) + " " + sBold.Render(v.Name) + " is connected"
	} else if res.AlreadyUp {
		head = " " + stateDot(engine.StateRunning) + " " + sBold.Render(v.Name) + " was up already"
	}
	if t := secs(res.ReadySeconds); t != "" && !res.AlreadyUp {
		head += sDim.Render("  in " + t)
	}
	fmt.Println(head)
	fmt.Println("   " + connectLine(v))
	if v.Status != nil && v.Status.Idle.Summary != "" && res.AlreadyUp {
		fmt.Println("   " + sDim.Render(v.Status.Idle.Summary))
	}
	if res.ToolsInstalling {
		fmt.Println("   " + sDim.Render("Your tools still install there. See how far they are: ") + sCode.Render("salvo status "+v.Name))
	} else if n := len(res.NeedLogin); n > 0 {
		var names []string
		for _, id := range res.NeedLogin {
			if t, ok := tools.Get(id); ok {
				names = append(names, t.Title)
			}
		}
		fmt.Println("   " + sWarn.Render(plural(n, "login")+" open: ") + strings.Join(names, ", ") + sDim.Render("  ·  salvo login "+v.Name))
	}
}

func cmdDown() *cobra.Command {
	var force, all bool
	c := &cobra.Command{
		Use:   "down [machine]",
		Short: "Stop a machine and delete its server",
		Long: `Stop a machine. Salvo stops the services, unmounts the volume and deletes the
server, so that it costs nothing. The volume with your files and logins stays.

Salvo refuses when an agent or a job is working. Use --force to stop anyway.

A server of your own (salvo add) is turned off: with its stop command, or
with systemctl poweroff on the server. --all leaves servers of your own alone.`,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			var names []string
			if all {
				// Servers of the user's own stop only when they are named.
				for _, n := range a.cfg.MachineNames() {
					if !engine.IsExisting(a.cfg.Machines[n]) {
						names = append(names, n)
					}
				}
			} else {
				name, err := machineArg(args)
				if err != nil {
					return err
				}
				names = []string{name}
			}
			results := make([]*engine.DownResult, len(names))
			errs := make([]error, len(names))
			if all && len(names) > 1 {
				downAll(ctx, names, force, results, errs)
			} else {
				for i, name := range names {
					results[i], errs[i] = a.eng.Down(ctx, name, engine.DownOptions{Force: force})
				}
			}
			var firstErr error
			for i, name := range names {
				res, err := results[i], errs[i]
				if err != nil {
					// The last word is one error. With --all the others show here.
					if firstErr == nil {
						firstErr = err
					} else if !a.json {
						_ = a.fail(err)
					}
					continue
				}
				if a.json {
					continue
				}
				a.out.Close()
				switch {
				case res.WasOff && !all:
					fmt.Println(" " + stateDot(engine.StateOff) + " " + sBold.Render(name) + " is off already")
				case res.WasOff:
				default:
					line := " " + stateDot(engine.StateOff) + " " + sBold.Render(name) + " is off"
					if s := res.Session; s != nil {
						line += sDim.Render(fmt.Sprintf("  ·  ran %s, about %s", engine.Span(s.End.Sub(s.Start)), engine.Money(a.eng.WithTax(s.Cost), s.Currency, 2)))
					}
					fmt.Println(line)
				}
			}
			if firstErr != nil {
				return firstErr
			}
			if a.json {
				if all {
					a.out.Result(results)
				} else {
					a.out.Result(results[0])
				}
			}
			return nil
		}),
	}
	c.Flags().BoolVarP(&force, "force", "f", false, "stop even when work is running")
	c.Flags().BoolVar(&all, "all", false, "stop every machine")
	return c
}

// downAll stops machines at the same time. In a terminal their steps would
// write over each other, so there one line stands for all of them.
func downAll(ctx context.Context, names []string, force bool, results []*engine.DownResult, errs []error) {
	if !a.json {
		var mu sync.Mutex
		var said []engine.Event
		a.eng.Report = func(ev engine.Event) {
			// What did not go as it should is worth a line in the end.
			if ev.Kind == engine.StepSkip || ev.Kind == engine.Warn {
				mu.Lock()
				said = append(said, ev)
				mu.Unlock()
			}
		}
		stop := startWork("Stopping " + strings.Join(names, ", "))
		defer func() {
			stop()
			for _, ev := range said {
				fmt.Println(" " + sWarn.Render("!") + " " + ev.Machine + ": " + sDim.Render(ev.Detail))
			}
		}()
	}
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			res, err := a.eng.Down(ctx, name, engine.DownOptions{Force: force})
			if err != nil && !a.json {
				// The step that failed was not shown.
				err = unreported(name, err)
			}
			results[i], errs[i] = res, err
		})
	}
	wg.Wait()
}

// unreported makes an error that a hidden step had into one that prints.
func unreported(name string, err error) error {
	var ue *config.UserError
	if errors.As(err, &ue) {
		return ue
	}
	return config.Errf("Look at it: salvo status "+name, "%s was not stopped: %v", name, err)
}

func cmdList() *cobra.Command {
	var quick bool
	c := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List your machines",
		Args:    cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			return runList(ctx, !quick)
		}),
	}
	c.Flags().BoolVar(&quick, "quick", false, "do not ask the running machines what they do")
	return c
}

func describeShape(v *engine.MachineView) string {
	if v.Type == "" && v.Existing {
		return ""
	}
	if v.Type == "" {
		return sDim.Render("size " + v.Config.Size)
	}
	s := v.Type
	if v.CPUs > 0 {
		s += sDim.Render(fmt.Sprintf(" · %d CPUs, %.0f GB", v.CPUs, v.MemGB))
	}
	return s
}

func priceCell(v *engine.MachineView) string {
	if v.Existing {
		return sDim.Render("your own")
	}
	if v.Hourly <= 0 {
		return ""
	}
	return engine.Money(v.Hourly, v.Currency, 3) + sDim.Render("/h")
}

func runList(ctx context.Context, deep bool) error {
	views := a.eng.List(ctx, deep)
	builds := engine.ImageBuilds()
	if a.json {
		a.out.Result(map[string]any{"machines": views, "image_builds": builds})
		return nil
	}
	defer func() {
		for _, b := range builds {
			mark := sAccent.Render("›")
			if b.State == engine.BuildFailed {
				mark = sWarn.Render("!")
			}
			fmt.Println(" " + mark + " " + sDim.Render(b.Line(time.Now())))
			if b.Hint != "" {
				fmt.Println("   " + sDim.Render(b.Hint))
			}
		}
	}()
	if len(views) == 0 {
		if len(a.cfg.Providers) == 0 {
			fmt.Println(" You have no machine yet. Start here: " + sCode.Render("salvo setup"))
		} else {
			fmt.Println(" You have no machine yet. Make one: " + sCode.Render("salvo new"))
		}
		return nil
	}
	var rows [][]string
	for _, v := range views {
		name := sBold.Render(v.Name)
		if v.IsDefault && len(views) > 1 {
			name += sFaint.Render(" *")
		}
		where := v.ProviderTitle + sDim.Render(" "+v.Config.Location)
		rows = append(rows, []string{" " + stateDot(v.State), name, describeShape(v), priceCell(v), where, summaryCell(v)})
	}
	fmt.Print(table(rows, 3))
	for _, v := range views {
		if v.Hint != "" {
			fmt.Println(" " + sWarn.Render("!") + " " + v.Name + ": " + sDim.Render(v.Hint))
		}
		for _, s := range v.Services {
			if s.Broken() {
				fmt.Println(" " + sErr.Render("✗") + " " + v.Name + ": " + s.Title + " is down" + sDim.Render(detailOf(s)))
			}
		}
	}
	return nil
}

func summaryCell(v *engine.MachineView) string {
	switch v.State {
	case engine.StateRunning:
		if v.Status != nil && v.Status.Idle.Active {
			return v.Summary
		}
		return sDim.Render(v.Summary)
	case engine.StateError, engine.StateUnreachable:
		return sErr.Render(v.Summary)
	case engine.StateOff:
		return sDim.Render(v.Summary)
	}
	return sWarn.Render(v.Summary)
}

func cmdStatus() *cobra.Command {
	c := &cobra.Command{
		Use:               "status [machine]",
		Short:             "Show what a machine does, what it costs and when it stops",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			v, err := a.eng.ViewWith(ctx, name, engine.Look{Deep: true, Tools: true})
			if err != nil {
				return err
			}
			if a.json {
				a.out.Result(v)
				return nil
			}
			printStatus(v)
			return nil
		}),
	}
	return c
}

func kv(rows *[][]string, k, v string) {
	if v != "" {
		*rows = append(*rows, []string{"   " + sDim.Render(k), v})
	}
}

func printStatus(v *engine.MachineView) {
	fmt.Println(" " + stateDot(v.State) + " " + sBold.Render(v.Name) + "  " + sDim.Render(v.ProviderTitle+" "+v.Config.Location))
	fmt.Println("   " + v.Summary)
	if v.Hint != "" {
		fmt.Println("   " + sWarn.Render(v.Hint))
	}
	fmt.Println()
	var rows [][]string
	st := v.Status
	if v.Server != nil {
		since := v.Server.Created
		if v.Existing && st != nil {
			since = st.Booted
		}
		up := ""
		if !since.IsZero() {
			up = sDim.Render("  ·  up " + engine.Span(time.Since(since)))
		}
		kv(&rows, "server", describeShape(v)+up)
		if st != nil {
			if !v.Existing {
				cost := engine.Money(a.eng.WithTax(st.Billing.Cost), st.Billing.Currency, 2) + sDim.Render(" so far at "+engine.Money(v.Hourly, v.Currency, 3)+"/h")
				if st.Billing.PaidUntil != nil {
					cost += sDim.Render("  ·  paid until " + st.Billing.PaidUntil.Local().Format("15:04"))
				}
				kv(&rows, "cost", cost)
			}
			var cpu, mem []float64
			for _, s := range st.History {
				cpu = append(cpu, s.CPU)
				mem = append(mem, s.MemPct)
			}
			if len(cpu) > 30 {
				cpu, mem = cpu[len(cpu)-30:], mem[len(mem)-30:]
			}
			kv(&rows, "processors", fmt.Sprintf("%3.0f %%  ", st.System.CPUPercent)+sAccent.Render(spark(cpu, 100))+sDim.Render(fmt.Sprintf("  %d CPUs, load %.2f", st.System.CPUs, st.System.Load1)))
			if st.System.MemTotalMB > 0 {
				kv(&rows, "memory", fmt.Sprintf("%3.0f %%  ", float64(st.System.MemUsedMB)/float64(st.System.MemTotalMB)*100)+sAccent.Render(spark(mem, 100))+
					sDim.Render(fmt.Sprintf("  %.1f of %.0f GB", float64(st.System.MemUsedMB)/1024, float64(st.System.MemTotalMB)/1024)))
			}
			disk := "volume"
			if v.Existing {
				disk = "disk"
			}
			kv(&rows, disk, fmt.Sprintf("%.1f of %.0f GB used", st.System.HomeUsedGB, st.System.HomeTotalGB))
			if st.Idle.StopAt != nil {
				kv(&rows, "stops", "at "+st.Idle.StopAt.Local().Format("15:04")+sDim.Render(", if it stays idle  ·  salvo keep "+v.Name+" 2h"))
			} else if st.Idle.KeepUntil != nil {
				kv(&rows, "kept", "until "+st.Idle.KeepUntil.Local().Format("15:04"))
			}
		}
	} else {
		kv(&rows, "size", describeShape(v)+"  "+priceCell(v))
		idle := fmt.Sprintf("stops after %d idle minutes", v.Config.IdleMinutes)
		if v.Config.AlwaysOn {
			idle = "stays up until `salvo down`"
		}
		kv(&rows, "idle rule", idle)
	}
	kv(&rows, "connect", connectLine(v))
	if v.MonthCost > 0 {
		kv(&rows, "this month", engine.Money(v.MonthCost, v.Currency, 2))
	}
	fmt.Print(table(rows, 3))

	if len(v.Services) > 0 {
		fmt.Println()
		note := "services"
		if v.Config.Alerts {
			note += "  ·  Salvo tells you when one goes down"
		}
		fmt.Println("   " + sDim.Render(note))
		fmt.Print(serviceTable(v.Services))
	}
	if st != nil && len(st.Agents) > 0 {
		fmt.Println()
		fmt.Println("   " + sDim.Render("agents"))
		var ar [][]string
		for i, s := range st.Agents {
			if i >= 6 {
				break
			}
			mark := sFaint.Render("○")
			when := sDim.Render(engine.Ago(s.LastActive, time.Now()))
			if s.Active {
				mark, when = sOK.Render("●"), "working"
			}
			title := s.Tool
			if t, ok := tools.Get(s.Tool); ok {
				title = t.Title
			}
			ar = append(ar, []string{"   " + mark, title, s.Project, when})
		}
		fmt.Print(table(ar, 2))
	}
	if st != nil && len(st.Tools) > 0 {
		fmt.Println()
		fmt.Println("   " + sDim.Render("tools"))
		fmt.Print(toolTable(st.Tools))
	}
}

func toolTable(state []agentapi.Tool) string {
	var rows [][]string
	for _, s := range state {
		t, _ := tools.Get(s.ID)
		mark, note := sOK.Render("✓"), s.Detail
		switch {
		case !s.Installed:
			mark, note = sErr.Render("✗"), "not installed"
		case s.LoggedIn != nil && !*s.LoggedIn:
			mark, note = sWarn.Render("!"), "login open"
		}
		rows = append(rows, []string{"   " + mark, t.Title, sDim.Render(s.Version), sDim.Render(note)})
	}
	return table(rows, 2)
}

// ensureUp returns the running server of a machine, and starts the machine
// first when it is off. Progress goes to the given printer.
func ensureUp(ctx context.Context, name string) (*provider.Server, *config.Machine, *config.Account, error) {
	m, acc, p, err := a.eng.Machine(name)
	if err != nil {
		return nil, nil, nil, err
	}
	srv, err := p.GetServer(ctx, provider.ServerName(name), m.Location)
	if err == nil && (engine.IsExisting(m) || !engine.LoadState(name).NeedsUp(srv)) {
		return srv, m, acc, nil
	}
	if err != nil && !errors.Is(err, provider.ErrNotFound) {
		return nil, nil, nil, err
	}
	res, err := a.eng.Up(ctx, name, engine.UpOptions{ReadyOnly: true})
	if err != nil {
		return nil, nil, nil, err
	}
	a.out.Close()
	return res.View.Server, m, acc, nil
}

// userTarget is the SSH login of the machine's user.
func userTarget(name string, m *config.Machine, srv *provider.Server, root bool) remote.Target {
	t := remote.Target{
		Host: srv.PublicIP, Port: srv.SSHPort, User: m.User, KeyPath: config.KeyPath(),
		KnownHosts: config.KnownHostsPath(), HostKeyAlias: engine.HostAlias(name), ControlDir: config.ControlDir(),
	}
	t.Pinned = engine.IsExisting(m)
	if root {
		t.User = "root"
	}
	return t
}

func cmdSSH() *cobra.Command {
	var root bool
	c := &cobra.Command{
		Use:   "ssh [machine] [-- command...]",
		Short: "Open a shell on a machine, and start the machine when it is off",
		Example: `  salvo ssh
  salvo ssh dev
  salvo ssh dev -- htop`,
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			var rest []string
			if i := cmd.ArgsLenAtDash(); i >= 0 {
				rest, args = args[i:], args[:i]
			}
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			if a.demo {
				return config.Errf("", "The demo cloud has no real servers, so there is nothing to log in to.")
			}
			srv, m, _, err := ensureUp(ctx, name)
			if err != nil {
				return err
			}
			// On a server of the user's own, Salvo's key opens the user's
			// account only. Root comes through sudo.
			viaSudo := root && engine.IsExisting(m)
			t := userTarget(name, m, srv, root && !viaSudo)
			tty := len(rest) == 0 || isTTY(os.Stdin)
			sshArgs := t.Args(tty)
			switch {
			case viaSudo && len(rest) > 0:
				sshArgs = append(sshArgs, "sudo -i bash -lc "+remote.Quote(shellLine(rest)))
			case viaSudo:
				sshArgs = append(sshArgs, "sudo -i")
			case len(rest) > 0:
				sshArgs = append(sshArgs, "bash -lc "+remote.Quote(shellLine(rest)))
			}
			bin, err := exec.LookPath("ssh")
			if err != nil {
				return config.Errf("Install OpenSSH.", "The ssh program is not installed.")
			}
			return syscall.Exec(bin, append([]string{"ssh"}, sshArgs...), os.Environ())
		}),
	}
	c.Flags().BoolVar(&root, "root", false, "log in as root")
	return c
}

func cmdRun() *cobra.Command {
	var down, detach bool
	var reason string
	c := &cobra.Command{
		Use:   "run [machine] -- command...",
		Short: "Run a job on a machine and keep the machine up while it runs",
		Long: `Run a command on a machine. Salvo starts the machine when it is off and keeps
it up for as long as the command runs, whatever the idle rule says. After the
command, the idle rule applies again, or use --down to stop at once.

With --detach the job goes on without your terminal: you can close the laptop,
and the machine stops itself when the job is done.`,
		Example: `  salvo run -- pnpm test
  salvo run big --down -- ./render.sh
  salvo run big --detach -- ffmpeg -i in.mov out.mp4`,
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			i := cmd.ArgsLenAtDash()
			if i < 0 || len(args[i:]) == 0 {
				return config.Errf("Example: salvo run -- pnpm test", "Put the command after two dashes.")
			}
			rest, args := args[i:], args[:i]
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			if a.demo {
				return config.Errf("", "The demo cloud has no real servers, so it cannot run a command.")
			}
			srv, m, _, err := ensureUp(ctx, name)
			if err != nil {
				return err
			}
			// Right after the first start the tools still install, and the
			// command may need one of them.
			if !engine.LoadState(name).ToolsReady {
				if err := a.eng.WaitTools(ctx, name); err != nil {
					return err
				}
				a.out.Close()
			}
			job := shellLine(rest)
			if reason == "" {
				reason = strings.Fields(rest[0])[0]
			}
			hold := "salvo hold --reason " + remote.Quote(reason) + " -- bash -lc " + remote.Quote(job)
			t := userTarget(name, m, srv, false)
			if detach {
				id := time.Now().Format("20060102-150405")
				log := "$HOME/.local/state/salvo/runs/" + id + ".log"
				// The braces matter: without them the shell would put the whole
				// line in the background, and that copy of the shell would keep
				// the SSH connection open until the job ends.
				script := "mkdir -p $HOME/.local/state/salvo/runs && { nohup setsid " + hold + " >" + log + " 2>&1 </dev/null & } && echo started"
				if _, err := t.Output(ctx, "bash -lc "+remote.Quote(script), remote.Opts{}); err != nil {
					return err
				}
				if a.json {
					a.out.Result(map[string]string{"machine": name, "run": id, "log": "~/.local/state/salvo/runs/" + id + ".log"})
					return nil
				}
				fmt.Println(" " + sOK.Render("✓") + " The job runs on " + sBold.Render(name) + ". The machine stays up until it is done.")
				fmt.Println("   " + sDim.Render("Follow it: ") + sCode.Render("salvo ssh "+name+" -- tail -f ~/.local/state/salvo/runs/"+id+".log"))
				return nil
			}
			c := t.Command(ctx, "bash -lc "+remote.Quote(hold), remote.Opts{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr, TTY: isTTY(os.Stdin)})
			runErr := c.Run()
			if down {
				if _, err := a.eng.Down(ctx, name, engine.DownOptions{Force: true, Reason: "salvo run --down"}); err != nil {
					return err
				}
			}
			if runErr != nil {
				var ee *exec.ExitError
				if errors.As(runErr, &ee) {
					return &exitError{ee.ExitCode()}
				}
				return runErr
			}
			return nil
		}),
	}
	c.Flags().BoolVar(&down, "down", false, "stop the machine when the command ends")
	c.Flags().BoolVar(&detach, "detach", false, "run in the background on the machine and return at once")
	c.Flags().StringVar(&reason, "reason", "", "what the job is; it shows in salvo status")
	return c
}

func cmdKeep() *cobra.Command {
	c := &cobra.Command{
		Use:   "keep [machine] <duration|off>",
		Short: "Do not stop a machine for a while, even when it is idle",
		Example: `  salvo keep 2h
  salvo keep dev 45m
  salvo keep dev off`,
		Args: cobra.RangeArgs(1, 2),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			dur := args[len(args)-1]
			name, err := machineArg(args[:len(args)-1])
			if err != nil {
				return err
			}
			if dur != "off" {
				d, err := time.ParseDuration(dur)
				if err != nil || d <= 0 {
					return config.Errf("Examples: 45m, 2h, 1h30m, off", "%q is not a time span.", dur)
				}
			}
			if err := a.eng.Keep(ctx, name, dur); err != nil {
				return err
			}
			if a.json {
				a.out.Result(map[string]string{"machine": name, "keep": dur})
				return nil
			}
			if dur == "off" {
				fmt.Println(" " + sOK.Render("✓") + " " + sBold.Render(name) + " follows its idle rule again.")
			} else {
				d, _ := time.ParseDuration(dur)
				fmt.Println(" " + sOK.Render("✓") + " " + sBold.Render(name) + " stays up until " + time.Now().Add(d).Format("15:04") + ".")
			}
			return nil
		}),
	}
	return c
}

func cmdCode() *cobra.Command {
	var editor string
	c := &cobra.Command{
		Use:   "code [machine] [folder]",
		Short: "Open a folder of a machine in your editor",
		Long: `Open a folder of a machine in VS Code, Cursor, Windsurf or Zed, over SSH. The
machine starts when it is off. Salvo takes the first editor that it finds, or
the one you name with --editor.`,
		Args:              cobra.MaximumNArgs(2),
		ValidArgsFunction: completeMachines,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			folder := ""
			if len(args) == 2 {
				folder, args = args[1], args[:1]
			} else if len(args) == 1 {
				if _, ok := a.cfg.Machines[args[0]]; !ok {
					folder, args = args[0], nil
				}
			}
			name, err := machineArg(args)
			if err != nil {
				return err
			}
			m, _, _, err := a.eng.Machine(name)
			if err != nil {
				return err
			}
			if !engine.SSHIncluded() {
				return config.Errf("Run once: salvo ssh-config --install", "Editors reach a machine through your SSH config, and Salvo is not in it yet.").WithCode(config.CodeSSHNotIncluded)
			}
			home, _ := os.UserHomeDir()
			folder = folderOnMachine(folder, m.User, home)
			host := "salvo-" + name
			names := editorNames
			if editor != "" {
				names = []string{editor}
			}
			for _, e := range names {
				bin := findEditor(e)
				if bin == "" {
					continue
				}
				var c *exec.Cmd
				if e == "zed" {
					c = exec.Command(bin, "ssh://"+host+folder)
				} else {
					c = exec.Command(bin, "--remote", "ssh-remote+"+host, folder)
				}
				if err := c.Start(); err != nil {
					return err
				}
				if a.json {
					a.out.Result(map[string]string{"machine": name, "editor": e, "folder": folder})
				} else {
					fmt.Println(" " + sOK.Render("✓") + " Opening " + folder + " on " + sBold.Render(name) + " in " + editorTitles[e] + ". The machine starts if it is off.")
				}
				return nil
			}
			if editor != "" {
				return config.Errf("Install "+editorTitle(editor)+", or choose another editor.", "Salvo did not find %s.", editorTitle(editor))
			}
			return config.Errf("Install VS Code, Cursor, Windsurf or Zed, or name one with --editor.", "Salvo found no editor.")
		}),
	}
	c.Flags().StringVar(&editor, "editor", "", "the editor: cursor, code, windsurf or zed")
	return c
}

// folderOnMachine is the full path on the machine of a folder that the user
// named. The shell here turns ~/dev/app into a path in the home folder of this
// computer (localHome), so such a path means the same place in the home folder
// on the machine.
func folderOnMachine(folder, user, localHome string) string {
	home := "/home/" + user
	if localHome != "" && localHome != "/" {
		if folder == localHome {
			folder = ""
		} else if rest, ok := strings.CutPrefix(folder, localHome+"/"); ok {
			folder = rest
		}
	}
	switch {
	case folder == "" || folder == "~":
		return home
	case strings.HasPrefix(folder, "/"):
		return folder
	}
	return home + "/" + strings.TrimPrefix(folder, "~/")
}

// cmdProxy is the ProxyCommand of Salvo's SSH config. ssh runs it for
// `ssh <machine>`. It finds the server, starts the machine when it is off,
// and then passes bytes between ssh and port 22 of the server.
func cmdProxy() *cobra.Command {
	c := &cobra.Command{
		Use:    "proxy <machine>",
		Short:  "Connect standard input and output to a machine's SSH port (for ssh's ProxyCommand)",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			name := args[0]
			// Everything a person should read goes to standard error:
			// standard output is the SSH connection.
			a.out = NewPrinter(os.Stderr, false)
			a.eng.Report = a.out.Event
			// When ssh gives up, its end of the pipes closes. A write must
			// then fail, not kill the process: a start in progress must
			// still roll back, so that no server stays behind.
			signal.Ignore(syscall.SIGPIPE)
			port := "22"
			if mm := a.cfg.Machines[name]; mm != nil && mm.Existing != nil && mm.Existing.Port != 0 {
				port = strconv.Itoa(mm.Existing.Port)
			}
			dial := func(ip string, wait time.Duration) net.Conn {
				conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, port), wait)
				if err != nil {
					return nil
				}
				return conn
			}
			var conn net.Conn
			// The fast way: the address of the last look still answers. An old
			// address may belong to somebody else by now.
			own := a.cfg.Machines[name] != nil && engine.IsExisting(a.cfg.Machines[name])
			if st := engine.LoadState(name); st.Server != nil && st.Op == nil &&
				(own || time.Since(st.StatusAt) < 5*time.Minute && !st.NeedsUp(st.Server)) {
				conn = dial(st.Server.PublicIP, 1500*time.Millisecond)
			}
			if conn == nil {
				srv, _, _, err := ensureUp(ctx, name)
				if err != nil {
					return err
				}
				engine.UpdateState(name, func(st *engine.LocalState) { st.Server = srv })
				for i := 0; i < 30 && conn == nil && ctx.Err() == nil; i++ {
					if conn = dial(srv.PublicIP, 3*time.Second); conn == nil {
						time.Sleep(time.Second)
					}
				}
				if conn == nil {
					return config.Errf("Look at it: salvo status "+name, "%s does not answer on its SSH port.", name)
				}
			}
			defer conn.Close()
			done := make(chan struct{}, 2)
			go func() { _, _ = io.Copy(conn, os.Stdin); done <- struct{}{} }()
			go func() { _, _ = io.Copy(os.Stdout, conn); done <- struct{}{} }()
			// ssh sends SIGHUP when it ends: then the connection is over too.
			select {
			case <-done:
			case <-ctx.Done():
			}
			return nil
		}),
	}
	return c
}

func cmdWatch() *cobra.Command {
	var interval time.Duration
	c := &cobra.Command{
		Use:   "watch",
		Short: "Print the state of every machine again and again (for the app)",
		Long: `Print the state of every machine as one JSON line, then again whenever it
changes or the interval is over. The macOS app runs this command.`,
		Args: cobra.NoArgs,
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			enc := json.NewEncoder(os.Stdout)
			repaired := map[string]bool{}
			var read time.Time // the age of the config that the watch uses
			// Commands that send an alert finish before the watch ends: the
			// app starts a new watch each time its panel opens.
			var sending sync.WaitGroup
			defer sending.Wait()
			frame := func(views []*engine.MachineView, early bool) error {
				f := map[string]any{"machines": views, "alerts": engine.RecentAlerts(20), "image_builds": engine.ImageBuilds(), "time": time.Now()}
				if early {
					f["early"] = true
				}
				return enc.Encode(f)
			}
			// The app waits for the first line. It comes as soon as the clouds
			// have said what runs, and says how old the rest is.
			soon := func(views []*engine.MachineView) {
				engine.MarkAlarms(views)
				_ = frame(views, true)
			}
			for {
				// The config may change while the watch runs.
				if info, err := os.Stat(config.Path()); err != nil || !info.ModTime().Equal(read) {
					if cfg, err := config.Load(); err == nil {
						a.cfg = cfg
						a.eng.Reload(cfg)
						if info != nil {
							read = info.ModTime()
						}
					}
				}
				views := a.eng.ListSoon(ctx, true, soon)
				soon = nil
				for _, v := range views {
					repairUnarmed(v, repaired, time.Now())
				}
				a.eng.RetryBuilds()
				a.eng.CheckAlerts(ctx, views)
				sending.Add(1)
				go func(eng *engine.Engine) {
					defer sending.Done()
					sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 40*time.Second)
					defer cancel()
					eng.SendAlerts(sctx)
				}(a.eng)
				if err := frame(views, false); err != nil {
					return nil
				}
				wait := interval
				for _, v := range views {
					if v.State == engine.StateStarting || v.State == engine.StateStopping {
						wait = 2 * time.Second
					}
				}
				select {
				case <-ctx.Done():
					return nil
				case <-time.After(wait):
				}
			}
		}),
	}
	c.Flags().DurationVar(&interval, "interval", 10*time.Second, "time between looks")
	return c
}

// unarmedGrace is how long a server may run unarmed before the watch steps
// in. A start arms the server a minute or two after it made it.
const unarmedGrace = 5 * time.Minute

// needsArming reports whether a machine runs on a server that Salvo made,
// that is not armed, and that no Salvo command works on. Such a server is
// left over from a start that was cut off. It never stops itself.
func needsArming(v *engine.MachineView, now time.Time) bool {
	return (v.State == engine.StateRunning && v.Status != nil && !v.Status.Armed || v.CutOff) &&
		!v.Existing && v.Op == nil && v.Server != nil &&
		!v.Server.Created.IsZero() && now.Sub(v.Server.Created) > unarmedGrace
}

// repairUnarmed runs `salvo up` for a left-over server, in a process of its
// own. Up arms a server that runs, so it stops itself when it is idle. Each
// server is tried once per watch, so a start that fails does not run again
// and again.
func repairUnarmed(v *engine.MachineView, tried map[string]bool, now time.Time) {
	if !needsArming(v, now) || tried[v.Server.ID] {
		return
	}
	tried[v.Server.ID] = true
	exe, err := os.Executable()
	if err != nil {
		return
	}
	args := []string{"up", v.Name, "--json"}
	if a.demo {
		args = append([]string{"--demo"}, args...)
	}
	c := exec.Command(exe, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if c.Start() == nil {
		go func() { _ = c.Wait() }()
	}
}

// shellLine turns the words after "--" into one shell command line. One word
// is a line of shell as it is, so that `salvo ssh dev -- 'cd app && make'`
// works. Several words are a command with its arguments, each kept whole.
func shellLine(words []string) string {
	if len(words) == 1 {
		return words[0]
	}
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = remote.Quote(w)
	}
	return strings.Join(quoted, " ")
}
