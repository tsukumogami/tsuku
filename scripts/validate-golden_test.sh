#!/usr/bin/env bash
# Tests for scripts/validate-golden.sh, most of them with --base-recipe: which differences
# between a changed recipe's plan and the stored one pass, and which don't.
#
# Hermetic: the script runs in a small stand-in checkout with a stand-in `tsuku`. A
# "recipe" here is a JSON file with the platforms it supports and the plan it gives.
#
# Usage: scripts/validate-golden_test.sh
# Exit:  0 all cases passed, 1 a case failed, 2 the harness could not run (VOID).
set -uo pipefail

SCRIPTS="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if ! command -v jq > /dev/null; then
  echo "VOID: jq is not installed, so no case could run" >&2
  exit 2
fi
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
FAILED=0

mkdir -p "$T/scripts/lib" "$T/testdata/golden" "$T/recipes/f"
cp "$SCRIPTS/validate-golden.sh" "$T/scripts/"
cp "$SCRIPTS/lib/r2-layout.sh" "$T/scripts/lib/"
echo '{"exclusions":[]}' > "$T/testdata/golden/exclusions.json"
cat > "$T/tsuku" <<'STUB'
#!/usr/bin/env bash
cmd=$1 args=" $* "
while [ $# -gt 0 ]; do
  [ "$1" = --recipe ] && recipe=$2
  [ "$1" = --os ] && os=$2
  [ "$1" = --version ] && version=$2
  shift
done
case "$cmd" in
  info) jq -e '{supported_platforms: .platforms | values}' "$recipe" ;;
  eval)
    # Without this the plan would name runtime dependencies, which no stored one has
    case "$args" in *" --no-runtime-deps "*) ;; *) echo "no --no-runtime-deps" >&2; exit 1 ;; esac
    # What this tsuku writes into every plan now, whatever the recipe
    jq -e --arg os "$os" --arg v "${version:-}" 'select(.without != $os and .without != $os + " " + $v) | .plan | values | . + {generated_at: "now", patchelf: "new address"}' "$recipe" ;;
esac
STUB
chmod +x "$T/tsuku"

LINUX='[{"os":"linux","arch":"amd64"}]'
BOTH='[{"os":"linux","arch":"amd64"},{"os":"darwin","arch":"arm64"}]'
FAMILIES='[{"os":"linux","arch":"amd64","linux_family":"debian"},{"os":"linux","arch":"amd64","linux_family":"suse"}]'
STEP='{"action":"download_file","url":"https://a/1","checksum":"aa","params":{"dest":"x"}}'
COPY='{"action":"install_binaries","params":{"binaries":["foo"]}}'

plan() { local IFS=,; echo "{\"tool\":\"foo\",\"steps\":[$*]}"; }

