# The macOS app and the CLI

The app holds no cloud logic. It runs the `salvo` program with `--json` and reads JSON. [CLI-JSON.md](../CLI-JSON.md) is the contract. This file says how the app uses it, and what nobody has tested yet. How to build and test the app is in [app/README.md](../../app/README.md).

## How the app uses the CLI

- One long `salvo watch --json` feeds the list. The interval is 3 s while the panel or a window is open and 20 s otherwise. When the process ends, the app starts it again (1 s after a normal end, slower after each failure). The last line is kept in `~/Library/Application Support/Salvo/machines.json`, so the panel has content in the first frame after a launch.
- `salvo up <m> --no-login --json` and `salvo down <m> [--force] --json` run inside the app. Their events build the progress that the row, the window and the menu bar glyph show. When a start ends, the app takes the machine from the result and does not ask `salvo ls` again.
- `--no-login` is always passed. The app has its own login view and starts `salvo login <m> --json` when `need_login` is not empty.
- To quit the app while an `up` or a `down` runs would end that command, so the app asks first.
- Everything else is one command per action: `catalog`, `ls`, `status`, `keep`, `new`, `add`, `set`, `rm --yes`, `default`, `sizes`, `cost`, `services`, `alerts test`, `tools`, `provider ls|add|locations|location|rm`, `doctor [--fix]`, `config [key value]`, `ssh-config [--install|--uninstall]`, `skill [--remove]`, `code [--editor]`.
- The app acts on the `code` of an error, not on its text. It offers "Stop Anyway" for `busy`, "Set Up and Open" for `ssh_not_included` (it runs `salvo ssh-config --install`, then `salvo code` again) and "Start With Another Size" for `sold_out`.
- "Open Terminal" runs `salvo ssh <m>` in a new terminal window. Terminal and iTerm open a small `.command` file. Ghostty, WezTerm, kitty and Alacritty get the script as an argument. None of these needs a permission. Rex gets an Apple event, and macOS asks the user once to allow it.
- The texts of the app say "about 3 minutes" for the first image build and "about a minute" for a later start. Change them in every place when the numbers change.
- The footer of the panel shows the cost of the calendar month (`month` of `salvo cost`). The Costs page shows the last 30 days and has a line for the month.

"Sign In" next to one tool runs `salvo login <m> --tool <id>`. The CLI puts an open login that the tool needs (Tailscale for T3 Code and Rex) before it. "Sign In" for the whole machine walks through all open logins, and each has a "Skip" button.

## The demo cloud

- The app starts each command with `SALVO_DEMO=1` and with `--demo`. One of the two is enough.
- In demo mode the CLI writes nothing outside the demo folder. The tests also give each demo world its own home folder, as a second guard.
- The demo cloud is one JSON file (`fake-cloud.json`). Several `salvo` processes can use it at the same time: each change runs under a file lock and replaces the file in one step (`internal/flock`). An older version had no lock. The end-to-end test (`LiveDemoTests`) still keeps its commands apart for that reason.
- `scripts/fixtures.sh` replaces the cloud logins that `salvo catalog` finds on the computer (`detected`) with an example, so that no account name gets into `app/Fixtures/catalog.json`.

## Not tested

- **A real click on the menu bar item.** `./build.sh check` tests the item in the running app: it exists, with a template image and a size; a press opens the panel; a second press, Escape and the handler of an outside click close it; the arrow keys and Return work. The check cannot move the pointer. So three things are open: how the glyph looks next to other menu bar items, whether the panel sits under the item, and whether a click on another app closes the panel. The app was built on a Mac whose menu bar had no room for the item (see the next point), so the panel was only seen in its fallback place at the top right.
- **The note about a full menu bar.** On a display with a notch, macOS keeps an item off screen when the menu bar has no room. The app then opens the panel once at the top right and says so. This case was seen. The other case was not: on a Mac with room, the note must never show.
- **Notifications, launch at login and the App Intents.** They are built and the tests cover their logic, but nobody has seen a banner, a login item or a run in Shortcuts. An app with an ad hoc signature may need a real signature for `SMAppService` and for Shortcuts to list the intents.
- **Real logins to the end.** The sign-in pages of Tailscale, Claude and Codex open from a real machine, and the copy of a GitHub login works from end to end. There is no record of a finished login with a code to type back.
- **`dist/Salvo.dmg` on a second Mac.**
