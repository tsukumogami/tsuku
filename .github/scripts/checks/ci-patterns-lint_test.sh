#!/usr/bin/env bash
# shellcheck disable=SC2016  # the $names in the planted run blocks are text, not ours to expand
set -uo pipefail

# Proves ci-patterns-lint.sh gives the right answer however large a run block is.
#
# The check once tested each block with `echo "$block" | grep -q`. grep -q stops reading at
# its first match, so on a large block echo was still writing, died of SIGPIPE, and under
# pipefail the match was read as no match (#2803). Every "large" case below puts the line
# one test looks for above a comment line far longer than a pipe holds. The writer then
# always has text left when grep stops, so the old form failed these on every run rather
# than now and then. There is one large case for each test the check makes on a block.

CHECK="$(cd "$(dirname "$0")" && pwd)/ci-patterns-lint.sh"
SCRATCH=$(mktemp -d)
trap 'rm -rf "$SCRATCH"' EXIT

pass=0; fail=0; void=0

report() {  # report <outcome> <name> [detail]
  case "$1" in
    PASS) pass=$((pass + 1)); echo "  [PASS] $2" ;;
    FAIL) fail=$((fail + 1)); echo "  [FAIL] $2${3:+ -- $3}" >&2 ;;
    VOID) void=$((void + 1)); echo "  [VOID] $2${3:+ -- $3}" >&2 ;;
  esac
}

HEAD=$'jobs:\n  a:\n    steps:\n      - name: s\n        run: |'
BLOCK_HEAD=$HEAD
FILE=w.yml
CLEAN="All workflow files follow CI consolidation patterns."
NO_GROUP="line=5::Loop with 'tsuku install' lacks ::group::/::endgroup:: markers"
NO_COLLECTION="line=5::Loop with 'tsuku install' lacks failure collection"

LOOP=$'          for t in a b; do\n            tsuku install "$t"\n          done'
GROUP='          echo "::group::tools"'
COLLECT='          FAILED+=("$t")'

# 400,000 characters: a Linux pipe holds 65,536 by default and grep reads less than
# 100,000 at a time.
FILLER="          # $(printf '%0400000d' 0)"

# assert_block <name> <clean | wanted text>... -- <run block line>...
# With "clean" the check must exit 0 and say so. Otherwise it must exit 1, and its output
# must hold each wanted text and no other finding.
assert_block() {
  local name="$1"; shift
  local want=() out rc text want_exit=1 findings
  while [ "$1" != "--" ]; do want+=("$1"); shift; done
  shift
  if [ "${want[0]}" = clean ]; then want=("$CLEAN"); want_exit=0; fi

  local dir="$SCRATCH/$name"
  mkdir -p "$dir/.github/workflows"
  printf '%s\n' "$HEAD" "$@" > "$dir/.github/workflows/$FILE"
  if [ ! -s "$dir/.github/workflows/$FILE" ]; then
    report VOID "$name" "scratch workflow was not written; premise does not hold"
    return
  fi

  out=$(cd "$dir" && bash "$CHECK" 2>&1); rc=$?
  if [ "$rc" -ne "$want_exit" ]; then
    report FAIL "$name" "exit $rc, wanted $want_exit; a match may have been read as no match: $out"
    return
  fi
  for text in "${want[@]}"; do
    if [[ "$out" != *"$text"* ]]; then
      report FAIL "$name" "output did not contain: $text"
      return
    fi
  done
  findings=$(grep -c '^::error' <<< "$out")
  if [ "$want_exit" -eq 1 ] && [ "$findings" -ne "${#want[@]}" ]; then
    report FAIL "$name" "$findings findings, wanted ${#want[@]}: $out"
    return
  fi
  report PASS "$name"
}

echo "ci-patterns-lint self-test:"

echo "Small blocks"
assert_block "a loop with neither is reported twice" "$NO_GROUP" "$NO_COLLECTION" -- "$LOOP"
assert_block "a loop with both is clean" clean -- "$GROUP" "$COLLECT" "$LOOP"