# run <base recipe> <changed recipe> <stored plan> [<platform of the stored plan>...]
# A platform may have a version in front, as in v2.0.0-linux-amd64.
# Leaves the output in $out, the summary in $summary, the code in $rc.
EXCLUDED='{"exclusions":[]}'
ARGS=()  # more arguments for the script
run() {
  local base=$1 changed=$2 stored=$3 platform
  shift 3
  [ $# -gt 0 ] || set -- linux-amd64
  rm -rf "$T/testdata/golden/plans" "$T/summary"
  mkdir -p "$T/testdata/golden/plans/f/foo"
  for platform in "$@"; do
    [[ "$platform" == v[0-9]* ]] || platform="v1.0.0-$platform"
    echo "$stored" > "$T/testdata/golden/plans/f/foo/$platform.json"
  done
  echo "$EXCLUDED" > "$T/testdata/golden/code-validation-exclusions.json"
  echo "$base" > "$T/base.toml"
  echo "$changed" > "$T/recipes/f/foo.toml"
  local args=()
  [ "$base" = none ] || args=(--base-recipe "$T/base.toml")
  args+=("${ARGS[@]}")
  out=$(GITHUB_TOKEN=stand-in GITHUB_STEP_SUMMARY="$T/summary" SUMMARY_LIMIT="${LIMIT:-900000}" \
    bash "$T/scripts/validate-golden.sh" foo --category registry "${args[@]}" 2>&1)
  rc=$?
  summary=$(cat "$T/summary" 2>/dev/null)
}
recipe() { echo "{\"platforms\":$1,\"plan\":$2}"; }  # recipe <platforms> <plan>
now() { jq -c '. + {patchelf: "new address"}' <<< "$1"; }  # a plan as stored by this tsuku

# check <case> <wanted code> <text wanted in the output> [<text wanted in the summary>...]
check() {
  local name=$1 want=$2 text missing=
  [ "$rc" = "$want" ] || missing="exit $rc, wanted $want"
  [[ "$out" == *"$3"* ]] || missing="$missing; the output lacks: $3"
  shift 3
  for text in "$@"; do [[ "$summary" == *"$text"* ]] || missing="$missing; the summary lacks: $text"; done
  if [ -z "$missing" ]; then
    echo "PASS: $name"
  else
    echo "FAIL: $name: $missing"
    printf '%s\n' "$out" "--- summary" "$summary" | sed 's/^/    /'
    FAILED=1
  fi
}

P=$(plan "$STEP" "$COPY")
WHOLE=$(plan "$STEP" "${COPY/\{\"binaries\"/\{\"install_mode\":\"directory\",\"binaries\"}")

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$WHOLE")" "$(now "$WHOLE")"
check "a plan that fits the stored one passes without a word" 0 "up to date"
[ -z "$summary" ] || { echo "FAIL: ... but the summary has text: $summary"; FAILED=1; }

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$WHOLE")" "$P"
check "a changed plan with the same downloads passes, with both differences apart" 0 "downloads stay the same" \
  "What this change does to the plan (v1.0.0-linux-amd64)" '+        "install_mode": "directory"' \
  "What changed since the plan was stored, not by this change (v1.0.0-linux-amd64)" '+  "patchelf": "new address"'
change=${summary#*What this change does}
change=${change%%What changed since*}
[[ "$change" != *patchelf* ]] || { echo "FAIL: ... but tsuku's own change is shown as the recipe's"; FAILED=1; }

run none "$(recipe "$LINUX" "$WHOLE")" "$P"
check "without a base recipe any difference fails" 1 "MISMATCH"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$P")" "$P"
check "the same plan from both recipes and another stored one passes" 0 "Nothing stops the change" \
  "this change doesn't alter the plan; the stored plan was out of date before it" "patchelf"
[[ "$summary" != *"address had changed"* ]] || { echo "FAIL: ... but it names an address"; FAILED=1; }

NEW=$(plan "${STEP/a\/1/a/2}" "$COPY")
run "$(recipe "$LINUX" "$NEW")" "$(recipe "$LINUX" "$NEW")" "$P"
check "an address that had changed before is named first" 0 "Nothing stops the change" \
  "one"$'\n\n'"- an address had changed before this pull request (\`foo\`): old \`https://a/1\`, new \`https://a/2\`" \
  "this change doesn't alter the plan"

NEW=$(plan "$STEP" "${STEP/a\/1/b/1}" "$COPY")
run "$(recipe "$LINUX" "$NEW")" "$(recipe "$LINUX" "$NEW")" "$P"
check "an address that came in before is named" 0 "Nothing stops the change" \
  "an address was new before this pull request (\`foo\`): \`https://b/1\`"

# with_deps <steps of foo> [<dependency> <its step>]...
with_deps() {
  local steps=$1 deps=
  shift
  while [ $# -gt 0 ]; do deps="$deps${deps:+,}{\"tool\":\"$1\",\"steps\":[$2]}"; shift 2; done
  echo "{\"tool\":\"foo\",\"dependencies\":[$deps],\"steps\":[$steps]}"
}
at() { echo "${STEP/a\/1/$1}"; }  # the step with another address
# moved <case> <stored plan> <plan now> <line wanted>...
moved() {
  local name=$1 stored=$2 plan=$3
  shift 3
  run "$(recipe "$FAMILIES" "$plan")" "$(recipe "$FAMILIES" "$plan")" "$stored" linux-debian-amd64 linux-suse-amd64
  check "$name" 0 "Nothing stops the change"
  if [ "$(grep 'before this pull request' <<< "$summary")" != "$(printf -- '- an address %s\n' "$@")" ]; then
    echo "FAIL: ... but it names other addresses:"
    grep 'before this pull request' <<< "$summary"
    FAILED=1
  fi
}
moved "a new dependency isn't taken for the new address of another one" \
  "$(with_deps "$STEP" patchelf "$(at p/1)")" "$(with_deps "$STEP" glibc "$(at g/1)" patchelf "$(at p/2)")" \
  "had changed before this pull request (\`patchelf\`): old \`https://p/1\`, new \`https://p/2\`" \
  "was new before this pull request (\`glibc\`): \`https://g/1\`"
moved "old and new addresses belong to the same tool, whatever the order" \
  "$(with_deps "$STEP" patchelf "$(at p/1)" zlib "$(at z/1)")" "$(with_deps "$STEP" zlib "$(at z/2)" patchelf "$(at p/2)")" \
  "had changed before this pull request (\`patchelf\`): old \`https://p/1\`, new \`https://p/2\`" \
  "had changed before this pull request (\`zlib\`): old \`https://z/1\`, new \`https://z/2\`"
moved "another dependency in place of one isn't a changed address" \
  "$(with_deps "$STEP" patchelf "$(at p/1)")" "$(with_deps "$STEP" glibc "$(at g/1)")" \
  "was gone before this pull request (\`patchelf\`): \`https://p/1\`" \
  "was new before this pull request (\`glibc\`): \`https://g/1\`"
moved "the first address of a plan is named" "$(plan "$COPY")" "$(plan "$(at c/1)" "$COPY")" \
  "was new before this pull request (\`foo\`): \`https://c/1\`"
moved "the last address of a plan is named" "$(plan "$(at c/1)" "$COPY")" "$(plan "$COPY")" \
  "was gone before this pull request (\`foo\`): \`https://c/1\`"
moved "several changed addresses in one tool aren't paired" \
  "$(plan "$(at c/1)" "$(at d/1)")" "$(plan "$(at d/2)" "$(at c/2)")" \
  "was gone before this pull request (\`foo\`): \`https://c/1\`" \
  "was gone before this pull request (\`foo\`): \`https://d/1\`" \
  "was new before this pull request (\`foo\`): \`https://d/2\`" \
  "was new before this pull request (\`foo\`): \`https://c/2\`"

# replaced <what> <stored step> <step in main's recipe> <step in the changed one> <address> <old> <new>
replaced() {
  run "$(recipe "$LINUX" "$(plan "$3")")" "$(recipe "$LINUX" "$(plan "$4")")" "$(plan "$2")"
  check "the stored address with another checksum fails: $1" 1 "look at that first" \
    "\`$5\` has another checksum than in the stored plan. Stored: \`$6\`, now: \`$7\`"
}
replaced "both recipes agree" "$STEP" "${STEP/aa/bb}" "${STEP/aa/bb}" https://a/1 aa bb
replaced "the change brings it" "$STEP" "$STEP" "${STEP/aa/bb}" https://a/1 aa bb
replaced "the recipes differ otherwise" "$STEP" "${STEP/aa/bb}" "${STEP/aa/bb},$COPY" https://a/1 aa bb
replaced "as parameters" '{"action":"get","params":{"url":"https://a/1","checksum":"aa"}}' \
  '{"action":"get","params":{"url":"https://a/1","checksum":"bb"}}' \
  '{"action":"get","params":{"url":"https://a/1","checksum":"bb"}}' https://a/1 aa bb
replaced "address and checksum apart" '{"action":"get","checksum":"aa","params":{"url":"https://a/1"}}' \
  '{"action":"get","checksum":"bb","params":{"url":"https://a/1"}}' \
  '{"action":"get","checksum":"bb","params":{"url":"https://a/1"}}' https://a/1 aa bb
replaced "a patch" '{"action":"apply_patch","params":{"url":"https://a/p","sha256":"aa"}}' \
  '{"action":"apply_patch","params":{"url":"https://a/p","sha256":"bb"}}' \
  '{"action":"apply_patch","params":{"url":"https://a/p","sha256":"bb"}}' https://a/p aa bb
replaced "a key" '{"action":"apt_repo","params":{"key_url":"https://a/k","key_sha256":"aa"}}' \
  '{"action":"apt_repo","params":{"key_url":"https://a/k","key_sha256":"bb"}}' \
  '{"action":"apt_repo","params":{"key_url":"https://a/k","key_sha256":"bb"}}' https://a/k aa bb

FALLBACK='{"action":"get","checksum":"aa","params":{"url":"https://a/1","fallback_urls":["https://b/1"]}}'
SWAPPED='{"action":"get","checksum":"bb","params":{"url":"https://b/1","fallback_urls":["https://a/1"]}}'
replaced "main and fallback address swapped" "$FALLBACK" "$SWAPPED" "$SWAPPED" https://b/1 aa bb

PATCH='{"action":"apply_patch","params":{"url":"https://a/p","sha256":"aa"}}'
BARE='{"action":"apply_patch","params":{"url":"https://a/p"}}'
run "$(recipe "$LINUX" "$(plan "$BARE")")" "$(recipe "$LINUX" "$(plan "$BARE")")" "$(plan "$PATCH")"
check "a checksum that both recipes lack is named" 0 "Nothing stops the change" \
  "\`https://a/p\` has a checksum in the stored plan and none now"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$P")" "$(plan "$STEP" "${STEP/aa/bb}" "$COPY")"
check "one of two stored checksums for an address passes" 0 "Nothing stops the change"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$P")" "$(plan "${STEP/aa/sha256:AA}" "$COPY")"
check "the same checksum written differently passes" 0 "Nothing stops the change"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" null)" "$P"
check "no plan from the changed recipe fails" 1 "could not generate plan" "the changed recipe gives no plan"

run "$(recipe "$LINUX" null)" "$(recipe "$LINUX" "$WHOLE")" "$P"
check "no plan from main's recipe fails" 1 "no plan to compare with" "How the plan differs from the stored one"

# differs <what> <step in main's recipe> <step in the changed one>
differs() {
  run "$(recipe "$LINUX" "$(plan "$2" "$COPY")")" "$(recipe "$LINUX" "$(plan "$3" "$COPY")")" "$P"
  check "another $1 fails" 1 "alters what is downloaded" "What this change does to the plan"
}
differs address "$STEP" "${STEP/a\/1/a/2}"
differs checksum "$STEP" "${STEP/aa/bb}"
differs "second download" "$STEP" "$STEP,${STEP/a\/1/a/2}"
differs "lock file" '{"action":"npm_exec","params":{"package":"p","package_lock":"one"}}' \
  '{"action":"npm_exec","params":{"package":"p","package_lock":"two"}}'
differs "package from a package manager" '{"action":"apk_install","params":{"packages":["a"]}}' \
  '{"action":"apk_install","params":{"packages":["a","b"]}}'
differs "address in a command" '{"action":"run_command","params":{"command":"curl https://a/1"}}' \
  '{"action":"run_command","params":{"command":"curl https://a/2"}}'

# Every field that names or pins a download, as a parameter of a step
for key in url fallback_urls mirror checksum sha256 checksum_url signature_url signature_key_url \
  signature_key_fingerprint key_url key_sha256 ppa repo tap package packages version distribution \
  module install_module crate gem go_sum lock_data lock_checksum requirements locked_requirements \
  cpanfile package_lock flake_ref locks; do
  differs "$key" "{\"action\":\"get\",\"params\":{\"$key\":\"one\"}}" "{\"action\":\"get\",\"params\":{\"$key\":\"two\"}}"
done
differs "way to install the same package" '{"action":"brew_install","params":{"packages":["a"]}}' \
  '{"action":"brew_cask","params":{"packages":["a"]}}'
differs "checksum beside an address in a command" \
  '{"action":"run_command","params":{"command":"curl https://a/1; echo aa | sha256sum -c"}}' \
  '{"action":"run_command","params":{"command":"curl https://a/1; echo bb | sha256sum -c"}}'
differs "address in a list" '{"action":"cmake_build","params":{"cmake_args":["-DX=https://a/1"]}}' \
  '{"action":"cmake_build","params":{"cmake_args":["-DX=https://a/2"]}}'

ODD='{"action":"get","params":"text"}'
run "$(recipe "$LINUX" "$(plan "$ODD")")" "$(recipe "$LINUX" "$(plan "$ODD" "$COPY")")" "$P"
check "plans whose downloads can't be read fail" 1 "couldn't tell what the two plans download"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$(plan "$STEP" "$STEP" "$COPY")")" "$P"
check "the same download twice passes" 0 "downloads stay the same"

DEP="{\"tool\":\"foo\",\"dependencies\":[{\"tool\":\"bar\",\"steps\":[${STEP/a\/1/bar/1}]}],\"steps\":[$STEP,$COPY]}"
run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$DEP")" "$P"
check "a new dependency fails, since it's a new download" 1 "alters what is downloaded"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$(plan "$COPY" "$STEP")")" "$P"
check "the same downloads in another order pass" 0 "downloads stay the same"

run "$(recipe "$BOTH" "$P")" "$(recipe "$LINUX" "$P")" "$(now "$P")" linux-amd64 darwin-arm64
check "dropping a platform with a stored plan fails" 1 "drops this platform" "\`v1.0.0-darwin-arm64\`"

run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$P")" "$(now "$P")" linux-amd64 darwin-arm64
check "a stored plan of a platform main's recipe doesn't have is only named" 0 "Nothing stops the change" \
  "\`v1.0.0-darwin-arm64\`: not compared"

run "$(recipe "$LINUX" "$P")" "$(recipe "$BOTH" "$P")" "$(now "$P")"
check "a platform the change adds passes, with its downloads in the note" 0 "Nothing stops the change" \
  "\`v1.0.0-darwin-arm64\`: not compared, the change adds this platform" \
  "What the added platform downloads (v1.0.0-darwin-arm64)" '"checksum":"aa"' '"url":"https://a/1"'

run "$(recipe "$LINUX" "$P")" "{\"without\":\"darwin\",\"platforms\":$BOTH,\"plan\":$P}" "$(now "$P")"
check "a platform the change adds fails without a plan" 1 "gives no plan for it" \
  "failed: \`darwin-arm64\`: the change adds this platform"

run "$(recipe "$LINUX" "$P")" "{\"without\":\"darwin 1.0.0\",\"platforms\":$BOTH,\"plan\":$P}" "$(now "$P")" \
  v1.0.0-linux-amd64 v2.0.0-linux-amd64
check "a platform the change adds needs a plan for one stored version only" 0 "Nothing stops the change" \
  "\`v1.0.0-darwin-arm64\`: the change adds this platform, and the recipe gives no plan for this version" \
  "What the added platform downloads (v2.0.0-darwin-arm64)"

ODDS=$(plan "$ODD")
run "$(recipe "$LINUX" "$ODDS")" "$(recipe "$BOTH" "$ODDS")" "$(now "$ODDS")"
check "an added platform whose downloads can't be read fails" 1 "couldn't tell what the added platform downloads"
[[ "$out" != *"gives no plan"* ]] || { echo "FAIL: ... but it says there's no plan"; FAILED=1; }

echo '{"exclusions":[{"recipe":"foo","platform":{"os":"darwin","arch":"arm64"}}]}' > "$T/testdata/golden/exclusions.json"
run "$(recipe "$LINUX" "$P")" "{\"without\":\"darwin\",\"platforms\":$BOTH,\"plan\":$P}" "$(now "$P")"
check "an added platform on the list of excluded ones isn't tried" 0 "up to date"

run "$(recipe "$BOTH" "$P")" "{\"without\":\"darwin\",\"platforms\":$BOTH,\"plan\":$P}" "$(now "$P")"
check "an excluded platform without a stored plan isn't planned" 0 "up to date"
run none "$(recipe "$BOTH" "$P")" "$(now "$P")"
check "... nor compared when there is a plan for it" 0 "up to date"
run none "$(recipe "$BOTH" "$WHOLE")" "$(now "$P")"
check "... and the other platforms are still compared" 1 "MISMATCH"
run none "$(recipe "$BOTH" "$P")" "$P" linux-amd64 darwin-arm64
check "an excluded platform with a stored plan is compared" 1 "MISMATCH: $T/testdata/golden/plans/f/foo/v1.0.0-darwin-arm64.json"

FIRST='[{"os":"darwin","arch":"arm64"},{"os":"linux","arch":"amd64"}]'
run none "$(recipe "$FIRST" "$WHOLE")" "$(now "$P")" v1.0.0-linux-amd64 v2.0.0-linux-amd64
check "the platforms after an excluded one are compared" 1 "v1.0.0-linux-amd64.json"
[[ "$out" == *"MISMATCH: "*"v2.0.0-linux-amd64.json"* ]] || { echo "FAIL: ... but the second version isn't"; FAILED=1; }

ARGS=(--os darwin)
run none "$(recipe "$BOTH" "$P")" "$(now "$P")"
check "nothing but excluded platforms isn't a pass" 3 "NOT COMPARED"
ARGS=()

# The stored plans from R2, with a stand-in aws that fails for the platform $LOST
mkdir -p "$T/bin"
cat > "$T/bin/aws" <<'STUB'
#!/usr/bin/env bash
if [ "$1" = s3api ]; then
  echo plans/f/foo/v1.0.0/linux-amd64.json plans/f/foo/v1.0.0/darwin-arm64.json
elif [[ "$3" != *"$LOST.json" ]]; then
  cp "$STORED" "$4"
else
  exit 1
fi
STUB
chmod +x "$T/bin/aws"
from_r2() {  # from_r2 <platform whose download fails>
  now "$P" > "$T/stored.json"
  PATH="$T/bin:$PATH" STORED="$T/stored.json" LOST=$1 TSUKU_GOLDEN_SOURCE=r2 \
    R2_BUCKET_URL=x R2_ACCESS_KEY_ID=x R2_SECRET_ACCESS_KEY=x run none "$(recipe "$BOTH" "$P")" "$P"
}
from_r2 none
check "stored plans from R2 are compared" 0 "up to date"
from_r2 darwin-arm64
check "a failed download of an excluded platform's plan isn't a pass" 2 "Failed to download plans/f/foo/v1.0.0/darwin-arm64.json"
echo '{"exclusions":[]}' > "$T/testdata/golden/exclusions.json"

run "$(recipe null "$P")" "$(recipe "$BOTH" "$P")" "$(now "$P")"
check "a missing stored plan fails when main's recipe can't be read" 1 "Missing golden files"

run "$(recipe "$BOTH" "$P")" "$(recipe "$BOTH" "$P")" "$(now "$P")"
check "a platform main's recipe has without a stored plan fails" 1 "Missing golden files"

run "$(recipe "$FAMILIES" "$P")" "$(recipe "${FAMILIES%%,\{\"os*}]" "$P")" "$(now "$P")" linux-debian-amd64 linux-suse-amd64
check "dropping one Linux family fails" 1 "drops this platform" "\`v1.0.0-linux-suse-amd64\`"

run "$(recipe null "$P")" "$(recipe "$LINUX" "$P")" "$(now "$P")" linux-amd64 darwin-arm64
check "a dropped platform fails when main's recipe can't be read" 1 "couldn't be read to compare"

run "$(recipe "$FAMILIES" "$P")" "$(recipe "$FAMILIES" "$WHOLE")" "$P" linux-debian-amd64 linux-suse-amd64
check "the same difference in two plans is shown once" 0 "downloads stay the same" \
  "What this change does to the plan (v1.0.0-linux-debian-amd64 v1.0.0-linux-suse-amd64)"
[ "$(grep -c 'install_mode' <<< "$summary")" = 1 ] || { echo "FAIL: ... but it's there more than once"; FAILED=1; }

LIMIT=400 run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$WHOLE")" "$P"
check "a summary without room says so, and the log has everything" 0 'install_mode' "more in the job's log"

EXCLUDED='{"exclusions":[{"recipe":"foo","issue":"#1","reason":"wanted"}]}'
run "$(recipe "$LINUX" "$(plan "${STEP/aa/bb}")")" "$(recipe "$LINUX" "$(plan "${STEP/aa/bb}")")" "$P"
check "an entry in the exclusions list allows a replaced file" 0 "SKIPPED"
run "$(recipe "$LINUX" "$P")" "$(recipe "$LINUX" "$(plan "${STEP/aa/bb}")")" "$P"
check "an entry in the exclusions list skips the comparison" 0 "SKIPPED"

if [ "$FAILED" -ne 0 ]; then
  echo "Some cases failed" >&2
  exit 1
fi
echo "All cases passed"
