#!/usr/bin/env bash
# Test one tool's sandbox install on every Linux family.
#
# Usage: scripts/test-sandbox-families.sh <tool>   (expects ./tsuku to be built)
#
# `tsuku install --sandbox` builds the family's images and then runs the test,
# all in one process. A single limit around it can't tell a slow image build
# from a slow test, so podman is wrapped here: each `podman build` gets the
# image build limit and each `podman run` gets the test limit.
#
# Limits in seconds, from about 40 runs between October and December 2026. The
# slowest passing plan took 132 (ninja on debian, run 49664335580). Image builds
# and test together took at most 243 (ninja on suse, run 49958524627); those logs
# don't split the two, so 243 is the most either can have taken. Every phase's
# time is printed, so the next change to a limit can use the real figures.
# The environment can override each limit, to try the script with short ones.
#
# The jobs' timeout-minutes in build-essentials.yml is worked out from these
# limits. TEST_LIMIT must stay below the 15 minutes tsuku itself gives the
# container, or tsuku ends the test first and the log names no limit.
set -uo pipefail

TOOL="${1:?usage: test-sandbox-families.sh <tool>}"
PLAN_LIMIT="${PLAN_LIMIT:-600}"
IMAGE_BUILD_LIMIT="${IMAGE_BUILD_LIMIT:-600}"
TEST_LIMIT="${TEST_LIMIT:-600}"
# Between asking podman to stop and killing it.
KILL_GRACE="${KILL_GRACE:-30}"
# Two image builds and one test, each with its grace, and 30 seconds for tsuku.
INSTALL_LIMIT=$((2 * IMAGE_BUILD_LIMIT + TEST_LIMIT + 3 * KILL_GRACE + 30))
FAMILIES=(debian rhel arch alpine suse)

REAL_PODMAN=$(command -v podman) || { echo "::error::podman not found"; exit 1; }
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT
export WORK REAL_PODMAN IMAGE_BUILD_LIMIT TEST_LIMIT KILL_GRACE
export PHASE_LOG="$WORK/phases" LIMIT_HIT="$WORK/limit-hit"

mkdir "$WORK/bin"
cat > "$WORK/bin/podman" <<'WRAPPER'
#!/usr/bin/env bash
case "${1:-}" in
  build) phase="image build"; limit=$IMAGE_BUILD_LIMIT ;;
  run)   phase="test";        limit=$TEST_LIMIT ;;
  *)     exec "$REAL_PODMAN" "$@" ;;
esac
# podman's output goes to files, so nothing it leaves behind can keep tsuku
# waiting on a pipe. tsuku sends the Dockerfile on stdin, and a background
# command only gets it through the explicit <&0.
out=$(mktemp -p "$WORK") && err=$(mktemp -p "$WORK") || exit 1
start=$SECONDS
"$REAL_PODMAN" "$@" <&0 > "$out" 2> "$err" &
podman=$!
sleep "$limit" < /dev/null > /dev/null 2>&1 &
clock=$!
wait -n "$podman" "$clock"
code=$?
if kill -0 "$clock" 2> /dev/null; then
  kill "$clock"
else
  # Out of time. Some of podman's helpers leave its process group, so end
  # everything below it: ask first, then stop what is still there.
  echo "$phase limit of ${limit}s" > "$LIMIT_HIT"
  tree() {
    local child
    for child in $(pgrep -P "$1"); do tree "$child"; done
    echo "$1"
  }
  mapfile -t pids < <(tree "$podman")
  kill -TERM "${pids[@]}" 2> /dev/null
  for ((i = 0; i < KILL_GRACE; i++)); do
    kill -0 "${pids[@]}" 2> /dev/null || break
    sleep 1
  done
  kill -KILL "${pids[@]}" 2> /dev/null
  code=124
fi
cat "$out"
# tsuku shows only stderr when a build fails, and the build steps are on stdout.
if [ "$phase" = "image build" ] && [ "$code" -ne 0 ]; then
  cat "$out" >&2
fi
cat "$err" >&2
echo "$phase: $((SECONDS - start))s (limit ${limit}s), exit $code" >> "$PHASE_LOG"
exit "$code"
WRAPPER
chmod +x "$WORK/bin/podman"

# A failing family is named at once and the others still run; the script then
# exits 1.
FAILED=()
for family in "${FAMILIES[@]}"; do
  echo "::group::Sandbox $TOOL on $family"
  : > "$PHASE_LOG"
  rm -f "$LIMIT_HIT"
  code=0
  reason=""
  start=$SECONDS
  timeout --kill-after=30 "$PLAN_LIMIT" ./tsuku eval "$TOOL" --os linux \
    --linux-family "$family" --install-deps > plan.json || code=$?
  took=$((SECONDS - start))
  echo "plan: ${took}s (limit ${PLAN_LIMIT}s), exit $code"
  if [ "$code" -ne 0 ]; then
    if [ "$took" -ge "$PLAN_LIMIT" ]; then
      echo "plan limit of ${PLAN_LIMIT}s" > "$LIMIT_HIT"
    fi
  else
    # The outer limit only catches a hang outside `podman build` and
    # `podman run`.
    start=$SECONDS
    PATH="$WORK/bin:$PATH" timeout --kill-after=30 "$INSTALL_LIMIT" \
      ./tsuku install --plan plan.json --sandbox --force || code=$?
    took=$((SECONDS - start))
    cat "$PHASE_LOG"
    if [ "$code" -ne 0 ] && [ "$took" -ge "$INSTALL_LIMIT" ] && [ ! -s "$LIMIT_HIT" ]; then
      echo "overall install limit of ${INSTALL_LIMIT}s" > "$LIMIT_HIT"
    fi
    # tsuku exits 0 when it finds no container runtime, and uses docker, past
    # the wrapper, when podman doesn't work. Neither may pass as a tested family.
    if [ "$code" -eq 0 ] && ! grep -q '^test: ' "$PHASE_LOG"; then
      reason="ran no test through podman"
      code=1
    fi
    if [ "$code" -ne 0 ]; then
      # A container can outlive a `podman run` that was killed, and would slow
      # the next family down.
      timeout 60 "$REAL_PODMAN" ps --quiet --filter label=io.tsuku.sandbox=true \
        | xargs -r timeout 60 "$REAL_PODMAN" rm --force > /dev/null || true
    fi
  fi
  echo "::endgroup::"
  if [ "$code" -ne 0 ]; then
    if [ -s "$LIMIT_HIT" ]; then
      reason="ran out of the $(cat "$LIMIT_HIT")"
    elif [ -z "$reason" ]; then
      reason="failed with exit $code"
    fi
    echo "::error::Sandbox $TOOL on $family $reason"
    FAILED+=("$family")
  fi
done

if [ ${#FAILED[@]} -gt 0 ]; then
  echo "::error::Failed families: ${FAILED[*]}"
  exit 1
fi
