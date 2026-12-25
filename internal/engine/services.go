package engine

// The services that Salvo watches on a server.
//
// The user names services of a machine (config.Machine.Services). Each deep
// look at the machine then asks for their state, over the same SSH login that
// every other look uses, as the machine's user and without root. The agent on
// the server is not part of it, so a service watch also works on a server
// that Salvo only watches (config.Existing.WatchOnly) and needs no new agent.
//
// A service has one of three forms:
//
//	tailscaled    a systemd service of the system
//	user:rex      a systemd service of the machine's user
//	docker:redis  a Docker container
//
// What a dead service means for the user is in alerts.go.

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AC40/salvo/internal/config"
	"github.com/AC40/salvo/internal/remote"
)

// Service states.
const (
	ServiceUp       = "up"
	ServiceDown     = "down"
	ServiceStarting = "starting"
	// ServiceMissing: the server does not have the service.
	ServiceMissing = "missing"
	// ServiceUnknown: the machine is off, or the server gave no answer.
	ServiceUnknown = "unknown"
)

// Service is one service on a server.
type Service struct {
	ID string `json:"id"`
	// Title is the name for people: "Tailscale", "uptimekuma".
	Title string `json:"title"`
	// About is what the service says about itself.
	About string `json:"about,omitempty"`
	State string `json:"state"`
	// Detail is one short line: "failed with the exit code 1".
	Detail string `json:"detail,omitempty"`
	// Since is when the service came into its state.
	Since *time.Time `json:"since,omitempty"`
	// Restarts is how often systemd or Docker started it again after a crash.
	Restarts int `json:"restarts,omitempty"`
}

// Broken reports whether the service does not do its work.
func (s Service) Broken() bool { return s.State == ServiceDown || s.State == ServiceMissing }

// AvailableService is a service that a server has.
type AvailableService struct {
	Service
	// Own is true for a service that somebody set up on this server, in
	// contrast to one that came with a package of the system.
	Own bool `json:"own"`
	// System is true for a part of the system that nobody watches, such as
	// systemd-journald. The short list leaves it out.
	System  bool `json:"system,omitempty"`
	Watched bool `json:"watched,omitempty"`
}

const (
	userPrefix   = "user:"
	dockerPrefix = "docker:"
)

var serviceRE = regexp.MustCompile(`^(user:|docker:)?[A-Za-z0-9][A-Za-z0-9:_.@\\-]{0,200}$`)

// CleanServiceID brings a service name into the form of the config.
func CleanServiceID(s string) (string, error) {
	s = strings.TrimSuffix(strings.TrimSpace(s), ".service")
	if !serviceRE.MatchString(s) {
		return "", config.Errf("Examples: tailscaled, user:rex, docker:redis", "%q is not the name of a service.", s)
	}
	return s, nil
}

var serviceTitles = map[string]string{
	"tailscaled": "Tailscale", "docker": "Docker", "nginx": "nginx", "postgresql": "PostgreSQL", "caddy": "Caddy",
	"ssh": "SSH", "sshd": "SSH", "redis-server": "Redis", "mysql": "MySQL", "pihole-FTL": "Pi-hole",
}

// ServiceTitle is the name of a service for people.
func ServiceTitle(id string) string {
	if t, ok := serviceTitles[id]; ok {
		return t
	}
	_, name, ok := strings.Cut(id, ":")
	if !ok {
		return id
	}
	return name
}

// unitOf is the systemd unit of a service: "rex" is rex.service, and a name
// with another ending, such as backup.timer, is a unit already.
func unitOf(name string) string {
	for _, end := range []string{".timer", ".socket", ".mount", ".path", ".target"} {
		if strings.HasSuffix(name, end) {
			return name
		}
	}
	return name + ".service"
}

// servicesHead is the start of every script here. Docker may need root; the
// script asks sudo only when it needs no password.
const servicesHead = `exec 2>/dev/null
export LC_ALL=C
[ -n "$XDG_RUNTIME_DIR" ] || export XDG_RUNTIME_DIR="/run/user/$(id -u)"
dk() { command -v docker >/dev/null || return 1; if docker info >/dev/null; then docker "$@"; else sudo -n docker "$@"; fi; }
echo "Uptime=$(cut -d' ' -f1 /proc/uptime)"
`

