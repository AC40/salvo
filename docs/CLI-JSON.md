# The JSON interface of the salvo command

The macOS app does not talk to any cloud. It runs the `salvo` program and reads JSON. This file is the contract between the two. Real samples of every shape are in `app/Fixtures/`; `scripts/fixtures.sh` records them from the CLI and the app's tests decode them.

## Rules

- Add `--json` to a command. Standard output then holds JSON lines only.
- A line is one of:
  - `{"event": {...}}`: progress, while a long command runs. Zero or more.
  - `{"result": ...}`: the answer. Exactly one, as the last line, when the command worked.
  - `{"login": {...}}`: only from `salvo login`, see below.
- When a command fails, the exit status is not 0, there is no `result` line, and standard error holds one line `{"error": {"message": "...", "hint": "...", "code": "..."}}`. `message` says what happened, `hint` says what to do. Both are plain sentences that the app can show as they are. `hint` may be empty. `code` names the kind of error when a program can do something about it, and is empty otherwise:
  - `busy`: `salvo down` refused because work is running. Offer "Stop anyway" (`--force`).
  - `off`: the command needs a running machine.
  - `ssh_not_included`: `salvo code` needs `salvo ssh-config --install` first.
  - `sold_out`: the cloud has no stock for the size right now.
- `salvo watch --json` is the exception: it prints `{"machines": [...], "alerts": [...], "time": "..."}` lines without the `result` wrapper, for as long as it runs.
- Times are RFC 3339. Prices in a `MachineView` (`hourly`, `month_cost`) include the user's tax setting. Prices inside `status.billing`, inside offers and inside session records do not; multiply by `1 + settings.tax_percent / 100`, or use the `*_with_tax` fields where they exist.
- The demo cloud: add `--demo`, or set the environment variable `SALVO_DEMO=1`. Every command then works on a pretend cloud in `~/.local/state/salvo-demo/` (or in `SALVO_DEMO_DIR`), with no account and no cost. The demo writes nothing outside that folder: `ssh-config --install` and `skill` write into it too. `salvo --demo demo-seed --reset` fills it with three machines and a month of history. `SALVO_FAKE_DELAY=<ms>` sets how long each pretend cloud call takes (default 350). `SALVO_FAKE_TRIPS=1` gives the reads that same time, for measurements. `SALVO_FAKE_LOGINS_OPEN=claude,codex` makes those tools report an open login, and `salvo login` then plays a pretend login for each. `SALVO_FAKE_SERVICES_DOWN=<service>` makes that watched service look dead.

## Events

```json
{"event": {"time": "...", "machine": "dev", "kind": "step_start", "step": "server", "title": "Starting the server"}}
```

| kind | Meaning | Fields |
| --- | --- | --- |
| `step_start` | A step began, or changed its title while it runs (same `step`). | `step`, `title` |
| `step_done` | The step worked. | `step`, `title` (past tense), `detail`, `seconds` |
| `step_skip` | The step was not needed. | `step`, `title`, `detail` |
| `step_fail` | The step failed. The command ends with an error. | `step`, `title`, `detail` (the reason), `hint` |
| `log` | One line of output of the running step. | `step`, `detail` |
| `note` | A message that is not tied to a step. | `detail` |
| `warn` | A message that needs attention. | `detail`, `hint` |
| `ready` | The user can log in and work now. The command goes on with things that nobody has to wait for. Show the machine as usable from here on. | `title`, `detail` (the command for a shell), `seconds` since the start |

Step IDs of `salvo up`: `look`, `prepare`, `image`, `volume`, `server`, `ssh`, `agent`, `mount`, `arm`, then the event `ready`, then `tools`, and `rollback` after a failure. Steps that are not needed do not appear. `image` is skipped when the account has no image yet: on Hetzner the start goes on without one. On Azure and Google Cloud the image is built then, with the steps `image.builder`, `image.ssh`, `image.agent`, `image.recipe`, `image.capture` and `image.cleanup`. The step `tools` only starts the install; the install itself shows in `status.setup`. Of `salvo down`: `stop`, `delete`.

## Commands for the app