echo "Large blocks: a faulty one is not let through"
assert_block "large, loop on top" "$NO_GROUP" "$NO_COLLECTION" -- "$LOOP" "$FILLER"
assert_block "large, install on top" "$NO_GROUP" "$NO_COLLECTION" -- \
  '          tsuku install a' "$FILLER" $'          while read -r t; do\n            :\n          done'

echo "Large blocks: a good one is not reported"
assert_block "large, docker run on top" clean -- '          docker run image' "$FILLER" "$LOOP"
assert_block "large, group marker on top" clean -- "$GROUP" "$FILLER" "$COLLECT" "$LOOP"
assert_block "large, FAILED+= on top" clean -- "$COLLECT" "$FILLER" "$GROUP" "$LOOP"
assert_block "large, FAIL_FILE on top" clean -- \
  '          echo "$t" >> "$FAIL_FILE"' "$FILLER" "$GROUP" "$LOOP"
assert_block "large, tmp fail file on top" clean -- \
  '          echo "$t" >> /tmp/failed' "$FILLER" "$GROUP" "$LOOP"
assert_block "large, braced file on top" clean -- \
  '          echo "$t" >> "${OUT}"' "$FILLER" "$GROUP" "$LOOP"

echo "tsuku validate reads the checkout's recipes"
VALIDATE='          ./tsuku validate --strict "$r"'
NO_ADDRESS="w.yml::'tsuku validate' needs 'TSUKU_REGISTRY_URL: \${{ github.workspace }}'"
assert_block "validate without an address" "$NO_ADDRESS" -- "$VALIDATE"
assert_block "validate with a network address" "$NO_ADDRESS" -- "$VALIDATE" \
  '        env:' '          TSUKU_REGISTRY_URL: https://example.invalid/${{ github.workspace }}'
assert_block "validate with the checkout" clean -- "$VALIDATE" \
  '        env:' '          TSUKU_REGISTRY_URL: ${{ github.workspace }}'
assert_block "validate in a comment" clean -- '          # ./tsuku validate checks a recipe'

# From here on a case is a whole workflow, and HEAD is only its top.
echo "The address of the recipes"
WRONG_ADDRESS="::The address of the recipes should be set in env, as: "
NO_REPO="::The address needs RECIPES_REPO in the env at the top of the workflow"
NO_STOP="::The address needs a step before it, in the same job"
WRONG_REPO="::RECIPES_REPO should only be set at the top of the workflow"
IN_RUN="::A name the author of a pull request chooses is written into a run block"

RAW='          TSUKU_REGISTRY_URL: https://raw.githubusercontent.com/'
BRANCH='/${{ github.head_ref || github.ref_name }}'
OLD_ADDRESS="$RAW"'${{ github.repository }}'"$BRANCH"
ADDRESS="$RAW"'${{ env.RECIPES_REPO }}'"$BRANCH"
REPO=$'env:\n  RECIPES_REPO: ${{ github.event_name != \'pull_request\' && github.repository || github.event.pull_request.head.repo.full_name }}'
JOB=$'jobs:\n  a:\n    steps:'
JOB_B=$'  b:\n    steps:'
STOP=$'      - name: Check the fork\n        if: env.RECIPES_REPO == \'\'\n        run: |\n          echo "::error::deleted"\n          exit 1\n'
NO_EXIT=$'      - name: Check the fork\n        if: env.RECIPES_REPO == \'\'\n        run: echo "deleted"'
INSTALL=$'      - name: Install\n        env:'
RUN='        run: ./tsuku install a'

HEAD=$REPO
assert_block "address from this repository's name" "w.yml,line=14$WRONG_ADDRESS" -- \
  "$JOB" "$STOP" "$INSTALL" "$OLD_ADDRESS" "$RUN"
assert_block "address from the pull request's repository" clean -- \
  "$JOB" "$STOP" "$INSTALL" "$ADDRESS" "$RUN" "$JOB_B" "$STOP" "$INSTALL" "$ADDRESS" "$RUN"
assert_block "address with a silent fallback" "$WRONG_ADDRESS" -- "$JOB" "$STOP" "$INSTALL" \
  "$RAW"'${{ github.event.pull_request.head.repo.full_name || github.repository }}'"$BRANCH" "$RUN"
