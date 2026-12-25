# Contributing

Bug reports and pull requests are welcome. For a large change, open an issue first.

## Build

You need Go (the version in [go.mod](go.mod)) and `make`. For the app you also need macOS, Xcode 26 and `brew install xcodegen`.

```sh
make                        # bin/salvo, with the server agent inside
make install                # puts salvo on your PATH
make app                    # the macOS app (Debug)
make dist                   # the CLI for macOS and Linux, in dist/
cd app && ./build.sh dist   # app/dist/Salvo.dmg
```

Run `make` before `go test`: the CLI holds the agent, and `make` builds it.

## Try your change

The demo cloud needs no account and costs nothing:

```sh
bin/salvo --demo demo-seed --reset
bin/salvo --demo ls
cd app && ./build.sh demo   # the app on the demo cloud
```

`--demo` never touches your real machines. Set `SALVO_DEMO_DIR=<folder>` to keep a demo of your own.

## Test

```sh
gofmt -l cmd internal       # prints nothing when all is well
go vet ./...
go test ./...
scripts/test-install.sh     # if you changed install.sh
cd app && ./build.sh test   # if you changed the app
```

If you changed the JSON output, record the app's fixtures again with `scripts/fixtures.sh`, and update [docs/CLI-JSON.md](docs/CLI-JSON.md).

These tests use no cloud. Each cloud also has a live test with the build tag `live`. It uses your account and costs a few cents. See [docs/notes](docs/notes/). A run of the Google Cloud test (`scripts/gcp-live-test.sh`) helps a lot, because nobody did one yet.

## Good to know

- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) explains the parts and the rules for the code. Read it before a larger change.
- Text for people is plain English: short sentences, active voice, no marketing words.
- Put no real host names, addresses, account names or tokens into code, tests or pictures.

## Release

1. Change the file `VERSION`, and merge that to `main`.
2. Push the tag `v<version>`.

[The release workflow](.github/workflows/release.yml) tests everything, builds the files and publishes them. `make release` builds the same files on your Mac.
