package hetzner

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/AC40/salvo/internal/provider"
)

// StockUserData makes the user data of a server that starts from Hetzner's
// own Ubuntu image.
//
// On that image SSH opens only after cloud-init is done, 3 to 9 seconds after
// the network is up. The boot hook below runs first in that stage. It opens
// SSH for the same keys at once, so the engine can work while the rest of the
// system still boots. The agent finds the machine config in the comment line
// (see parseMachine in internal/agent/machine.go).
//
// On a server that has the agent already (a reboot) the hook does nothing.
func (p *Provider) StockUserData(machine []byte, authorizedKeys []string) []byte {
	var keys strings.Builder
	for _, k := range authorizedKeys {
		// One key per line and no quote: the text goes into a shell script.
		k = strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ", "'", "").Replace(k))
		if k != "" {
			keys.WriteString(k + "\n")
		}
	}
	return []byte(`Content-Type: multipart/mixed; boundary="salvo-part"
MIME-Version: 1.0

--salvo-part
Content-Type: text/cloud-config

#cloud-config
{"ssh_deletekeys": false, "preserve_hostname": true}
--salvo-part
Content-Type: text/cloud-boothook

#!/bin/sh
# salvo-machine: ` + strings.ReplaceAll(string(machine), "\n", " ") + `
[ -x /usr/local/bin/salvo-agent ] && exit 0
umask 077
mkdir -p /root/.ssh /run/sshd
chmod 755 /run/sshd
cat >>/root/.ssh/authorized_keys <<'SALVO_KEYS_EOF'
` + keys.String() + `SALVO_KEYS_EOF
[ -s /etc/ssh/ssh_host_ed25519_key ] || ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key
systemctl stop --no-block ssh.socket
/usr/sbin/sshd -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no -o PermitRootLogin=prohibit-password -o PidFile=/run/salvo-early-sshd.pid
--salvo-part--
`)
}

// speedHost is Hetzner's public speed test server of a location.
func speedHost(location string) string {
	letters := strings.TrimRight(location, "0123456789")
	switch location {
	case "fsn1", "nbg1", "hel1":
		return location + "-speed.hetzner.com"
	}
	return letters + "-speed.hetzner.com"
}

// Distances opens one connection to the speed test server of each location.
// It does not wait for the far ones: shortly after the third answer it returns.
func (p *Provider) Distances(ctx context.Context, locations []provider.Location) map[string]time.Duration {
	ctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = map[string]time.Duration{}
	)
	for _, l := range locations {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// The name lookup must not count as distance.
			addrs, err := net.DefaultResolver.LookupIP(ctx, "ip4", speedHost(l.ID))
			if err != nil || len(addrs) == 0 {
				return
			}
			var d net.Dialer
			start := time.Now()
			conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(addrs[0].String(), "443"))
			if err != nil {
				return
			}
			took := time.Since(start)
			_ = conn.Close()
			mu.Lock()
			out[l.ID] = took
			if len(out) == 3 {
				time.AfterFunc(60*time.Millisecond, cancel)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}
