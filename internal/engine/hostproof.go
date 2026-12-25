package engine

// The first contact with a new machine.
//
// ssh takes any host key at a first contact. Somebody on the network path
// could answer in place of the new server, and the next thing that Salvo
// sends is the document that arms it, on Hetzner with the API token of the
// whole project.
//
// So Salvo puts a random number into the machine config, which reaches the
// server through the API of the cloud and not over this connection. The agent
// answers with a code made of that number and its host key. Only the real
// server knows the number, and the code fits only the real key.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"os/exec"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/agentapi"
	"github.com/AC40/salvo/internal/config"
)

// How long the check waits for an answer, and between two questions.
var (
	proofWait  = time.Minute
	proofPause = 2 * time.Second
)

// newHostProof makes the random number for a machine that has no pinned key,
// and remembers it until the check. It returns "" when a key is pinned.
//
// always is for a server that starts from the cloud's own Ubuntu. It shows a
// host key of its own at first, so it has something to prove even when the key
// of the machine is known.
func newHostProof(machine string, always bool) string {
	if LoadState(machine).HostProof != "" {
		// An earlier start was cut off before its check, so a key that is
		// pinned now was never proven.
		forgetHostKey(machine)
	}
	if !always && pinnedHostKey(machine) != "" {
		UpdateState(machine, func(st *LocalState) { st.HostProof = "" })
		return ""
	}
	proof := randomProof()
	UpdateState(machine, func(st *LocalState) { st.HostProof = proof })
	return proof
}

func randomProof() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // it never fails: see crypto/rand
	return hex.EncodeToString(b)
}

// firstContact is the name under which the first host key of a server is kept
// that starts from the cloud's own Ubuntu. No machine can have such a name.
func firstContact(machine string) string { return machine + "_first" }

// pinnedHostKey returns the pinned key of a machine as "<type> <base64>".
// ssh-keygen reads the file, because ssh may write host names as hashes.
func pinnedHostKey(machine string) string {
	out, err := exec.Command("ssh-keygen", "-F", HostAlias(machine), "-f", config.KnownHostsPath()).Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) >= 3 && !strings.HasPrefix(f[0], "#") {
			return f[1] + " " + f[2]
		}
	}
	return ""
}

// checkHostProof proves that the server at the other end is the one that
// Salvo made, when that is still open. When the check fails, Salvo forgets the
// key and the caller stops before anything of worth goes to the server.
//
// It must run before the server is armed, also when one login does several
// things: while LocalState.HostProof is set, no secret may go out. The agent
// must be up to date before it, because an old one cannot answer.
func (e *Engine) checkHostProof(ctx context.Context, name string, box Box) error {
	want := LoadState(name).HostProof
	if want == "" {
		return nil
	}
	err := e.proveHost(ctx, box, name, want, "salvo up "+name)
	if err != nil {
		forgetHostKey(name)
		return err
	}
	UpdateState(name, func(st *LocalState) { st.HostProof = "" })
	return nil
}

// proveHost asks the server at the other end of box for the proof of its host
// key. want is the number that only the real server knows; without one nothing
// can be proven, and that is an error. again is the command to try again with.
func (e *Engine) proveHost(ctx context.Context, box Box, title, want, again string) error {
	if e.AgentBinary == nil || e.AgentVersion == "" {
		// Without the agent inside, this is a build for development, and the
		// agent on the server may be too old to answer.
		return nil
	}
	if want == "" {
		return config.Errf("Delete it and start again: salvo down "+title,
			"Salvo cannot tell any more whether this server is really %s, so it sent nothing secret to it.", title)
	}
	got, key, err := box.HostProof(ctx)
	// A connection can break, and the metadata service can be slow. Only an
	// answer that is wrong ends this at once.
	for deadline := time.Now().Add(proofWait); err != nil && ctx.Err() == nil && time.Now().Before(deadline); {
		time.Sleep(proofPause)
		got, key, err = box.HostProof(ctx)
	}
	if err == nil && key != "" && hmac.Equal([]byte(got), []byte(agentapi.HostProof(want, key))) {
		return nil
	}
	box.Close()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	why := "Its host key is not the one of the server that Salvo made."
	if err != nil {
		why = err.Error()
	}
	return config.Errf("Somebody on this network may answer in its place. Try again from another network: "+again,
		"Salvo could not prove that this server is %s, so it sent nothing secret to it. %s", title, why)
}