const unitProps = "Id,Description,LoadState,ActiveState,SubState,Result,ExecMainStatus,NRestarts,StateChangeTimestampMonotonic"

// servicesScript asks for the state of the services: one block per service.
func servicesScript(ids []string) string {
	var b strings.Builder
	b.WriteString(servicesHead)
	for _, id := range ids {
		b.WriteString("echo " + remote.Quote("# "+id) + "\n")
		if name, ok := strings.CutPrefix(id, dockerPrefix); ok {
			b.WriteString(`dk inspect --type container -f 'Status={{.State.Status}}
Health={{if .State.Health}}{{.State.Health.Status}}{{end}}
ExitCode={{.State.ExitCode}}
Restarts={{.RestartCount}}
StartedAt={{.State.StartedAt}}
FinishedAt={{.State.FinishedAt}}
Image={{.Config.Image}}' ` + remote.Quote(name) + ` || { if dk info >/dev/null; then echo Status=missing; elif command -v docker >/dev/null; then echo Status=nodocker; else echo Status=missing; fi; }
`)
			continue
		}
		flag := ""
		name := id
		if n, ok := strings.CutPrefix(id, userPrefix); ok {
			flag, name = "--user ", n
		}
		b.WriteString("systemctl " + flag + "show -p " + unitProps + " -- " + remote.Quote(unitOf(name)) + "\n")
		if id == "tailscaled" {
			// The service can run while Tailscale is logged out or turned
			// off. The server is then off the tailnet all the same.
			b.WriteString(`echo "Backend=$(tailscale status --json --peers=false | sed -n 's/.*"BackendState": *"\([^"]*\)".*/\1/p' | head -n1)"` + "\n")
		}
	}
	b.WriteString("exit 0\n")
	return b.String()
}

// parseServices reads the answer of servicesScript.
func parseServices(ids []string, out string, now time.Time) []Service {
	blocks := map[string]map[string]string{}
	cur := map[string]string{}
	blocks[""] = cur
	for _, line := range strings.Split(out, "\n") {
		if id, ok := strings.CutPrefix(line, "# "); ok {
			cur = map[string]string{}
			blocks[id] = cur
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			cur[k] = strings.TrimSpace(v)
		}
	}
	uptime, _ := strconv.ParseFloat(blocks[""]["Uptime"], 64)
	list := make([]Service, 0, len(ids))
	for _, id := range ids {
		s := Service{ID: id, Title: ServiceTitle(id), State: ServiceUnknown}
		if kv := blocks[id]; len(kv) > 0 {
			if strings.HasPrefix(id, dockerPrefix) {
				readContainer(&s, kv)
			} else {
				readUnit(&s, kv, uptime, now)
			}
		}
		list = append(list, s)
	}
	return list
}

// readUnit fills a service from the properties of a systemd unit.
func readUnit(s *Service, kv map[string]string, uptime float64, now time.Time) {
	if d := kv["Description"]; d != unitOf(strings.TrimPrefix(s.ID, userPrefix)) {
		s.About = d
	}
	s.Restarts, _ = strconv.Atoi(kv["NRestarts"])
	if us, err := strconv.ParseFloat(kv["StateChangeTimestampMonotonic"], 64); err == nil && us > 0 && uptime > 0 {
		t := now.Add(-time.Duration((uptime - us/1e6) * float64(time.Second))).Truncate(time.Second)
		if !t.After(now) {
			s.Since = &t
		}
	}
	if kv["LoadState"] == "not-found" {
		s.State, s.Detail, s.Since = ServiceMissing, "not on this server", nil
		return
	}
	switch kv["ActiveState"] {
	case "active", "reloading", "refreshing":
		s.State = ServiceUp
		if b := kv["Backend"]; b != "" && b != "Running" && b != "Starting" {
			s.State, s.Since = ServiceDown, nil
			s.Detail = "the service runs, but Tailscale is " + map[string]string{
				"NeedsLogin": "not signed in", "NeedsMachineAuth": "not approved in the tailnet", "Stopped": "turned off",
			}[b]
			if strings.HasSuffix(s.Detail, "is ") {
				s.Detail += b
			}
		}
	case "activating":
		if strings.HasPrefix(kv["SubState"], "auto-restart") {
			s.State, s.Detail = ServiceDown, "it crashes, and systemd starts it again and again"
			return
		}
		s.State = ServiceStarting
	case "deactivating", "maintenance":
		s.State, s.Detail = ServiceDown, "stopping"
	case "failed":
		s.State, s.Detail = ServiceDown, failure(kv["Result"], kv["ExecMainStatus"])
	case "inactive":
		s.State, s.Detail = ServiceDown, "stopped"
	}
}

