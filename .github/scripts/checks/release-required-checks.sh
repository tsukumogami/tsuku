#!/usr/bin/env bash
# release-required-checks.sh - hold the release gate's list to real jobs
#
# release-prepare.yml passes a required-checks list to shirabe's reusable
# release workflow, which refuses a release unless the newest result of each
# named check on the release commit is a success. A name that no job produces
# would refuse every release; a name two jobs share collapses to whichever
# finished last. This check fails on either before the list reaches a release.
#
# A list line is either a bare check name or "<workflow file>: <check name>".
#
# A bare name must be the check-run name of exactly one job in a workflow that
# runs on every push to main: a push trigger that covers main, with no paths or
# paths-ignore filter. A pull request's own checks never run on the merge
# commit, and a path-filtered workflow skips some commits, so neither counts.
#
# A "<file>: <name>" line lets the release dispatch <file> on the release
# commit when the check is missing there, so the workflow may be
# path-filtered. <file> must exist in the workflows directory and have a
# workflow_dispatch trigger, <name> must be the check-run name of exactly one
# of its jobs, and that job's `if:`, when it has one, must hold
# `github.event_name == 'workflow_dispatch'`, so the dispatched run can't
# skip it on some other condition (a paths filter that finds no change).
#
# Check-run names are worked out as GitHub does: the job's name (its id when it
# has none), and for a matrix job one name per combination, either with the
# matrix values substituted into the name or appended in parentheses. A name
# that still holds an expression after that (a matrix built from another job's
# output, say) can't be known here and matches nothing.
#
# The list must not be empty: an empty list turns the gate off.
#
# Usage: .github/scripts/checks/release-required-checks.sh [caller] [workflows-dir]
#   caller defaults to .github/workflows/release-prepare.yml,
#   workflows-dir to the caller's directory.
# Exit: 0 every line matches exactly one job; 1 a line fails (each printed);
# 2 usage, or a file yq can't read. Needs yq (mikefarah v4) and jq.
# The jq program and the workflow text hold literal ${{ }} on purpose.
# shellcheck disable=SC2016
set -euo pipefail

caller=${1:-.github/workflows/release-prepare.yml}
dir=${2:-$(dirname "$caller")}

for t in yq jq; do
  if ! command -v "$t" >/dev/null; then
    echo "release-required-checks: $t is required" >&2
    exit 2
  fi
done
if [ ! -f "$caller" ] || [ ! -d "$dir" ]; then
  echo "release-required-checks: no caller at $caller or no directory $dir" >&2
  exit 2
fi

