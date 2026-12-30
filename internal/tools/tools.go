// Package tools is the catalog of what a machine can have on it: the things a
// person would install and log in to by hand on a new development server.
//
// A tool has up to four parts, all shell scripts:
//
//   - System runs as root when the image is built. Everything that must live
//     outside /home goes here, because only /home outlives a server.
//   - Install runs as the user on the volume, once, and again when the tool
//     list changes. It must be safe to run again.
//   - Setup runs as the user after Install and after a login. It starts the
//     tool's services. It must be safe to run again.
//   - Check prints facts as key=value lines.
//
// A tool may also have a Login: one command that a person completes in the
// browser. Salvo runs it on the machine and opens the link on the user's
// computer.
package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/AC40/salvo/internal/agentapi"
)

// Tool is one entry of the catalog.
type Tool struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	// Group sorts the catalog: connect, agents, workspace, languages.
	Group string `json:"group"`
	// Default is true for tools that a new coding machine gets unless the user says no.
	Default bool `json:"default"`
	// BuiltIn tools are part of every image and cannot be turned off.
	BuiltIn bool `json:"built_in,omitempty"`
	// Needs lists tools that must be logged in before this one is set up.
	Needs []string `json:"needs,omitempty"`

	System string `json:"-"`
	// Host is the root part for a server that Salvo did not make, where no
	// Salvo image brought the system parts. Empty means System, when set.
	Host    string `json:"-"`
	Install string `json:"-"`
	Setup   string `json:"-"`
	Check   string `json:"-"`

	// Login is the command that a person completes. Empty when the tool has no login.
	Login string `json:"-"`
	// LoginTitle says what the login gives, for example "Sign in to Claude".
	LoginTitle string `json:"login_title,omitempty"`
	// LoginHelp is one or two plain sentences that show before the login starts.
	LoginHelp string `json:"login_help,omitempty"`
	// LoginInTerminal is true for a login that draws a list on the whole
	// screen and takes arrow keys. It works in a terminal only, so the app
	// opens one for it.
	LoginInTerminal bool
	// OpenPattern picks the link to open on the user's computer from the
	// output of Login. Nil means the first https link.
	OpenPattern *regexp.Regexp `json:"-"`
	// HasLogin mirrors Login != "" for JSON.
	HasLogin bool `json:"has_login"`
}

const (
	GroupConnect   = "connect"
	GroupAgents    = "agents"
	GroupWorkspace = "workspace"
	GroupLanguages = "languages"
)

// GroupTitle is one heading of the catalog.
type GroupTitle struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// GroupTitles are the headings of the catalog, in order.
var GroupTitles = []GroupTitle{
	{GroupConnect, "Connect"},
	{GroupAgents, "Coding agents"},
	{GroupWorkspace, "Workspace"},
	{GroupLanguages, "Languages"},
}

// userEnv is at the top of every user script. A script over SSH has no login
// profile of an interactive shell, so the PATH is set here.
const userEnv = `export PATH="$HOME/.local/bin:$HOME/.t3/bin:$HOME/.bun/bin:$HOME/.cargo/bin:$HOME/.local/go/bin:$HOME/go/bin:$HOME/.opencode/bin:$PATH"
export XDG_RUNTIME_DIR="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
export DBUS_SESSION_BUS_ADDRESS="${DBUS_SESSION_BUS_ADDRESS:-unix:path=$XDG_RUNTIME_DIR/bus}"
# Node.js from nvm, on a server that Salvo did not make.
if [ -s "$HOME/.nvm/nvm.sh" ] && ! command -v node >/dev/null 2>&1; then . "$HOME/.nvm/nvm.sh" >/dev/null 2>&1 || true; fi
has() { command -v "$1" >/dev/null 2>&1; }
`

