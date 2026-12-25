# The agent and the image recipe

This file explains the choices in `internal/agent` (the program that runs on each server) and `internal/image` (the script that builds the system image). [ARCHITECTURE.md](../ARCHITECTURE.md) and `internal/agentapi` say what the two must do. This file says how they do it, and why. The last section says what was tested on a real cloud and what was not.

## Who may run what on the server

| Command | Who | How |
| --- | --- | --- |
| `status`, `keep`, `hold`, `hold ls`, `version`, `help` | any user | no sudo |
| `stop` / `salvo down`, `sessions` | the machine's user | the agent runs itself again with `sudo -n` |
| `arm`, `install`, `prepare`, `watch`, `attach`, `detach` | root | a user without root gets one line that says so |

The parts that make this work:

- `/run/salvo/state.json`, `/etc/salvo/machine.json` and `/etc/salvo/arm.json` can be read by every user. None of them holds a secret. `arm.json` is the Arm document without `secrets`, plus the names of the secrets that came with it (`secret_keys`).
- `/run/salvo/holds` and `/run/salvo/user` belong to `root:1000` with mode 2775. The user writes holds and the keep time there. The rest of `/run/salvo` belongs to root.
- `/etc/sudoers.d/90-salvo` gives sudo without a password to `#1000`, the number and not the name. `prepare` renames the account at each boot, and a rule by name would stop working.

## The keep time is in two files

`agentapi.KeepFile` (`/home/.salvo/keep-until`) is in a folder for root only, so the user cannot write it. The time that counts is in `/run/salvo/user/keep-until`. The watch loop copies it to the volume once per minute, and `prepare` brings it back at boot. So a keep time outlives a new server, with up to one minute of delay for a keep that the user set without sudo.

Both files hold one time in RFC 3339 form, for example `2026-12-16T14:00:00Z`. Unix seconds are read too. A missing or empty file means "off".

`keep` takes a Go duration (`90m`, `2h30m`), a plain number of hours (`3`) or days (`2d`). The longest keep is 30 days.

## Holds

A hold file is an `agentapi.Hold` plus `start_ticks`, the start time of the process from `/proc/<pid>/stat`. With it, a new process that got the same number is not taken for the old one. The PID is the PID of the command, not of `salvo-agent hold`, so the hold lives as long as the job even when the wrapper is killed.

A hold counts while its process is alive and, with `--for`, while the limit is not over. The watch loop removes the files of holds that are over.

## The stop decision

`agent.Decide` is a pure function: the same input gives the same answer. It follows the rules in ARCHITECTURE.md. These details are not there:

- **Unarmed** is a reason (`unarmed`) and makes `active` true. It also moves `last_active`, so the idle time starts when the Arm document arrives.
- **`idle.minutes` of 0** (not set) means 30.
- **`max_hours` with billing by the hour** stops the server in the delete window of the last allowed hour, at `created + max_hours - 9 min`. A delete a few seconds after the limit would start one more paid hour, and the limit is a cost limit.
- **`max_hours` together with `never`**: the limit still applies. A user who sets both wants the limit.
- **`max_hours` never stops an unarmed server.** It has no creation time to count from.
- **An unarmed server on Azure or Google Cloud deletes itself after 2 quiet hours** (or after its idle time, when that is longer). Its start was cut off, and nobody may ever look again. It needs no secret there. On Hetzner it has no token, so only the computer can repair it: `salvo watch` arms it, and the app runs that.
- **A stop that was cut off goes on.** When the process of a stop died half way, the watch loop runs the stop again.
- **Only root reaches the metadata service** over HTTP on Azure and Google Cloud (`metadata.go`). It hands out the token of the server's identity, and containers must not get it.
- **`min_seconds`** (billing by the second): an idle server is not deleted before the least charged time is over, because that saves nothing.
- **`stop_at` for a busy server** is the earliest delete if all activity ended now. For a server with a keep time it counts from the end of the keep.
- **The first 10 minutes** count as activity. They count from the end of `prepare` (`/run/salvo/booted`).

## What counts as activity: three details

- **The processors.** The server is busy when the average over the last 5 minutes is more than 15 % of all processors, or when at least 0.7 of one processor was busy (`percent / 100 * processors >= 0.7`). The second test is for one thread on a large server: on 16 processors it is only 6 % of all of them. The reason says which test fired: "the processors are 43 % busy" or "a job keeps 1.0 of the 16 processors busy".
- **SSH.** A login counts when `who` shows it on a `pts` terminal with a remote host. Lines that tmux and screen write for their windows do not count. Without this, a detached tmux would keep a server up for ever.
- **Coding agents.** `Machine.Tools` is not used for the activity. The agent looks for transcripts of Claude Code, Codex and opencode on every server, because the scan is cheap and a tool can be installed by hand.

