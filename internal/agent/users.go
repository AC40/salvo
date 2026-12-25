package agent

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// account is one line of /etc/passwd.
type account struct {
	Name string
	UID  int
	GID  int
	Home string
}

// accounts reads /etc/passwd.
func (e *Env) accounts() []account {
	b, err := os.ReadFile(e.P("/etc/passwd"))
	if err != nil {
		return nil
	}
	var out []account
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) < 7 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, account{Name: f[0], UID: uid, GID: gid, Home: f[5]})
	}
	return out
}

// groupName returns the name of the group with the given ID, or "".
func (e *Env) groupName(gid int) string {
	b, err := os.ReadFile(e.P("/etc/group"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 3 && f[2] == strconv.Itoa(gid) {
			return f[0]
		}
	}
	return ""
}

// groupExists reports whether /etc/group has a group with that name.
func (e *Env) groupExists(name string) bool {
	b, err := os.ReadFile(e.P("/etc/group"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, name+":") {
			return true
		}
	}
	return false
}

// ensureUser makes sure that the account with uid 1000 has the name from the
// machine config. The image holds that account under the name `salvo`. The
// number never changes, because the files on the volume belong to it.
func (e *Env) ensureUser(user string) error {
	var current *account
	for _, a := range e.accounts() {
		a := a
		if a.UID == UserID {
			current = &a
		} else if a.Name == user {
			return fmt.Errorf("the account name %q is taken by another account on this image (uid %d). Choose another user name for the machine", user, a.UID)
		}
	}
	home := userHome(user)

	if current == nil {
		// Not a Salvo image, or somebody removed the account. Make it.
		args := []string{"-M", "-d", home, "-u", strconv.Itoa(UserID), "-U", "-s", "/bin/bash"}
		var groups []string
		for _, g := range []string{"sudo", "docker"} {
			if e.groupExists(g) {
				groups = append(groups, g)
			}
		}
		if len(groups) > 0 {
			args = append(args, "-G", strings.Join(groups, ","))
		}
		if _, err := e.run("useradd", append(args, user)...); err != nil {
			return fmt.Errorf("could not make the account %s: %v", user, err)
		}
		e.logf("made the account %s", user)
		return nil
	}

	if current.Name != user || current.Home != home {
		// The guest agent of a cloud can add an account at the same moment
		// and hold the lock on /etc/passwd, so try a few times.
		var err error
		for i := 0; i < 5; i++ {
			if current.Name != user {
				_, err = e.run("usermod", "-l", user, "-d", home, current.Name)
			} else {
				_, err = e.run("usermod", "-d", home, current.Name)
			}
			if err == nil {
				break
			}
			e.Sleep(2 * time.Second)
		}
		if err != nil {
			return fmt.Errorf("could not rename the account %s to %s: %v", current.Name, user, err)
		}
		e.logf("renamed the account %s to %s", current.Name, user)
	}

	// The group of the account has the same name as the account.
	if g := e.groupName(current.GID); g != "" && g != user && current.GID == UserID {
		if e.groupExists(user) {
			e.logf("the group name %s is taken, so the group %s keeps its name", user, g)
		} else if _, err := e.run("groupmod", "-n", user, g); err != nil {
			return fmt.Errorf("could not rename the group %s to %s: %v", g, user, err)
		}
	}
	return nil
}

// setLinger makes systemd start the user's own services at boot, without a
// login. The file is what `loginctl enable-linger` writes. We write it
// ourselves, because logind may not be ready this early in the boot.
func (e *Env) setLinger(user string) {
	dir := "/var/lib/systemd/linger"
	if err := os.MkdirAll(e.P(dir), 0o755); err != nil {
		e.logf("could not turn on lingering: %v", err)
		return
	}
	entries, _ := os.ReadDir(e.P(dir))
	for _, ent := range entries {
		// A file under the old name of the account would point at nobody.
		if ent.Name() != user && ent.Name() == "salvo" {
			os.Remove(e.P(dir + "/" + ent.Name()))
		}
	}
	if !e.exists(dir + "/" + user) {
		if err := os.WriteFile(e.P(dir+"/"+user), nil, 0o644); err != nil {
			e.logf("could not turn on lingering: %v", err)
		}
	}
	e.try("loginctl", "enable-linger", user)
}
