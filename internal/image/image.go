// Package image holds the recipe of the Salvo system image: a shell script
// that turns a stock Ubuntu 24.04 server into the image that every Salvo
// server starts from.
//
// The engine uploads the agent to /usr/local/bin/salvo-agent, optionally a
// script to ExtraScriptPath, and then runs Script as root with the
// environment variable SALVO_EXTRA_PACKAGES="pkg1 pkg2". The script prints
// one line that starts with "==> " for each step.
package image

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"sort"
	"strings"
)

// ExtraScriptPath is where the engine puts a root shell script before it
// runs the recipe. The script installs the system parts of optional tools.
// The recipe runs it with bash after the base packages, Docker, Tailscale,
// the GitHub CLI and Node.js are there, and before `salvo-agent install`.
// The build fails when the script fails. The recipe deletes the file.
const ExtraScriptPath = "/root/salvo-extra.sh"

// LiveScript is the recipe for a machine that is in use (SALVO_LIVE in
// recipe.sh), as one script. extra is the content for ExtraScriptPath.
func LiveScript(extra string) string {
	const mark = "SALVO_EXTRA_SCRIPT_EOF"
	return "umask 077\ncat >" + ExtraScriptPath + " <<'" + mark + "'\n" + extra + "\n" + mark + "\numask 022\nexport SALVO_LIVE=1\n" + string(recipe)
}

// FreezeScript makes the disk of a build server ready for a snapshot while
// the server runs: it takes the SSH keys off, with the same unit that does it
// at a shutdown (salvo-seal in recipe.sh), and makes the disk read-only. The connection that runs it stays open, but no new one can open.
// The deadline of the server is in memory, so it still works.
const FreezeScript = `set -e
systemctl stop salvo-seal.service
for f in /root/.ssh/authorized_keys /home/*/.ssh/authorized_keys /etc/ssh/ssh_host_*_key; do
  if [ -e "$f" ]; then echo "$f must not get into the image" >&2; exit 1; fi
done
systemctl stop rsyslog.service cron.service unattended-upgrades.service >/dev/null 2>&1 || true
journalctl --relinquish-var >/dev/null 2>&1 || true
rm -rf /var/log/journal/*
sync
# The kernel writes everything out and makes every disk read-only.
echo u >/proc/sysrq-trigger
for i in $(seq 1 50); do
  if grep -q '^/dev/[^ ]* / ext4 ro' /proc/mounts; then echo frozen; exit 0; fi
  sleep 0.2
done
echo "the disk of the build server did not become read-only" >&2
exit 1
`

//go:embed recipe.sh
var recipe []byte

// Script returns the recipe. The caller must not change the bytes.
func Script() []byte {
	out := make([]byte, len(recipe))
	copy(out, recipe)
	return out
}

// Packages cleans a list of extra apt packages: no empty names, no doubles,
// in a fixed order.
func Packages(extra []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, p := range extra {
		for _, name := range strings.Fields(p) {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// Hash names a recipe together with its extra packages: 12 lower case hex
// digits, which is a legal label value on every cloud. An image with the
// same hash was built from the same script and the same packages. The order
// of the packages does not matter.
func Hash(extraPackages []string) string {
	h := sha256.New()
	h.Write(recipe)
	for _, p := range Packages(extraPackages) {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}
