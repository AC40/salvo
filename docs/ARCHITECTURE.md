# Salvo architecture

Salvo gives you cloud machines that exist only while they do work. This file is the contract for everybody who writes code here. Read it before you change a package.

## The model

Every cloud is used in the same way. A machine has three parts:

| Part | What it holds | Lifetime |
| --- | --- | --- |
| Image | Ubuntu 24.04, system packages, Docker, Tailscale, the Salvo agent. No secrets. One per account and CPU architecture, shared by all machines. | Rebuilt with `salvo bake` |
| Volume | A network disk mounted as `/home`. Logins, repos, tool installs, the Tailscale identity, the SSH host key, Docker volumes. One per machine. | Permanent, until `salvo rm` |
| Server | Rented compute. Nothing of its own. | From `salvo up` to `salvo down`, or until it is idle |

A server is always deleted, never only switched off. Hetzner charges a switched-off server in full, and on every cloud a delete is the cheapest state. The next `salvo up` makes a new server from the image and attaches the same volume, so the machine comes back with the same name, the same host key and the same logins.

A **machine** is a named entry in the user's config (`salvo up dev`). It says which provider, location, size and idle rule to use. The server is the machine's current body.

## Servers that Salvo did not make

`salvo add <ssh host>` adds a server the user has already. It has no image, no volume and no cloud account in Salvo: `config.Machine.Existing` holds its address and what Salvo found. The engine gives it a stand-in provider (`internal/engine/existing.go`) that knows one server and refuses every change in the cloud. The server counts as on when its SSH port answers. `salvo keep` and a change of the size fail with a plain message.

- Salvo logs in once through the user's own SSH config (`remote.Target.Config`), adds its own key to that account, and pins the host key it read over that login. From then on it logs in as that account with its own key; root runs through `sudo -n`.
- The agent runs with the role `existing` (`salvo-agent attach`): the watch loop only, with no prepare unit, no sshd or sudoers file, no stop. The idle rule never stops the server. `salvo-agent detach` (run by `salvo rm`) removes it again, and `salvo rm` takes Salvo's key out of `authorized_keys`.
- `salvo up` and `salvo down` turn such a server on and off (`internal/engine/power.go`). `salvo up` runs the start command of the machine on the user's computer and waits for the SSH port. `salvo down` runs the stop command, or `systemctl poweroff` on the server when there is none. `salvo add` proposes both commands. `salvo down --all` leaves the server alone.
- Tools: the system parts that a Salvo image would have come from `tools.HostScript`. Tools that were there before Salvo (`Existing.Found`) keep their setup; Salvo installs and sets up only the others.
- `Existing.WatchOnly` (`salvo add --watch-only`): no agent and no sudo. `internal/engine/light.go` reads the load with one shell script and makes the agent's status document from it; the history comes from Salvo's own looks.

## Services and alerts

`config.Machine.Services` names what Salvo watches: `tailscaled` (systemd), `user:rex` (systemd of the user), `docker:redis`. Each deep look runs one script as the machine's user next to the status call (`internal/engine/services.go`). The agent has no part in it, so a server needs no new agent. For `tailscaled` the state of Tailscale itself counts too: a service that runs while Tailscale is logged out is down.

`salvo watch` gives each round to `Engine.CheckAlerts` (`internal/engine/alerts.go`). The memory is `alerts.json` in the state folder, under a file lock, because the app starts a new watch whenever its panel opens. It holds the open checks and the last 50 alerts. An alert goes into the frames of the watch, where the app picks up the ones with a new ID, and to `settings.notify_command`, with up to 5 tries.

A server that Salvo reaches over Tailscale looks off when its Tailscale dies. When this computer is on the server's local network, `View` asks at `Existing.LAN` too. The pinned host key proves that it is the same server. The alert then names Tailscale and not the server.

## Parts of the code