## `stop` runs in its own systemd unit

A stop ends the login sessions of the user and stops Tailscale. A stop that was started from such a session, or over Tailscale, would end itself half way and leave the volume mounted. So `salvo-agent stop`, when it is not already inside a systemd unit, starts itself again with `systemd-run --wait` as the unit `salvo-stop-<time>` and waits for it. The caller still gets the output (`stopped` after `stop --no-delete`) and the exit status. When the SSH connection of the caller drops, the unit goes on.

The state of a stop is in `/run/salvo/stop.json` (`phase`: `running`, `stopped`, `deleting`, `failed`). `status` reads it:

- After `stop --no-delete`: `idle.active` is false and the summary says that the server waits for its delete. See the next section for what happens when nobody deletes it.
- After a delete that failed: `problems` holds "This server could not delete itself: ... It keeps billing. Run `salvo down <name>` on your computer." The watch loop tries the delete again every 5 minutes.
- After a delete that the cloud accepted, with the server still there after 10 minutes: the watch loop sends the delete again, and `problems` says so.

### `--no-delete` means: the caller deletes, and the agent is the fallback

After `stop --no-delete` the caller has 15 minutes to delete the server. When the server still exists after that, the caller is gone (the CLI died, the laptop went to sleep), and the watch loop deletes the server itself. It uses the same code as a normal self-delete: the services are down already, so only the delete call is left, with its retries, and with the problem text in `status` when it fails.

While the server waits, `idle.stop_at` is the time of that fallback delete, and the summary says "If nobody deletes it, it deletes itself at 02:12."

A caller that wants to keep a stopped server for longer than 15 minutes has to reboot it. A reboot clears `/run/salvo/stop.json` and brings the machine back.

### Retries of a failed delete

A delete call is tried up to 4 times within about one minute. A refusal that a retry cannot repair (no token, status 401 on Hetzner, status 403 on any cloud) ends the tries at once. After that, the watch loop tries one delete every 5 minutes for as long as the server exists. This is slow on purpose and never stops: a server that cannot delete itself costs money, and when the user repairs the cause (a new token with `salvo up`, a role for the identity), the next try deletes the server. On Azure, a role that was given a moment ago can also need some minutes before it works.

## Secrets

`arm` writes `Arm.Secrets` to `/home/.salvo/secrets.json` (mode 600, root). When the volume is not mounted, it writes them to `/run/salvo/secrets.json`, which is in memory. A stop copies the secrets to that file before it unmounts the volume, so that a later try of the delete still has them.

No secret is in `arm.json`, in `state.json`, in a log line or in an error message. `arm` does not echo input that it cannot read.

## Self-destruct on Azure and Google Cloud