var catalog = []Tool{
	{
		ID: "tailscale", Title: "Tailscale", Group: GroupConnect, Default: true, BuiltIn: true,
		Summary:    "A private network between your devices. The machine gets a fixed name that your laptop and phone can reach.",
		LoginTitle: "Add the machine to your tailnet",
		LoginHelp:  "A browser tab opens. Choose your tailnet and approve the machine.",
		Login:      `sudo tailscale up --hostname="$(hostname)" --operator="$USER" --ssh`,
		Check: `if has tailscale; then echo installed=1; echo "version=$(tailscale version 2>/dev/null | head -n1)"
  state="$(tailscale status --json 2>/dev/null | jq -r '.BackendState // empty')"
  if [ "$state" = Running ]; then echo logged_in=1; echo "detail=$(tailscale status --json | jq -r '.Self.DNSName' | sed 's/\.$//')"; else echo logged_in=0; fi
fi`,
	},
	{
		ID: "github", Title: "GitHub", Group: GroupConnect, Default: true, BuiltIn: true,
		Summary:    "The gh command and git access to your repositories.",
		LoginTitle: "Sign in to GitHub",
		LoginHelp:  "A browser tab opens. Enter the code that Salvo shows.",
		// gh asks nothing this way: it prints the code and the link, and
		// waits for the browser. Its note about a missing clipboard on the
		// server helps nobody, so it is cut.
		Login: `set -o pipefail
GH_PROMPT_DISABLED=1 gh auth login --hostname github.com --git-protocol https --web </dev/null 2>&1 | grep --line-buffered -v -i -e clipboard -e xsel`,
		// gh prints a tip with another link first. The page for the code is the one to open.
		OpenPattern: regexp.MustCompile(`(https://github\.com/login/device\S*)`),
		// git reaches GitHub over HTTPS with the gh login, so the machine
		// needs no SSH key in the GitHub account. Remotes that are written
		// in the SSH form keep working through the rewrite rules.
		Setup: `if has gh && gh auth status >/dev/null 2>&1; then
  gh auth setup-git >/dev/null 2>&1 || true
  git config --global --replace-all url."https://github.com/".insteadOf "git@github.com:" "git@github.com:"
  git config --global --add url."https://github.com/".insteadOf "ssh://git@github.com/"
fi`,
		Check: `if has gh; then echo installed=1; echo "version=$(gh --version | head -n1 | cut -d' ' -f3)"
  if gh auth status >/dev/null 2>&1; then echo logged_in=1
    # Every login, the active one first. An older gh prints no list: then the active one alone.
    names="$(gh auth status --hostname github.com --json hosts --jq '[.hosts["github.com"][] | select(.state=="success")] | sort_by(.active | not) | map(.login) | join(", ")' 2>/dev/null)"
    echo "detail=${names:-$(gh api user -q .login 2>/dev/null)}"
  else echo logged_in=0; fi
fi`,
	},
	{
		ID: "claude", Title: "Claude Code", Group: GroupAgents, Default: true,
		Summary:    "Anthropic's coding agent.",
		Install:    `has claude || curl --proto '=https' --tlsv1.2 -fsSL https://claude.ai/install.sh | bash >/dev/null`,
		LoginTitle: "Sign in to Claude",
		LoginHelp:  "A browser tab opens. Approve, then paste the code back when the terminal asks for it.",
		Login:      `claude auth login`,
		Check: `if has claude; then echo installed=1; echo "version=$(claude --version 2>/dev/null | head -n1 | cut -d' ' -f1)"
  if claude auth status >/dev/null 2>&1; then echo logged_in=1; else echo logged_in=0; fi
fi`,
	},
	{
		ID: "codex", Title: "Codex", Group: GroupAgents, Default: true,
		Summary:    "OpenAI's coding agent.",
		Install:    `has codex || npm install -g --silent @openai/codex >/dev/null`,
		LoginTitle: "Sign in to Codex",
		LoginHelp:  "A browser tab opens. Enter the code that the terminal shows. Log in here, and do not copy the login of another computer: two computers that share one login lock each other out.",
		Login:      `codex login --device-auth || codex login`,
		Check: `if has codex; then echo installed=1; echo "version=$(codex --version 2>/dev/null | head -n1 | awk '{print $NF}')"
  if codex login status >/dev/null 2>&1; then echo logged_in=1; else echo logged_in=0; fi
fi`,
	},
	{
		ID: "opencode", Title: "opencode", Group: GroupAgents,
		Summary:         "An open source coding agent that works with many model providers.",
		Install:         `has opencode || curl --proto '=https' --tlsv1.2 -fsSL https://opencode.ai/install | bash >/dev/null`,
		LoginTitle:      "Connect a model provider to opencode",
		Login:           `opencode auth login`,
		LoginInTerminal: true,
		Check: `if has opencode; then echo installed=1; echo "version=$(opencode --version 2>/dev/null | head -n1)"
  if [ -s "$HOME/.local/share/opencode/auth.json" ]; then echo logged_in=1; else echo logged_in=0; fi
fi`,
	},
	{
		ID: "t3", Title: "T3 Code", Group: GroupWorkspace, Default: true, Needs: []string{"tailscale"},
		Summary: "Run and steer agents on this machine from the T3 Code app on your Mac and phone.",
		Install: `has t3 || npm install -g --silent t3 >/dev/null`,
		Setup: `if has t3; then
  mkdir -p "$HOME/.t3/userdata"
  # A fixed port, so that the Tailscale HTTPS mapping stays right after a boot.
  grep -q '^T3CODE_PORT=' "$HOME/.t3/service.env" 2>/dev/null || echo "T3CODE_PORT=3773" >>"$HOME/.t3/service.env"
  settings="$HOME/.t3/userdata/settings.json"
  [ -f "$settings" ] || echo '{}' >"$settings"
  # Without this, a link from another T3 Code environment is refused.
  if [ "$(jq -r '.linkedEnvironmentsEnabled // false' "$settings")" != true ]; then
    tmp="$(mktemp)" && jq '. + {linkedEnvironmentsEnabled: true}' "$settings" >"$tmp" && mv "$tmp" "$settings"
  fi
  systemctl --user is-active -q t3code.service 2>/dev/null || t3 up --headless --lan >/dev/null 2>&1 || true
fi`,
		LoginTitle:  "Pair the T3 Code app with this machine",
		LoginHelp:   "The T3 Code app on this computer opens and adds the machine as an environment.",
		Login:       `t3 pair --tailscale --ttl 15m`,
		OpenPattern: regexp.MustCompile(`App link:\s*(t3code://\S+)`),
		Check: `if has t3; then echo installed=1; echo "version=$(t3 --version 2>/dev/null | head -n1 | awk '{print $NF}' | sed 's/^v//')"
  if systemctl --user is-active -q t3code.service 2>/dev/null; then echo "detail=running"; else echo "detail=not running"; fi
  # An app is paired when the server holds a session for it. Links from other
  # T3 Code environments are sessions too, but of a bot, so they do not count.
  # The mark that Salvo leaves covers an old t3 without this command, and the
  # moments after a pairing before the app has used its token.
  apps="$(t3 auth session list --json 2>/dev/null | jq -r '[.[] | select(.subject != "mcp-client" and .client.deviceType != "bot")] | length' 2>/dev/null)"
  if [ "${apps:-0}" -gt 0 ] 2>/dev/null || [ -f "$HOME/.t3/.salvo-paired" ]; then echo logged_in=1; else echo logged_in=0; fi
fi`,
	},
	{
		ID: "rex", Title: "Rex", Group: GroupWorkspace, Default: true, Needs: []string{"tailscale"},
		Summary: "The terminal multiplexer. Sessions on this machine show up in the Rex app and come back after a restart.",
		System: `if ! rex version 2>/dev/null | grep -q '^rex '; then
  curl --proto '=https' --tlsv1.2 -fsSL https://pkgs.superlogical.com/rex/install.sh | sh >/dev/null
fi`,
		// The Rex apps reach the server over the tailnet. tailnet:// listens
		// on the Tailscale addresses only, and Tailscale tells Rex who calls.
		Setup: `if has rex && systemctl --user show-environment >/dev/null 2>&1; then
  dir="$HOME/.config/systemd/user"
  if tailscale ip -4 >/dev/null 2>&1; then
    mkdir -p "$dir/rex.service.d"
    printf '%s\n' '# Written by Salvo.' '[Service]' 'ExecStart=' 'ExecStart=/usr/bin/rex server run --log-format text --extra-listen tailnet://:7297' >"$dir/rex.service.d/10-salvo.conf"
  fi
  rex server install >/dev/null 2>&1 || true
  systemctl --user daemon-reload
  systemctl --user enable rex.service >/dev/null 2>&1 || true
  systemctl --user is-active -q rex.service || systemctl --user start rex.service || true
fi`,
		Check: `if has rex; then echo installed=1; echo "version=$(rex version 2>/dev/null | head -n1 | awk '{print $2}')"
  if systemctl --user is-active -q rex.service 2>/dev/null; then
    name="$(tailscale status --json 2>/dev/null | jq -r 'if .BackendState == "Running" then .Self.DNSName else empty end' | sed 's/\.$//')"
    if [ -n "$name" ]; then echo "detail=http://$name:7297"; else echo "detail=running, over SSH only"; fi
  else echo "detail=not running"; fi
fi`,
	},
	{
		ID: "herdr", Title: "herdr", Group: GroupWorkspace,
		Summary: "An agent multiplexer for the terminal: all your agents in one window, with their state.",
		Install: `has herdr || curl --proto '=https' --tlsv1.2 -fsSL https://herdr.dev/install.sh | sh >/dev/null`,
		Check:   `if has herdr; then echo installed=1; echo "version=$(herdr --version 2>/dev/null | head -n1 | awk '{print $NF}')"; fi`,
	},
	{
		ID: "nomac", Title: "NoMac", Group: GroupWorkspace,
		Summary:    "Lets your agents rent a cloud Mac with Xcode for iOS and macOS builds. NoMac bills its own credit by the minute.",
		Install:    `has nomac || npm install -g --silent @nomac/cli >/dev/null`,
		LoginTitle: "Sign in to NoMac",
		LoginHelp:  "A browser tab opens. Check the code that Salvo shows, and approve.",
		Login:      `nomac login`,
		// The one page to open is the one for the code.
		OpenPattern: regexp.MustCompile(`(https://(?:[a-z0-9-]+\.)*nomac\.app/\S+)`),
		// The agents get NoMac's MCP server once there is a login for it to
		// use. claude refuses to add a name that is there already. codex
		// would replace it, so Salvo asks first: an entry of the user's own stays.
		Setup: `if has nomac && [ -s "$HOME/.nomac/credentials.json" ]; then
  if has claude; then claude mcp add -s user nomac -- nomac mcp >/dev/null 2>&1 </dev/null || true; fi
  if has codex && ! codex mcp get nomac >/dev/null 2>&1 </dev/null; then codex mcp add nomac -- nomac mcp >/dev/null 2>&1 </dev/null || true; fi
fi`,
		Check: `if has nomac; then echo installed=1; echo "version=$(nomac --version 2>/dev/null | head -n1)"
  if who="$(nomac whoami 2>/dev/null)"; then echo logged_in=1
    echo "detail=$(printf '%s\n' "$who" | sed -n 's/^org: *\(.*\) ([^()]*)$/\1/p' | head -n1)"
  else echo logged_in=0; fi
fi`,
	},
	{
		ID: "docker", Title: "Docker", Group: GroupWorkspace, Default: true, BuiltIn: true,
		Summary: "Containers, with Compose and Buildx. Named volumes stay between sessions.",
		Check:   `if has docker; then echo installed=1; echo "version=$(docker --version 2>/dev/null | sed 's/Docker version \([^,]*\).*/\1/')"; fi`,
	},
	{
		ID: "node", Title: "Node.js", Group: GroupLanguages, Default: true, BuiltIn: true,
		Summary: "Node.js LTS with npm. Global packages install into your home folder, so they stay.",
		Install: `has pnpm || npm install -g --silent pnpm >/dev/null 2>&1 || true`,
		Check:   `if has node; then echo installed=1; echo "version=$(node --version 2>/dev/null)"; fi`,
	},
	{
		ID: "python", Title: "Python", Group: GroupLanguages, Default: true, BuiltIn: true,
		Summary: "Python 3 with uv.",
		Check:   `if has python3; then echo installed=1; echo "version=$(python3 --version 2>/dev/null | cut -d' ' -f2)"; fi`,
	},
	{
		ID: "bun", Title: "Bun", Group: GroupLanguages,
		Summary: "The Bun JavaScript runtime.",
		Install: `has bun || curl --proto '=https' --tlsv1.2 -fsSL https://bun.sh/install | bash >/dev/null 2>&1`,
		Check:   `if has bun; then echo installed=1; echo "version=$(bun --version 2>/dev/null)"; fi`,
	},
	{
		ID: "go", Title: "Go", Group: GroupLanguages,
		Summary: "The Go toolchain, in your home folder.",
		Install: `if ! has go; then
  case "$(uname -m)" in x86_64) a=amd64 ;; aarch64 | arm64) a=arm64 ;; esac
  v="$(curl --proto '=https' --tlsv1.2 -fsSL 'https://go.dev/VERSION?m=text' | head -n1)"
  rm -rf "$HOME/.local/go" && mkdir -p "$HOME/.local"
  curl --proto '=https' --tlsv1.2 -fsSL "https://go.dev/dl/$v.linux-$a.tar.gz" | tar -C "$HOME/.local" -xz
fi`,
		Check: `if has go; then echo installed=1; echo "version=$(go version 2>/dev/null | awk '{print $3}' | sed 's/^go//')"; fi`,
	},
	{
		ID: "rust", Title: "Rust", Group: GroupLanguages,
		Summary: "Rust with rustup and cargo.",
		Install: `has cargo || curl --proto '=https' --tlsv1.2 -fsSL https://sh.rustup.rs | sh -s -- -y --no-modify-path >/dev/null 2>&1`,
		Check:   `if has cargo; then echo installed=1; echo "version=$(rustc --version 2>/dev/null | cut -d' ' -f2)"; fi`,
	},
}

