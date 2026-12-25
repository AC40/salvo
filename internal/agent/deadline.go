package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// A build server must not outlive its build, also when the computer that
// started it went to sleep or lost its network. So the CLI gives it a
// deadline right after its boot, and the server deletes itself then.
//
// The token and the timer are in /run, which is memory. Neither gets into the
// image that is made from the disk of this server.

// SetDeadline reads an Arm document with the secrets for the delete, and
// starts the timer.
func (e *Env) SetDeadline(args []string, r io.Reader) error {
	if !e.isRoot() {
		return errors.New("deadline must run as root")
	}
	if len(args) != 2 || args[0] != "--after" {
		return errors.New("use: deadline --after 30m")
	}
	after, err := time.ParseDuration(args[1])
	if err != nil || after < time.Minute || after > 24*time.Hour {
		return fmt.Errorf("%q is not a time between 1m and 24h", args[1])
	}
	if m, err := e.loadMachine(); err == nil && m.Role != agentapi.RoleBuilder {
		return errors.New("only a build server has a deadline")
	}
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return err
	}
	var arm agentapi.Arm
	if json.Unmarshal(data, &arm) != nil {
		// The error could quote the input, and the input holds a secret.
		return errors.New("the input is not an Arm document in JSON form")
	}
	if err := e.mkdir(agentapi.RunDir, 0o755); err != nil {
		return err
	}
	if len(arm.Secrets) > 0 {
		if err := e.writeJSON(runSecrets, arm.Secrets, 0o600); err != nil {
			return fmt.Errorf("could not store the secrets for the delete: %v", err)
		}
	}
	arm.Secrets = nil
	if err := e.writeJSON(deadlineFile, arm, 0o600); err != nil {
		return err
	}
	if _, err := e.run("systemd-run", "--quiet", "--on-active="+fmt.Sprint(int(after.Seconds())), "--timer-property=AccuracySec=5s",
		"--unit", "salvo-deadline", "--description", "Salvo: delete this build server", agentapi.AgentPath, "expire"); err != nil {
		return fmt.Errorf("the timer did not start: %v", err)
	}
	fmt.Fprintf(e.Stdout, "This server deletes itself in %s.\n", minutes(after))
	return nil
}

// Expire deletes a build server whose time is over. It does not give up: each
// hour of a forgotten server costs money.
func (e *Env) Expire() error {
	if !e.isRoot() {
		return errors.New("expire must run as root")
	}
	var arm agentapi.Arm
	if err := e.readJSON(deadlineFile, &arm); err != nil {
		return errors.New("this server has no deadline")
	}
	secrets := e.loadSecrets()
	for try := 0; ; try++ {
		err := e.deleteSelf(selfDelete{Machine: e.machineProvider(), Arm: arm, Secrets: secrets})
		if err == nil {
			e.logf("the time of this build server is over. The cloud accepted the delete")
			return nil
		}
		e.logf("this build server could not delete itself: %s", strings.TrimSuffix(err.Error(), "."))
		if try >= 60*24 {
			return err
		}
		e.Sleep(time.Minute)
	}
}