| Command | Result | Fixture |
| --- | --- | --- |
| `salvo catalog` | Everything the forms need: `providers` (with `fields`, `setup_steps`, `setup_url`), `detected` logins on this computer, `sizes`, `tools`, `tool_groups`, `default_tools`, `default_user`, `settable`, `ssh_included`, `skill_installed`, `secrets_where`, `version` | `catalog.json` |
| `salvo setup --plan` | `{"plan": {...}}`: the machine that the setup proposes, and nothing is made: `account`, `provider_kind`, `provider_title`, `name`, `location` (the nearest one with stock), `city`, `country`, `distance_ms`, `size`, `type`, `cpus`, `mem_gb`, `hourly` (with tax), `currency`, `billing_unit`, `idle_minutes`, `volume_gb`, `volume_monthly` (with tax), `tools`, `sold_out`. It takes `--provider`, `--name`, `--size` and `--location`. It connects the one cloud login it finds when no account is connected | |
| `salvo setup --yes` | The same plan, made and started: events, then the answer of `salvo up`. It refuses a login that it found when its project holds other things; `--shared-project` takes it anyway. `--no-ssh-config` and `--no-skill` leave those two out | |
| `salvo ls` | `{"machines": [MachineView], "image_builds": [ImageBuild]}`. Add `--quick` to skip the look into running machines (faster). | `ls.json`, `ls-empty.json` |
| `salvo watch [--interval 10s]` | A stream of `{"machines": [MachineView], "alerts": [Alert], "image_builds": [ImageBuild], "time"}`. The first line can come before the servers have answered: then it holds what the clouds say now and the last known `status`, with its age in `status_age`, and it has `"early": true`. It also decides on alerts and sends them, see "Alerts" | `watch.ndjson` |
| `salvo status <m>` | One `MachineView`, with `status.tools` filled | `status.json` |
| `salvo up <m> [--size l] [--spot]` | events, then `{"machine": MachineView, "already_up", "seconds", "ready_seconds", "new_volume", "need_login": [tool IDs], "tools_installing", "image_building", "cannot_stop_itself", "warnings"}`, see "The answer of a start". `--wait` also waits for the tools | `up.ndjson`, `up-logins-open.ndjson` |
| `salvo down <m> [--force]` | events, then `{"machine", "was_off", "session": SessionRecord, "seconds"}`. `salvo down --all` stops the machines at the same time and gives a list; one that refuses does not hold up the others. Without `--force` it fails when work is running; the error message names the work. | `down.ndjson` |
| `salvo keep <m> <2h\|45m\|off>` | `{"machine", "keep"}` | `keep.json` |
| `salvo new <name> --size m [--provider p] [--location l] [--idle 30] [--always-on] [--spot] [--volume 40] [--user u] [--tools a,b] [--arch arm64]` | `{"name", "config"}` | `new.json` |
| `salvo set <m> key=value...` | `{"name", "config", "notes"}`. Keys are in `catalog.settable`. | `set.json` |
| `salvo rm <m> --yes` | events, then `{"removed"}`. Deletes the volume. Ask the user first. | |
| `salvo add --list` | `{"hosts": [{host, address, user, name, machine}]}`: the hosts of the user's SSH config. `name` is the machine name `add` would give; `machine` is set when the host is added already. | `add-hosts.json` |
| `salvo add <ssh host> [--name n] [--tools a,b \| --no-tools] [--note t] [--no-login]` | events (steps `probe`, `key`, `ssh`, `agent`, `attach`, `tools`), then the same result as `up`. Adds a server the user has already. Without `--tools`: the tools that are there, and the defaults. | `add.ndjson` |
| `salvo add <ssh host> --watch-only [--services a,b]` | The same, without the steps `agent`, `attach` and `tools`: Salvo installs nothing and needs no sudo. Turns the alerts of the machine on. | |
| `salvo services [<m>]` | `{"machine", "alerts", "services": [Service]}` | `services.json` |
| `salvo services add <m> <service>...`, `salvo services rm <m> <service>...` | The same, after the change. The first service turns the alerts of the machine on (`alerts_turned_on`). `add` needs a running machine (code `off`). | |
| `salvo services ls [<m>] [--all]` | `{"machine", "available": [Service with own, watched]}`: what the server has | `services-ls.json` |
| `salvo alerts` | `{"alerts": [Alert]}` | |
| `salvo alerts test` | `{"alert"}`. Puts a test alert into the frames of `salvo watch` and runs the notify command; fails when that command fails. | |
| `salvo rm <m>` for an added server | events, then `{"removed", "existing": true}`. Takes Salvo's agent and key off; the server and its files stay. Needs no `--yes`. | |
| `salvo default [<m>]` | `{"default"}` | |
| `salvo sizes [--provider p] [--location l] [--arch a] [--all] [--fresh]` | `{"account", "location", "arch", "age", "sizes": [{name, cpus, mem_gb, for, pick, hourly_with_tax, month_at_8h, month_always_on}], "offers"}`. Salvo uses a list of up to 5 minutes and says its age in seconds in `age`; `--fresh` asks the cloud again | `sizes.json` |
| `salvo cost [--days 30]` | `CostSummary`: `total`, `always_on`, `saved`, `hours`, `sessions`, `machines`, `days`, `recent`, and `month` (the current calendar month: `name`, `total`, `always_on`, `saved`, `hours`, `sessions`). A machine that runs now counts with its cost so far, as of Salvo's last look at it; its entry in `recent` has the reason `running now` | `cost.json` |
| `salvo provider ls` | `{"providers": [{name, kind, title, location, account_id, account_name, machines}]}` | `provider-ls.json` |
| `salvo provider add <kind> --field key=value... [--location l] [--name n]` | `{"name", "kind", "account", "location"}`. A value `-` is read from standard input: send secrets that way. A secret as an argument is refused. One `-` field takes all of standard input, so a key file with many lines works. Several `-` fields take one line each, in the order of the flags. | `provider-add.json` |
| `salvo provider add <kind> --detect` | The same, with the login that `catalog.detected` found. It refuses a Hetzner project that holds servers or volumes that Salvo did not make; `--shared-project` takes it anyway | |
| `salvo provider locations <account>` | `{"locations": [{id, city, country, group}]}` | `provider-locations.json` |
| `salvo provider location <account> <location>` | Sets the default location | |
| `salvo provider rm <account>` | `{"removed"}` | |
| `salvo tools <m>` | `{"machine", "tools": [Tool]}` for a running machine | `tools.json` |
| `salvo tools <m> --install` | Installs the tools again, then the same | |
| `salvo login <m> [--tool id]` | `login` lines, then `{"machine", "tools"}`. When the tools still install, it waits first and prints the step `tools` as events | `login.ndjson` |
| `salvo doctor [--fix]` | `{"findings": [{level, title, detail, fix}], "fixed"}`; `level` is `ok`, `warn` or `fail`; `fixed` is a list of plain sentences, or null | `doctor.json`, `doctor-fix.json` |
| `salvo bake [--provider p]` | events, then the image | |
| `salvo adopt [<m>]` | `{"adoptable": [...]}` or `{"adopted"}` | |
| `salvo config [key value]` | `{"settings": {default_machine, tax_percent, packages, no_open_links, notify_command}, "path"}`. A setting without a value is absent. The keys to set are `tax_percent`, `packages`, `open_links` and `notify_command` | `config.json` |
| `salvo ssh-config [--install\|--uninstall]` | `{"path", "included"}` | `ssh-config.json` |
| `salvo skill [--remove]` | `{"installed", "agents"}` | `skill.json` |
| `salvo tailscale [--remove]` | `{"connected"}`. A token on standard input stores it. Without input it reports whether a stored token works. | |
| `salvo code <m> [folder] [--editor cursor\|code\|windsurf\|zed]` | `{"machine", "editor", "folder"}` | |