func failure(result, status string) string {
	switch result {
	case "exit-code":
		return "failed with the exit code " + status
	case "oom-kill":
		return "killed, because the server ran out of memory"
	case "signal", "core-dump":
		return "crashed"
	case "timeout":
		return "failed: it took too long to start or stop"
	case "watchdog":
		return "failed: it stopped answering"
	case "start-limit-hit":
		return "failed: it crashed too often, and systemd gave up"
	}
	return "failed"
}

// readContainer fills a service from the state of a Docker container.
func readContainer(s *Service, kv map[string]string) {
	s.About = kv["Image"]
	s.Restarts, _ = strconv.Atoi(kv["Restarts"])
	at := func(key string) {
		if t, err := time.Parse(time.RFC3339Nano, kv[key]); err == nil && t.Year() > 1 {
			t = t.Truncate(time.Second)
			s.Since = &t
		}
	}
	switch kv["Status"] {
	case "running":
		s.State = ServiceUp
		at("StartedAt")
		if kv["Health"] == "unhealthy" {
			s.State, s.Detail, s.Since = ServiceDown, "it runs, but its health check fails", nil
		}
	case "restarting":
		s.State, s.Detail = ServiceDown, "it crashes, and Docker starts it again and again"
	case "paused":
		s.State, s.Detail = ServiceDown, "paused"
	case "exited", "dead", "removing":
		s.State, s.Detail = ServiceDown, "stopped"
		if c := kv["ExitCode"]; c != "" && c != "0" {
			s.Detail = "stopped with the exit code " + c
		}
		at("FinishedAt")
	case "created":
		s.State, s.Detail = ServiceDown, "never started"
	case "nodocker":
		s.State, s.Detail = ServiceDown, "Docker does not run"
	case "missing":
		s.State, s.Detail = ServiceMissing, "not on this server"
	}
}

// listServicesScript prints every service that the server has loaded, and
// every container.
const listServicesScript = servicesHead + `echo '# system'
systemctl show '*.service' -p ` + unitProps + `,Type,FragmentPath,UnitFileState
echo '# user'
systemctl --user show '*.service' -p ` + unitProps + `,Type,FragmentPath,UnitFileState
echo '# docker'
dk ps -a --format '{{.Names}}	{{.Image}}	{{.State}}'
exit 0
`

// quietServices are parts of the system that the short list leaves out.
var quietServices = regexp.MustCompile(`^(systemd-|getty@|serial-getty@|user@|user-runtime-dir@|dbus|polkit|kmod|console-setup|keyboard-setup|alsa|plymouth|apparmor|apport|blk-availability|lvm2|multipath|snapd\.|cloud-|e2scrub|grub|modprobe@|initrd|setvtrgb|ufw|finalrd|gpu-manager|keyboxd|ssh-agent|gpg|dirmngr|pipewire|wireplumber|at-spi|xdg-|udisks|upower|rtkit|accounts-daemon|ModemManager|wpa_supplicant|networkd-dispatcher|packagekit|fwupd|irqbalance|rsyslog|google-|walinuxagent|hv-|open-vm-tools|vgauth|qemu-guest|salvo-)`)