func init() {
	for i := range catalog {
		catalog[i].HasLogin = catalog[i].Login != ""
	}
}

// All returns the catalog in display order.
func All() []Tool { return append([]Tool(nil), catalog...) }

// Get returns one tool.
func Get(id string) (Tool, bool) {
	for _, t := range catalog {
		if t.ID == id {
			return t, true
		}
	}
	return Tool{}, false
}

// Defaults are the tools of a new coding machine.
func Defaults() []string {
	var out []string
	for _, t := range catalog {
		if t.Default {
			out = append(out, t.ID)
		}
	}
	return out
}

// Clean returns the valid IDs of ids in catalog order, and the IDs that the
// catalog does not know. Unlike Normalize it adds no built-in tool: a server
// that Salvo did not make has no image with them.
func Clean(ids []string) (valid, unknown []string) {
	want := map[string]bool{}
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" {
			continue
		}
		if _, ok := Get(id); ok {
			want[id] = true
		} else {
			unknown = append(unknown, id)
		}
	}
	for _, t := range catalog {
		if want[t.ID] {
			valid = append(valid, t.ID)
		}
	}
	return valid, unknown
}

// Normalize returns the valid IDs of ids in catalog order, with every
// built-in tool added, and the IDs that the catalog does not know.
func Normalize(ids []string) (valid, unknown []string) {
	want := map[string]bool{}
	for _, id := range ids {
		id = strings.ToLower(strings.TrimSpace(id))
		if id == "" {
			continue
		}
		if _, ok := Get(id); ok {
			want[id] = true
		} else {
			unknown = append(unknown, id)
		}
	}
	for _, t := range catalog {
		if t.BuiltIn || want[t.ID] {
			valid = append(valid, t.ID)
		}
	}
	return valid, unknown
}

