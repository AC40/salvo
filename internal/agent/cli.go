package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

const friendlyHelp = `salvo: this server exists only while it does work.

  salvo status              what keeps the server up, and when it deletes itself
  salvo keep 2h             no auto-stop for the next 2 hours (45m, 3h, 1d)
  salvo keep off            end the keep
  salvo hold -- <command>   run a command and keep the server up while it runs
  salvo hold ls             the holds that are open
  salvo down                stop this server and delete it now
  salvo help                this text

Only /home is kept. It is a volume that outlives the server. Everything else
is new on the next server. The server is idle when nobody is logged in over
SSH, no coding agent writes, no hold or keep is open and the processors rest.
An executable script in ~/.config/salvo/busy.d that ends with status 0 also
keeps the server up.
`

const agentHelp = `salvo-agent runs on a Salvo server. The Salvo CLI calls it over SSH.

  salvo-agent install                    write the systemd units (image recipe)
  salvo-agent prepare                    set the machine up at boot (systemd)
  salvo-agent bootstrap                  install and prepare in one step, on a
                                         server that has no Salvo image
  salvo-agent setup                      install the tools; reads the scripts from
                                         standard input and returns at once
  salvo-agent deadline --after <duration>
                                         a build server deletes itself then
  salvo-agent watch                      the watch loop (systemd)
  salvo-agent arm                        read the Arm document from standard input
  salvo-agent attach                     watch a server that Salvo did not make;
                                         reads the machine config from standard input
  salvo-agent detach                     take the agent off such a server again
  salvo-agent host-proof                 prove the SSH host key to the CLI
  salvo-agent status [--json]            print the status
  salvo-agent keep <duration>|off        no auto-stop until then
  salvo-agent hold [--reason r] [--for d] -- <command...>
                                         run a command and keep the server up
  salvo-agent hold ls [--json]           the holds that are open
  salvo-agent stop [--reason r] [--no-delete]
                                         stop everything, unmount the volume,
                                         delete the server
  salvo-agent sessions [--json]          the session records on the volume
  salvo-agent version                    the version
`

// Main runs the agent with the arguments of the process and returns the
// exit status.
func Main(argv []string) int {
	e := NewEnv()
	prog := "salvo-agent"
	if len(argv) > 0 {
		prog = filepath.Base(argv[0])
		argv = argv[1:]
	}
	return e.Run(prog, argv)
}

// Run runs one command. prog is the name the program was called by: through
// the link `salvo` it shows the short command set for people.
func (e *Env) Run(prog string, args []string) int {
	friendly := prog == "salvo"
	help := agentHelp
	if friendly {
		help = friendlyHelp
	}
	if len(args) == 0 {
		fmt.Fprint(e.Stdout, help)
		return 0
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(e.Stdout, help)
		return 0
	case "version", "--version":
		fmt.Fprintln(e.Stdout, Version)
		return 0
	case "status":
		return e.fail(e.printStatus(hasFlag(rest, "--json")))
	case "keep":
		if len(rest) == 0 {
			if t := e.keepUntil(); t != nil {
				fmt.Fprintf(e.Stdout, "No auto-stop until %s.\n", clock(*t, e.Now()))
			} else {
				fmt.Fprintln(e.Stdout, "No keep is set. Use for example `"+prog+" keep 2h`.")
			}
			return 0
		}
		return e.fail(e.Keep(strings.Join(rest, "")))
	case "hold":
		return e.holdCommand(rest)
	case "stop", "down":
		return e.stopCommand(cmd, rest)
	case "sessions":
		if !e.isRoot() {
			return e.viaSudo(append([]string{cmd}, rest...))
		}
		return e.fail(e.printSessions(hasFlag(rest, "--json")))
	case "arm":
		return e.fail(e.ArmFrom(e.Stdin))
	case "host-proof":
		return e.fail(e.PrintHostProof())
	case "attach":
		return e.fail(e.Attach(e.Stdin))
	case "detach":
		return e.fail(e.Detach())
	case "install":
		return e.fail(e.Install())
	case "prepare":
		return e.fail(e.Prepare())
	case "watch":
		return e.fail(e.Watch())
	case "bootstrap":
		return e.fail(e.Bootstrap())
	case "setup":
		return e.fail(e.StartSetup(e.Stdin))
	case "setup-run":
		return e.fail(e.RunSetup())
	case "deadline":
		return e.fail(e.SetDeadline(rest, e.Stdin))
	case "expire":
		return e.fail(e.Expire())
	}
	fmt.Fprintf(e.Stderr, "%s: unknown command %q. Run `%s help`.\n", prog, cmd, prog)
	return 2
}

