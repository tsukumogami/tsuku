#!/usr/bin/env bash
# Test one tool's sandbox install on each Linux family.
#
# Usage: scripts/test-sandbox-families.sh <tool> [family...]
# Without families it takes all five. Expects ./tsuku to be built.
#
# `tsuku install --sandbox` loads the family's base image, builds its images and
# then runs the test, all in one process. A single limit around it can't tell a
# slow image build from a slow test, so podman is wrapped here: the base image is
# pulled first, with the image load limit, then each `podman build` gets the
# image build limit and each `podman run` gets the test limit.
#
# Limits in seconds, from about 40 runs between October and December 2026. The
# slowest passing plan took 132 (ninja on debian, run 49664335580). Image builds
# and test together took at most 243 (ninja on suse, run 49958524627); those logs
# don't split the two, so 243 is the most either can have taken. Loading a base
# image took docker at most 8 (arch, 57 Checksum Pinning logs, October to
# December 2026). Every phase's time is printed, so the next change to a limit
# can use the real figures. The environment can override each limit: the
# Homebrew job in integration-tests.yml sets shorter ones.
#
# The timeout-minutes in build-essentials.yml are worked out from these limits;
# the Homebrew job's limits are chosen to fit its 60 minutes. TEST_LIMIT must stay
# below the 15 minutes tsuku itself gives the container, or tsuku ends the test
# first and the log names no limit.
set -uo pipefail

TOOL="${1:?usage: test-sandbox-families.sh <tool> [family...]}"
shift
FAMILIES=("$@")
[ ${#FAMILIES[@]} -gt 0 ] || FAMILIES=(debian rhel arch alpine suse)
PLAN_LIMIT="${PLAN_LIMIT:-600}"
IMAGE_LOAD_LIMIT="${IMAGE_LOAD_LIMIT:-120}"
IMAGE_BUILD_LIMIT="${IMAGE_BUILD_LIMIT:-600}"
TEST_LIMIT="${TEST_LIMIT:-600}"
# Between asking podman to stop and killing it.
KILL_GRACE="${KILL_GRACE:-30}"
# Seconds between two notes on a running image build. They are printed with the
# phases' times once the install has ended, so a cancelled job doesn't show them.
# No job sets this; it's for trying the script with short limits.
NOTE_INTERVAL="${NOTE_INTERVAL:-10}"
# One load, two image builds and one test, one grace (the first phase to run out
# ends the install), and 30 seconds for tsuku.
INSTALL_LIMIT=$((IMAGE_LOAD_LIMIT + 2 * IMAGE_BUILD_LIMIT + TEST_LIMIT + KILL_GRACE + 30))

REAL_PODMAN=$(command -v podman) || { echo "::error::podman not found"; exit 1; }
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
export WORK REAL_PODMAN IMAGE_LOAD_LIMIT IMAGE_BUILD_LIMIT TEST_LIMIT KILL_GRACE NOTE_INTERVAL
export PHASE_LOG="$WORK/phases" REASON_FILE="$WORK/reason"

mkdir "$WORK/bin"
cat > "$WORK/bin/podman" <<'WRAPPER'
#!/usr/bin/env bash
# One line on a running phase: the time since its start, how much its output
# grew, and the end of its last line. zypper shows a download as dots on one
# unfinished line, so whole lines alone wouldn't tell a slow one from a stuck one.
# Uses run_phase's out, err, start and size. The runner can take `##[` anywhere in a
# line as a command, so it is broken up.
note() {
  local now last
  now=$(cat "$out" "$err" | wc -c)
  last=$(tail -c 400 "$out" | tr '\r' '\n' | awk 'NF { l = $0 } END { print l }' \
    | LC_ALL=C tr -cd '[:print:]' | sed 's/##\[/# #[/g' | tail -c 80)
  printf '  %s at %ds: output +%d bytes | %s\n' "$1" $((SECONDS - start)) $((now - size)) "$last"
  size=$now
}

# Run podman with a limit: run_phase <phase> <limit> <podman arguments...>
run_phase() {
  local phase=$1 limit=$2 out err start size=0 podman tick left step code child count
  shift 2
  # podman's output goes to files, so nothing it leaves behind can keep tsuku
  # waiting on a pipe. A background command only gets stdin through the
  # explicit <&0.
  out=$(mktemp -p "$WORK") && err=$(mktemp -p "$WORK") || exit 1
  start=$SECONDS
  left=$limit
  "$REAL_PODMAN" "$@" <&0 > "$out" 2> "$err" &
  podman=$!
  while :; do
    step=$((left < NOTE_INTERVAL ? left : NOTE_INTERVAL))
    sleep "$step" > /dev/null 2>&1 &
    tick=$!
    wait -n "$podman" "$tick"
    # `wait -n` can miss a podman that ended while a note was written; a plain
    # `wait` still has its exit code.
    if ! kill -0 "$podman" 2> /dev/null; then
      kill "$tick" 2> /dev/null
      wait "$podman"
      code=$?
      [ "$code" -eq 0 ] || echo "failed in the $phase with exit $code" > "$REASON_FILE"
      break
    fi
    left=$((left - step))
    if [ "$phase" = "image build" ]; then note "$phase" >> "$PHASE_LOG"; fi
    [ "$left" -le 0 ] || continue
    # Out of time. Some of podman's helpers leave its process group, so end
    # everything below it: ask first, then stop what is still there.
    echo "ran out of the $phase limit of ${limit}s" > "$REASON_FILE"
    tree() {
      for child in $(pgrep -P "$1"); do tree "$child"; done
      echo "$1"
    }
    mapfile -t pids < <(tree "$podman")
    kill -TERM "${pids[@]}" 2> /dev/null
    for ((i = 0; i < KILL_GRACE; i++)); do
      kill -0 "${pids[@]}" 2> /dev/null || break
      sleep 1
    done
    # podman may have started more helpers since. Freeze what is there and look
    # again until nothing new turns up, then kill it all. A helper whose parent has
    # ended belongs to process 1, but is still in this install's process group.
    count=0
    while [ "${#pids[@]}" -gt "$count" ]; do
      count=${#pids[@]}
      kill -STOP "${pids[@]}" 2> /dev/null
      mapfile -t pids < <({
        for child in "${pids[@]}"; do tree "$child"; done
        pgrep -g 0 -P 1
      } | sort -u)
    done
    kill -KILL "${pids[@]}" 2> /dev/null
    code=124
    break
  done
  cat "$out"
  # tsuku shows only stderr when a build fails, and the build steps are on stdout.
  if [ "$phase" = "image build" ] && [ "$code" -ne 0 ]; then
    cat "$out" >&2
  fi
  cat "$err" >&2
  echo "$phase: $((SECONDS - start))s (limit ${limit}s), exit $code" >> "$PHASE_LOG"
  return "$code"
}

case "${1:-}" in
  build)
    # tsuku sends the Dockerfile on stdin (`-f -`) or names its folder last.
    input=/dev/null
    dockerfile="${*: -1}/Dockerfile"
    if [[ " $* " == *" -f - "* ]]; then
      input=$(mktemp -p "$WORK") || exit 1
      cat > "$input"
      dockerfile=$input
    fi
    base=$(awk 'toupper($1) == "FROM" { print $2; exit }' "$dockerfile")
    # An image that is already here, such as the one just built, needs no load.
    if [ -n "$base" ] && ! "$REAL_PODMAN" image exists "$base"; then
      run_phase "image load" "$IMAGE_LOAD_LIMIT" pull "$base" < /dev/null || exit
    fi
    run_phase "image build" "$IMAGE_BUILD_LIMIT" "$@" < "$input"
    ;;
  run) run_phase "test" "$TEST_LIMIT" "$@" ;;
  *)   exec "$REAL_PODMAN" "$@" ;;
