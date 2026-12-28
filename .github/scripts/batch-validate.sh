#!/usr/bin/env bash
# Install each recipe of a batch in a container, one Linux family after the other, and
# keep a result for each.
#
#   batch-validate.sh run <tsuku> <arch> <recipe list> <state folder> <family>...
#   batch-validate.sh collect <state folder> <results file>
#
# `run` writes each result down as soon as it's known, and names the install it's busy
# with before it starts. So `collect` finds the results of a run that was cut off, and
# reports the install it was cut off in as one that ran into its time limit.
#
# The sandbox stops a container after 2 minutes, or 15 for a build. RECIPE_LIMIT also
# covers what happens around the container. After RUN_LIMIT no further install starts;
# the recipes left over get no result.
set -euo pipefail

RECIPE_LIMIT=${RECIPE_LIMIT:-1000}
RUN_LIMIT=${RUN_LIMIT:-5700}

result() { # recipe platform exit_code attempts blocked_by
  jq -cn --arg recipe "$1" --arg platform "$2" --argjson exit_code "$3" --argjson attempts "$4" \
    --argjson blocked_by "$5" '{$recipe, $platform,
      status: (if $exit_code == 0 then "pass" else "fail" end), $exit_code, $attempts, $blocked_by}'
}

# The answer has install_exit_code, or exit_code for a few early errors. An install whose
# verification failed has install_exit_code 0, and counts with tsuku's code for that, 7.
exit_code_of() {
  jq -r 'if has("install_exit_code") then
           if .passed == true then 0 elif .install_exit_code != 0 then .install_exit_code else 7 end
         elif (.exit_code // 0) != 0 then .exit_code else 1 end' "$1" 2>/dev/null || echo 1
}

# True if no container was started: there is no runtime, or it refused (125).
never_ran() {
  jq -e '.install_exit_code == 125
         or ((.error // "") | tostring | startswith("no container runtime"))' "$1" >/dev/null 2>&1
}

remove_containers() {
  local runtime
  for runtime in podman docker; do
    if command -v "$runtime" >/dev/null; then
      "$runtime" ps -q --filter label=io.tsuku.sandbox | xargs -r "$runtime" rm -f >/dev/null || true
    fi
  done
}

run() {
  local tsuku=$1 arch=$2 list=$3 state=$4
  shift 4
  local answer=$state/answer.json family platform path recipe attempt code status blocked_by left=0
  mkdir -p "$state"
  : > "$state/results.ndjson"

  for family in "$@"; do
    platform="linux-$family-glibc-$arch"
    if [ "$family" = alpine ]; then
      platform="linux-$family-musl-$arch"
    fi
    echo "=== Validating on $platform ==="

    while IFS= read -r path <&3; do
      recipe=$(basename "$path" .toml)
      if [ "$SECONDS" -ge "$RUN_LIMIT" ]; then
        left=$((left + 1))
        continue
      fi
      echo "--- $recipe on $platform ---"
      result "$recipe" "$platform" 124 1 '[]' > "$state/running"

      for attempt in 1 2 3; do
        status=0
        timeout -k 30 "$RECIPE_LIMIT" "$tsuku" install --sandbox --force --recipe "$path" \
          --target-family "$family" --env GITHUB_TOKEN="${GITHUB_TOKEN:-}" --json \
          > "$answer" 2>/dev/null < /dev/null || status=$?
        # The build log would add up to 16 KiB for each failing recipe and family.
        jq 'del(.install_output, .verify_output)' "$answer" 2>/dev/null || true
        code=$(exit_code_of "$answer")
        code=${code:-1}  # an empty answer
        if [ "$status" = 124 ] || [ "$status" = 137 ]; then
          code=124
        fi
        if [ "$code" != 5 ] || [ "$attempt" = 3 ] || [ "$SECONDS" -ge "$RUN_LIMIT" ]; then
          break
        fi
        echo "Network error, retrying (attempt $((attempt + 1)))..."
        sleep "${RETRY_WAIT:-$((2 ** attempt))}"
      done

      if [ "$code" = 124 ] || [ "$code" = -1 ]; then
        remove_containers
      fi
      if never_ran "$answer"; then
        echo "::warning::no result for $recipe on $platform: no container was started"
      else
        blocked_by=$(jq -c '.missing_recipes // []' "$answer" 2>/dev/null || true)
        result "$recipe" "$platform" "$code" "$attempt" "${blocked_by:-[]}" >> "$state/results.ndjson"
      fi
      rm -f "$state/running"
    done 3< "$list"
  done
  if [ "$left" -gt 0 ]; then
    echo "::warning::the time ran out with $left install(s) left, they get no result"
  fi
}

collect() {
  local state=$1 file=$2
  if [ -f "$state/running" ]; then
    echo "::warning::the validation was cut off during $(jq -r '"\(.recipe) on \(.platform)"' "$state/running")"
    # On a line of its own, even if the last result was cut off halfway.
    { echo; cat "$state/running"; } >> "$state/results.ndjson"
    rm -f "$state/running"
  fi
  # A line that was cut off isn't a result.
  # If the run ended between a result and the next install, the first of the two counts.
  jq -nR '[inputs | fromjson?]
    | reduce .[] as $r ([]; if any(.[]; .recipe == $r.recipe and .platform == $r.platform)
                            then . else . + [$r] end)' < "$state/results.ndjson" > "$file"
  {
    echo "### $(basename "$file" .json)"
    jq -r '"- Total: \(length)",
           "- Passed: \(map(select(.status == "pass")) | length)",
           "- Failed: \(map(select(.status == "fail")) | length)"' "$file"
    echo ""
    echo '```json'
    jq . "$file"
    echo '```'
  } >> "${GITHUB_STEP_SUMMARY:-/dev/stdout}"
}

command=${1:-}
shift || true
case "$command" in
  run | collect) "$command" "$@" ;;
  *) echo "usage: batch-validate.sh run|collect ..." >&2; exit 2 ;;
esac
