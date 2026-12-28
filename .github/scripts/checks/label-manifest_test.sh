#!/usr/bin/env bash
# shellcheck disable=SC2016  # the $HOME in a planted label name is text, not ours to expand
set -uo pipefail

# Proves label-manifest.sh --check gives the right answer however long the manifest is.
#
# The check once piped the declared labels into grep -q. grep -q stops at its first match,
# the writer still had labels to write and died of SIGPIPE, and under pipefail the check
# took a match as a miss (#2901): a malformed manifest was let through, and a declared
# label was reported as undeclared. Each "long" case puts the match first and far more text
# than a pipe holds behind it, so the old form failed it on every run.
#
# `gh` is replaced on PATH by a stand-in that prints a fixed label list and refuses every
# other call, so nothing here reaches GitHub. Only --check is run.

CHECK="$(cd "$(dirname "$0")" && pwd)/label-manifest.sh"
SCRATCH=$(mktemp -d)
trap 'rm -rf "$SCRATCH"' EXIT

pass=0; fail=0
report() {  # report <outcome> <name> [detail]
  case "$1" in
    PASS) pass=$((pass + 1)); echo "  [PASS] $2" ;;
    FAIL) fail=$((fail + 1)); echo "  [FAIL] $2${3:+ -- $3}" >&2 ;;
  esac
}

mkdir -p "$SCRATCH/bin"
cat > "$SCRATCH/bin/gh" <<'STUB'
#!/usr/bin/env bash
if [ "$1 $2" = "label list" ]; then cat "$STUB_LABELS"; exit 0; fi
echo "stand-in gh: unexpected call: $*" >&2
exit 99
STUB
chmod +x "$SCRATCH/bin/gh"

# entry <name> <description> : one well-formed manifest entry
entry() { printf -- '- name: "%s"\n  color: "ededed"\n  description: "%s"\n' "$1" "$2"; }
# live <name>... : the repository's labels, each with description "d"
live() { jq -n '[$ARGS.positional[] | {name: ., color: "ededed", description: "d"}]' --args "$@" > "$SCRATCH/live.json"; }

# run_check : runs the check on $SCRATCH/labels.yml and live.json; sets OUT and RC. Long
# runs of zeros are cut from OUT to keep a failure readable.
run_check() {
  OUT=$(PATH="$SCRATCH/bin:$PATH" STUB_LABELS="$SCRATCH/live.json" MANIFEST_FILE="$SCRATCH/labels.yml" \
        bash "$CHECK" --check 2>&1 | sed -E 's/0{40,}/0../g'; exit "${PIPESTATUS[0]}"); RC=$?
}

# expect <name> <exit> <text the output must hold> [<text it must not hold>]
expect() {
  if [ "$RC" -ne "$2" ]; then
    report FAIL "$1" "exit $RC, wanted $2; $HINT $OUT"
  elif [[ "$OUT" != *"$3"* ]]; then
    report FAIL "$1" "output lacks '$3'; $HINT $OUT"
  elif [ -n "${4:-}" ] && [[ "$OUT" == *"$4"* ]]; then
    report FAIL "$1" "output holds '$4'; $HINT $OUT"
  else
    report PASS "$1"
  fi
}

MALFORMED="malformed entry; every label needs name, color and description"
UNDECLARED="exists on the repository but is not declared"

echo "label-manifest self-test:"

echo "Short manifests"
HINT=""
live bug docs
{ entry bug d; entry docs d; } > "$SCRATCH/labels.yml"
run_check; expect "a matching manifest is clean" 0 "0 missing, 0 differing, 0 undeclared" "$UNDECLARED"

live bug docs extra
run_check; expect "a label only the repository has is named" 0 "label 'extra' $UNDECLARED"

live 'good first issue' 'c++ (x)|y' 'a.b/c:d #1' '$HOME & co'
{ for name in 'good first issue' 'c++ (x)|y' 'a.b/c:d #1' '$HOME & co'; do entry "$name" d; done; } > "$SCRATCH/labels.yml"
run_check; expect "spaces and special characters in a name" 0 "0 missing, 0 differing, 0 undeclared" "$UNDECLARED"

live bug docs
{ printf '  description: "d"\n'; entry bug d; } > "$SCRATCH/labels.yml"
run_check; expect "a malformed entry is refused" 2 "$MALFORMED"

# A Linux pipe holds 65,536 characters by default and grep reads less than 100,000 at a
# time. One argument can hold 131,071, and the check passes each name as one.
echo "Long manifests"
HINT="pipefail can report a match as a miss (#2901):"
LONG=$(printf '%0400000d' 0)
{ printf '  description: "d"\n'; entry bug "$LONG"; } > "$SCRATCH/labels.yml"
run_check; expect "long, malformed entry on top is refused" 2 "$MALFORMED"

NAME=$(printf '%0120000d' 0)
live bug
jq --rawfile name <(printf '%s' "$NAME") \
  '. + [("a", "b", "c") | {name: (. + $name), color: "ededed", description: "d"}]' \
  "$SCRATCH/live.json" > "$SCRATCH/live2.json"
mv "$SCRATCH/live2.json" "$SCRATCH/live.json"
{ entry bug d; entry "a$NAME" d; entry "b$NAME" d; entry "c$NAME" d; } > "$SCRATCH/labels.yml"
run_check; expect "long, declared label on top is not called undeclared" 0 "0 missing, 0 differing, 0 undeclared" "$UNDECLARED"

echo "label-manifest self-test: $pass passed, $fail failed."
[ "$fail" -eq 0 ]