```
cmd/salvo            the CLI (macOS and Linux)
cmd/salvo-agent      the agent that runs on each server (Linux only at run time)
internal/provider    the Provider interface, labels, names        <- contract
internal/provider/{hetzner,azure,gcp,fake}
internal/provider/conformance   the live test that every provider passes
internal/agentapi    JSON documents between CLI and agent          <- contract
internal/agent       the agent's logic
internal/image       the image recipe (shell) and its hash
internal/remote      SSH, through the system's ssh program
internal/engine      up, down, bake, status: cloud-neutral, built on Provider
internal/config      the config file and the state folder
internal/secrets     the keychain
internal/tools       the tools a machine can have (Tailscale, Claude Code, ...)
internal/skill       the skills that teach coding agents to use Salvo
internal/tailscale   the Tailscale API: adds a machine to the user's tailnet without a click (optional)
internal/agentbin    the agent for linux/amd64 and linux/arm64, inside the CLI
internal/flock       file locks, and writes that replace a file in one step
internal/cli         commands, terminal UI, JSON output
app/                 the macOS app (SwiftUI). It runs the bundled CLI with --json
```

Module path: `github.com/AC40/salvo`. Go 1.27.

Rules for all Go code:

- The agent must compile on macOS too, so that tests run there. It calls `mount`, `systemctl`, `useradd` and friends through `os/exec`, never through Linux-only syscalls. Paths go through a root prefix that tests can change.
- Text from a server is not trusted. It passes through `internal/plain` where it comes in, before a terminal shows it. It goes into a local command, a file or an SSH config only after a check against a strict pattern (see `checkPower`). A link from a server opens only when it is `https` or `t3code`.
- No package except `internal/secrets` reads or writes a secret store. No secret goes into the config file, into user data, into a label, into a log line or into an error message.
- A provider never changes or deletes a resource without the label `managed-by=salvo`. The user's account can hold other things.
- Errors are written for the user: what happened, and what to do next. No stack of wrapped Go errors in front of the message.
- Text for people follows plain English: short sentences, active voice, no jargon without a definition.

## Speed

A person waits for the network, not for this program. So:

- `internal/engine/ask.go` asks the server of the last look while the cloud says which server the machine has. The cloud decides: an answer counts only when the cloud names that same server at the same address, and only a server with a pinned host key is asked early. Use `askServer` or `onRunning` for a new command that talks to a running machine. What it runs must be harmless to repeat.
- Independent questions run at the same time: the status, the services and the tools of a server, the checks of the tools on it, the accounts of `salvo doctor`.
- One SSH connection per server stays open for a minute. Only `salvo down` closes it. Never close it after a read: other commands use it.
- What may be old says so. `status_age` is the age of a status, `age` that of a price list. An answer that failed never turns into the last known good one.
- `go run ./scripts/bench -before <old salvo>` measures all of that with 80 ms per round trip, and `scripts/bench-app.sh` measures the app.

## A start

The user waits for `salvo up` and `salvo setup`, so three rules hold in `internal/engine/up.go`:

- Questions to the cloud go out at the same time.
- The machine is **ready** when the user can log in, `/home` is the volume, and the idle watch is on. Then the engine emits the event `ready`.
- Everything else comes behind that: the install of the tools, the update of the agent, the check of the logins, the image. A failure there is a warning. It never takes the machine away.

### The first start of an account

There is no Salvo image yet, and a build takes minutes. A provider that is a `provider.StockStarter` (Hetzner) starts the first machine from the cloud's own Ubuntu. Azure and Google Cloud build the image first, as before: the way below is not proven there.

1. The user data is a small boot script with the machine config in a comment line (`StockUserData`). The script opens SSH before cloud-init is done.
2. The engine logs in once and brings the agent. The server proves the host key of this very connection (`hostproof.go`). Nothing secret goes out before that.
3. `salvo-agent bootstrap` over the same connection: units, volume, account, the machine's own host key. The engine pins that key, and then arms the idle watch.
4. Ready. `salvo-agent setup` installs the system packages and the tools in the unit `salvo-setup` on the server. It goes on when the user's computer goes away. While it runs, the server counts as busy, and `salvo down` refuses without `--force`.
5. `salvo bake --auto` builds the image, in a process of its own on the user's computer.

`LocalState.Bootstrap` marks a server between steps 1 and 3, from the moment before the create call. When a start is cut off there, the machine shows as `cut_off`, `salvo up` goes on with it, `salvo watch` does so on its own after 5 minutes, and `salvo down` deletes it.

A machine that starts without an image again, because the build failed or the image needs a larger disk than the server has, takes the same way.

### The image build in the background

Its state is in `builds/<account>-<arch>.json` in the state folder (`internal/engine/autobake.go`). `salvo ls`, `salvo doctor` and `salvo watch` show a build that runs or that failed. A failed one is tried again after 2 minutes, 10 minutes, 1 hour, and then every 6 hours, by `salvo watch` or by the next start without an image.

