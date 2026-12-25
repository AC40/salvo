#!/bin/sh
# Build the CLI and the app from this checkout, install both, and restart the
# app. For development: run it by hand, or from a hook of your editor or your
# coding agent, so that the installed Salvo is always the code in the folder.
#
#   scripts/dev-deploy.sh             build and install now, in this terminal
#   scripts/dev-deploy.sh --background   the same, detached; for a hook
#   scripts/dev-deploy.sh --status    show the last lines of the log
#
# It is careful:
#   - Nothing happens when the sources are the same as at the last install.
#   - A build that fails leaves the installed app alone. The same sources are
#     not built again until something changes.
#   - Only the main checkout installs. A worktree of a branch does not.
#   - One deploy at a time. A request during a deploy runs after it.
#   - The app is swapped only when it does no work: no `salvo login`, `up`,
#     `down` or other command of the app runs. The app's `watch` and the
#     `proxy` of an open SSH session do not count; an SSH session keeps
#     running, because the new app goes in with a rename, not over the old
#     files.
#   - The app is not swapped while it is the front app (you use it). It waits
#     up to 30 minutes for both, then gives up until the next request.
#   - The app starts again only if it ran before.
#
# Log: ~/.local/state/salvo-dev/deploy.log
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd -P)"
STATE="$HOME/.local/state/salvo-dev"
LOG="$STATE/deploy.log"
APP_DEST="/Applications/Salvo.app"
BUNDLE_ID="app.salvo.Salvo"
mkdir -p "$STATE"

case "${1:-}" in
  --status)
    tail -n 20 "$LOG" 2>/dev/null
    exit 0
    ;;
  --background)
    SALVO_DEPLOY_BG=1 nohup "$0" >>"$LOG" 2>&1 </dev/null &
    exit 0
    ;;
esac

# In the background, standard output is the log already.
log() {
  line="$(date '+%Y-%m-%d %H:%M:%S') $*"
  echo "$line"
  [ -z "${SALVO_DEPLOY_BG:-}" ] && echo "$line" >>"$LOG"
}

# Only the main checkout. In a worktree the git dir differs from the common dir.
if [ "$(git -C "$ROOT" rev-parse --git-dir 2>/dev/null)" != "$(git -C "$ROOT" rev-parse --git-common-dir 2>/dev/null)" ]; then
  exit 0
fi

touch "$STATE/requested"

# One runner. Another one sees the request when its loop comes round again.
if [ -z "${SALVO_DEPLOY_LOCKED:-}" ]; then
  SALVO_DEPLOY_LOCKED=1 exec lockf -s -t 0 "$STATE/lock" "$0" "$@"
fi

source_hash() {
  cd "$ROOT" || return
  git ls-files -co --exclude-standard -- \
    cmd internal go.mod go.sum Makefile \
    app/Sources app/Resources app/project.yml app/build.sh |
    sort | while IFS= read -r f; do [ -f "$f" ] && echo "$f"; done |
    tr '\n' '\0' | xargs -0 shasum 2>/dev/null | shasum | cut -c1-16
}

# Helper processes of the installed app that do work right now.
busy_commands() {
  pgrep -fl "$APP_DEST/Contents/Helpers/salvo" 2>/dev/null |
    grep -vE "Helpers/salvo (watch|proxy)( |$)" |
    sed 's/^[0-9]* //'
}

app_running() { pgrep -f "$APP_DEST/Contents/MacOS/Salvo" >/dev/null; }

app_in_front() {
  lsappinfo info -only bundleid "$(lsappinfo front)" 2>/dev/null | grep -q "\"$BUNDLE_ID\""
}

# Waits until the app does no work and is not in front. Fails after 30 minutes.
wait_until_safe() {
  waited=0
  while :; do
    busy="$(busy_commands)"
    if [ -z "$busy" ] && ! app_in_front; then
      return 0
    fi
    if [ "$waited" -ge 1800 ]; then
      log "gave up after 30 min: ${busy:-the app is in front}"
      return 1
    fi
    [ "$waited" = 0 ] && log "waiting: ${busy:-the app is in front}"
    sleep 15
    waited=$((waited + 15))
  done
}

build() {
  cd "$ROOT" || return 1
  heavy_cmd=""
  command -v heavy >/dev/null 2>&1 && heavy_cmd="heavy"
  $heavy_cmd make cli >"$STATE/build.log" 2>&1 || return 1
  SALVO_NO_SIGN=1 SALVO_BUILD_DIR="$STATE/xcode" ./app/build.sh release >>"$STATE/build.log" 2>&1 || return 1
  built="$STATE/xcode/Build/Products/Release/Salvo.app"
  rm -rf "$STATE/Salvo.app"
  ditto "$built" "$STATE/Salvo.app" || return 1
  # Signed like `build.sh dist` without an identity: inside first, then the app.
  codesign --force --options runtime --timestamp=none --sign - --identifier app.salvo.cli \
    "$STATE/Salvo.app/Contents/Helpers/salvo" >>"$STATE/build.log" 2>&1 || return 1
  codesign --force --options runtime --timestamp=none --sign - "$STATE/Salvo.app" >>"$STATE/build.log" 2>&1 || return 1
  codesign --verify --deep --strict "$STATE/Salvo.app" >>"$STATE/build.log" 2>&1
}

install_app() {
  was_running=0
  app_running && was_running=1
  if [ "$was_running" = 1 ]; then
    osascript -e "tell application id \"$BUNDLE_ID\" to quit" >/dev/null 2>&1
    i=0
    while app_running && [ "$i" -lt 20 ]; do sleep 0.5; i=$((i + 1)); done
    # The app stops its `salvo watch` on SIGTERM too.
    app_running && pkill -TERM -f "$APP_DEST/Contents/MacOS/Salvo"
    sleep 1
  fi
  # A rename, not a copy over the old files: running helpers keep theirs.
  rm -rf "/Applications/.Salvo.app.new" "/Applications/.Salvo.app.old"
  ditto "$STATE/Salvo.app" "/Applications/.Salvo.app.new" || return 1
  [ -d "$APP_DEST" ] && mv "$APP_DEST" "/Applications/.Salvo.app.old"
  mv "/Applications/.Salvo.app.new" "$APP_DEST" || {
    mv "/Applications/.Salvo.app.old" "$APP_DEST"
    return 1
  }
  rm -rf "/Applications/.Salvo.app.old"
  install -m 755 "$ROOT/bin/salvo" "$HOME/.local/bin/salvo" 2>/dev/null
  [ "$was_running" = 1 ] && open -g "$APP_DEST"
  return 0
}

while [ -e "$STATE/requested" ]; do
  rm -f "$STATE/requested"
  hash="$(source_hash)"
  [ "$hash" = "$(cat "$STATE/installed" 2>/dev/null)" ] && continue
  [ "$hash" = "$(cat "$STATE/failed" 2>/dev/null)" ] && continue
  log "building $hash"
  started=$(date +%s)
  if ! build; then
    echo "$hash" >"$STATE/failed"
    log "build failed, the installed app stays. $(grep -m1 -E 'error:|FAIL|cannot' "$STATE/build.log" | cut -c1-300)"
    continue
  fi
  log "built in $(($(date +%s) - started)) s"
  if [ "$(source_hash)" != "$hash" ]; then
    # Sources changed during the build. Build them too before installing.
    touch "$STATE/requested"
  fi
  # Not marked as failed: the next request tries again.
  wait_until_safe || continue
  if install_app; then
    echo "$hash" >"$STATE/installed"
    log "installed $hash"
  else
    log "install failed"
  fi
done
