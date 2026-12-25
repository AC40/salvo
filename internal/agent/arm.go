package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
)

// armDoc is /etc/salvo/arm.json: the Arm document without its secrets, and
// the names of the secrets that came with it. Everybody may read the file,
// so that `status` works without sudo.
type armDoc struct {
	agentapi.Arm
	SecretKeys []string `json:"secret_keys,omitempty"`
}

// loadArm reads the Arm document. The second result is false on a server
// that the CLI has not armed.
func (e *Env) loadArm() (agentapi.Arm, bool) {
	var a armDoc
	if err := e.readJSON(armFile, &a); err != nil {
		return agentapi.Arm{}, false
	}
	a.Arm.Secrets = nil
	return a.Arm, true
}

// armHasSecret reports whether the Arm document came with that secret.
func (e *Env) armHasSecret(key string) bool {
	var a armDoc
	if err := e.readJSON(armFile, &a); err != nil {
		return false
	}
	for _, k := range a.SecretKeys {
		if k == key {
			return true
		}
	}
	return false
}

// ArmFrom reads the Arm document from the CLI and stores it. From then on
// the watch loop may delete the server.
func (e *Env) ArmFrom(r io.Reader) error {
	if !e.isRoot() {
		return errors.New("arm must run as root")
	}
	data, err := io.ReadAll(io.LimitReader(r, 1<<20))
	if err != nil {
		return fmt.Errorf("could not read the Arm document: %v", err)
	}
	var arm agentapi.Arm
	if err := json.Unmarshal(data, &arm); err != nil {
		// The text of the error could quote the input, and the input can
		// hold a secret. So the message names no detail.
		return errors.New("the input is not an Arm document in JSON form")
	}
	switch arm.BillingUnit {
	case unitHour, unitSecond:
	case "":
		arm.BillingUnit = unitHour
	default:
		return fmt.Errorf("the billing unit %q is unknown. It must be \"hour\" or \"second\"", arm.BillingUnit)
	}
	if arm.Hourly < 0 {
		return errors.New("the price per hour is below zero")
	}
	now := e.Now()
	if arm.Created.IsZero() || arm.Created.After(now.Add(5*time.Minute)) {
		// Without a creation time, the paid hours count from the boot.
		arm.Created = e.booted().UTC()
	}

	doc := armDoc{Arm: arm}
	doc.Arm.Secrets = nil
	for k, v := range arm.Secrets {
		if v != "" {
			doc.SecretKeys = append(doc.SecretKeys, k)
		}
	}
	sort.Strings(doc.SecretKeys)

	// The secrets go to the volume, readable by root only. A server whose
	// volume is not mounted keeps them in memory-backed /run.
	if len(doc.SecretKeys) > 0 {
		target := runSecrets
		if e.volumeMounted() && e.exists(agentapi.StateDir) {
			target = agentapi.SecretsFile
		}
		if err := e.writeJSON(target, arm.Secrets, 0o600); err != nil {
			return fmt.Errorf("could not store the secrets for the delete: %v", err)
		}
	}
	if err := e.mkdir(agentapi.ConfigDir, 0o755); err != nil {
		return err
	}
	if err := e.writeJSON(armFile, doc, 0o644); err != nil {
		return fmt.Errorf("could not write %s: %v", armFile, err)
	}
	fmt.Fprintln(e.Stdout, "armed")
	return nil
}