// parseAvailable reads the answer of listServicesScript.
func parseAvailable(out string, now time.Time) []AvailableService {
	var list []AvailableService
	uptime := 0.0
	section := ""
	kv := map[string]string{}
	flush := func() {
		defer func() { kv = map[string]string{} }()
		id := strings.TrimSuffix(kv["Id"], ".service")
		if id == "" || kv["LoadState"] != "loaded" {
			return
		}
		// A unit that is neither on, nor enabled, nor failed is no service
		// that anybody counts on.
		enabled := strings.HasPrefix(kv["UnitFileState"], "enabled")
		if kv["ActiveState"] == "inactive" && (!enabled || kv["Type"] == "oneshot") {
			return
		}
		if section == "user" {
			id = userPrefix + id
		}
		a := AvailableService{Service: Service{ID: id, Title: ServiceTitle(id), State: ServiceUnknown}}
		readUnit(&a.Service, kv, uptime, now)
		p := kv["FragmentPath"]
		a.Own = strings.HasPrefix(p, "/etc/systemd/") || strings.Contains(p, "/.config/systemd/")
		a.System = !a.Own && (kv["Type"] == "oneshot" || quietServices.MatchString(strings.TrimPrefix(id, userPrefix)))
		list = append(list, a)
	}
	for _, line := range strings.Split(out, "\n") {
		if s, ok := strings.CutPrefix(line, "# "); ok {
			flush()
			section = s
			continue
		}
		switch section {
		case "":
			if v, ok := strings.CutPrefix(line, "Uptime="); ok {
				uptime, _ = strconv.ParseFloat(v, 64)
			}
		case "docker":
			f := strings.Split(line, "\t")
			if len(f) != 3 || f[0] == "" {
				continue
			}
			id := dockerPrefix + f[0]
			a := AvailableService{Service: Service{ID: id, Title: ServiceTitle(id), State: ServiceUnknown}, Own: true}
			readContainer(&a.Service, map[string]string{"Status": f[2], "Image": f[1]})
			list = append(list, a)
		default:
			if line == "" {
				flush()
			} else if k, v, ok := strings.Cut(line, "="); ok {
				kv[k] = strings.TrimSpace(v)
			}
		}
	}
	flush()
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.Own != b.Own {
			return a.Own
		}
		return strings.ToLower(a.Title) < strings.ToLower(b.Title)
	})
	return list
}

// serviceAliases are names that people use for a unit with another name.
var serviceAliases = map[string][]string{
	"tailscale": {"tailscaled"}, "postgres": {"postgresql"}, "redis": {"redis-server"}, "sshd": {"ssh"}, "ssh": {"sshd"},
	"mysql": {"mysqld", "mariadb"}, "apache": {"apache2", "httpd"}, "pihole": {"pihole-FTL"},
}

// matchService finds the service that the user means: the exact name first,
// then a known other name, then the one service whose name holds the word.
func matchService(want string, have []AvailableService) (string, error) {
	want, err := CleanServiceID(want)
	if err != nil {
		return "", err
	}
	names := append([]string{want}, serviceAliases[strings.ToLower(want)]...)
	for _, n := range names {
		for _, prefix := range []string{"", userPrefix, dockerPrefix} {
			for _, h := range have {
				if strings.EqualFold(h.ID, prefix+n) {
					return h.ID, nil
				}
			}
		}
	}
	var near []string
	for _, h := range have {
		if !h.System && strings.Contains(strings.ToLower(h.ID), strings.ToLower(want)) {
			near = append(near, h.ID)
		}
	}
	if len(near) == 1 {
		return near[0], nil
	}
	if len(near) > 1 {
		return "", config.Errf("Name one of them: "+strings.Join(near, ", "), "More than one service matches %q.", want)
	}
	return "", nil
}

// AvailableServices asks a running machine which services it has.
func (e *Engine) AvailableServices(ctx context.Context, name string) ([]AvailableService, error) {
	m, _, _, err := e.Machine(name)
	if err != nil {
		return nil, err
	}
	out, err := onRunning(ctx, e, name, func(ctx context.Context, m *config.Machine, box Box) (string, error) {
		out, err := box.UserOutput(ctx, m.User, listServicesScript)
		if err != nil {
			err = fmt.Errorf("%s did not list its services: %w", name, err)
		}
		return out, err
	})
	if err != nil {
		return nil, err
	}
	list := parseAvailable(out, e.Now())
	watched := map[string]bool{}
	for _, id := range m.Services {
		watched[id] = true
	}
	for i := range list {
		list[i].Watched = watched[list[i].ID]
	}
	return list, nil
}

// lookServices asks for the state of the machine's watched services.
func (e *Engine) lookServices(ctx context.Context, box Box, m *config.Machine) ([]Service, error) {
	if len(m.Services) == 0 {
		return nil, nil
	}
	out, err := box.UserOutput(ctx, m.User, servicesScript(m.Services))
	if err != nil {
		return nil, err
	}
	return parseServices(m.Services, out, e.Now()), nil
}

