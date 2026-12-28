#!/usr/bin/env bash
# Decide whether a run of batch-generate.yml goes on, from `enabled` in batch-control.json.
#
#   batch-schedule.sh <event name> [control file]
#
# A run started by hand always goes on. A scheduled run goes on only if the field is
# `true`: it ends quietly on `false`, and fails if the answer can't be read.
# Writes paused=true or paused=false to GITHUB_OUTPUT.
set -euo pipefail

event=${1:?usage: batch-schedule.sh <event name> [control file]}
file=${2:-batch-control.json}

answer() {
  echo "paused=$1" >> "${GITHUB_OUTPUT:-/dev/stdout}"
}

if [ "$event" = workflow_dispatch ]; then
  echo "Started by hand, so the switch for scheduled runs isn't read"
  answer false
  exit 0
fi

# `.enabled // true` would turn false into true, so the value is compared as it is.
enabled=$(jq -c .enabled "$file") || enabled=
case "$enabled" in
  true)
    echo "Scheduled runs are on"
    answer false
    ;;
  false)
    reason=$(jq -r '.reason // "" | tostring | gsub("\\s+"; " ")' "$file")
    echo "::notice::Scheduled batch runs are paused in $file${reason:+: $reason}"
    answer true
    ;;
  *)
    echo "::error::'enabled' in $file is neither true nor false or can't be read, so this scheduled run stops" >&2
    exit 1
    ;;
esac
