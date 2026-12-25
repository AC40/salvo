package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/AC40/salvo/internal/agentapi"
)

// PrintHostProof answers the CLI at its first contact: a code made of the
// random number in the machine config and the host key that this server shows.
// With it the CLI knows that nobody answers in this server's place. The number
// comes from the metadata service each time, so it is in no file.
func (e *Env) PrintHostProof() error {
	if !e.isRoot() {
		return errors.New("host-proof must run as root")
	}
	m, err := e.fetchMachine()
	if err != nil {
		return err
	}
	if m.HostProof == "" {
		return errors.New("the machine config of this server has no proof")
	}
	for _, f := range []string{volumeSSHDir + "/" + hostKeyName + ".pub", etcSSHDir + "/" + hostKeyName + ".pub"} {
		if k := strings.Fields(e.readTrim(f)); len(k) >= 2 {
			fmt.Fprintln(e.Stdout, agentapi.HostProof(m.HostProof, k[0]+" "+k[1]))
			return nil
		}
	}
	return errors.New("this server has no SSH host key")
}
