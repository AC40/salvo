package agent

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	keysBegin = "# BEGIN SALVO (salvo-agent writes this block at each boot; put your own keys below it)"
	keysEnd   = "# END SALVO"
)

// mergeAuthorizedKeys puts the keys of the machine config into a marked block
// and keeps every other line of the file as it is.
//
// The block comes first. sshd uses the first line that matches a key, and on
// Azure and GCP cloud-init gives root a line for the same key that only
// prints "please login as another user". Our line must win.
func mergeAuthorizedKeys(existing string, keys []string) string {
	var rest []string
	inBlock := false
	for _, line := range strings.Split(strings.ReplaceAll(existing, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "# BEGIN SALVO"):
			inBlock = true
		case strings.HasPrefix(trimmed, "# END SALVO"):
			inBlock = false
		case !inBlock:
			rest = append(rest, line)
		}
	}
	// Cut the empty lines at both ends of what the user wrote.
	for len(rest) > 0 && strings.TrimSpace(rest[0]) == "" {
		rest = rest[1:]
	}
	for len(rest) > 0 && strings.TrimSpace(rest[len(rest)-1]) == "" {
		rest = rest[:len(rest)-1]
	}

	var b strings.Builder
	b.WriteString(keysBegin + "\n")
	seen := map[string]bool{}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] || strings.ContainsAny(k, "\r\n") {
			continue
		}
		seen[k] = true
		b.WriteString(k + "\n")
	}
	b.WriteString(keysEnd + "\n")
	if len(rest) > 0 {
		b.WriteString(strings.Join(rest, "\n") + "\n")
	}
	return b.String()
}

// installKeys writes the block into ~/.ssh/authorized_keys of one account.
func (e *Env) installKeys(home string, uid, gid int, keys []string) error {
	dir := filepath.Join(home, ".ssh")
	file := filepath.Join(dir, "authorized_keys")
	if err := os.MkdirAll(e.P(dir), 0o700); err != nil {
		return err
	}
	old, _ := os.ReadFile(e.P(file))
	merged := mergeAuthorizedKeys(string(old), keys)
	if merged != string(old) {
		if err := e.writeFile(file, []byte(merged), 0o600); err != nil {
			return err
		}
	}
	// sshd refuses keys in a folder that somebody else may write.
	_ = os.Chmod(e.P(dir), 0o700)
	_ = os.Chmod(e.P(file), 0o600)
	for _, p := range []string{dir, file} {
		if err := e.Chown(e.P(p), uid, gid); err != nil {
			return err
		}
	}
	return nil
}
