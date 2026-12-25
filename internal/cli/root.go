// Package cli is the salvo command: its subcommands, what they print in a
// terminal, and what they print as JSON for the macOS app.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/AC40/salvo/internal/agentbin"
	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/engine"
	"github.com/AC40/salvo/internal/secrets"

	// The clouds register themselves.
	_ "github.com/AC40/salvo/internal/provider/azure"
	_ "github.com/AC40/salvo/internal/provider/fake"
	_ "github.com/AC40/salvo/internal/provider/gcp"
	_ "github.com/AC40/salvo/internal/provider/hetzner"
)

// Version is set at build time.
var Version = "dev"

// app is the state of one run of the command.
type app struct {
	json bool
	demo bool
	cfg  *config.Config
	eng  *engine.Engine
	out  *Printer
}

var a = &app{}

// exitError carries an exit status without a message.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// demoDir is the folder that holds everything of the demo cloud.
func demoDir() string {
	if d := os.Getenv("SALVO_DEMO_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "salvo-demo")
}

// demoFoldersInUse says whether the config and the state are those of the demo.
func demoFoldersInUse() bool {
	return config.Dir() == filepath.Join(demoDir(), "config") && config.StateDir() == filepath.Join(demoDir(), "state")
}

// load reads the config and makes the engine. Every command that touches
// machines calls it first.
func (a *app) load() error {
	// The variable alone must select the demo: the app sets it for every
	// process, and a demo that falls back to the real accounts would be a trap.
	if os.Getenv("SALVO_DEMO") == "1" {
		a.demo = true
	}
	// An engine that was made for the real machines must not serve the demo.
	if a.eng != nil && (!a.demo || demoFoldersInUse()) {
		return nil
	}
	if a.demo {
		// The demo has its own folders, so that it never mixes with real machines.
		base := demoDir()
		os.Setenv("SALVO_CONFIG_DIR", filepath.Join(base, "config"))
		os.Setenv("SALVO_STATE_DIR", filepath.Join(base, "state"))
		os.Setenv("SALVO_SECRETS_FILE", filepath.Join(base, "config", "secrets.json"))
		// Nothing of the demo is written outside its folder: not the Include
		// line of the SSH config, and not the agent skill.
		os.Setenv("SALVO_USER_SSH_CONFIG", filepath.Join(base, "home", "ssh_config"))
		os.Setenv("SALVO_AGENT_HOME", filepath.Join(base, "home"))
		for _, d := range []string{".claude", ".codex"} {
			_ = os.MkdirAll(filepath.Join(base, "home", d), 0o755)
		}
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	a.cfg = cfg
	a.eng = engine.New(cfg, secrets.Open(config.Dir()), Version)
	a.eng.AgentVersion = agentbin.Version()
	a.eng.AgentBinary = agentbin.GetGzip
	a.eng.Detach = detach
	a.out = NewPrinter(os.Stdout, a.json)
	a.eng.Report = a.out.Event
	return nil
}

// detach starts this program again, in a process that goes on when this one
// ends and when the terminal closes. Its output goes to a log in the state
// folder.
func detach(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if a.demo {
		args = append([]string{"--demo"}, args...)
	}
	if err := os.MkdirAll(config.StateDir(), 0o700); err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(config.StateDir(), "background.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	c := exec.Command(exe, args...)
	c.Dir = "/"
	c.Stdout, c.Stderr = log, log
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}

// fail prints an error in the form of the output mode and returns the exit error.
func (a *app) fail(err error) error {
	if a.out != nil {
		a.out.Close()
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return err
	}
	msg, hint, code := err.Error(), "", ""
	var ue *config.UserError
	if errors.As(err, &ue) {
		msg, hint, code = ue.Message, ue.Hint, ue.Code
	}
	if a.json {
		data, _ := json.Marshal(map[string]any{"error": map[string]string{"message": msg, "hint": hint, "code": code}})
		fmt.Fprintln(os.Stderr, string(data))
		return &exitError{1}
	}
	// A failed step already showed the message.
	if !engine.Reported(err) && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, " "+sErr.Render("✗")+" "+msg)
		if hint != "" {
			fmt.Fprintln(os.Stderr, "   "+sDim.Render(hint))
		}
	}
	return &exitError{1}
}

// run wraps a command function: load, run, print errors in one way.
func run(fn func(ctx context.Context, cmd *cobra.Command, args []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if err := a.load(); err != nil {
			return a.fail(err)
		}
		// SIGHUP too: ssh ends its ProxyCommand with it when it gives up,
		// and a closed terminal sends it. Without a handler the process dies
		// on the spot, and a start in progress leaves a server behind that
		// is not armed, so it never stops itself.
		ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		if a.json {
			// The reader of the events is another program, for example the
			// app. When it quits, Go would end this process at its next line,
			// and a start would leave a server that is not armed. With a
			// handler the write just fails, and the start goes on.
			signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
		}
		err := fn(ctx, cmd, args)
		a.out.Close()
		if err != nil {
			return a.fail(err)
		}
		return nil
	}
}

// machineArg returns the machine to act on: the first argument, or the default.
func machineArg(args []string) (string, error) {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	return a.cfg.ResolveMachine(name)
}

// completeMachines offers machine names for shell completion.
func completeMachines(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return cfg.MachineNames(), cobra.ShellCompDirectiveNoFileComp
}

const banner = `Salvo: cloud machines that exist only while they work.`

// Root builds the command tree.
func Root() *cobra.Command {
	root := &cobra.Command{
		Use:           "salvo",
		Short:         banner,
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		Args:          cobra.NoArgs,
		// `salvo` alone: the setup when nothing is set up, the list otherwise.
		RunE: run(func(ctx context.Context, cmd *cobra.Command, args []string) error {
			if a.cfg.Empty() && !a.json && isTTY(os.Stdin) {
				return runSetup(ctx, setupOptions{})
			}
			return runList(ctx, true)
		}),
	}
	root.PersistentFlags().BoolVar(&a.json, "json", false, "print JSON for programs")
	root.PersistentFlags().BoolVar(&a.demo, "demo", false, "use the demo cloud: free, on this computer, for trying Salvo")
	root.SetVersionTemplate("salvo {{.Version}}\n")
	root.CompletionOptions.HiddenDefaultCmd = true

	root.AddGroup(
		&cobra.Group{ID: "daily", Title: "Every day:"},
		&cobra.Group{ID: "machines", Title: "Machines:"},
		&cobra.Group{ID: "setup", Title: "Setup:"},
		&cobra.Group{ID: "more", Title: "More:"},
	)
	add := func(group string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = group
			root.AddCommand(c)
		}
	}
	add("daily", cmdUp(), cmdDown(), cmdList(), cmdStatus(), cmdSSH(), cmdRun(), cmdKeep(), cmdCode(), cmdServices(), cmdAlerts())
	add("machines", cmdNew(), cmdAdd(), cmdSet(), cmdRemove(), cmdDefault(), cmdSizes(), cmdCost(), cmdAdopt())
	add("setup", cmdSetup(), cmdProvider(), cmdLogin(), cmdTools(), cmdTailscale(), cmdSSHConfig(), cmdSkill(), cmdConfig())
	add("more", cmdBake(), cmdDoctor(), cmdWatch(), cmdProxy(), cmdWOL(), cmdCatalog(), cmdDemoSeed(), cmdCompletion(root))
	root.SetHelpCommandGroupID("more")
	return root
}

// Main runs the command and returns the exit status.
func Main() int {
	// A demo flag in the environment lets the app run every command against
	// the demo cloud without changing its arguments.
	if os.Getenv("SALVO_DEMO") == "1" {
		a.demo = true
	}
	root := Root()
	if err := root.Execute(); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		msg := err.Error()
		// Cobra's own errors: unknown command, bad flag.
		fmt.Fprintln(os.Stderr, " "+sErr.Render("✗")+" "+strings.ToUpper(msg[:1])+msg[1:]+".")
		fmt.Fprintln(os.Stderr, "   "+sDim.Render("See: salvo help"))
		return 2
	}
	return 0
}
