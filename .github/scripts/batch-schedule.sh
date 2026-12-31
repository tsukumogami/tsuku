#!/usr/bin/env bash
# Decide whether a run of batch-generate.yml goes on, from `enabled` in batch-control.json.
#
#   batch-schedule.sh <event name>
#
# The field is read from main as it is now. A run can wait for hours behind another one,
# and its own checkout still has the value from before that.
#
# A run started by hand always goes on. A scheduled run goes on only if the field is
# `true`: it ends quietly on `false`, and fails if the answer can't be read.
#
# batch-operations.yml asks here too. It always passes `schedule`, because the field also
# holds for its runs started by hand.
#
# Writes paused=true or paused=false to GITHUB_OUTPUT.
set -euo pipefail

event=${1:?usage: batch-schedule.sh <event name>}
file=batch-control.json

answer() {
  echo "paused=$1" >> "${GITHUB_OUTPUT:-/dev/stdout}"
}

if [ "$event" = workflow_dispatch ]; then
  echo "Started by hand, so the switch for scheduled runs isn't read"
  answer false
  exit 0
fi

control=
if git fetch --quiet --depth=1 origin main; then
  control=$(git show "FETCH_HEAD:$file") || control=
fi

# `.enabled // true` would turn false into true, so the value is compared as it is.
enabled=$(jq -c .enabled <<< "$control") || enabled=
case "$enabled" in
  true)
    echo "Scheduled runs are on"
    answer false
    ;;
  false)
    reason=$(jq -r '.reason // "" | tostring | gsub("\\s+"; " ")' <<< "$control")
    echo "::notice::Scheduled batch runs are paused in main's $file${reason:+: $reason}"
    answer true
    ;;
  *)
    echo "::error::'enabled' in main's $file is neither true nor false or can't be read, so this scheduled run stops" >&2
    exit 1
    ;;
esac