esac
WRAPPER
chmod +x "$WORK/bin/podman"

# A failing family is named at once and the others still run; the script then
# exits 1.
FAILED=()
for family in "${FAMILIES[@]}"; do
  echo "::group::Sandbox $TOOL on $family"
  : > "$PHASE_LOG"
  rm -f "$REASON_FILE"
  code=0
  reason=""
  start=$SECONDS
  timeout --kill-after="$KILL_GRACE" "$PLAN_LIMIT" ./tsuku eval "$TOOL" --os linux \
    --linux-family "$family" --install-deps > plan.json || code=$?
  took=$((SECONDS - start))
  echo "plan: ${took}s (limit ${PLAN_LIMIT}s), exit $code"
  if [ "$code" -ne 0 ]; then
    reason="failed in planning with exit $code"
    if [ "$took" -ge "$PLAN_LIMIT" ]; then
      reason="ran out of the plan limit of ${PLAN_LIMIT}s"
    fi
  else
    # The outer limit only catches a hang outside the wrapped podman calls.
    start=$SECONDS
    PATH="$WORK/bin:$PATH" timeout --kill-after="$KILL_GRACE" "$INSTALL_LIMIT" \
      ./tsuku install --plan plan.json --sandbox --force || code=$?
    took=$((SECONDS - start))
    cat "$PHASE_LOG"
    if [ "$code" -ne 0 ] && [ "$took" -ge "$INSTALL_LIMIT" ] && [ ! -s "$REASON_FILE" ]; then
      echo "ran out of the overall install limit of ${INSTALL_LIMIT}s" > "$REASON_FILE"
    fi
    # tsuku exits 0 when it finds no container runtime, and uses docker, past
    # the wrapper, when podman doesn't work. Neither may pass as a tested family.
    if [ "$code" -eq 0 ] && ! grep -q '^test: ' "$PHASE_LOG"; then
      reason="ran no test through podman"
      code=1
    fi
    if [ "$code" -ne 0 ]; then
      # A container can outlive a `podman run` that was killed, and would slow
      # the next family down. Two calls of 30 seconds at most, which the jobs'
      # timeout-minutes count on.
      timeout --kill-after=5 25 "$REAL_PODMAN" ps --quiet --filter label=io.tsuku.sandbox=true \
        | xargs -r timeout --kill-after=5 25 "$REAL_PODMAN" rm --force > /dev/null || true
    fi
  fi
  echo "::endgroup::"
  if [ "$code" -ne 0 ]; then
    if [ -z "$reason" ] && [ -s "$REASON_FILE" ]; then
      reason=$(cat "$REASON_FILE")
    fi
    reason="${reason:-failed with exit $code}"
    echo "::error::Sandbox $TOOL on $family $reason"
    FAILED+=("$family")
  fi
done

if [ ${#FAILED[@]} -gt 0 ]; then
  echo "::error::Failed families: ${FAILED[*]}"
  exit 1
fi