// fail prints an error for the user and turns it into an exit status.
func (e *Env) fail(err error) int {
	if err == nil {
		return 0
	}
	msg := err.Error()
	if !strings.HasSuffix(msg, ".") && !strings.HasSuffix(msg, "`") {
		msg += "."
	}
	fmt.Fprintln(e.Stderr, strings.ToUpper(msg[:1])+msg[1:])
	return 1
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

// viaSudo runs the same command again as root. The machine's user has sudo
// without a password.
func (e *Env) viaSudo(args []string) int {
	self := agentapi.AgentPath
	if !e.exists(self) {
		self, _ = os.Executable()
	}
	proc, err := e.Start(append([]string{"sudo", "-n", self}, args...))
	if err != nil {
		fmt.Fprintf(e.Stderr, "This command needs root, and sudo did not start: %v.\n", err)
		return 1
	}
	return proc.Wait()
}

func (e *Env) holdCommand(args []string) int {
	if len(args) > 0 && (args[0] == "ls" || args[0] == "list") {
		return e.fail(e.printHolds(hasFlag(args[1:], "--json")))
	}
	var reason string
	var limit time.Duration
	for len(args) > 0 {
		a := args[0]
		switch {
		case a == "--":
			args = args[1:]
			code, err := e.Hold(reason, limit, args)
			if err != nil {
				e.fail(err)
			}
			return code
		case a == "--reason" && len(args) > 1:
			reason, args = args[1], args[2:]
		case strings.HasPrefix(a, "--reason="):
			reason, args = strings.TrimPrefix(a, "--reason="), args[1:]
		case a == "--for" && len(args) > 1:
			d, err := parseKeepDuration(args[1])
			if err != nil {
				return e.fail(err)
			}
			limit, args = d, args[2:]
		case strings.HasPrefix(a, "--for="):
			d, err := parseKeepDuration(strings.TrimPrefix(a, "--for="))
			if err != nil {
				return e.fail(err)
			}
			limit, args = d, args[1:]
		case strings.HasPrefix(a, "-"):
			fmt.Fprintf(e.Stderr, "Unknown option %q. Use: hold [--reason r] [--for d] -- <command...>\n", a)
			return 2
		default:
			// The command starts here, without the `--`.
			code, err := e.Hold(reason, limit, args)
			if err != nil {
				e.fail(err)
			}
			return code
		}
	}
	code, err := e.Hold(reason, limit, nil)
	if err != nil {
		e.fail(err)
	}
	return code
}

func (e *Env) stopCommand(cmd string, args []string) int {
	if err := e.refuseStopExisting(); err != nil {
		return e.fail(err)
	}
	var opt StopOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--no-delete":
			opt.NoDelete = true
		case a == "--reason" && i+1 < len(args):
			i++
			opt.Reason = args[i]
		case strings.HasPrefix(a, "--reason="):
			opt.Reason = strings.TrimPrefix(a, "--reason=")
		default:
			fmt.Fprintf(e.Stderr, "Unknown option %q. Use: %s [--reason r] [--no-delete]\n", a, cmd)
			return 2
		}
	}
	if opt.Reason == "" {
		opt.Reason = "salvo down"
		if cmd == "down" {
			opt.Reason = "salvo down on the server"
		}
	}
	if !e.isRoot() {
		if cmd == "down" {
			fmt.Fprintln(e.Stdout, "Stopping this server and deleting it. The volume keeps everything in /home.")
		}
		sudoArgs := []string{"stop", "--reason", opt.Reason}
		if opt.NoDelete {
			sudoArgs = append(sudoArgs, "--no-delete")
		}
		return e.viaSudo(sudoArgs)
	}
	// A stop ends the login sessions of the user and stops Tailscale. When
	// the caller sits in such a session, or came in over Tailscale, the
	// stop would end itself half way. So the work runs in a unit of its
	// own, and this process only waits for it.
	if e.Getenv("INVOCATION_ID") == "" && e.Getenv("SALVO_STOP_INLINE") == "" {
		if code, ok := e.stopDetached(opt); ok {
			return code
		}
	}
	return e.fail(e.Stop(opt))
}

// stopDetached runs the stop as a transient systemd unit and waits for it.
// The second result is false when the unit did not run; the caller then
// stops in its own process.
func (e *Env) stopDetached(opt StopOptions) (int, bool) {
	before := e.Now().Add(-time.Second)
	args := []string{
		"--unit", fmt.Sprintf("salvo-stop-%d", e.Now().Unix()),
		"--description", "Salvo: stop this server",
		"--quiet", "--collect", "--wait",
		agentapi.AgentPath, "stop", "--reason", opt.Reason,
	}
	if opt.NoDelete {
		args = append(args, "--no-delete")
	}
	_, _ = e.Runner.Run(context.Background(), Cmd{Name: "systemd-run", Args: args, Timeout: 15 * time.Minute})
	st, ok := e.loadStop()
	if !ok || st.Updated.Before(before) {
		return 0, false
	}
	switch st.Phase {
	case phaseStopped:
		fmt.Fprintln(e.Stdout, "stopped")
		return 0, true
	case phaseDeleting:
		fmt.Fprintln(e.Stdout, "The cloud accepted the delete. This server goes away now.")
		return 0, true
	case phaseFailed:
		m, _ := e.loadMachine()
		name := "<machine>"
		if m != nil {
			name = m.Name
		}
		fmt.Fprintf(e.Stderr, "This server could not delete itself: %s. It keeps billing. Run `salvo down %s` on your computer.\n", strings.TrimSuffix(st.Error, "."), name)
		return 1, true
	}
	fmt.Fprintln(e.Stderr, "The stop did not finish. Look at `journalctl -u 'salvo-stop-*'` on the server.")
	return 1, true
}

// printSessions writes the session records as a JSON array or as a table.
func (e *Env) printSessions(asJSON bool) error {
	recs, err := e.readSessions()
	if err != nil {
		return fmt.Errorf("could not read %s: %v", agentapi.SessionsFile, err)
	}
	if asJSON {
		return json.NewEncoder(e.Stdout).Encode(recs)
	}
	if len(recs) == 0 {
		fmt.Fprintln(e.Stdout, "No sessions are recorded yet.")
		return nil
	}
	loc := e.Now().Location()
	for _, r := range recs {
		fmt.Fprintf(e.Stdout, "%s  %-10s  %6s h  %9s  %s\n",
			r.Start.In(loc).Format("2006-01-02 15:04"), r.Type, hoursText(r.BilledSeconds), money(r.Cost, r.Currency, 2), r.Reason)
	}
	return nil
}