// Hash identifies a tool list, so that Salvo sees when it changed.
func Hash(ids []string) string {
	ids, _ = Normalize(ids)
	return HashOf(ids)
}

// HashOf identifies the exact tool list, with no built-in tool added.
func HashOf(ids []string) string {
	ids, _ = Clean(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:6])
}

// SystemScript is the root script that the image build runs after the base
// recipe. It holds the System part of every tool of the catalog, so that one
// image serves every machine whatever its tool list is.
func SystemScript() string {
	var sb strings.Builder
	sb.WriteString("set -euo pipefail\nexport DEBIAN_FRONTEND=noninteractive\n")
	for _, t := range catalog {
		if t.System == "" {
			continue
		}
		sb.WriteString("echo '==> " + t.Title + "'\n")
		sb.WriteString(t.System + "\n")
	}
	return sb.String()
}

// hostScripts are the root parts of the built-in tools for a server that
// Salvo did not make. On a Salvo machine the image has them. Each one does
// nothing when the tool is there already.
var hostScripts = map[string]string{
	"tailscale": `has tailscale || curl --proto '=https' --tlsv1.2 -fsSL https://tailscale.com/install.sh | sh >/dev/null`,
	"github": `if ! has gh; then
  install -d -m 755 /etc/apt/keyrings
  curl --proto '=https' --tlsv1.2 -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli-archive-keyring.gpg
  chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" >/etc/apt/sources.list.d/github-cli.list
  apt_get update && apt_get install gh
fi`,
	"docker": `if ! has docker; then apt_get install docker.io docker-compose-v2 docker-buildx; fi
getent group docker >/dev/null && usermod -aG docker "$SALVO_USER" || true`,
	// Node.js from nvm counts: the user scripts load it.
	"node":   `if ! has node && ! runuser -u "$SALVO_USER" -- test -s "$SALVO_HOME/.nvm/nvm.sh"; then curl --proto '=https' --tlsv1.2 -fsSL https://deb.nodesource.com/setup_lts.x | bash - >/dev/null && apt_get install nodejs; fi`,
	"python": `has python3 && python3 -m venv --help >/dev/null 2>&1 || apt_get install python3 python3-venv python3-pip`,
}

