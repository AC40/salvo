---
name: salvo-machine
description: You are running on a Salvo cloud machine that deletes its own server when it is idle. Use this when you start a long job, a quiet wait or a background process on this machine, when you install system packages, when you choose where to put caches and build output, or when the user asks why the machine stopped, what it costs, or how to keep it up.
---

# You are on a Salvo machine

This computer is a rented cloud server. Salvo deletes the server when nothing happens on it for a while, so that the owner pays only for active time. The next start makes a new server and attaches the same disk as `/home`.

## What stays and what does not

| Place | Stays? |
| --- | --- |
| `/home/<user>`: repos, dotfiles, logins, `npm install -g`, `uv tool install`, `cargo install`, Docker named volumes | Yes |
| `sudo apt install`, files in `/etc`, `/usr/local`, `/opt` | No. Gone at the next start |
| `/scratch/<user>`: fast local disk | No. Empty at each start. Good for build caches |
| Docker images | No. They download again. Named volumes stay |
| Running processes, tmux sessions, dev servers | No |

When a system package must stay, do not work around it. Tell the user to add it to the image on their own computer: `salvo config packages <list>`, then `salvo bake`.

## What keeps the machine up

The machine counts as busy while one of these is true:

- A coding agent (Claude Code, Codex, opencode) wrote to its transcript in the last 5 minutes. Your own work counts.
- The processors are busy.
- Somebody is logged in over SSH with a terminal.
- A hold is open (see below).

When none is true for the idle time of the machine (often 30 minutes), the server is deleted. Unsaved work in memory is lost. Files under `/home` are safe.

## Keep it up on purpose

```sh
salvo status                 # busy or idle, when it stops, what it costs
salvo hold -- <command>      # run a command; the machine stays up while it runs
salvo keep 2h                # no stop for 2 hours, whatever happens
salvo keep off               # back to the idle rule
```

Use `salvo hold --` for anything that must finish and that may be quiet for minutes: a long download, a soak test, a wait for an external system, a job that you start in the background and do not watch. Example:

```sh
nohup salvo hold --reason "nightly import" -- ./import.sh > ~/import.log 2>&1 &
```

Prefer `hold` over `keep`: a hold ends with the job, a `keep` runs until its time is over and costs money for nothing if the job ends early.

## When the task needs a Mac

This machine runs Linux, so Xcode and the iOS Simulator do not run here. If the command `nomac` exists, it rents a cloud Mac: use its MCP tools, or `nomac start`, `nomac sync .`, `nomac exec --wait 600 -- <command>` and `nomac stop`.

- A Mac costs the user prepaid credit for every minute that it is on. Check `nomac credits` first, tell the user the price, and stop the Mac when the work is done. Never buy credit yourself.
- Copy results back before you stop it (`nomac pull <path>`). Everything outside `~/drive` on the Mac is deleted.
- The Mac and this machine do not know of each other. When Salvo deletes this server, the Mac runs on until its own idle stop. Put a long build under `salvo hold -- nomac exec ...`, so that this machine stays up for it.
- `nomac` is not signed in? Tell the user to run `salvo login <machine> --tool nomac` on their own computer.

## Rules

- Do not turn off, mask or edit the `salvo-agent` or `salvo-prepare` services, and do not touch `/home/.salvo`. They are what brings the machine back.
- Do not run `sudo poweroff` or `shutdown` to save money: a server that is switched off still costs money on some clouds. `salvo down` stops the machine the right way. Run it only when the user asked for it.
- Commit and push work that matters before a long quiet time. The disk is safe, but a pushed commit is safer.
