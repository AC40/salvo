#!/usr/bin/env bash
# Measure the macOS app on a demo cloud of its own: the time from its launch to
# the first content, and what it costs while nobody looks. Give one app or
# several to compare.
#
#   (cd app && ./build.sh release)
#   scripts/bench-app.sh [app/.build/Build/Products/Release/Salvo.app ...]
#
# RUNS=6 launches per app, REST=20 seconds at rest. No window opens.
set -euo pipefail
cd "$(dirname "$0")/.."
[ $# -gt 0 ] || set -- app/.build/Build/Products/Release/Salvo.app
RUNS="${RUNS:-6}" REST="${REST:-20}"
work="$(mktemp -d "${TMPDIR:-/tmp}/salvo-bench-app.XXXXXX")"
trap 'rm -rf "$work"' EXIT

# The app gets a home folder of its own, so its cache and its settings are
# never yours. The two settings keep it from opening a panel or a window.
start() { # <app> <trace file>
  HOME="$work/home" CFFIXED_USER_HOME="$work/home" SALVO_DEMO=1 SALVO_DEMO_DIR="$work/demo" SALVO_FAKE_DELAY=80 SALVO_FAKE_TRIPS=1 SALVO_TRACE=1 SALVO_NO_OPEN=1 \
    "$1/Contents/MacOS/Salvo" --demo -menuBarNoticeShown YES -onboardingDone YES 2>"$2" &
  pid=$!
}
stop() { kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; }
waitfor() { for _ in $(seq 160); do grep -q "SALVOTRACE $1 " "$2" && return; sleep 0.05; done; echo "no $1" >&2; }

mkdir -p "$work/home"
SALVO_DEMO_DIR="$work/demo" "$1/Contents/Helpers/salvo" --demo demo-seed --reset >/dev/null
echo "load: $(uptime | sed 's/.*average[s]*: //')"
# One app at a time, and the first launch does not count: it reads the program
# from the disk, and that says more about the memory of this Mac.
for round in 1 2; do
  n=0
  for app in "$@"; do
    n=$((n + 1))
    for run in $(seq 0 $(((RUNS + 1) / 2))); do
      trace="$work/trace.$round.$n.$run"
      start "$app" "$trace"
      waitfor live "$trace"; waitfor loaded "$trace"
      stop
      [ "$run" = 0 ] || sed -n "s/^SALVOTRACE /$n /p" "$trace" >>"$work/all"
    done
  done
done
seconds() { # processor seconds of the app and of the programs that it started
  ps -o time= -p "$pid" $(pgrep -P "$pid" | sed 's/^/-p /') | awk -F: '{ s += $1 * 60 + $2 } END { print s }'
}
n=0
for app in "$@"; do
  n=$((n + 1))
  echo; echo "$app"
  for what in main launched cache early live loaded; do
    awk -v n="$n" -v w="$what" '$1 == n && $2 == w { print $3 }' "$work/all" | sort -n |
      awk -v w="$what" '{ v[NR] = $1 } END { if (NR) printf "  %-9s %6d ms   (best %d)\n", w, v[int((NR + 1) / 2)], v[1] }'
  done
  start "$app" "$work/rest"
  waitfor loaded "$work/rest"; sleep 3
  a="$(seconds)"; sleep "$REST"; b="$(seconds)"
  awk -v a="$a" -v b="$b" -v t="$REST" 'BEGIN { printf "  at rest   %6.2f %% of one processor\n", (b - a) / t * 100 }'
  ps -o rss= -p "$pid" | awk '{ printf "  memory    %6.0f MB\n", $1 / 1024 }'
  stop
done