// HostScript is the root script for a server that Salvo did not make: the
// system parts of the given tools, which a Salvo image would have. It needs
// SALVO_USER and SALVO_HOME. One tool that fails does not stop the others.
func HostScript(ids []string) string {
	ids, _ = Clean(ids)
	var sb strings.Builder
	sb.WriteString(`export DEBIAN_FRONTEND=noninteractive
has() { command -v "$1" >/dev/null 2>&1; }
apt_ready=
apt_get() {
  if [ "$1" = update ]; then apt-get -qq update >/dev/null; apt_ready=1; return; fi
  [ -n "$apt_ready" ] || { apt-get -qq update >/dev/null; apt_ready=1; }
  shift; apt-get -qq -y -o Dpkg::Use-Pty=0 install --no-install-recommends "$@" >/dev/null
}
# The checks of the tools read JSON.
has jq || apt_get install jq || true
`)
	for _, id := range ids {
		t, _ := Get(id)
		body := t.Host
		if body == "" {
			body = hostScripts[id]
		}
		if body == "" {
			body = t.System
		}
		block(&sb, t, t.Title, body)
	}
	return sb.String()
}

// SystemHash changes when a System script changes. It is part of the image recipe hash.
func SystemHash() string {
	sum := sha256.Sum256([]byte(SystemScript()))
	return hex.EncodeToString(sum[:6])
}