A build server must never stay behind. On Hetzner it gets a deadline of 25 minutes with the first login (`salvo-agent deadline`): it deletes itself then, also when the computer that started it is off. The token for that is only in memory (`/run`), and the server proves its host key before it gets it. So that the deadline always works, the server is never switched off: the engine makes its disk read-only and takes the snapshot while it runs (`provider.LiveCapturer`, `image.FreezeScript`). On Azure and Google Cloud the next build or `salvo doctor --fix` removes a left-over.

### Later starts

The image for Hetzner boots without cloud-init, without snapd, without a wait for the network, and without an initial RAM disk. The agent sets the IPv6 address and grows the system disk after the boot. The section "Making the boot fast" in `internal/image/recipe.sh` says what it leaves out.

## Providers

`internal/provider/provider.go` is the full contract and its comments are binding. The main points:

- `Offers` returns every server type of a location with CPU count, memory, architecture, price and stock. The engine chooses the type. A size such as `m` means "at least 8 CPUs and 16 GB", and the engine takes the cheapest offer that fits and has stock.
- `Prepare` makes the shared, free things once: resource group, network, firewall, identity. The firewall lets in tcp 22, udp 41641 (Tailscale) and ping, and nothing else. On Google Cloud, the network `default` of a project has more open rules of its own, see [notes/gcp.md](notes/gcp.md#the-network-default-is-more-open-than-the-contract-says).
- `CreateServer` passes `UserData` (a JSON document, see `agentapi.Machine`) through unchanged. The agent reads it from the metadata service:
  - Hetzner: `http://169.254.169.254/hetzner/v1/userdata`
  - Azure: the `userData` property of the VM (not `customData`), read from `http://169.254.169.254/metadata/instance/compute/userData?api-version=2021-01-01&format=text` with the header `Metadata: true`. It arrives base64 encoded.
  - GCP: the metadata key `salvo-config`, read from `http://metadata.google.internal/computeMetadata/v1/instance/attributes/salvo-config` with the header `Metadata-Flavor: Google`.
- `AuthorizedKeys` must open `Server.SSHUser` on a stock Ubuntu image: `root` on Hetzner, an admin user with password-free sudo on Azure and GCP (use the name `salvoadmin`). On a Salvo image the agent also opens root for the same keys, and the engine then logs in as root.
- Volumes are created empty, with no file system. The agent formats an empty volume at first boot and gives it the label `salvo-home`.
- `DeleteServer` removes everything that came with the server, detaches the volume, and returns only when the volume is free for the next server.
- Self-destruct: an idle server deletes itself. On Hetzner the agent needs an API token (`SelfDestructSecrets` returns `{"token": ...}`). On Azure the server gets a managed identity that may delete virtual machines in Salvo's resource group. On GCP the server gets a service account scope that may delete instances. The agent side of this is in `internal/agent`.
- Stock image when `ServerSpec.Image` is nil: Ubuntu 24.04 LTS for the asked architecture.
- Optional interfaces, found with a type assertion: `StockStarter`, `Settler` (finishes a new volume while the server boots), `LiveCapturer`, `Ranger` (which location is near).
- `SALVO_SCOPE=<name>` gives everything on Hetzner another `managed-by` label and the firewall another name. A test Salvo then cannot see, use or delete what the real one made in the same project.

Labels (Hetzner labels, Azure tags, GCP labels) on every resource: `managed-by=salvo`, `salvo-role=server|volume|image|builder`, `salvo-machine=<name>` where it applies, and on images `salvo-arch` and `salvo-recipe`.

Names: server `salvo-<machine>`, volume `salvo-<machine>-home`, builder `salvo-builder-<arch>`, image `salvo-image-<arch>-<stamp>`.

Each real provider has a live test with the build tag `live` that calls `conformance.Run`. It costs a few cents and deletes the servers, volumes and images that it made. The Hetzner and Azure providers passed it. The Google Cloud provider has not run on the real cloud yet. [notes/](notes/) holds what is special about each cloud.

## The agent

One static Go binary, `salvo-agent`, baked into the image at `/usr/local/bin/salvo-agent`, with a symlink `/usr/local/bin/salvo` so that people and coding agents on the server can type `salvo keep 2h`. The CLI carries the agent for linux/amd64 and linux/arm64 inside itself and replaces the one on the server when the versions differ.

The agent opens no network port. The CLI runs it over SSH as root and reads JSON.

| Command | Who calls it | What it does |
| --- | --- | --- |
| `salvo-agent install` | the image recipe, `bootstrap` | Writes the systemd units, the sshd config and the sudoers file, and turns the units on |
| `salvo-agent prepare` | systemd, at each boot, before SSH, Tailscale, Docker and the user's session | Reads the machine config from the metadata service, makes the user, mounts the volume as `/home`, restores the host key, opens the keys |
| `salvo-agent bootstrap` | the CLI, on a server without a Salvo image | `install` and `prepare` in one step while the server still boots. Prints the machine's host key |
| `salvo-agent setup` | the CLI, when tools are missing | Reads the scripts (`agentapi.SetupRequest`) from standard input, starts them in the unit `salvo-setup`, and returns. `status` reports how far it is |
| `salvo-agent deadline --after <d>` | the CLI, on a build server | The server deletes itself after that time |
| `salvo-agent watch` | systemd, as a service | Takes a sample every 15 seconds, decides once per minute whether the server is idle, and stops the server when it is due |
| `salvo-agent arm` | the CLI, after each `salvo up` | Reads `agentapi.Arm` from standard input: price, billing unit, creation time, self-destruct secrets. Before this, the server never deletes itself |
| `salvo-agent host-proof` | the CLI, at the first contact with a new machine | Proves that the SSH host key is the one of this server, see `internal/engine/hostproof.go` |
| `salvo-agent status --json` | the CLI and the app | Prints `agentapi.Status` |
| `salvo-agent keep <duration>\|off` | any user | No auto-stop until then |
| `salvo-agent hold [--reason r] -- <command>` | any user | Runs the command and keeps the server up while it runs |
| `salvo-agent stop [--reason r] [--no-delete]` | the CLI at `salvo down`, the watchdog | Writes the session record, stops everything that writes to the volume, unmounts it, deletes the server |
| `salvo-agent sessions --json` | the CLI | Prints the session records from the volume |
| `salvo-agent attach`, `salvo-agent detach` | the CLI at `salvo add` and `salvo rm` | Starts and removes the watch on a server that Salvo did not make |

### What counts as activity

The server is busy when at least one of these is true. Each one becomes an `agentapi.Reason`.

- It booted less than 10 minutes ago.
- `salvo keep` set a time that is not over.
- A hold is open and its process is alive.
- Somebody is logged in over SSH with a terminal.
- A coding agent wrote to its transcript in the last 5 minutes (`~/.claude/projects`, `~/.codex/sessions`, `~/.local/share/opencode`).
- The processors were more than 15 % busy on average over the last 5 minutes, or a job kept at least 0.7 of one processor busy.
- A script in `~/.config/salvo/busy.d/` ends with status 0.

### When an idle server is deleted

- Billing by the hour (Hetzner): only in the last 9 minutes of a paid hour, and not in the last 2 minutes. Before that an idle server costs nothing extra, and it is still there when the user comes back. Paid hours count from the creation time in the Arm document.
- Billing by the second (Azure, GCP): as soon as the idle time of the policy is over.
- Policy `never`: only `salvo down` stops the server.
- `max_hours`: after that many hours, even when busy.

## The CLI

Every command that the app needs takes `--json`. With it, a command prints one JSON document on standard output, or a stream of JSON lines for a long command. Errors go to standard error as one JSON object `{"error": {"message": ..., "hint": ..., "code": ...}}` and the exit status is not 0. The exact shapes are in [CLI-JSON.md](CLI-JSON.md).

Files on the user's computer:

- `~/.config/salvo/config.toml`: providers (no secrets) and machines.
- `~/.config/salvo/id_ed25519`: Salvo's own SSH key. It is made at first use.
- `~/.config/salvo/known_hosts`: the pinned host keys, one per machine.
- `~/.config/salvo/ssh_config`: one `Host` block per machine, included from `~/.ssh/config`, so that `ssh dev` and editors with remote support work.
- `~/.local/state/salvo/`: the session ledger and caches.
- Secrets: the macOS keychain (service `salvo`). On Linux the Secret Service, or `~/.config/salvo/secrets.json` with mode 600 when none runs.
