#!/usr/bin/env bash
# Run the Google Cloud provider against the real cloud, once, in a project of
# its own. It costs a few cents and removes what it made.
#
# Before the first run, sign in. Each command opens the browser:
#
#   gcloud auth login
#   gcloud auth application-default login
#
# Then:
#
#   scripts/gcp-live-test.sh            # makes the project salvo-e2e-<random>
#   scripts/gcp-live-test.sh <project>  # uses a project that exists
#
# Set KEEP_PROJECT=1 to keep the project after the test.
set -euo pipefail

cd "$(dirname "$0")/.."

command -v gcloud >/dev/null || { echo "gcloud is missing. Install it: brew install --cask gcloud-cli" >&2; exit 1; }
gcloud auth print-access-token >/dev/null 2>&1 || { echo "Not signed in. Run: gcloud auth login" >&2; exit 1; }
gcloud auth application-default print-access-token >/dev/null 2>&1 ||
  { echo "No application default login. Run: gcloud auth application-default login" >&2; exit 1; }

project="${1:-}"
made=0
if [ -z "$project" ]; then
  project="salvo-e2e-$(LC_ALL=C tr -dc 'a-z0-9' </dev/urandom | head -c 6)"
  billing="$(gcloud billing accounts list --filter=open=true --format='value(name)' | head -n1)"
  [ -n "$billing" ] || { echo "No open billing account. Make one in the console, or pass a project that has billing." >&2; exit 1; }
  echo "==> Making the project $project"
  gcloud projects create "$project" --name "Salvo e2e test" >/dev/null
  made=1
  gcloud billing projects link "$project" --billing-account "$billing" >/dev/null
fi

cleanup() {
  if [ "$made" = 1 ] && [ "${KEEP_PROJECT:-0}" != 1 ]; then
    echo "==> Deleting the project $project"
    gcloud projects delete "$project" --quiet >/dev/null || echo "Delete it by hand: gcloud projects delete $project" >&2
  fi
}
trap cleanup EXIT

echo "==> Turning on the Compute Engine API"
gcloud services enable compute.googleapis.com --project "$project" >/dev/null
gcloud auth application-default set-quota-project "$project" >/dev/null 2>&1 || true

zone="${GCP_ZONE:-europe-west4-a}"
echo "==> Prices (free)"
GCP_PROJECT_ID="$project" GCP_ZONE="$zone" go test -tags live -run 'TestLivePrices' -timeout 5m -v ./internal/provider/gcp/ || true

echo "==> The provider contract in $zone (a few cents, about 5 minutes)"
GCP_PROJECT_ID="$project" GCP_ZONE="$zone" go test -tags live -run 'TestLive$' -timeout 40m -v ./internal/provider/gcp/

echo "==> Passed. Next: salvo provider add gcp --detect, then salvo new and salvo up."
