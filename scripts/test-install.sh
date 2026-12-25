#!/bin/sh
# Test install.sh against a pretend release on a local file server. Nothing
# outside a temporary folder changes. It needs python3, and takes a few seconds.
#
#   scripts/test-install.sh            with sh, and with dash when it is there
set -eu
cd "$(dirname "$0")/.."
SCRIPT="$PWD/install.sh"
T="$(mktemp -d)"
SERVER=""
SLEEPER=""
# shellcheck disable=SC2329
stop() {
  [ -z "$SERVER" ] || kill "$SERVER" 2>/dev/null || true
  [ -z "$SLEEPER" ] || kill "$SLEEPER" 2>/dev/null || true
  rm -rf "$T"
}
trap stop EXIT

sum() { if command -v sha256sum >/dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }

# The pretend release.
OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
mkdir -p "$T/good" "$T/stage" "$T/home"
printf '#!/bin/sh\necho "salvo 9.9.9"\n' >"$T/stage/salvo"
chmod 755 "$T/stage/salvo"
for t in darwin-arm64 darwin-amd64 linux-arm64 linux-amd64; do
  tar -czf "$T/good/salvo-$t.tar.gz" -C "$T/stage" salvo
done
if [ "$OS" = darwin ]; then
  A="$T/stage/Salvo.app/Contents"
  mkdir -p "$A/MacOS"
  cp "$T/stage/salvo" "$A/MacOS/Salvo"
  cat >"$A/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>CFBundleExecutable</key><string>Salvo</string>
<key>CFBundleIdentifier</key><string>app.salvo.InstallTest</string></dict></plist>
PLIST
  codesign --force --sign - "$T/stage/Salvo.app" 2>/dev/null
  ditto -c -k --keepParent "$T/stage/Salvo.app" "$T/good/Salvo-macos.zip"
fi
(cd "$T/good" && sum ./* | sed 's| \./| |' >checksums.txt)
cp -R "$T/good" "$T/wrong-sum"
sed 's/^......../00000000/' "$T/good/checksums.txt" >"$T/wrong-sum/checksums.txt"
cp -R "$T/good" "$T/no-sum"
echo >"$T/no-sum/checksums.txt"
cp -R "$T/good" "$T/no-file"
rm "$T"/no-file/salvo-*

python3 -u -m http.server 0 --bind 127.0.0.1 --directory "$T" >"$T/server.log" 2>&1 &
SERVER=$!
PORT=""
i=0
while [ -z "$PORT" ] && [ $i -lt 50 ]; do
  sleep 0.1
  PORT="$(sed -n 's/.* port \([0-9]*\).*/\1/p' "$T/server.log")"
  i=$((i + 1))
done
[ -n "$PORT" ] || { echo "the file server did not start"; exit 1; }

FAILED=0
# run <name> <expected status> <text in the output> <release> [options]
run() {
  name="$1" want="$2" text="$3" release="$4"
  shift 4
  status=0
  # Piped, as in `curl | sh`.
  env HOME="$T/home" TMPDIR="$T" SALVO_BASE_URL="http://127.0.0.1:$PORT/$release" SALVO_APP_DIR="$T/apps" \
    PATH="${TEST_PATH:-/usr/bin:/bin:/usr/sbin:/sbin}" SHELL=/bin/zsh "$SHELL_UNDER_TEST" -s -- "$@" <"$SCRIPT" >"$T/out" 2>&1 || status=$?
  if [ "$status" = "$want" ] && grep -qF -- "$text" "$T/out"; then
    echo "pass  $SHELL_UNDER_TEST  $name"
  else
    echo "FAIL  $SHELL_UNDER_TEST  $name (status $status, wanted $want and \"$text\")"
    sed 's/^/      /' "$T/out"
    FAILED=1
  fi
  left="$(find "$T" -maxdepth 1 -name 'salvo-install.*'; find "$T/home" "$T/apps" -name '.[Ss]alvo*' 2>/dev/null)"
  [ -z "$left" ] || { echo "FAIL  $name left files behind: $left"; FAILED=1; }
}
expect() { # <name> <command...>
  name="$1"
  shift
  if "$@"; then echo "pass  $SHELL_UNDER_TEST  $name"; else echo "FAIL  $SHELL_UNDER_TEST  $name"; FAILED=1; fi
}

SHELLS="sh"
if command -v dash >/dev/null 2>&1; then SHELLS="sh dash"; fi
for SHELL_UNDER_TEST in $SHELLS; do
  rm -rf "${T:?}/home" "${T:?}/apps"
  mkdir -p "$T/home" "$T/apps"
  bin="$T/home/.local/bin/salvo"

  run "a wrong checksum stops it" 1 "The checksum of salvo-" wrong-sum
  run "a missing checksum stops it" 1 "has no checksum for" no-sum
  run "a missing file stops it" 1 "Could not download the salvo program" no-file
  expect "nothing is installed after a failure" test ! -e "$bin"
  run "an unknown option stops it" 1 "There is no option --nope" good --nope
  run "help" 0 "install.sh [--app]" good --help
  run "it installs, and tells how to fix the PATH" 0 "is not on your PATH yet" good
  expect "the program runs" test "$("$bin" --version)" = "salvo 9.9.9"

  echo old >"$bin"
  run "a wrong checksum keeps the old program" 1 "Nothing was installed" wrong-sum
  expect "the old program is still there" grep -q old "$bin"
  TEST_PATH="$T/home/.local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  run "it replaces the old program" 0 "Installed salvo 9.9.9" good
  expect "no PATH hint when the folder is on the PATH" sh -c "! grep -q 'not on your PATH' '$T/out'"
  TEST_PATH=""

  if [ "$OS" = darwin ]; then
    run "the app" 0 "Installed $T/apps/Salvo.app" good --app
    run "the app again" 0 "Replacing the Salvo.app" good --app
    # A kill between the two renames. This mv sends it after the first one.
    mkdir -p "$T/killmv"
    # shellcheck disable=SC2016
    printf '#!/bin/sh\n/bin/mv "$@" || exit 1\ncase "$2" in *.Salvo.app.old.*) kill -HUP $PPID; sleep 1 ;; esac\n' >"$T/killmv/mv"
    chmod 755 "$T/killmv/mv"
    TEST_PATH="$T/killmv:/usr/bin:/bin:/usr/sbin:/sbin"
    run "an update that is cut off" 143 "Replacing the Salvo.app" good --app
    TEST_PATH=""
    expect "the old app is back after it" test -d "$T/apps/Salvo.app"
    expect "the app is whole" codesign --verify --deep --strict "$T/apps/Salvo.app"
    bash -c 'exec -a "$0" sleep 60' "$T/apps/Salvo.app/Contents/MacOS/Salvo" &
    SLEEPER=$!
    sleep 0.3
    run "a running app is not replaced" 1 "Salvo.app is running" good --app
    kill "$SLEEPER"
    wait "$SLEEPER" 2>/dev/null || true
    SLEEPER=""
  else
    run "no app on Linux" 1 "The app is for macOS" good --app
  fi
done
exit "$FAILED"
