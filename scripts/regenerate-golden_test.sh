#!/usr/bin/env bash
# Tests for how scripts/regenerate-golden.sh finds the version to make a recipe's plans for.
#
# It has to be the version an install picks, which isn't always the newest one listed.
# The recipes have to come from the script's own checkout: right after a merge the
# published ones may not be there yet, or may still be the old ones. And when the
# version lookup fails, its error has to reach the output. The script also has to keep
# tsuku's background updater off, which would use the checkout's recipes too.
#
# Hermetic: the script runs in a small stand-in checkout with a stand-in `tsuku`.
#
# Usage: scripts/regenerate-golden_test.sh
# Exit:  0 all cases passed, 1 a case failed, 2 the harness could not run (VOID).
set -uo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/regenerate-golden.sh"
if ! command -v jq > /dev/null; then
  echo "VOID: jq is not installed, so no case could run" >&2
  exit 2
fi
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
FAILED=0

cat > "$T/tsuku" <<'STUB'
#!/usr/bin/env bash
echo "$1 ${TSUKU_REGISTRY_URL:-unset}" >> "$CALLS"
echo "$*" >> "$CALLS.args"
echo "check=${TSUKU_NO_UPDATE_CHECK:-} ci=${CI:-} auto=${TSUKU_AUTO_UPDATE:-}" >> "$CALLS.updater"
case "$1" in
  info)
    families=
    [ "$CASE" = families ] && families=',{"os":"linux","arch":"amd64","linux_family":"debian"}'
    echo '{"supported_platforms":[{"os":"linux","arch":"amd64"}'"$families"']}' ;;
  # The newest entry is a prerelease, which an install doesn't pick.
  versions) printf 'Available versions (2 total):\n\n  v1.3.0-beta.1\n  v1.2.0\n' ;;
  eval)
    case "$CASE" in
      refused)
        echo "Resolving foo..." >&2
        echo "Error: failed to generate plan: GET https://api.example.com/tags: 503 unavailable" >&2
        exit 1 ;;
      unnamed) echo '{"tool":"foo"}'; exit ;;
      garbled) echo 'not a plan'; exit ;;
    esac
    version=1.2.0
    [ "$CASE" = unversioned ] && version=dev
    while [ $# -gt 0 ]; do
      [ "$1" = --version ] && version=$2
      shift
    done
    echo "{\"tool\":\"foo\",\"version\":\"$version\",\"generated_at\":\"now\"}" ;;
esac
STUB
chmod +x "$T/tsuku"

# run <case> [<script argument>...]: a fresh checkout, the output in $out, the code in $rc.
# The settings the script has to make itself start unset, or set the other way in OUTSIDE.
OUTSIDE=()
run() {
  CASE=$1
  shift
  repo="$T/$CASE"
  mkdir -p "$repo/scripts" "$repo/recipes/f"
  cp "$SCRIPT" "$repo/scripts/"
  cp "$T/tsuku" "$repo/"
  touch "$repo/recipes/f/foo.toml"
  plans="$repo/testdata/golden/plans/f/foo"
  if [ "$CASE" = stored ]; then
    mkdir -p "$plans"
    echo '{}' > "$plans/v1.0.0-linux-amd64.json"
  fi
  export CASE CALLS="$repo/calls"
  rc=0
  out=$(env -u TSUKU_REGISTRY_URL -u TSUKU_NO_UPDATE_CHECK -u CI \
    -u TSUKU_AUTO_UPDATE GITHUB_TOKEN=stand-in ${OUTSIDE[@]+"${OUTSIDE[@]}"} \
    "$repo/scripts/regenerate-golden.sh" foo "$@" 2>&1) || rc=$?
}

# check <description> <command>...: the command has to succeed
check() {
  local what=$1
  shift
  if "$@"; then
    echo "ok   $CASE: $what"
  else
    echo "FAIL $CASE: $what"
    printf '%s\n' "$out" "exit $rc" | sed 's/^/     /'
    FAILED=1
  fi
}
# plans_are [<file>...]: these plans are there, and no others
plans_are() { [ "$(cd "$plans" && echo *)" = "${*:-*}" ]; }
says() { grep -qF -- "$1" <<< "$out"; }
only_the_checkout() { [ -s "$CALLS" ] && ! grep -v " $repo\$" "$CALLS"; }
updater_off() { [ -s "$CALLS.updater" ] && ! grep -vx 'check=1 ci=true auto=0' "$CALLS.updater"; }

run picked
check "succeeds" [ "$rc" -eq 0 ]
check "makes the plan for the version an install picks" plans_are v1.2.0-linux-amd64.json
check "stores the plan without its date" [ "$(jq -c . "$plans/v1.2.0-linux-amd64.json")" = '{"tool":"foo","version":"1.2.0"}' ]
check "makes the plan only once" [ "$(grep -c '^eval ' "$CALLS")" -eq 1 ]
check "leaves the runtime dependencies out" [ "$(grep -c '^eval .*--no-runtime-deps' "$CALLS.args")" -eq 1 ]
check "reads recipes only from the checkout" only_the_checkout
check "keeps the background updater off" updater_off

run families
check "succeeds" [ "$rc" -eq 0 ]
check "makes every platform's plan for that version" \
  plans_are v1.2.0-linux-amd64.json v1.2.0-linux-debian-amd64.json
check "names the version and the family for the second" \
  grep -q -- '--version 1.2.0 --linux-family debian$' "$CALLS.args"

run stored
check "succeeds" [ "$rc" -eq 0 ]
check "keeps the stored version" plans_are v1.0.0-linux-amd64.json
check "makes its plan again" [ "$(jq -r .version "$plans/v1.0.0-linux-amd64.json")" = 1.0.0 ]
check "asks for the platform and keeps the dependencies' versions" \
  grep -qF -- "--os linux --arch amd64 --install-deps --no-runtime-deps --version 1.0.0 --pin-from $plans/v1.0.0-linux-amd64.json" "$CALLS.args"

OUTSIDE=(TSUKU_REGISTRY_URL=https://elsewhere.example.com CI=false TSUKU_AUTO_UPDATE=1)
run given --version 1.1.0
check "succeeds" [ "$rc" -eq 0 ]
check "makes the plan for the version it was given" plans_are v1.1.0-linux-amd64.json
check "reads recipes only from the checkout" only_the_checkout
check "keeps the background updater off" updater_off
OUTSIDE=()

run refused
check "exits 1" [ "$rc" -eq 1 ]
check "names the recipe" says "Could not resolve latest version for foo"
check "shows what the address answered" says "https://api.example.com/tags: 503 unavailable"
check "makes no plan for a listed version" plans_are

for case in unnamed garbled; do
  run "$case"
  check "exits 1" [ "$rc" -eq 1 ]
  check "says that the plan names no version" says "for foo: the plan names no version"
  check "makes no plan for a listed version" plans_are
done

# A recipe without a version source: a plan stored as "dev" would check nothing.
run unversioned
check "exits 1" [ "$rc" -eq 1 ]
check "says that the recipe names no version" says "The recipe foo names no version to store a plan for"
check "makes no plan" plans_are

exit "$FAILED"
