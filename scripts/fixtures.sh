#!/usr/bin/env bash
# Record the JSON output of every command against the demo cloud into
# app/Fixtures. The app's tests decode these files, so run this after a change
# to the JSON of the CLI. It needs bin/salvo (run `make` first).
set -euo pipefail

cd "$(dirname "$0")/.."
B="$PWD/bin/salvo"
F="$PWD/app/Fixtures"
work="$(mktemp -d)"
trap 'find "$work" -type f -delete; find "$work" -depth -type d -exec rmdir {} \; 2>/dev/null || true' EXIT

export SALVO_DEMO=1 SALVO_DEMO_DIR="$work/demo" SALVO_FAKE_DELAY=5
mkdir -p "$F"

"$B" catalog >"$F/catalog.json"
# The catalog lists the cloud logins that it found on this computer, with
# their account names. A recording in git must not carry those.
python3 - "$F/catalog.json" <<'CATALOG'
import json, sys
p = sys.argv[1]
d = json.load(open(p))
r = d["result"]
r["detected"] = [{"kind": "azure", "source": "the Azure CLI login (Example subscription)"}]
r["default_user"] = "you"
r["config_path"] = "~/.config/salvo/config.toml"
r["secrets_where"] = "the system keychain"
with open(p, "w") as f:
    json.dump(d, f)
    f.write("\n")
CATALOG
"$B" ls --json >"$F/ls-empty.json"
"$B" provider add fake --field token=x --json >"$F/provider-add.json"
"$B" provider ls --json >"$F/provider-ls.json"
"$B" provider locations fake --json >"$F/provider-locations.json"
"$B" sizes --json >"$F/sizes.json"
"$B" new studio --size m --user robin --json >"$F/new.json"
"$B" new big --size xl --always-on --user robin --json >/dev/null
"$B" new render --size l --idle 15 --user robin --json >/dev/null
"$B" up studio --json >"$F/up.ndjson"
SALVO_FAKE_LOGINS_OPEN=claude,codex "$B" up big --json >"$F/up-logins-open.ndjson"
"$B" ls --json >"$F/ls.json"
"$B" status studio --json >"$F/status.json"
SALVO_FAKE_LOGINS_OPEN=claude,codex "$B" tools big --json >"$F/tools.json"
SALVO_FAKE_LOGINS_OPEN=claude,codex "$B" login big --json >"$F/login.ndjson"
"$B" keep studio 2h --json >"$F/keep.json"
"$B" set studio idle=45 --json >"$F/set.json"
"$B" services add studio tailscale uptimekuma --json >/dev/null
SALVO_FAKE_SERVICES_DOWN=uptimekuma "$B" services studio --json >"$F/services.json"
"$B" services ls studio --json >"$F/services-ls.json"
"$B" down studio --force --json >"$F/down.ndjson"
"$B" cost --json >"$F/cost.json"
"$B" config --json >"$F/config.json"
"$B" ssh-config --install --json >"$F/ssh-config.json"
"$B" skill --json >"$F/skill.json"
"$B" up nope --json 2>"$F/error.err.json" || true
"$B" keep studio 1h --json 2>"$F/error-off.err.json" || true

# A build server that was left behind, so that doctor has something to fix.
python3 - "$work/demo/state/fake-cloud.json" <<'EOF'
import json, sys
p = sys.argv[1]
w = json.load(open(p))
w["servers"]["salvo-builder-amd64"] = {
    "id": "srv-999", "name": "salvo-builder-amd64", "machine": "", "role": "builder", "location": "demo1",
    "type": "demo-2", "arch": "amd64", "status": "running", "public_ip": "203.0.113.99",
    "created": "2026-01-01T00:00:00Z", "labels": {"managed-by": "salvo", "salvo-role": "builder"}, "ssh_user": "root",
}
json.dump(w, open(p, "w"))
EOF
"$B" doctor --json >"$F/doctor.json"
"$B" doctor --fix --json >"$F/doctor-fix.json"

# A stop that is refused because work runs needs a busy machine. The seeded
# demo has one at most times; record the error when it is there.
"$B" demo-seed --reset --json >/dev/null
if ! "$B" down dev --json >/dev/null 2>"$F/error-busy.err.json"; then :; else
  echo "note: dev was not busy, error-busy.err.json was not refreshed" >&2
  git checkout -- "$F/error-busy.err.json" 2>/dev/null || true
fi

("$B" watch --json --interval 1s >"$F/watch.ndjson" & w=$!; sleep 3; kill "$w") 2>/dev/null || true
# The temporary folder of this run says nothing to a reader.
WORK="$work" python3 - "$F"/*.json "$F"/*.ndjson <<'CLEAN'
import os, sys
work = os.environ["WORK"]
for p in sys.argv[1:]:
    text = open(p).read()
    clean = text.replace(os.path.realpath(work), "/tmp/salvo").replace(work, "/tmp/salvo")
    if clean != text:
        open(p, "w").write(clean)
CLEAN

echo "recorded $(ls "$F" | wc -l | tr -d ' ') fixtures in app/Fixtures"
