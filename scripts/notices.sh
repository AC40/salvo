#!/bin/sh
# Print the licenses of all Go modules that are inside salvo and salvo-agent.
# A release carries the result as THIRD_PARTY_NOTICES.txt.
set -eu
cd "$(dirname "$0")/.."
GO="${GO:-go}"

# Homebrew keeps Go's license one folder up.
root="$("$GO" env GOROOT)"
[ -f "$root/LICENSE" ] || root="$root/.."

# One list per system, each as its own command, so that a failure stops here.
modules() {
  GOOS=$1 CGO_ENABLED=0 "$GO" list -deps \
    -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{"\t"}}{{.Dir}}{{end}}{{end}}' ./cmd/salvo ./cmd/salvo-agent
}
darwin="$(modules darwin)"
linux="$(modules linux)"

echo "Salvo contains the software below. Each part has its own license."
{
  printf 'Go\t%s\n' "$root"
  printf '%s\n%s\n' "$darwin" "$linux" | sort -u | sed '/^$/d'
} | while IFS="$(printf '\t')" read -r name dir; do
  printf '\n%s\n%s\n\n' "================================================================" "$name"
  found=0
  for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
    [ -f "$f" ] || continue
    cat "$f"
    echo
    found=1
  done
  [ "$found" = 1 ] || { echo "no license file: $name" >&2; exit 1; }
done