# The list from the job that calls shirabe's release.yml.
if ! list=$(yq -o=json '.' "$caller" | jq -r '
    [.jobs[] | select((.uses // "") | test("/\\.github/workflows/release\\.yml@"))]
    | if length == 1 then .[0].with["required-checks"] // "" else error("expected one job calling release.yml, found \(length)") end'); then
  echo "release-required-checks: cannot read the required-checks list from $caller" >&2
  exit 2
fi

lines=()
while IFS= read -r line; do
  line=$(printf '%s' "$line" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')
  [ -n "$line" ] && lines+=("$line")
done <<<"$list"

if [ "${#lines[@]}" -eq 0 ]; then
  echo "empty: $caller passes no required-checks, so the release gate is off"
  exit 1
fi

# One line per job of a workflow: "<always-run push 0|1>\t<dispatchable 0|1>\t<if>\t<check-run name>".
# Unknowable names (still holding an expression) are dropped.
JQ_JOBS='
def on_obj:
  if type == "string" then {(.): null}
  elif type == "array" then (map({(.): null}) | add)
  else . end;
def covers_main:
  if . == null then true
  else ((.branches // null) as $b | (."branches-ignore" // null) as $i
        | (($b == null) or ($b | index("main") != null))
          and (($i == null) or ($i | index("main") == null))
          and (has("paths") | not) and (has("paths-ignore") | not)
          and (((has("tags") or has("tags-ignore")) and (has("branches") | not)) | not))
  end;
def combos($m):
  if $m == null then [null]
  elif ($m | type) != "object" then []
  else
    ($m | del(.include, .exclude)) as $axes
    | if ($axes | length) == 0 then
        (($m.include // []) | if type == "array" and all(type == "object") then . else [] end)
      elif (($m.include // []) | length) > 0 or (($m.exclude // []) | length) > 0 then []
      elif ([$axes[] | type] | all(. == "array")) | not then []
      else reduce ($axes | to_entries[]) as $e ([{}];
             [.[] as $c | $e.value[] | $c + {($e.key): .}])
      end
  end;
def subst($c):
  reduce ($c | to_entries[]) as $e (.;
    gsub("\\$\\{\\{\\s*matrix\\." + $e.key + "\\s*\\}\\}"; ($e.value | tostring)));
(.on | on_obj) as $on
| (if ($on | has("push")) and ($on.push | covers_main) then 1 else 0 end) as $always
| (if ($on | has("workflow_dispatch")) then 1 else 0 end) as $disp
| .jobs | to_entries[] | select(.value.uses == null)
| (.value.name // .key) as $n
| ((.value.if // "") | tostring | gsub("[\t\n]"; " ")) as $if
| combos(.value.strategy.matrix) as $cs
| $cs[] as $c
| (if $c == null then $n
   elif ($n | test("\\$\\{\\{")) then ($n | subst($c))
   else "\($n) (\([$c[] | tostring] | join(", ")))"
   end) as $name
| select($name | test("\\$\\{\\{") | not)
| "\($always)\t\($disp)\t\($if)\t\($name)"'

# jobs_of <file>: the job lines of one workflow file.
jobs_of() {
  yq -o=json '.' "$1" | jq -r "$JQ_JOBS"
}

always=""
for wf in "$dir"/*.yml "$dir"/*.yaml; do
  [ -f "$wf" ] || continue
  if ! out=$(jobs_of "$wf"); then
    echo "release-required-checks: cannot read $wf" >&2
    exit 2
  fi
  [ -n "$out" ] || continue
  always+=$(printf '%s\n' "$out" | awk -F '\t' '$1 == 1 { print $4 }')$'\n'
done

fail=0
for l in "${lines[@]}"; do
  # The same split the release's runner makes: a workflow file, a colon,
  # at least one space, then the check name.
  wf=$(printf '%s\n' "$l" | sed -n 's/^\([A-Za-z0-9._-]*\.ya*ml\):[[:space:]][[:space:]]*.*$/\1/p')
  if [ -z "$wf" ]; then
    count=$(printf '%s' "$always" | grep -cxF -- "$l" || true)
    if [ "$count" -eq 0 ]; then
      echo "unknown: '$l' is not a job of any workflow that runs on every push to main"
      fail=1
    elif [ "$count" -gt 1 ]; then
      echo "ambiguous: '$l' is the name of $count always-run push jobs; the gate would read only the newest"
      fail=1
    fi
    continue
  fi
  name=$(printf '%s\n' "$l" | sed 's/^[A-Za-z0-9._-]*\.ya*ml:[[:space:]]*//')
  if [ ! -f "$dir/$wf" ]; then
    echo "unknown: '$l' names $wf, which is not a workflow in $dir"
    fail=1
    continue
  fi
  if ! out=$(jobs_of "$dir/$wf"); then
    echo "release-required-checks: cannot read $dir/$wf" >&2
    exit 2
  fi
  if [ "$(printf '%s\n' "$out" | awk -F '\t' 'NR == 1 { print $2 }')" != 1 ]; then
    echo "undispatchable: '$l' names $wf, which has no workflow_dispatch trigger, so the release can't run it"
    fail=1
    continue
  fi
  matches=$(printf '%s\n' "$out" | awk -F '\t' -v n="$name" '$4 == n')
  count=$(printf '%s' "$matches" | grep -c . || true)
  if [ "$count" -eq 0 ]; then
    echo "unknown: '$l' is not a job of $wf"
    fail=1
  elif [ "$count" -gt 1 ]; then
    echo "ambiguous: '$l' is the name of $count jobs of $wf; the gate would read only the newest"
    fail=1
  else
    # A job with an if: must let a dispatch through on its own, with an
    # == comparison of github.event_name to workflow_dispatch. A condition on
    # anything else, another job's paths-filter output say, can be false on
    # the dispatched run, and a != comparison reads the other way. This reads
    # the text and doesn't evaluate it: `... == 'workflow_dispatch' && false`
    # would pass.
    cond=$(printf '%s\n' "$matches" | awk -F '\t' '{ print $3 }')
    if [ -n "$cond" ] && ! grep -qE "github\.event_name[[:space:]]*==[[:space:]]*['\"]workflow_dispatch['\"]" <<<"$cond"; then
      echo "skipped-on-dispatch: '$l' is a job whose if: doesn't compare github.event_name == 'workflow_dispatch', so a dispatched $wf could skip it"
      fail=1
    fi
  fi
done
exit "$fail"