assert_block "address put together in a run block" "$WRONG_ADDRESS" -- "$JOB" "$STOP" \
  '      - run: TSUKU_REGISTRY_URL="https://raw.githubusercontent.com/$GITHUB_REPOSITORY/$GITHUB_HEAD_REF" ./tsuku install a'
assert_block "address in a comment" clean -- "$JOB" "  #$OLD_ADDRESS" "$RUN"
FILE=w.yaml
assert_block "address in a .yaml file" "w.yaml,line=14$WRONG_ADDRESS" -- \
  "$JOB" "$STOP" "$INSTALL" "$OLD_ADDRESS" "$RUN"
FILE=w.yml

echo "The step for a deleted fork"
assert_block "no step" "$NO_STOP" -- "$JOB" "$INSTALL" "$ADDRESS" "$RUN"
assert_block "step only in another job" "$NO_STOP" -- \
  "$JOB" "$STOP" "$INSTALL" "$ADDRESS" "$RUN" "$JOB_B" "$INSTALL" "$ADDRESS" "$RUN"
assert_block "step behind the first use" "$NO_STOP" -- \
  "$JOB" "$INSTALL" "$ADDRESS" "$RUN" "$STOP" "$INSTALL" "$ADDRESS" "$RUN"
assert_block "step that doesn't stop the job" "$NO_STOP" -- \
  "$JOB" "$NO_EXIT" $'      - name: Other\n        run: exit 1' "$INSTALL" "$ADDRESS" "$RUN"

echo "RECIPES_REPO"
HEAD="on: push"
assert_block "not set" "$NO_REPO" -- "$JOB" "$STOP" "$INSTALL" "$ADDRESS" "$RUN"
assert_block "set with a silent fallback" "$WRONG_REPO" "$NO_REPO" -- \
  'env:' '  RECIPES_REPO: ${{ github.event.pull_request.head.repo.full_name || github.repository }}' \
  "$JOB" "$STOP" "$INSTALL" "$ADDRESS" "$RUN"
HEAD=$REPO
assert_block "set again in a step" "$WRONG_REPO" -- \
  "$JOB" "$STOP" "$INSTALL" '          RECIPES_REPO: ${{ github.repository }}' "$ADDRESS" "$RUN"

echo "Names from the pull request in a run block"
HEAD=$JOB
assert_block "branch in a run block" "w.yml,line=6$IN_RUN" -- \
  $'      - run: |\n          echo a\n          echo "${{ github.head_ref }}"'
assert_block "repository in a one-line run" "$IN_RUN" -- \
  '      - run: echo "${{ github.event.pull_request.head.repo.full_name }}"'
assert_block "RECIPES_REPO in a run block" "$IN_RUN" -- '      - run: echo "${{ env.RECIPES_REPO }}"'
assert_block "branch in env" clean -- \
  $'      - run: |\n          echo "$BRANCH"\n        env:\n          BRANCH: ${{ github.head_ref }}'
HEAD=$BLOCK_HEAD

# echo takes a bare -n, -e or -E as an option instead of printing it; a here-string passes
# it on. No pattern matches such a line, so the findings must not depend on it. The check's
# blank-line test still uses echo, which is why one of these at column 0 doesn't end the
# block, as an unindented line otherwise would.
echo "Lines echo reads as options"
assert_block "bare options in a faulty block" "$NO_GROUP" "$NO_COLLECTION" -- \
  -n -e -E '          -n' "$LOOP"
assert_block "bare options in a good block" clean -- \
  -n -e -E '          -n' "$GROUP" "$COLLECT" "$LOOP"

# The test for a `run:` line can't be made to fail from outside: grep needs the newline
# echo writes last. So the form itself is kept out.
echo "The form itself"
piped=$(grep -nE '^[^#]*\|[[:space:]]*grep' "$CHECK")
if [ -z "$piped" ]; then
  report PASS "no test pipes into grep"
else
  report FAIL "no test pipes into grep" "$piped"
fi

echo "ci-patterns-lint self-test: $pass passed, $fail failed, $void void."
[ "$fail" -eq 0 ] && [ "$void" -eq 0 ]
