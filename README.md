<img src="assets/icon.svg" width="72" height="72" alt="">

# Salvo

**Cloud machines that exist only while they work.**

You want to run more coding agents, a heavy test suite or a video render, and your laptop is full. Salvo starts a server in your own cloud account, connects your tools to it, and deletes the server when the work is done. Your files and logins stay on a disk. You pay for the hours of work, not for the month.

<p align="center">
  <img src="assets/screenshots/window.png" width="840" alt="The window of the Salvo app: a list of machines on the left, and for one machine what it does, what it costs, when it stops, its load and its coding agents.">
</p>

## Install

On a Mac, the app and the command line tool:

```sh
curl -fsSL https://raw.githubusercontent.com/AC40/salvo/main/install.sh | sh -s -- --app
```

Only the command line tool, on macOS or Linux:

```sh
curl -fsSL https://raw.githubusercontent.com/AC40/salvo/main/install.sh | sh
```

[The script](install.sh) checks the SHA-256 of what it downloads and never uses `sudo`. The app needs macOS 15 or later, the command line tool macOS 13.

You can also download `Salvo.dmg` from the [latest release](https://github.com/AC40/salvo/releases/latest). Drag Salvo to your Applications folder before you open it. Apple has not checked (notarized) the app, because the project has no paid Apple developer account. So macOS stops the first start of a copy that you downloaded in a browser. To open it, try once, then go to **System Settings > Privacy & Security**, scroll down and click **Open Anyway** ([Apple's guide](https://support.apple.com/guide/mac-help/mh40616/mac)).

To build it yourself, see [CONTRIBUTING.md](CONTRIBUTING.md).

## Try it for free

The demo cloud is a pretend cloud on your computer. It needs no account and costs nothing:

```sh
salvo --demo demo-seed     # three machines and a month of history
salvo --demo ls
```

## First run

```sh
salvo setup
```

1. **Connect a cloud.** Salvo finds a login of the Azure CLI, gcloud or the hcloud CLI on your computer and offers to use it. If there is none, it shows the clicks that make an API token.
2. **Say yes to a machine.** Salvo proposes one near you, with its price. You can change the name, the size, the place, the tools and when it stops.
3. **Work, and log in.** You can use the machine at once, while your tools still install on it. Your coding agents, GitHub and Tailscale (a private network between your devices) need you once per machine. Salvo opens each login in your browser, and the logins stay on the disk. You can skip any of them.

The app does the same setup in a window.

<!-- All times of this file are in this table. Change them here only. -->

| | Time |
| --- | --- |
| The first start in a Hetzner account, until you can work | about 30 seconds |
| Until all tools are on that first machine, behind your work | 1 to 3 minutes more |
| Every later start on Hetzner | about 20 seconds |
| The first start on Azure or Google Cloud, which builds the system image first | some minutes |

Measured in December 2026 over a line like one at home, from the command to a shell on the machine. Most of that time Hetzner needs to make and boot the server, so it changes with the hour: one first start took 39 seconds.

## Every day

```sh
salvo up          # start your default machine
salvo ssh         # a shell on it; starts it if it is off
salvo status      # what it does, what it costs, when it stops
salvo ls          # all machines
salvo keep 2h     # no automatic stop for two hours
salvo down        # stop now

salvo run -- 'cd ~/dev/app && make test'   # run a job; the machine stays up exactly as long
```

A new machine has an empty home folder. Clone your repository there first: `salvo ssh`, then `git clone`.

You do not have to remember `salvo down`. When a machine is idle for 30 minutes, it deletes its own server. On Hetzner it waits for the end of the hour, which is paid already. A machine is not idle while a coding agent works, a job runs, the processors are busy or somebody is logged in.

After `salvo ssh-config --install`, plain `ssh dev`, `rsync` and your editor reach the machine too, and wake it when it is off.

Your agents can use Salvo as well: `salvo skill` teaches Claude Code and Codex how. The [guide](docs/GUIDE.md) has the rest: sizes, long jobs, servers you have already, alerts, and what stays on a machine.

## Clouds and cost

Salvo is free. You pay your cloud, at its prices, for three things:

- **The server**, only while the machine is up. On Hetzner, 8 CPUs and 16 GB cost about € 0.10 per hour.
- **The disk**, always. On Hetzner, 40 GB cost about € 2 a month.
- **The system image**, a few cents a month.

So 8 hours on 22 days cost about € 19 a month. `salvo sizes` shows today's prices, and `salvo cost` shows what you spent. The prices here are from December 2026, without tax.

| Cloud | State |
| --- | --- |
| Hetzner Cloud | Works. Tested on the real cloud, end to end |
| Microsoft Azure | Works. Tested on the real cloud, end to end, in one region (`swedencentral`). Your login must be allowed to give roles (Owner), or a machine cannot stop itself. `salvo up` warns you then |
| Google Cloud | Not tested on the real cloud yet, only against a pretend API. Expect problems, and [report them](https://github.com/AC40/salvo/issues) |

## Security

- There is no Salvo service and no Salvo account. Your computer talks to your cloud directly.
- Secrets are in the macOS keychain. On Linux they are in the Secret Service, or in a file that only you can read.
- Salvo changes only cloud resources with the label `managed-by=salvo`. The firewall lets in SSH with keys, Tailscale and ping.
- **Make a project only for Salvo.** A server must be able to delete itself, so it holds a right in your cloud: on Hetzner your API token. Whoever is root on one server can use that right for the other servers of the project too.

[SECURITY.md](SECURITY.md) has the details, and how to report a problem.

## More

- [Guide](docs/GUIDE.md): everything that Salvo can do
- [Contributing](CONTRIBUTING.md): build it, test it, change it
- [Architecture](docs/ARCHITECTURE.md), the [JSON interface](docs/CLI-JSON.md) and [notes on each cloud](docs/notes/)
- [The macOS app](app/README.md)

[MIT license](LICENSE). The names and marks of other products belong to their owners.