`salvo ssh <m>` and `salvo run` are for terminals. To give the user a shell, the app opens a terminal window that runs `salvo ssh <m>`.

### The answer of a start

- `ready_seconds`: the time until the user could work. Show this one. `seconds` is the whole command.
- `tools_installing`: the tools install on the server right now. `need_login` then lists the logins that will be open. `salvo login` waits for the tools by itself.
- `image_building`: Salvo builds the system image in the background. See `image_builds`.
- `cannot_stop_itself`: the server has no right to delete itself, so it costs money until `salvo down`. `warnings` says why, and a `warn` event says so before the server starts.

### ImageBuild

A build of the system image that runs or that failed: `account`, `location`, `arch`, `state` (`running` or `failed`), `title` (what it does now), `started`, `updated`, `error`, `hint`, `tries`, `next_try`. A build that worked is not in the list. Salvo tries a failed one again on its own, and machines work without it: their starts take longer.

## MachineView

The main shape. See `ls.json`.

- `name`, `config` (the machine's settings), `provider_kind`, `provider_title`, `is_default`.
- `existing`: true for a server the user added with `salvo add`. Salvo watches it, sets up its tools and runs its logins, but never deletes it. Its `provider_kind` is `existing`, `provider_title` is its cloud (`Google Cloud`) or `Your server`, `config.existing` has `ssh_host`, `address`, `cloud`, `type`, `zone`, `found` (tools that were there before), `up` and `down` (the start and stop commands; they run on this computer) and `mac` (for Wake-on-LAN). It has no price and no stop time. It shows `off` when its SSH port does not answer, with the `summary` "Off. Last seen 2 hours ago." and, without an `up` command, a `hint`. It shows `unreachable` when the port answers but Salvo cannot log in. `salvo up` on it runs the `up` command when it is off (steps `wake` and `boot`), then connects and installs what is missing; without an `up` command it fails with the code `off`. `salvo down` on it runs the `down` command, or `systemctl poweroff` on the server (steps `poweroff` and `quiet`); `salvo down --all` leaves it alone. `keep` and `set size=...` fail with a plain message.
- `state`: `off`, `starting`, `running`, `stopping`, `unreachable` (the cloud says it runs, it does not answer), `error` (the cloud could not be asked; `error` and `hint` say why).
- `summary`: one plain sentence about the state. Show it as it is.
- `hint`: set when the user should do something.
- `op`: set while any Salvo process (this one, a terminal, the app) changes the machine: `kind` (`up`, `down`), `step`, `title`, `started`. This is how the app shows progress of a `salvo up` that the user started in a terminal.
- `server`: the running server (`type`, `public_ip`, `created`, `spot`), or absent.
- `status`: what the agent on the server reports, or absent. `status_age` says how old it is in seconds (0 when fresh).
  - `status.idle`: `active`, `reasons` (`kind`: boot, keep, hold, ssh, agent, cpu, custom, unarmed; `detail`), `idle_seconds`, `stop_at` (when it deletes itself if it stays idle), `keep_until`, `summary`, `policy`.
  - `status.billing`: `hourly`, `currency`, `unit` (`hour` or `second`), `cost` (this session so far), `paid_until`.
  - `status.system`: `cpus`, `load1`, `cpu_percent`, `mem_total_mb`, `mem_used_mb`, `home_total_gb`, `home_used_gb`, `containers`, `ssh_sessions`.
  - `status.agents`: coding agent sessions: `tool`, `project`, `last_active`, `active`.
  - `status.history`: one sample per minute for the last hour: `t` (unix seconds), `cpu` (percent), `mem` (percent), `active`.
  - `status.network`: `tailscale_name`, `tailscale_ip`, `tailscale_state`.
  - `status.tools`: `id`, `installed`, `logged_in` (absent for a tool without a login), `version`, `detail`. Filled by `salvo status` and `salvo up`; `salvo ls` and `salvo watch` carry the last known list.
  - `status.problems`: plain sentences about things that are wrong on the server.
  - `status.setup`: the install of the tools since the last boot, or absent: `phase` (`running`, `done`, `failed`), `title` (the part that runs now), `started`, `finished`, `failed` (tool IDs; `system` stands for the system packages), `error`. While it runs, the machine is not idle.
  - `status.bare`: true while a machine that started without an image has no system packages yet.
- `type`, `cpus`, `mem_gb`, `hourly`, `currency`, `billing_unit`: the server that runs, or the one that `salvo up` would pick now.
- `tailscale_name`: stays known while the machine is off.
- `last_session` (the last finished session), `month_cost` (this calendar month, with the cost so far of the session that runs now).
- `services`: the watched services (`config.services`), each with `id`, `title`, `about`, `state` (`up`, `down`, `starting`, `missing`, or `unknown` while the machine is off), `detail` (why it is down), `since` and `restarts`. `config.alerts` says whether Salvo sends alerts about the machine.
- `cut_off`: true for a server whose start ended before it was ready. Its `state` is `unreachable`. `salvo up` goes on with it, and `salvo watch` does that on its own after 5 minutes.
- `alarm`: true in `salvo watch` while a server with alerts is down. `via_lan`: true when the server answers only on its local network.
- `config.existing.watch_only`: Salvo has no agent on the server. `status` then has no agents and no tools.

## Alerts

`alerts` in a frame of `salvo watch` holds the last 20, oldest first: `id` (grows with each alert), `time`, `kind` (`server_down`, `server_up`, `server_unreachable`, `service_down`, `service_up`, `service_crashed`, `test`), `machine`, `service`, `title`, `text`, `command` (`waiting`, `sent` or `failed`, for the user's notify command) and `error` (why that command failed). Show each `id` once, and remember the last one between runs.

## Login

`salvo login <m> --json` walks through the open logins of a machine. Each needs the user: a page in the browser, sometimes a code to read or to type.

```json
{"login": {"tool": "claude", "kind": "start", "title": "Sign in to Claude", "help": "A browser tab opens. ..."}}
{"login": {"tool": "claude", "kind": "output", "text": "Paste code here if prompted > "}}
{"login": {"tool": "claude", "kind": "link", "url": "https://..."}}
{"login": {"tool": "claude", "kind": "done", "detail": ""}}
```

`kind` is `start`, `output` (text that the login printed; show it in a monospaced, scrolling view, because it may hold a code), `link` (the CLI already opened it in the browser; show it as a fallback), `ask`, `done`, `failed`, `moved` (it goes on in a terminal window), `skipped` (with `detail`, for example: it needs another tool's login first), `state` (no login is open; it has no `tool`). The command ends with a `result` line that holds the new tool states.

What the user types goes to the standard input of the `salvo login` process, as lines. The CLI plays the terminal for the login: it sends each line end as the Return key, and it answers the cursor question that programs such as `gh` ask before they read a key. Show the text field only when the last output stops in the middle of a line (a prompt such as `Paste code here > `); most logins need the browser only.

To skip the login that runs now, write the line `salvo:skip <tool>`, for example `salvo:skip codex`. It works during a login and as the answer to an `ask` line. The CLI answers with `skipped` and goes on to the next login. A line that names another tool than the current one does nothing, so a late skip cannot hit the next login.

With `--tool`, only the login of that tool runs, and before it the open logins that it needs (Tailscale for T3 Code and Rex).

An `ask` line is a question. The command waits until it reads one line on standard input: `no`, `yes`, or the `id`s of the chosen `options` with commas between them. A closed input counts as no.

```json
{"login": {"tool": "github", "kind": "ask", "id": "github-copy", "title": "Use the GitHub logins of this Mac?", "help": "Salvo sends them over SSH to dev, and nowhere else. ...", "multiple": true, "options": [
  {"id": "octocat", "label": "octocat", "detail": "active on this Mac", "selected": true},
  {"id": "octocat-work", "label": "octocat-work", "selected": true},
  {"id": "octocat-old", "label": "octocat-old", "detail": "GitHub does not take this login any more. Renew it on this Mac: gh auth login", "disabled": true}]}}
```

There are three questions: `github-copy`, `terminal` and `tailscale-join`. The CLI asks `tailscale-join` (yes or no) before a server of the user's own joins the tailnet with the stored Tailscale token. The CLI asks `github-copy` when `gh` on this computer has a login that works. `gh` can hold several logins: each is one option, `selected` marks the ones to tick at the start, and a `disabled` option is a login that GitHub does not take any more (show it with its `detail`, but do not let the user choose it). With one login, `detail` of the line also holds its name. `yes` means every option that is not disabled. The login that is active on this computer is the active one on the machine; `gh auth switch` there changes it. After a choice the login ends with `done` and needs no browser. After a no the GitHub sign-in runs with a code and a link, and asks for no text.

The question `terminal` comes for a login that draws a list on the whole screen and takes arrow keys (opencode). It works in a terminal only. `detail` holds the command, such as `salvo login dev --tool opencode`. Open a terminal window that runs it, then answer `yes`: the CLI answers with a `moved` line and goes on to the next login. After a `no` it answers with `skipped`.

`SALVO_NO_OPEN=1` stops the CLI from opening links in the browser (for tests).