The provider notes describe the calls: [azure.md](azure.md#self-destruct-how-a-server-deletes-itself) and [gcp.md](gcp.md#self-destruct-how-a-server-deletes-itself). Unit tests cover the agent's code for both clouds with a fake metadata service and a fake API. On the real Azure, an idle server deleted itself. **Not tested on the real Google Cloud: the self-delete.**

- **Azure** (`destroy_azure.go`): token from `http://169.254.169.254/metadata/identity/oauth2/token?api-version=2018-02-01&resource=https://management.azure.com/` (header `Metadata: true`), resource ID from `/metadata/instance/compute/resourceId`, then `DELETE https://management.azure.com<resourceId>?api-version=2024-07-01&forceDeletion=true`. With one user-assigned identity on the server, the token service picks it without a client ID. For a server with more than one identity, `SelfDestructSecrets` can return `client_id` or `identity_resource_id` (sent as `msi_res_id`), and the agent passes it on. Status 401 gets a new token at the next try. Status 403 names the role that is missing (Virtual Machine Contributor on the resource group). The agent logs no header of the answer.
- **Google Cloud** (`destroy_gcp.go`): token from `/computeMetadata/v1/instance/service-accounts/default/token`, then project, zone and name from the metadata server, then `DELETE https://compute.googleapis.com/compute/v1/projects/<p>/zones/<z>/instances/<n>`. Status 403 names the role to give (`roles/compute.instanceAdmin.v1` for the default compute service account). Status 404 on the token means that the server has no service account. The agent does not watch for a Spot preemption (`instance/preempted`); the volume is not unmounted cleanly then, and the next boot replays the journal of the file system.

On both clouds the agent relies on the provider for what goes with the server: the system disk, the network interface and the address must be created so that they are deleted with the server, and the volume so that it is only detached.

## The time zone

`Machine.Timezone` (an IANA name such as `Europe/Berlin`) sets the clock of the server in `prepare`. The agent writes the two files that `timedatectl set-timezone` writes, the link `/etc/localtime` and `/etc/timezone`, and does not call that program, because its service may not answer this early in the boot. A name that is not a file below `/usr/share/zoneinfo` is logged and ignored. An empty name means `Etc/UTC`.

Every clock time in a sentence (`idle.summary`, `salvo status`, `salvo keep`) is in that zone and has no zone name: "holds it until 02:58". Without a zone the times say UTC: "holds it until 01:58 UTC". All times in the JSON stay in UTC.

## Money in `salvo status`

On the server, `salvo status` and `salvo-agent sessions` (without `--json`) show money as the CLI does: `€ 0.03`, `$0.03`, `£0.03`, and `0.03 CHF` for a currency without a known sign. The hourly price has three digits. The environment of the `stopping` hook keeps plain numbers (`SALVO_COST=0.01`, `SALVO_CURRENCY=EUR`).

## The volume

- `prepare` formats a disk only when two checks agree: `blkid -p` finds no signature and no partition table, and the first 2 MiB of the disk are zeros. A disk with data in a format that `blkid` does not know is refused with a clear message.
- A disk with a partition table and no file system is refused. Salvo expects the file system on the whole disk.
- A volume with another file system than ext4 is mounted as it is and never grown.
- The format uses `-E nodiscard` (a new disk has nothing to discard, and on some clouds the discard takes minutes) and 1 % reserved blocks.
- When the mount fails, `prepare` runs `e2fsck -p` once and tries again. A server that died without an unmount can need that.

## Docker and the build cache

Docker's images are in containerd, on the server's own disk. On a new server, `prepare` removes what points at images that are gone: the folders in `docker/containers` and in `docker/buildkit`, the build cache. Named volumes stay.

The recipe writes `/etc/docker/daemon.json` with `"features": {"containerd-snapshotter": true}`. Without it, a Docker version below 29 keeps its images in `/var/lib/docker`, which is on the volume.

## The image recipe

The recipe runs in two ways. A build makes a disk that becomes an image. With `SALVO_LIVE=1` it installs the same packages on a machine that is in use, and it ends before the parts that empty folders: there, the folders of Tailscale and Docker are the user's volume. `TestLiveRunNeverEmptiesTheVolume` holds that order.

`cloud-init clean` runs a script of the Ubuntu installer on Hetzner's image that deletes `/etc/cloud/cloud-init.disabled`. So the recipe writes that file after it, or the image boots several seconds slower.

- **Extra script.** The recipe runs `image.ExtraScriptPath` with bash after Node.js, uv and the extra packages, and before the account and `salvo-agent install`. A failure fails the build. The clean-up deletes the file. The script is not part of `image.Hash`. The engine adds its hash (`tools.SystemHash`) to the list of packages, so a change of the script leads to a new image too (`RecipeHash` in `internal/engine/up.go`).
- **Extra packages.** A name that is not a legal Debian package name fails the build before apt runs.
- **The account at uid 1000.** A stock account there that is not in use is deleted. One that is in use (on Azure the engine is logged in as `salvoadmin`, which has uid 1000 on a stock image) cannot be deleted and `usermod` refuses to change it, so the recipe gives it the next free number in `/etc/passwd` and `/etc/group` and gives its home folder to the new number. Its running session goes on.
- **SSH host keys.** The recipe does not delete the host keys while it runs. sshd reads them again for each new connection, and the engine still needs one for `CapturePrep`. A unit `salvo-seal.service` deletes them when the build server shuts down for the snapshot. If the shutdown is not a clean one, the keys stay in the image; cloud-init makes new ones on each new server anyway, and `prepare` installs the key of the volume.
- **Daily apt jobs are off** (`apt-daily`, `apt-daily-upgrade`, unattended upgrades). On a server that lives for hours they would run after each boot, use the processors and look like work to the idle rule. `salvo bake` is how a machine gets updates.
- **`~/.local/bin` comes first in PATH, in four places.** `/etc/profile.d/salvo.sh` (login shells) and `/etc/zsh/zshenv` (zsh) are not enough: a command over SSH (`ssh dev claude`) reads no shell profile, and neither does a service of the user. So the recipe also moves `PATH` from `/etc/environment` to `/etc/security/pam_env.conf`, where the value can name the home folder (`@{HOME}/.local/bin:...`), and writes `/etc/environment.d/999-salvo.conf` for the user's systemd services. So the scripts in `internal/tools` can rely on it for every way in.
- **npm.** `/etc/npmrc` holds `prefix=${HOME}/.local`. npm from NodeSource reads its global config from `/usr/etc/npmrc`, so that path is a link to `/etc/npmrc`.
- **Docker** comes from Ubuntu's own packages (`docker.io`, `docker-compose-v2`, `docker-buildx`). They are the same on amd64 and arm64 and need no extra package source.
- `fd` and `bat` are links to `fdfind` and `batcat`, the names that Ubuntu uses.

## The order of the boot

It is explained in a comment in `internal/agent/install.go`. In short: cloud-init makes its accounts and host keys before `network-online.target`; `salvo-prepare.service` runs after that target and before SSH, Tailscale, containerd, Docker and `user@1000`; so the volume is mounted over whatever cloud-init put into `/home`, and no account of a cloud can get uid 1000, because the image already holds one.

A server whose machine config says `"role": "builder"` gets the file `/run/salvo/builder`. The units of Tailscale, containerd, Docker, `user@1000` and the watch loop have `ConditionPathExists=!/run/salvo/builder`, so nothing writes state to a disk that becomes an image.

The name `salvoadmin` is reserved: Azure and Google Cloud make an account with that name on each server. The CLI refuses it as the `user` of a machine (`ValidUser` in `internal/config/config.go`), and `prepare` fails with a clear message when the name of the user is taken.

## Test settings

`/etc/salvo/agent.env` (or the environment of the service) can shorten the times of the watch loop: `SALVO_BOOT_GRACE`, `SALVO_SAMPLE_EVERY`, `SALVO_EVAL_EVERY`, `SALVO_STOP_FALLBACK` (Go durations) and `SALVO_DRY_RUN=1` (log a due stop, do nothing). A real server has no such file. `status` reads the same file, so both agree.

## What `agentapi` does not say

- `Status` has no field for a stop that is under way. The summary and `problems` say it in words. A program that wants to show "stopping" has to read a sentence.
- `Idle.Reasons` does not say since when a reason holds, so "busy for 2 h" cannot be shown.

## What was tested on a real cloud

**On one Hetzner server** (cx23, Ubuntu 24.04, amd64, hel1), with a 10 GB volume that had no file system. The recipe ran on the server, and then the server was rebooted five times. Results:

- The recipe took about 3 minutes, with an extra package, an extra script, and a stock account with uid 1000 that was in use (the recipe moved it to uid 1001).
- First boot: `prepare` formatted the empty volume (label `salvo-home`) and mounted it as `/home` with `discard`. It renamed the account and made the host key on the volume, and SSH showed that key. Tailscale, Docker and containerd ran with their state on the volume and on `/scratch`.
- Second boot: the host key (with a strict host key check), the file system UUID, the files, a Docker volume, the Tailscale state and a keep time were the same as before. The volume had grown from 10 to 11 GB in the cloud, and the file system followed.
- These commands worked as the user, without sudo: `salvo status`, `status --json`, `keep`, `keep off`, `hold`, `hold ls`. `npm config get prefix` gave `~/.local`. A plain SSH command and a user service had `~/.local/bin` first in PATH.
- Activity: an SSH login with a terminal, a Claude Code transcript, a `busy.d` script and a hold each kept the server up, with the right sentence.
- Decisions, with the times shortened and `SALVO_DRY_RUN=1`: billing by the second stops after the idle time. Billing by the hour waits in minute 20 of the paid hour (stop planned for minute 51) and stops in minute 52.
- `stop --no-delete` as root (the engine's call) printed `stopped` after 13 seconds. Nothing was mounted, the file system was clean, and the session record and the output of the `stopping` hook were on the volume. The same stop, started by the user from a login session inside `/home`, also finished, although the stop ended that session.
- With a wrong token, the idle server stopped, the delete failed with status 401, and `status` showed the problem. The token was in no log and in no state file except the secrets file.
- The fallback after `stop --no-delete` fired (after 40 seconds in the test) and reported its failed delete.
- With the right token, the watch loop's next try deleted the server. The volume was detached and intact.
- The time zone, with a stored machine config and the metadata service cut off: the clock changed and the sentences used it.

**With the whole engine**, on Hetzner and on Azure (`swedencentral`): the image build, the first start from that image, a later start, the self-delete of an idle server, `salvo down` and `salvo rm`. On Hetzner the idle server deleted itself in minute 52 of the paid hour, on Azure after 15 idle minutes.

Not tested on a real cloud:

- Anything on a Google Cloud server that Salvo made, including the self-delete, cloud-init and the guest agent of Google.
- The recipe and the agent on arm64.
- The second processor test and `max_hours`. Unit tests cover them.
- The loss of a Spot server.
- The PATH on a server from an image. The PATH files were checked on the Hetzner test server, where they were written by hand, and in an Ubuntu 24.04 container.
