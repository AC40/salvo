# The Salvo guide

What Salvo can do, in detail. To install it and to make the first machine, see the [README](../README.md). `salvo <command> --help` explains every command.

- [How it works](#how-it-works)
- [Sizes](#sizes)
- [Change a machine](#change-a-machine)
- [Connect with SSH and editors](#connect-with-ssh-and-editors)
- [Jobs](#jobs)
- [What stays on a machine](#what-stays-on-a-machine)
- [Tools and logins](#tools-and-logins)
- [For coding agents](#for-coding-agents)
- [Servers you have already](#servers-you-have-already)
- [Watch a server and its services](#watch-a-server-and-its-services)
- [Cost](#cost)
- [Two computers](#two-computers)
- [When something is wrong](#when-something-is-wrong)
- [Remove Salvo](#remove-salvo)

## How it works

A machine has three parts.

| Part | What it holds | Lifetime |
| --- | --- | --- |
| **Volume** | A network disk that is mounted as `/home`: your repos, logins, tool installs, the Tailscale identity, Docker volumes | Permanent, until `salvo rm` |
| **Server** | Rented compute. Nothing of its own | From `salvo up` until the work is done |
| **Image** | Ubuntu with Docker, Tailscale, Node.js, Python and the Salvo agent. No secrets. Shared by all your machines | Rebuilt with `salvo bake` |

`salvo up` makes a server from the image and attaches the volume. The machine comes back with the same name, the same SSH host key and the same logins as last time. `salvo down` deletes the server.

A small program on the server, the Salvo agent, watches for activity. The machine counts as busy while one of these is true:

- A coding agent (Claude Code, Codex, opencode) wrote to its transcript in the last 5 minutes.
- The processors are busy.
- Somebody is logged in over SSH.
- A job runs under `salvo run` or `salvo hold`.

When nothing happens for the idle time of the machine (30 minutes, if you did not change it), the agent deletes the server.

On a cloud that charges by the hour, such as Hetzner, an idle server is deleted only in the last minutes of an hour that is paid already. Before that it costs nothing extra, and it is still there when you come back.

On Azure, the server gets the right to delete itself through a role. If your login may not give roles, the server cannot do that and runs until `salvo down`. `salvo up` and `salvo doctor` tell you then, and say who can fix it.

## Sizes

| Size | At least | Good for |
| --- | --- | --- |
| `xs` | 2 CPUs, 4 GB | one light agent, scripts |
| `s` | 4 CPUs, 8 GB | one or two agents |
| `m` | 8 CPUs, 16 GB | several agents, tests, a dev stack |
| `l` | 16 CPUs, 32 GB | many agents, heavy builds |
| `xl` | 32 CPUs, 64 GB | big builds, renders, large test suites |

A size is a minimum. At each start Salvo takes the cheapest server type of your cloud that fits and has stock, and tells you which one and what it costs. `salvo sizes` shows today's picks and prices. You can also write `8x32` (CPUs x GB) or the exact name of a server type.

```sh
salvo up dev --size xl   # more power, for this session only
```

## Change a machine

```sh
salvo new                          # make one more machine; asks
salvo new lab --size s --always-on # a small machine that never stops on its own
salvo set dev idle=60 size=l       # change a machine
salvo set dev tools=+herdr         # add a tool
salvo set dev volume_gb=80         # grow the volume; the machine must be off
salvo default dev                  # the machine that commands use when you name none
salvo rm dev                       # delete the machine and its volume, with all data
```

`salvo set --help` lists every setting, for example `max_hours` (a limit even for a busy machine) and `spot` (cheaper compute that the cloud may take back).

## Connect with SSH and editors

`salvo ssh` works at once. To use plain SSH too, run this once:

```sh
salvo ssh-config --install
```

It adds one Include line to `~/.ssh/config`. From then on every program that uses SSH reaches a machine by its name, and wakes it when it is off:

```sh
ssh dev                  # the machine starts, then you are in
rsync -az ./dist/ dev:dist/
salvo code dev dev/app   # the folder ~/dev/app there, in VS Code, Cursor, Windsurf or Zed
```

`salvo ssh-config --uninstall` takes the line out again.

## Jobs

`salvo run` is for work that has an end. The command runs in your home folder on the machine. Salvo copies no files, so put your repository or your data there first, with `git clone` or `rsync`.

```sh
salvo run -- 'cd ~/dev/app && pnpm test'                  # on the default machine
salvo run render --down -- ./render.sh                    # start, render, stop
salvo run render --detach -- ffmpeg -i in.mov out.mp4     # close the laptop; the machine stops after the job
```

The machine starts when it is off, and stays up exactly as long as the job runs. The exit status is the one of the job. After the job the idle rule applies again, or the machine stops at once with `--down`.

`salvo keep 2h` holds a machine for a fixed time, and `salvo keep off` ends that.

## What stays on a machine

| You do this on the machine | Does it stay? |
| --- | --- |
| Change a file in your home folder: a repo, a dotfile, a login | Yes |
| `npm install -g`, `uv tool install`, `cargo install`, a binary in `~/.local/bin` | Yes |
| Create a Docker named volume, for example a database | Yes |
| Pull a Docker image | No. It downloads again |
| `sudo apt install` | No. Use `salvo config packages <list>` and `salvo bake` |
| Write to `/scratch` | No. It is the server's own fast disk, for caches |

## Tools and logins

A machine comes with the tools you pick. Salvo installs them on the volume, so they stay.

| | |
| --- | --- |
| Connect | Tailscale, GitHub |
| Coding agents | Claude Code, Codex, opencode |
| Workspace | T3 Code, Rex, herdr, NoMac, Docker |
| Languages | Node.js, Python with uv, Bun, Go, Rust |

`salvo tools` lists the catalog. `salvo tools dev` shows what is installed and logged in on a machine.

`salvo login dev` runs the logins that are still open. Salvo asks before it copies a GitHub login from your computer. When `gh` holds several, you choose which ones go to the machine. Salvo never copies the login of a coding agent, because two computers that share one lock each other out.

You approve each new machine once in the browser of Tailscale. If you give Salvo a token with `salvo tailscale`, new machines join your tailnet on their own.

### A Mac for iOS builds

Salvo machines run Linux, and Xcode needs macOS. [NoMac](https://nomac.app) rents out cloud Macs by the minute. With the tool `nomac` on a machine, your agents there can start a Mac, build and test on it, and stop it again:

```sh
salvo set dev tools=+nomac
salvo up dev                      # installs it
salvo login dev --tool nomac      # approve in the browser
```

After the login, Claude Code and Codex on the machine have NoMac's MCP server (the tools they use to drive a Mac). Start a new agent session to see it. Other agents can use the `nomac` command.

NoMac is a separate account with its own prepaid credit. A Mac does not show up in `salvo ls` or in `salvo cost`, and `salvo down` does not stop it. A Mac stops on its own after 10 minutes without use, or at its time limit. `nomac status` shows what runs, and `nomac stop` ends it. Stopping deletes everything on the Mac outside `~/drive`.

## For coding agents

`salvo skill` installs a skill (a short instruction file) for Claude Code and Codex on your computer. Your agents then know what a Salvo machine is, when one helps, and how to use one: `salvo run dev -- <command>`. With `--json` a command prints JSON for programs. See [CLI-JSON.md](CLI-JSON.md).

Salvo also puts a skill on each machine. An agent that runs there knows what stays on the disk, and how to keep the machine up for a quiet job: `salvo hold -- <command>`.

## Servers you have already

A server that runs all the time, a box under your desk, a cloud server from before Salvo: add it, and it shows up next to your machines with its load, its coding agents and its logins.

```sh
salvo add --list                  # the hosts of your SSH config
salvo add lab                     # a host from ~/.ssh/config
salvo add me@203.0.113.7 --name desk --tools claude,codex
salvo up lab                      # start it if it is off, connect, install what is missing
salvo down lab                    # turn it off
salvo rm lab                      # take Salvo off it; the server stays
```

Salvo logs in the way `ssh lab` does, adds its own key for the same account and installs its agent. The agent only watches: Salvo never resizes or deletes a server of your own, and it needs no cloud account for it. Salvo installs the tools that are missing and leaves the setup of the tools that were there already as it is. The account needs Linux, systemd and sudo without a password. Without sudo, Salvo can still [watch the server](#watch-a-server-and-its-services).

### Start and stop your own server

A server of your own whose SSH port does not answer counts as off. Salvo starts it with its start command, which runs on your computer, and waits for the port to answer. It stops it with its stop command, or with `systemctl poweroff` on the server. `salvo down --all` leaves servers of your own alone.

`salvo add` proposes both from what the server says about itself:

| Server | Start | Stop |
| --- | --- | --- |
| Google Cloud | `gcloud compute instances start` | `systemctl poweroff` |
| Azure | `az vm start` | `az vm deallocate`. Azure still charges for a VM that was shut down from inside |
| Hetzner | `hcloud server poweron` | `systemctl poweroff` |
| A computer on your local network | `salvo wol <hardware address>` (Wake-on-LAN) | `systemctl poweroff` |

You can set both yourself:

```sh
salvo set desk up='salvo wol 00:00:5e:00:53:01 --via pi'
```

A Wake-on-LAN packet only travels inside one network. `--via <ssh host>` sends it from a computer there that is always on.

## Watch a server and its services

Salvo tells you when a server of yours, or a service on it, goes down, and when it is back.

```sh
salvo add pi --watch-only --services tailscale,nginx   # install nothing there, only watch
salvo services ls pi                                   # what the server runs
salvo services add pi docker:redis user:backup         # a container, a service of your account
salvo services pi                                      # how they are
salvo set pi alerts=off                                # no more alerts about pi
salvo alerts                                           # the last alerts
```

`--watch-only` puts nothing on the server but Salvo's key. It needs no sudo there and works on any processor, also on a small ARM board. Services can be watched on every machine, not only on such a server.

The app shows an alert as a notification. To get it elsewhere too, for example on your phone, name a command that runs on your computer for each alert:

```sh
salvo config notify_command 'curl -s -H "Title: $SALVO_ALERT_TITLE" -d "$SALVO_ALERT_TEXT" ntfy.sh/<your topic>'
salvo alerts test
```

Your computer does the watching. So alerts come while the app (or `salvo watch`) runs and the computer is awake. After a sleep, Salvo looks again and tells you what is down then. A service must be down for half a minute and a server for a minute, so a restart is no alert. `salvo down` is none either, and neither is a computer of yours without a network.

## Cost

You pay your cloud, at its prices. Three things cost money:

- **The server**, per hour or per second, only while the machine is up. `salvo sizes` shows the price.
- **The volume**, per GB and month, always.
- **The image**, a few cents a month.

`salvo cost` adds up your sessions and compares them with the same machines running the whole month. Clouds list prices without tax. `salvo config tax_percent 19` adds a tax of 19 % to every price on screen.

`salvo doctor` looks for things that cost money for nothing: a build server that was left behind, a server without a machine, old images. `salvo doctor --fix` deletes the build servers and the old images.

## Two computers

A machine lives in your cloud account, not on one computer. On a second computer, connect the same account with `salvo provider add`. Then `salvo adopt` lists the machines that you can use there, and `salvo adopt dev` adds one.

## When something is wrong

- `salvo doctor` checks the setup and says what to do.
- `salvo status dev` shows the problems that a machine reports about itself.
- If the size has no stock, try another one for this session: `salvo up dev --size l`.
- For a bug, open an [issue](https://github.com/AC40/salvo/issues). Leave out tokens and addresses.

To update Salvo, quit the app and run the [install command](../README.md#install) again.

## Remove Salvo

1. Delete your machines: `salvo ls`, then `salvo rm <machine>` for each one. This deletes their volumes and all data on them.
2. Run `salvo ssh-config --uninstall` and `salvo skill --remove`.
3. In the console of your cloud, delete what is left with the label `managed-by=salvo`. The system image costs a few cents a month. The network and the firewall are free.
4. Take the cloud and Tailscale tokens off your computer: `salvo provider ls`, then `salvo provider rm <account>` for each one, and `salvo tailscale --remove`. Delete the tokens in the console of the cloud and of Tailscale too.
5. Delete the program (`~/.local/bin/salvo`), `Salvo.app`, and the folders `~/.config/salvo`, `~/.local/state/salvo` and `~/.local/state/salvo-demo`.
