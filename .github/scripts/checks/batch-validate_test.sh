#!/usr/bin/env bash
# Cases for batch-validate.sh. A stand-in answers instead of tsuku, so nothing here
# reaches the network, starts a container or installs a package.
set -euo pipefail

SCRIPT="$(cd "$(dirname "$0")/.." && pwd)/batch-validate.sh"
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT
export GITHUB_STEP_SUMMARY=$TMP/summary GITHUB_TOKEN=none RETRY_WAIT=0
passed=0 failed=0

check() { # description want got
  if [ "$2" = "$3" ]; then
    passed=$((passed + 1))
    echo "  [PASS] $1"
  else
    failed=$((failed + 1))
    printf '  [FAIL] %s\n    want: %s\n    got:  %s\n' "$1" "$2" "$3" >&2
  fi
}

# The recipe's name says how the stand-in behaves.
mkdir -p "$TMP/bin"
cat > "$TMP/bin/tsuku" <<'EOF'
#!/usr/bin/env bash
while [ $# -gt 0 ]; do
  case "$1" in
    --recipe) recipe=$(basename "$2" .toml); shift ;;
    --target-family) family=$2; shift ;;
  esac
  shift
done
echo "$recipe $family" >> "$CALLS"
case "$recipe" in
  good) echo '{"passed":true,"install_exit_code":0,"verify_exit_code":0,"error":null}' ;;
  noverify) echo '{"passed":false,"install_exit_code":0,"verify_exit_code":1,"error":"verification failed"}'; exit 6 ;;
  broken) echo '{"passed":false,"install_exit_code":9,"install_output":"long","error":"x"}'; exit 6 ;;
  needs) echo '{"status":"error","category":"missing_dep","message":"x","install_exit_code":8,"missing_recipes":["gtk+"]}'; exit 8 ;;
  network) echo '{"status":"error","category":"network_error","message":"x","missing_recipes":null,"install_exit_code":5}'; exit 5 ;;
  flaky) if [ "$(grep -c '^flaky' "$CALLS")" = 1 ]; then echo '{"status":"error","install_exit_code":5}'; exit 5; fi
         echo '{"passed":true,"install_exit_code":0}' ;;
  ambiguous) echo '{"status":"error","exit_code":10}'; exit 10 ;;
  silent) exit 1 ;;
  text) echo 'not JSON' ;;
  hang) sleep 20 ;;
  stopped) echo '{"passed":false,"install_exit_code":-1,"error":"x"}'; exit 6 ;;
  noruntime) echo '{"passed":false,"install_exit_code":-1,"error":"no container runtime available (install Podman or Docker)"}' ;;
  refused) echo '{"passed":false,"install_exit_code":125,"error":"x"}'; exit 6 ;;
esac
EOF
printf '#!/bin/sh\necho "$*" >> "$RUNTIME_CALLS"\n[ "$1" = ps ] && echo abc || true\n' > "$TMP/bin/docker"
cp "$TMP/bin/docker" "$TMP/bin/podman"
chmod +x "$TMP/bin/"*
export PATH="$TMP/bin:$PATH" CALLS=$TMP/calls RUNTIME_CALLS=$TMP/runtime-calls

list() {
  : > "$TMP/list"
  : > "$CALLS"
  : > "$RUNTIME_CALLS"
  rm -rf "$TMP/state"
  for name in "$@"; do
    echo "recipes/${name:0:1}/$name.toml" >> "$TMP/list"
  done
}
validate() { "$SCRIPT" run "$TMP/bin/tsuku" "$ARCH" "$TMP/list" "$TMP/state" "$@" > "$TMP/log" 2>&1; }
ARCH=x86_64
collect() { "$SCRIPT" collect "$TMP/state" "$TMP/results.json" > "$TMP/log2" 2>&1; }
short() { jq -r '[.[] | "\(.recipe):\(.status):\(.exit_code):\(.attempts)"] | join(" ")' "$TMP/results.json"; }

list good noverify broken needs network flaky ambiguous silent text stopped
validate debian
collect
check "each kind of answer gives its result" \
  "good:pass:0:1 noverify:fail:7:1 broken:fail:9:1 needs:fail:8:1 network:fail:5:3 flaky:pass:0:2 ambiguous:fail:10:1 silent:fail:1:1 text:fail:1:1 stopped:fail:-1:1" \
  "$(short)"
check "a missing dependency is named" '["gtk+"]' "$(jq -c '.[] | select(.recipe == "needs").blocked_by' "$TMP/results.json")"
check "the build log isn't printed" 0 "$(grep -c '"install_output"' "$TMP/log" || true)"
check "the container of a stopped install is removed" "rm -f abc" "$(sort -u "$RUNTIME_CALLS" | grep '^rm')"

list good broken
validate debian alpine
collect
check "one family after the other" "good debian,broken debian,good alpine,broken alpine" "$(paste -sd, "$CALLS")"
check "the platforms' names" "linux-debian-glibc-x86_64 linux-alpine-musl-x86_64" \
  "$(jq -r '[.[].platform] | unique | reverse | join(" ")' "$TMP/results.json" | tr -d '\n')"
ARCH=arm64
validate suse
collect
check "the platform's name on arm64" "linux-suse-glibc-arm64" "$(jq -r '.[0].platform' "$TMP/results.json")"
ARCH=x86_64

list hang good
RECIPE_LIMIT=1 validate debian
collect
check "an install over the limit fails, and the next one runs" "hang:fail:124:1 good:pass:0:1" "$(short)"

list noruntime refused good
validate debian
collect
check "an install without a container gets no result" "good:pass:0:1" "$(short)"
check "and a warning" 2 "$(grep -c '^::warning::no result for' "$TMP/log")"

list good broken
RUN_LIMIT=0 validate debian rhel
collect
check "after the time ran out nothing starts" "" "$(cat "$CALLS")"
check "and there's no result" "[]" "$(jq -c . "$TMP/results.json")"
check "and a warning says how many are left" 1 "$(grep -c '^::warning::the time ran out with 4 install' "$TMP/log")"

# Cut the run off in the second install, as the step's time limit does.
list good hang broken
setsid "$SCRIPT" run "$TMP/bin/tsuku" x86_64 "$TMP/list" "$TMP/state" debian > /dev/null 2>&1 &
pid=$!
for _ in $(seq 100); do
  if grep -q hang "$CALLS"; then break; fi
  sleep 0.1
done
kill -KILL -- "-$pid"
wait "$pid" 2>/dev/null || true
pkill -KILL -f "$TMP/bin/tsuku" || true
printf '{"recipe":"bro' >> "$TMP/state/results.ndjson"
collect
check "a run that was cut off keeps its results and names the running install" \
  "good:pass:0:1 hang:fail:124:1" "$(short)"
check "with a warning" "::warning::the validation was cut off during hang on linux-debian-glibc-x86_64" "$(cat "$TMP/log2")"

list good
validate debian
echo '{"recipe":"good","platform":"linux-debian-glibc-x86_64","status":"fail","exit_code":124,"attempts":1}' > "$TMP/state/running"
collect
check "a run that was cut off right after a result keeps that result alone" "good:pass:0:1" "$(short)"

list
validate debian
collect
check "a batch without recipes gives an empty list" "[]" "$(jq -c . "$TMP/results.json")"

rm -rf "$TMP/state" "$TMP/results.json"
code=0
collect || code=$?
check "without a run there's no results file" "yes" "$([ "$code" != 0 ] && [ ! -s "$TMP/results.json" ] && echo yes)"

echo
echo "batch-validate: $passed passed, $failed failed"
[ "$failed" = 0 ]
