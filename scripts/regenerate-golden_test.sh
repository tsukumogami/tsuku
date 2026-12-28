#!/usr/bin/env bash
# Tests for how scripts/regenerate-golden.sh finds the latest version of a recipe.
#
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
echo "check=${TSUKU_NO_UPDATE_CHECK:-} ci=${CI:-} auto=${TSUKU_AUTO_UPDATE:-}" >> "$CALLS.updater"
case "$1" in
  info) echo '{"supported_platforms":[{"os":"linux","arch":"amd64"}]}' ;;
  versions)
    case "$CASE" in
      refused)
        echo "Fetching versions for foo (GitHub:foo/foo)..."
        echo "Error: failed to list tags:" >&2
        echo "GET https://api.example.com/tags: 503 unavailable" >&2
        exit 5 ;;
      empty) printf 'Available versions (0 total):\n\n' ;;
      *) printf 'Available versions (2 total):\n\n  v1.2.0\n  v1.1.0\n' ;;
    esac ;;
  eval) echo '{"tool":"foo"}' ;;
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
says() { grep -qF -- "$1" <<< "$out"; }
only_the_checkout() { [ -s "$CALLS" ] && ! grep -v " $repo\$" "$CALLS"; }
updater_off() { [ -s "$CALLS.updater" ] && ! grep -vx 'check=1 ci=true auto=0' "$CALLS.updater"; }

run listed
check "succeeds" [ "$rc" -eq 0 ]
check "generates the newest version" [ -f "$repo/testdata/golden/plans/f/foo/v1.2.0-linux-amd64.json" ]
check "reads recipes only from the checkout" only_the_checkout

check "keeps the background updater off" updater_off

OUTSIDE=(TSUKU_REGISTRY_URL=https://elsewhere.example.com CI=false TSUKU_AUTO_UPDATE=1)
run given --version 1.1.0
check "succeeds" [ "$rc" -eq 0 ]
check "reads recipes only from the checkout" only_the_checkout
check "keeps the background updater off" updater_off
OUTSIDE=()

run refused
check "exits 1" [ "$rc" -eq 1 ]
check "names the recipe" says "Could not resolve latest version for foo"
check "shows what the address answered" says "https://api.example.com/tags: 503 unavailable"

run empty
check "exits 1" [ "$rc" -eq 1 ]
check "says that there are no versions" says "no versions listed"

exit "$FAILED"