// FailPrefix starts a line that reports a tool whose script failed.
const FailPrefix = "!! "

func block(sb *strings.Builder, t Tool, title, body string) {
	if body == "" {
		return
	}
	if title != "" {
		sb.WriteString("echo '==> " + title + "'\n")
	}
	// A subshell with its own error handling: one tool that fails does not
	// stop the others.
	sb.WriteString("( set -e\n" + body + "\n) || echo '" + FailPrefix + t.ID + "'\n")
}

// InstallScript installs and sets up the given tools, as the user. It adds
// no built-in tool: pass the list through Normalize for a Salvo machine.
func InstallScript(ids []string) string {
	ids, _ = Clean(ids)
	var sb strings.Builder
	sb.WriteString(userEnv)
	sb.WriteString("mkdir -p \"$HOME/.local/bin\"\n")
	// `npm install -g` must not need root. A Salvo image sets this up; on a
	// server that Salvo did not make, the user's own npm config gets it.
	sb.WriteString(`if has npm && [ ! -w "$(npm prefix -g 2>/dev/null)" ]; then npm config set prefix "$HOME/.local" >/dev/null 2>&1 || true; fi` + "\n")
	for _, id := range ids {
		t, _ := Get(id)
		block(&sb, t, t.Title, t.Install)
	}
	for _, id := range ids {
		t, _ := Get(id)
		block(&sb, t, "", t.Setup)
	}
	return sb.String()
}

