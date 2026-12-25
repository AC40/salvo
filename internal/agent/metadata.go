package agent

import "github.com/AC40/salvo/internal/agentapi"

// guardMetadata lets only root reach the metadata service of the cloud over
// HTTP.
//
// On Azure and Google Cloud that service hands out a token for the identity
// with which the server deletes itself, and the identity can do more than
// that: it can change the other servers of the resource group or project.
// Without the guard, every program and every container on the server can ask
// for the token, also a web app that fetches a link for a stranger. The
// machine's user has sudo and can still get it.
//
// Port 80 only: Google answers DNS at the same address. prepare calls this
// before Docker starts. A failure is not fatal, because the server works
// without the guard.
func (e *Env) guardMetadata(m *agentapi.Machine) {
	if m.Provider != cloudAzure && m.Provider != cloudGCP {
		return // Hetzner's service holds the machine config only, and no secret
	}
	to := []string{"-d", "169.254.169.254/32", "-p", "tcp", "--dport", "80"}
	rules := [][]string{
		// What programs on the server itself send.
		append(append([]string{"filter", "OUTPUT"}, to...), "-m", "owner", "!", "--uid-owner", "0", "-j", "REJECT"),
		// What containers send: it comes in from their bridge. Docker does
		// not touch this table.
		append(append([]string{"raw", "PREROUTING"}, to...), "-j", "DROP"),
	}
	for _, r := range rules {
		call := func(op string) []string {
			return append([]string{"-w", "10", "-t", r[0], op, r[1]}, r[2:]...)
		}
		if _, err := e.run("iptables", call("-C")...); err == nil {
			continue
		}
		if _, err := e.run("iptables", call("-I")...); err != nil {
			e.logf("programs on this server can reach the metadata service of the cloud: %v", err)
		}
	}
}
