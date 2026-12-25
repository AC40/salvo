---
name: salvo
description: Start, use and stop the user's Salvo cloud machines. Use when a task needs more memory, more processors or a longer run than this computer should carry (large test suites, builds, renders, many parallel agents, a dev stack with Docker), when the user says "run this on a machine", "spin up a box", or names one of their Salvo machines, and when you need to know what a machine costs or whether it is running.
---

# Salvo

Salvo gives the user cloud machines that exist only while they work. A machine has a permanent volume (its `/home`: repos, logins, tools) and a server that is rented by the hour or second. `salvo up` makes the server, `salvo down` deletes it, and an idle machine deletes its own server. The files and logins come back at the next start.

So starting a machine costs the user money, a little, and only while it runs. Use a machine when it helps the task. Do not start one for work that this computer does in a few minutes.

## First, look

```sh
salvo ls --json           # every machine: state, size, price per hour, what it does
salvo status dev --json   # one machine in detail
```

`state` is `off`, `starting`, `running`, `stopping`, `unreachable` or `error`. `hourly` is the price per hour while it runs. `summary` is one plain sentence about what the machine does.

If `salvo` is not installed, or `salvo ls` shows no machine, tell the user to run `salvo setup`. Do not try to set up a cloud account yourself.

A machine with `"existing": true` is a server of the user's own that they added with `salvo add`. It costs the same whether you use it or not. When its SSH port does not answer, it shows as `off`; `salvo up <name>` starts it with the start command the user gave it, if it has one. Do not run `salvo down` on it unless the user asks: that turns the server off. `salvo keep` and `--size` do not apply to it. `salvo run`, `salvo ssh` and `ssh salvo-<name>` work as for any machine.

`services` lists the services that the user watches on a machine, with their state. `salvo services <machine>` shows them, and `salvo services add <machine> <service>` adds one when the user asks to hear about it. A machine with `"watch_only": true` is there to be watched: do not run work on it.

## Run something on a machine

The best way is one command that starts the machine when it is off, runs the job, and keeps the machine up exactly while the job runs:

```sh
salvo run dev -- bash -lc 'cd ~/dev/app && pnpm test'
```

- The exit status is the job's exit status. Output streams to you.
- Leave out the name to use the user's default machine.
- For a job that outlasts your session, add `--detach`. It returns at once and prints the log file. The machine stops itself after the job.
- Add `--down` to stop the machine the moment the job ends. Use it only when nothing else uses the machine (check `salvo status` for agents first).

For several commands, or for file copies, use plain SSH. `ssh dev`, `scp` and `rsync` work when the user ran `salvo ssh-config --install`; if `ssh dev true` fails with "could not resolve hostname", use `salvo ssh dev -- <command>` instead.

```sh
salvo ssh dev -- git -C ~/dev/app pull
rsync -az ./dist/ dev:dist/
```

A connection starts the machine when it is off. The first connection after a stop takes about 20 seconds on Hetzner, and longer on the other clouds.

## Sizes

A machine has a size: `xs` (2 CPUs, 4 GB), `s` (4, 8), `m` (8, 16), `l` (16, 32), `xl` (32, 64). You can ask for more for one session:

```sh
salvo up dev --size l
```

`salvo sizes --json` lists today's prices. Pick the smallest size that fits. Ask the user before you go to `xl`.

## Keep it up, or let it stop

A machine counts as busy while a coding agent writes to its transcript, while its processors work, while somebody is logged in, or while `salvo run` runs a job. After the idle time of the machine (often 30 minutes) it deletes its server.

- A long quiet step (waiting for a download, a soak test)? `salvo keep dev 2h`. Undo it with `salvo keep dev off`.
- On the machine itself, the same commands exist: `salvo keep 2h`, `salvo hold -- <command>`, `salvo status`.
- Done, and sure that nobody else uses it? `salvo down dev`. It refuses when work is running. Do not pass `--force` unless the user asked you to stop the machine.

You never need to stop a machine to save the user's files. Everything under `/home` stays.

## What lives where on a machine

- `/home/<user>`: the volume. Repos, dotfiles, logins, global npm packages, `uv` tools, Docker named volumes. It stays.
- Everything else (`/usr`, `/etc`, `/opt`): the image. A `sudo apt install` is gone at the next start. For a package that must stay, tell the user: `salvo config packages <list>` and then `salvo bake`.
- `/scratch`: fast local disk, empty at each start. Good for build caches.

## Rules

- Never run `salvo rm`. It deletes a machine's volume with all data. Only the user does that.
- Never run `salvo provider rm`, `salvo setup` or `salvo login` for the user. Logins need the user's browser. If a tool on the machine is not logged in (`salvo tools dev --json` shows `"logged_in": false`), tell the user to run `salvo login dev`.
- Do not copy login files of coding agents (`~/.claude`, `~/.codex`) between computers. Two computers that share one login lock each other out.
- Say what you started. When you start a machine, tell the user its name and price per hour once.
