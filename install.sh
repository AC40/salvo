#!/bin/sh
# Install Salvo from the latest release on GitHub.
#
#   curl -fsSL https://raw.githubusercontent.com/AC40/salvo/main/install.sh | sh
#   curl -fsSL https://raw.githubusercontent.com/AC40/salvo/main/install.sh | sh -s -- --app
#
# It downloads the salvo program for this computer, checks its SHA-256 against
# the checksums of the release, and puts it into ~/.local/bin (or /usr/local/bin
# when only that one is on your PATH and writable). With --app it also puts
# Salvo.app into /Applications. It never uses sudo.
#
# Options:
#   --app               also install the macOS app
#   --version <version> a certain release, for example 0.1.0 (default: the latest)
#   --help              show this text
#
# Environment, set for sh and not for curl (curl ... | SALVO_INSTALL_DIR=~/bin sh):
#   SALVO_INSTALL_DIR   the folder for the salvo program
#   SALVO_APP_DIR       the folder for Salvo.app (default /Applications)
#   SALVO_BASE_URL      the folder that holds the files, for a mirror or a test
set -eu

REPO="https://github.com/AC40/salvo"
WORK=""
STAGED=""
OLD_APP=""

say() { printf '%s\n' "$*"; }

fail() {
  printf 'salvo install: %s\n' "$1" >&2
  shift
  for line in "$@"; do printf '  %s\n' "$line" >&2; done
  exit 1
}

# Puts the old app back when the new one did not get its place. Then removes
# what this run made, and only that.
cleanup() {
  if [ -n "$OLD_APP" ] && [ -d "$OLD_APP" ] && [ ! -e "$APP" ]; then mv "$OLD_APP" "$APP"; fi
  [ -z "$WORK" ] || rm -rf "$WORK"
  [ -z "$STAGED" ] || rm -rf "$STAGED"
}

usage() {
  cat <<'USAGE'
Install Salvo from the latest release on GitHub.

  install.sh [--app] [--version <version>]

  --app                also put Salvo.app into /Applications (macOS)
  --version <version>  a certain release, for example 0.1.0

  SALVO_INSTALL_DIR    the folder for the salvo program
  SALVO_APP_DIR        the folder for Salvo.app
USAGE
}

download() { # <file name> <what it is>
  proto='=https'
  case "$BASE" in http://*) proto='=http' ;; esac # only with SALVO_BASE_URL
  curl -fsSL --proto "$proto" --retry 2 --connect-timeout 15 -o "$WORK/$1" "$BASE/$1" ||
    fail "Could not download $2." "$BASE/$1" "Is the internet connection up, and does this release exist? See $REPO/releases"
}

sha256() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | cut -d ' ' -f 1
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | cut -d ' ' -f 1
  else
    fail "This computer has neither sha256sum nor shasum, so the download cannot be checked."
  fi
}

check() { # <file name>
  want="$(awk -v name="$1" '$2 == name || $2 == "*" name { print $1; exit }' "$WORK/checksums.txt")"
  [ -n "$want" ] || fail "The release has no checksum for $1. Nothing was installed."
  got="$(sha256 "$WORK/$1")"
  [ "$got" = "$want" ] || fail "The checksum of $1 is wrong. Nothing was installed." \
    "expected $want" "got      $got" "The download is damaged or was changed. Try again in a minute."
}

on_path() { case ":$PATH:" in *":$1:"*) return 0 ;; *) return 1 ;; esac; }

choose_bin_dir() {
  if [ -n "${SALVO_INSTALL_DIR:-}" ]; then
    say "$SALVO_INSTALL_DIR"
  elif ! on_path "$HOME/.local/bin" && on_path /usr/local/bin && [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
    say /usr/local/bin
  else
    say "$HOME/.local/bin"
  fi
}

app_runs() { pgrep -f "^$APP/Contents/MacOS/Salvo" >/dev/null 2>&1; }

app_running_fail() {
  fail "Salvo.app is running, so it was not replaced. $1" \
    "Quit Salvo in its menu, then run this command again."
}

check_app() {
  [ "$OS" = darwin ] || fail "The app is for macOS. Leave out --app to install the salvo program."
  major="$(sw_vers -productVersion | cut -d . -f 1)"
  [ "$major" -ge 15 ] || fail "The app needs macOS 15 or later. Leave out --app to install the salvo program."
  if [ ! -d "$APP_DIR" ] || [ ! -w "$APP_DIR" ]; then
    fail "You cannot write to $APP_DIR." "Choose another folder that exists: curl ... | SALVO_APP_DIR=<folder> sh -s -- --app"
  fi
  ! app_runs || app_running_fail "Nothing was installed."
}

path_hint() {
  if ! on_path "$BIN"; then
    case "${SHELL:-}" in
      */zsh) rc=".zshrc" ;;
      */bash) if [ "$OS" = darwin ]; then rc=".bash_profile"; else rc=".bashrc"; fi ;;
      */fish)
        say ""
        say "$BIN is not on your PATH yet. Run this once:"
        say "  fish_add_path \"$BIN\""
        return
        ;;
      *) rc=".profile" ;;
    esac
    say ""
    say "$BIN is not on your PATH yet. Run this once, then open a new terminal:"
    say "  echo 'export PATH=\"$BIN:\$PATH\"' >> ~/$rc"
    return
  fi
  first="$(command -v salvo 2>/dev/null || true)"
  if [ -n "$first" ] && [ "$first" != "$BIN/salvo" ]; then
    say ""
    say "Another salvo comes first on your PATH: $first"
    say "Remove it to use the new one."
  fi
}

