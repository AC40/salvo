# The Salvo app for macOS

A menu bar app with a main window. It holds no cloud logic: it runs the `salvo` program with `--json` and reads JSON. The contract is in [docs/CLI-JSON.md](../docs/CLI-JSON.md). How the app uses it, and what nobody has tested yet, is in [docs/notes/app.md](../docs/notes/app.md). The rules for the look are in [DESIGN.md](DESIGN.md).

## Build

You need Xcode 26 and `xcodegen`. The project file is generated and not in git. Run `make` in the folder above first: it builds `bin/salvo`, which goes into the app.

```sh
./build.sh          # generate the project and build (Debug)
./build.sh test     # build, run the tests, and write Snapshots/
./build.sh demo     # build and run on the demo cloud: free, on your Mac
./build.sh run      # build and run on your real machines
./build.sh check    # build, then try the menu bar item and the panel without a person
./build.sh release  # the Release configuration
./build.sh dist     # Release, signed, as dist/Salvo.dmg and dist/Salvo-macos.zip
```

The build copies `../bin/salvo` into the app at `Contents/Helpers/salvo` and signs it. The app looks there first; when the app was built without it, set `SALVO_CLI` to a `salvo` program.

Start the app with `--demo` (or `SALVO_DEMO=1`) and every `salvo` process it starts works on the demo cloud. The demo keeps its own settings and its own cache, so it does not change the real app.

For development: `--show panel|window|costs|clouds|health|settings|setup|agents|icons` opens that part at launch (`agents` is the panel with the card of all agents, `icons` the icon picker of the first machine), `--press-item` does what a click on the menu bar item does, `--appearance light|dark` sets the look, and `salvo://` links drive a running app (`open -a Salvo.app salvo://start/dev`). The links are `open`, `open/<machine>`, `start/<machine>`, `stop/<machine>`, `login/<machine>`, `costs` and `new`. Any web page can hold such a link, so the app asks before it starts, stops or signs in, and it takes only the name of a machine that is there.

When a build hangs at `GatherProvisioningInputs`, Xcode waits for the keychain: a password dialog is open somewhere on the Mac. Answer the dialog, or build with `SALVO_NO_SIGN=1 ./build.sh test`, which skips Xcode's signing step.

## Install your own build

`scripts/dev-deploy.sh` builds the CLI and the app from your checkout, puts the app in `/Applications` and the CLI in `~/.local/bin`, and restarts the app if it ran. Use it when you work on Salvo and want your installed copy to be the code in your folder. It replaces a released Salvo in `/Applications`.

```sh
../scripts/dev-deploy.sh               # build and install now, in this terminal
../scripts/dev-deploy.sh --background  # the same, detached
../scripts/dev-deploy.sh --status      # the last lines of the log
```

- It does nothing when the sources are the same as at the last install.
- It keeps the installed app when the build fails, and does not build the same sources again.
- It waits while the app runs a command (a sign-in, `up`, `down`) or is the front app, for up to 30 minutes.
- It installs only from the main checkout. In a git worktree it does nothing.
- The app gets an ad hoc signature.

The log is in `~/.local/state/salvo-dev/deploy.log`. To install after each change, call the script with `--background` from a tool of your choice, for example a git hook or a hook of your coding agent. The repository sets up no such hook.

## Release

`.github/workflows/release.yml` builds the public releases when a version tag is pushed.

`./build.sh dist` builds the same files on your Mac: the Release configuration as a universal app (Apple silicon and Intel). It signs the `salvo` program and the app with the hardened runtime, and makes `dist/Salvo.dmg` (the app and a link to Applications) and `dist/Salvo-macos.zip` (the app alone, for `install.sh`). `make release` in the folder above also builds the archives of the CLI and the checksums.

Without a signing identity the signature is ad hoc, and Apple has not notarized the app. The public releases are made this way until the project has a Developer ID. Such an app runs on the Mac that built it. macOS stops the first start of a downloaded copy.

To make a release that macOS opens at once, you need a Developer ID certificate (an "Apple Development" certificate is not enough) and a notarization. Save the notary login once:

```sh
xcrun notarytool store-credentials salvo --apple-id you@example.com --team-id TEAMID --password app-specific-password
```

Then these two commands make a DMG that opens on any Mac without a warning. Nobody has run them for Salvo yet:

```sh
SIGN_IDENTITY="Developer ID Application: Your Name (TEAMID)" ./build.sh dist
xcrun notarytool submit dist/Salvo.dmg --keychain-profile salvo --wait && xcrun stapler staple dist/Salvo.dmg
```

The ticket goes on the DMG only. The app in `Salvo-macos.zip` is signed, but it carries no ticket.

`security find-identity -v -p codesigning` prints the exact name of your identity.

## Where things are

```
Sources/Core      models of every JSON shape, the line parser, the CLI runner,
                  the store, the progress model, formatters, system integration
Sources/Design    colors, type, the mark, controls, the parts of a page, charts
Sources/App       AppKit: the menu bar item, the panel, the windows, the menu
Sources/Panel     the panel under the menu bar item
Sources/Window    machine detail, new machine, costs, clouds, health
Sources/Onboarding  the first-run setup in three screens, connecting a cloud, logins
Sources/Settings  the settings window
Sources/Intents   App Intents for Shortcuts, Spotlight and Siri
Fixtures          output of every command, recorded from the CLI
Tests             unit tests, end-to-end tests on the demo cloud, snapshot tests
Snapshots         pictures of the main states, written by the tests
Tools             make-icon.swift draws the app icon
```

## Tests

`./build.sh test` runs three kinds:

- Unit tests: every file in `Fixtures/` decodes; the line parser with partial and mixed lines; the store with a scripted CLI; the progress model from `up.ndjson`; the process runner against small shell scripts; the login flow against a fake `salvo login`.
- End to end (`LiveDemoTests`): the real store against the bundled `salvo` and a demo cloud in a temporary folder. It covers start, stop with the refusal, keep, settings, new, delete, costs, doctor, the logins and the whole setup.
- Snapshots (`SnapshotTests`): the views are drawn into windows that are never shown, with recorded data and a fixed clock, and written to `Snapshots/`.

The fixtures are recorded from the CLI with `../scripts/fixtures.sh`. The tests check shapes, required fields and rules (the order of the steps, a result after the events), not the values of one recording, so they pass again after a new recording.

`./build.sh check` tests what a unit test cannot reach: the real menu bar item and its panel. The app starts on a demo cloud of its own, presses the item's button the way a click does, sends key events through its own event queue (Escape, the arrows, Return), and prints one `SELFCHECK pass` or `SELFCHECK FAIL` line per step. It cannot move the pointer, so a person has to try a real click on the item and on another app.

## Snapshots

`Snapshots/` holds a picture of every main state. The tests write them at one pixel per point and with 32 levels per color, which keeps the folder below 5 MB. The main states are there in light and dark; the others have one picture. Glass and materials need the window server, so they are flat in these pictures. The files named `live-*` are captures of the running app, at full resolution, with the real glass.

## The mark

A machine has a volume that stays and a server that exists only while it works. The mark draws that: a bar (the volume) and a block above it (the server). Off, the block is an outline. Running, it is solid. While the machine starts, the block fills as the steps finish. The menu bar glyph, the mark in every row and the app icon share this shape (`Sources/Design/Glyph.swift`, `Tools/make-icon.swift`).
