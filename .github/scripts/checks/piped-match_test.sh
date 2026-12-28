#!/usr/bin/env bash
set -uo pipefail

# Keeps `writer | grep -q` out of every script in this folder that sets pipefail.
#
# grep -q stops reading at its first match. A writer that still has a line to write then
# dies of SIGPIPE, and pipefail reports a match as a miss (#2803, #2901). bash writes a
# text of several lines one line at a time, so a short text can be misread too. Read the
# text with a here-string instead: grep -q PATTERN <<< "$text".
#
# A script without pipefail takes grep's own exit status and is left alone.

CHECKS="$(cd "$(dirname "$0")" && pwd)"
SCRATCH=$(mktemp -d)
trap 'rm -rf "$SCRATCH"' EXIT

pass=0; fail=0
report() {  # report <outcome> <name> [detail]
  case "$1" in
    PASS) pass=$((pass + 1)); echo "  [PASS] $2" ;;
    FAIL) fail=$((fail + 1)); echo "  [FAIL] $2${3:+ -- $3}" >&2 ;;
  esac
}

# A word of a command: plain characters and quoted strings, so that a -q inside a quoted
# pattern isn't taken for the option. What stands between grep and its -q is either such
# words or options alone, which may hold any character.
WORD="([^[:space:]|;&()'\"]|'[^']*'|\"[^\"]*\")+"
# What may stand between the pipe and grep: a brace or a parenthesis, assignments, `command`
# and a path.
BEFORE_GREP="([{(][[:space:]]*)?([A-Za-z_][A-Za-z0-9_]*=($WORD)?[[:space:]]+)*(command[[:space:]]+)?(/[^[:space:]]*/)?"
ARGS="((-[^[:space:]]+[[:space:]]+)*|(${WORD}[[:space:]]+)*)"
QUIET="(-[A-Za-z0-9]*q|--quiet|--silent)"

# commands_of <script> <drop> : prints <line>:<text> for every command line. Comment lines are
# dropped, and a line ending in a backslash or a pipe is joined with the next. With <drop> 1,
# a # behind a pipe starts a comment and is dropped first; with 0 it's part of a string.
commands_of() {
  awk -v drop="$2" '
    /^[[:space:]]*#/ { next }
    {
      if (text == "") start = NR
      text = text $0
      if (drop) sub(/\|&?[[:space:]]+#.*$/, "|", text)
      if (sub(/\\$/, " ", text) || text ~ /\|&?[[:space:]]*$/) next
      print start ":" text
      text = ""
    }
    END { if (text != "") print start ":" text }
  ' "$1"
}

# piped_matches <script> : prints <line>:<text> for every pipe into a quiet grep. `||` is not
# a pipe. A # behind a pipe can be a comment or part of a string, so both are searched.
piped_matches() {
  { commands_of "$1" 0; commands_of "$1" 1; } |
    grep -E "(^|[^|])\\|&?[[:space:]]*${BEFORE_GREP}[ef]?grep[[:space:]]+$ARGS$QUIET" |
    sort -un
}

sets_pipefail() { grep -qE '^[[:space:]]*set[[:space:]].*pipefail' "$1"; }

echo "piped-match self-test:"

echo "The search itself"
# P stands for the pipe, so that this file doesn't hold the form it looks for.
P='|'
finds() {  # finds <name> <text> : the search must report the text
  printf '%s\n' "$2" > "$SCRATCH/s.sh"
  if [ -n "$(piped_matches "$SCRATCH/s.sh")" ]; then report PASS "finds $1"; else report FAIL "finds $1" "$2"; fi
}
passes_over() {  # passes_over <name> <text> : the search must not report the text
  printf '%s\n' "$2" > "$SCRATCH/s.sh"
  if [ -z "$(piped_matches "$SCRATCH/s.sh")" ]; then report PASS "passes over $1"; else report FAIL "passes over $1" "$2"; fi
}
finds "echo into grep -q" "if echo \"\$x\" $P grep -q a; then"
finds "grep -qE after another option" "printf '%s' \"\$x\" $P grep -i -qE 'a|b'"
finds "grep --quiet" "echo \"\$x\" $P grep --quiet a"
finds "a pipe at the end of a line" "echo \"\$x\" $P"$'\n  grep -q a'
finds "a pipe after a continued line" "echo \"\$x\" \\"$'\n'"  $P grep -q a"
finds "a pipe with a comment behind it" "echo \"\$x\" $P # look for a"$'\n  grep -q a'
finds "-q after the pattern" "echo \"\$x\" $P grep 'a|b c' -q"
finds "-q after -e and its pattern" "echo \"\$x\" $P grep -e a -q"
finds "-q after an option with parentheses" "echo \"\$x\" $P grep -m\$((n+1)) -q a"
finds "a string that holds a pipe and a #" "echo \"$P # of tools $P\" $P grep -q tools"
finds "a variable set for grep" "echo \"\$x\" $P LC_ALL=C grep -q a"
finds "grep by its path" "echo \"\$x\" $P /usr/bin/grep -q a"
finds "grep in braces" "echo \"\$x\" $P { grep -q a; }"
passes_over "a here-string" "if grep -q a <<< \"\$x\" || grep -q b <<< \"\$x\"; then"
passes_over "a grep that reads everything" "echo \"\$x\" $P grep -c a"
passes_over "-q inside a pattern" "echo \"\$x\" $P grep -c 'a -q'"
passes_over "a later here-string" "echo \"\$x\" $P grep -c a; grep -q b <<< \"\$x\""
passes_over "a comment" "# never echo \"\$x\" $P grep -q a"

echo "The scripts in this folder"
examined=0
for script in "$CHECKS"/*.sh; do
  sets_pipefail "$script" || continue
  examined=$((examined + 1))
  found=$(piped_matches "$script")
  if [ -n "$found" ]; then
    report FAIL "${script##*/}" "pipes text into grep -q; pipefail can report a match as a miss:
$found"
  fi
done
if [ "$examined" -eq 0 ]; then
  report FAIL "the folder holds scripts to examine" "none sets pipefail"
else
  report PASS "examined $examined scripts that set pipefail"
fi

echo "piped-match self-test: $pass passed, $fail failed."
[ "$fail" -eq 0 ]