// SetupScript runs only the Setup part of the given tools, as the user. Salvo
// runs it after a login, because some services need a login of another tool.
func SetupScript(ids []string) string {
	ids, _ = Clean(ids)
	var sb strings.Builder
	sb.WriteString(userEnv)
	for _, id := range ids {
		t, _ := Get(id)
		block(&sb, t, "", t.Setup)
	}
	return sb.String()
}

// LoginCommand is the command line that runs a tool's login in the user's shell.
func LoginCommand(t Tool) string {
	return userEnv + t.Login
}

// CheckScript prints the state of the given tools, as the user. The output
// is a list of sections: a line "# <id>" and then key=value lines. Some tools
// need a second to say whether they are signed in, so all checks run at the
// same time, each into a pipe of its own. It needs bash.
func CheckScript(ids []string) string {
	ids, _ = Clean(ids)
	var sb strings.Builder
	sb.WriteString(userEnv)
	const firstPipe = 20 // bash keeps the lower numbers for itself
	for i, id := range ids {
		if t, _ := Get(id); t.Check != "" {
			fmt.Fprintf(&sb, "exec %d< <( ( %s\n) 2>/dev/null </dev/null )\n", firstPipe+i, t.Check)
		}
	}
	for i, id := range ids {
		sb.WriteString("echo '# " + id + "'\n")
		if t, _ := Get(id); t.Check != "" {
			fmt.Fprintf(&sb, "cat <&%d\n", firstPipe+i)
		}
	}
	return sb.String()
}

// ParseCheck reads the output of CheckScript.
func ParseCheck(out string) []agentapi.Tool {
	var res []agentapi.Tool
	var cur *agentapi.Tool
	flush := func() {
		if cur != nil {
			res = append(res, *cur)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			flush()
			cur = &agentapi.Tool{ID: strings.TrimPrefix(line, "# ")}
			if t, ok := Get(cur.ID); ok && t.Login != "" {
				f := false
				cur.LoggedIn = &f
			}
			continue
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "installed":
			cur.Installed = v == "1"
		case "version":
			cur.Version = v
		case "detail":
			cur.Detail = v
		case "logged_in":
			b := v == "1"
			cur.LoggedIn = &b
		}
	}
	flush()
	sort.SliceStable(res, func(i, j int) bool { return order(res[i].ID) < order(res[j].ID) })
	return res
}

func order(id string) int {
	for i, t := range catalog {
		if t.ID == id {
			return i
		}
	}
	return len(catalog)
}

// NeedLogin lists the tools of ids that have a login and are installed but
// not logged in, in the order in which a person should do them.
func NeedLogin(state []agentapi.Tool) []string {
	var out []string
	for _, s := range state {
		if s.Installed && s.LoggedIn != nil && !*s.LoggedIn {
			out = append(out, s.ID)
		}
	}
	return out
}
