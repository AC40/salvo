# Security

## Report a problem

Please do not open a public issue for a security problem. Use GitHub's private reporting: open the [Security tab](https://github.com/AC40/salvo/security) of this repository and choose **Report a vulnerability**. Only the maintainer sees the report.

Say what somebody could do, and how to repeat it. Leave out real tokens, host names and addresses. Salvo is a small project of one person: expect an answer within some days, not hours. Only the newest version gets fixes.

## Who trusts whom

There is no Salvo service. Your computer talks to your cloud and to your servers directly.

**Your computer** holds everything: the login of your cloud account and Salvo's SSH key. Whoever can run programs as you on it has all of that too.

**Your cloud account.** Salvo changes and deletes only resources with the label `managed-by=salvo`. A new machine never takes over a server or a volume that another computer or another person made under the same name; only `salvo adopt` does. Everybody who has access to the cloud project has access to the machines in it.

**A machine that Salvo made.** You are root there: your account has `sudo` without a password, because coding agents and tools need it. So a program that runs as you on the machine, for example a coding agent or an npm package, can do everything on that machine. Treat it like your laptop. Next to its own key, Salvo puts your public SSH keys (`~/.ssh/id_*.pub`) on the machine, so that plain `ssh` works too.

**A server that you added** with `salvo add`. Salvo does not trust it. It must not be able to run anything on your computer:

- The start and stop commands that Salvo proposes come from what the server says about itself. Salvo takes only names of a strict form, shows you the commands, and in a terminal asks before it saves them. It never runs one during `salvo add`.
- Salvo takes control characters out of the text of a server before it shows it. A session that you open yourself (`salvo ssh`, `salvo run`, a sign-in) goes to your terminal as it is, like with plain `ssh`.
- Of the links in a sign-in, Salvo opens web pages (`https`) and T3 Code links only. The server can still choose the web page, so look at the address before you type a password.
- Salvo does not pass your SSH agent on.

**A server trusts Salvo's key.** The account that you add needs `sudo` without a password, so Salvo's key on your computer is as good as root on that server. `--watch-only` needs no `sudo`.

## Secrets

| Secret | Where |
| --- | --- |
| Cloud tokens, the Tailscale token | The macOS keychain. On Linux the Secret Service, or `~/.config/salvo/secrets.json`, which only you can read |
| Salvo's SSH key | `~/.config/salvo/id_ed25519`, readable by you only, without a passphrase |
| The Hetzner token on a machine | `/home/.salvo/secrets.json` on the volume, readable by root only |
| The Hetzner token on the build server of the system image | In memory only (`/run`), readable by root only. It never gets into the image |
| Logins of your tools (GitHub, Claude Code, ...) | In your home folder on the volume |

The config file, the machine config that the cloud hands to a server, labels and the system image hold no secrets.

## What a server may do in your cloud

A server deletes itself when it is idle. For that it needs a right in your cloud account, and no cloud offers one that covers only the server itself in a simple way. Whoever is root on a server has the right too:

- **Hetzner:** your API token, with full access to its project. **Use a project only for Salvo.** Salvo warns you when the project of a token that it found on your computer holds other things.
- **Azure:** an identity with the role Virtual Machine Contributor in the resource group `salvo`. It can change and delete all virtual machines and disks there, and run commands on them. It has no rights outside that group.
- **Google Cloud:** the default service account of the project, for Compute Engine. What it can do depends on its roles. With the role Editor it reaches every server of the project, and probably more. **Use a project only for Salvo.**

On Azure and Google Cloud, only root on the server can ask for that identity. Containers and programs of other accounts cannot.

## The network

The firewall lets in SSH (keys only, no passwords), Tailscale and ping. It has the same rules for IPv4 and IPv6 where a server has IPv6.

Salvo pins the SSH host key of each machine. At the very first contact with a new machine, and with the build server of the system image, the server proves its key with a number that it got through the API of the cloud, before Salvo sends anything secret. The first machine of a Hetzner account starts from plain Ubuntu: there, one login before that proof brings Salvo's agent, and it carries no secret.

## Known limits

- A Hetzner token on a server opens the whole project. Hetzner has no smaller one.
- Keychain items of Salvo are made with the `security` program of macOS. Other programs of the same user can probably read them without a question.
- The first contact from a second computer (`salvo adopt` of a machine that runs) takes the host key as it comes. Stop the machine and start it again from the new computer to have the key proven.
- The system image installs Tailscale, Docker, Node.js, the GitHub CLI, uv and Rex, and a machine installs the tools that you choose, each in the newest version from its maker over HTTPS. Salvo does not check them against a fixed checksum. You trust these makers with root on your machines.
- The macOS app is not notarized, and it has no sandbox, because it runs `ssh` and the command line tool. The checksums of a release protect against a damaged download, and not against somebody who controls the GitHub repository.
- **Cost:** a server stops itself only after Salvo has set it up. If your computer goes off in the middle of the first minutes, a server can stay. On Azure and Google Cloud it deletes itself after two quiet hours. On Hetzner the Salvo app (or `salvo watch`) finishes the setup when it runs again; without it the server costs money until you run `salvo ls` and `salvo down`. On Hetzner, a build server deletes itself 25 minutes after Salvo first reached it, also when your computer is off by then. On Azure and Google Cloud a build server that was left behind has no limit: `salvo doctor` finds it, and `salvo doctor --fix` deletes it. A spending alert in your cloud account is a good idea.
- When the server has lost its right to delete itself (a deleted token, a missing role), it stops its services and keeps costing money. The app and `salvo status` say so.
- Google Cloud support was tested against a pretend API only.