// unknownServices are the watched services of a machine that nobody can ask.
func unknownServices(ids []string) []Service {
	var out []Service
	for _, id := range ids {
		out = append(out, Service{ID: id, Title: ServiceTitle(id), State: ServiceUnknown})
	}
	return out
}

// ServiceChange is the answer to a change of the watched services.
type ServiceChange struct {
	Machine  string    `json:"machine"`
	Alerts   bool      `json:"alerts"`
	Services []Service `json:"services"`
	// AlertsTurnedOn is true when this change turned the alerts on.
	AlertsTurnedOn bool `json:"alerts_turned_on,omitempty"`
}

// Services returns the watched services of a machine with their state.
func (e *Engine) Services(ctx context.Context, name string) (*ServiceChange, error) {
	v, err := e.View(ctx, name, true)
	if err != nil {
		return nil, err
	}
	res := &ServiceChange{Machine: name, Alerts: v.Config.Alerts, Services: v.Services}
	if res.Services == nil {
		res.Services = []Service{}
	}
	return res, nil
}

// WatchServices adds services to the ones that Salvo watches on a machine.
// The server must be on: Salvo checks that it has them. The first service
// turns the alerts of the machine on.
func (e *Engine) WatchServices(ctx context.Context, name string, wanted []string) (*ServiceChange, error) {
	have, err := e.AvailableServices(ctx, name)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, w := range wanted {
		id, err := matchService(w, have)
		if err != nil {
			return nil, err
		}
		if id == "" {
			// A unit that is stopped, or that is no .service, is not in the
			// list. Ask for it by its exact name.
			if id, err = e.findService(ctx, name, w); err != nil {
				return nil, err
			}
		}
		ids = append(ids, id)
	}
	turnedOn := false
	if err := e.changeMachine(name, func(m *config.Machine) {
		turnedOn = len(m.Services) == 0 && !m.Alerts
		if turnedOn {
			m.Alerts = true
		}
		for _, id := range ids {
			if !contains(m.Services, id) {
				m.Services = append(m.Services, id)
			}
		}
	}); err != nil {
		return nil, err
	}
	res, err := e.Services(ctx, name)
	if err == nil {
		res.AlertsTurnedOn = turnedOn
	}
	return res, err
}

func (e *Engine) findService(ctx context.Context, name, want string) (string, error) {
	id, err := CleanServiceID(want)
	if err != nil {
		return "", err
	}
	out, err := onRunning(ctx, e, name, func(ctx context.Context, m *config.Machine, box Box) (string, error) {
		return box.UserOutput(ctx, m.User, servicesScript([]string{id}))
	})
	if err != nil {
		return "", err
	}
	if s := parseServices([]string{id}, out, e.Now())[0]; s.State == ServiceMissing || s.State == ServiceUnknown {
		return "", config.Errf("See what it has: salvo services ls "+name, "%s has no service %q.", name, want)
	}
	return id, nil
}

// UnwatchServices takes services off the watched ones.
func (e *Engine) UnwatchServices(name string, wanted []string) error {
	m, ok := e.Cfg.Machines[name]
	if !ok {
		return config.Errf("See your machines: salvo ls", "There is no machine named %q.", name)
	}
	var have []AvailableService
	for _, id := range m.Services {
		have = append(have, AvailableService{Service: Service{ID: id}})
	}
	drop := map[string]bool{}
	for _, w := range wanted {
		id, err := matchService(w, have)
		if err != nil {
			return err
		}
		if id == "" {
			return config.Errf("It watches: "+orText(strings.Join(m.Services, ", "), "nothing"), "Salvo does not watch %q on %s.", w, name)
		}
		drop[id] = true
	}
	return e.changeMachine(name, func(m *config.Machine) {
		var kept []string
		for _, id := range m.Services {
			if !drop[id] {
				kept = append(kept, id)
			}
		}
		m.Services = kept
	})
}

// changeMachine changes the saved config of a machine.
func (e *Engine) changeMachine(name string, fn func(m *config.Machine)) error {
	m, ok := e.Cfg.Machines[name]
	if !ok {
		return config.Errf("See your machines: salvo ls", "There is no machine named %q.", name)
	}
	fn(m)
	return e.Cfg.Save()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