install_cli() {
  mkdir "$WORK/cli"
  tar -xzf "$WORK/$CLI_FILE" -C "$WORK/cli" salvo || fail "Could not unpack $CLI_FILE. Nothing was installed."
  other="Choose another folder: curl ... | SALVO_INSTALL_DIR=<folder> sh"
  mkdir -p "$BIN" 2>/dev/null || fail "Could not make the folder $BIN." "$other"
  [ -w "$BIN" ] || fail "You cannot write to $BIN." "$other"
  [ ! -d "$BIN/salvo" ] || fail "$BIN/salvo is a folder. Nothing was installed."
  # A copy next to the old one, then a rename: a salvo that runs keeps its file.
  STAGED="$BIN/.salvo.new.$$"
  cp "$WORK/cli/salvo" "$STAGED"
  chmod 755 "$STAGED"
  # Run it once before it replaces anything.
  version="$("$STAGED" --version)" || fail "The downloaded salvo does not run on this computer. Nothing was installed."
  mv -f "$STAGED" "$BIN/salvo"
  STAGED=""
  say "Installed $version: $BIN/salvo"
}

install_app() {
  mkdir "$WORK/app"
  ditto -x -k "$WORK/$APP_FILE" "$WORK/app" || fail "Could not unpack $APP_FILE. The app was not installed."
  codesign --verify --deep --strict "$WORK/app/Salvo.app" 2>/dev/null ||
    fail "The signature of the downloaded Salvo.app is broken. The app was not installed."
  STAGED="$APP_DIR/.Salvo.app.new.$$"
  ditto "$WORK/app/Salvo.app" "$STAGED"
  ! app_runs || app_running_fail "The salvo program is installed."
  if [ -d "$APP" ]; then
    say "Replacing the Salvo.app that is there."
    OLD_APP="$APP_DIR/.Salvo.app.old.$$"
    mv "$APP" "$OLD_APP" || fail "Could not move the old Salvo.app away. It is still there."
    mv "$STAGED" "$APP" || fail "Could not put the new Salvo.app in place. The old one is back."
    rm -rf "$OLD_APP" 2>/dev/null || say "Could not delete all of the old app. You can delete it yourself: $OLD_APP"
    OLD_APP=""
  else
    mv "$STAGED" "$APP"
  fi
  STAGED=""
  say "Installed $APP"
}

main() {
  with_app=no
  release=""
  while [ $# -gt 0 ]; do
    case "$1" in
      --app) with_app=yes ;;
      --version)
        [ $# -ge 2 ] || fail "--version needs a version, for example 0.1.0."
        release="${2#v}"
        shift
        ;;
      -h | --help)
        usage
        exit 0
        ;;
      *) fail "There is no option $1. Options: --app, --version <version>, --help" ;;
    esac
    shift
  done

  case "$(uname -s)" in
    Darwin) OS=darwin ;;
    Linux) OS=linux ;;
    *) fail "Salvo runs on macOS and Linux, not on $(uname -s)." ;;
  esac
  case "$(uname -m)" in
    arm64 | aarch64) ARCH=arm64 ;;
    x86_64 | amd64) ARCH=amd64 ;;
    *) fail "There is no Salvo for the processor type $(uname -m)." ;;
  esac
  # A terminal that runs under Rosetta says x86_64 on an Apple processor.
  if [ "$OS" = darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || true)" = 1 ]; then ARCH=arm64; fi

  for tool in curl tar awk; do
    command -v "$tool" >/dev/null 2>&1 || fail "This needs the program $tool. Install it first."
  done
  [ -n "${HOME:-}" ] || fail "HOME is not set."

  APP_DIR="${SALVO_APP_DIR:-/Applications}"
  APP_DIR="${APP_DIR%/}"
  APP="$APP_DIR/Salvo.app"
  [ "$with_app" = no ] || check_app

  if [ -n "${SALVO_BASE_URL:-}" ]; then
    BASE="${SALVO_BASE_URL%/}"
  elif [ -n "$release" ]; then
    BASE="$REPO/releases/download/v$release"
  else
    BASE="$REPO/releases/latest/download"
  fi

  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM HUP
  WORK="$(mktemp -d "${TMPDIR:-/tmp}/salvo-install.XXXXXX")"

  # Get and check everything before anything is installed.
  CLI_FILE="salvo-$OS-$ARCH.tar.gz"
  APP_FILE="Salvo-macos.zip"
  say "Downloading Salvo for $OS $ARCH..."
  download checksums.txt "the checksums of the release"
  download "$CLI_FILE" "the salvo program"
  check "$CLI_FILE"
  if [ "$with_app" = yes ]; then
    say "Downloading Salvo.app..."
    download "$APP_FILE" "the app"
    check "$APP_FILE"
  fi

  BIN="$(choose_bin_dir)"
  install_cli
  [ "$with_app" = no ] || install_app
  path_hint
  say ""
  say "Next: salvo setup"
  say "Or try it without a cloud account: salvo --demo demo-seed && salvo --demo ls"
  [ "$with_app" = no ] || say "Open the app: open \"$APP\""
}

# The last line starts everything, so a download that breaks off runs nothing.
main "$@"
