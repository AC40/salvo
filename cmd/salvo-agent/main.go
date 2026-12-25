// Command salvo-agent runs on each Salvo server. It mounts the volume as
// /home at boot, watches for activity, and deletes the server when it is
// idle. The logic is in internal/agent.
//
// Through the link /usr/local/bin/salvo it shows a short command set for
// people and coding agents on the server.
package main

import (
	"os"

	"github.com/AC40/salvo/internal/agent"
)

func main() {
	os.Exit(agent.Main(os.Args))
}
