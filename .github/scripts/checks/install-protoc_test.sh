#!/usr/bin/env bash
set -uo pipefail

# Runs the "Install protobuf compiler" step of the workflows in WORKFLOWS, as each file has
# it, for every kind of runner (#2878). On an Intel Mac the step must not use Homebrew,
# which has no Intel bottles for new versions and compiles protobuf and cmake instead.
#
# Nothing here reaches the network. curl, brew, sudo, sleep, uname and cmake are stubs, and the
# step's PATH holds only those and links to the few tools it needs, so a missing stub can't
# fall through to the real command. sleep's stub records the pauses instead of taking them.
# The real download, and the real binary on macOS, are shown only by a run of the workflows.

REPO_ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
SCRIPT="$REPO_ROOT/tsuku-llm/ci/install-protoc.sh"
WORKFLOWS="llm-build release"
STUBS="curl brew sudo sleep uname cmake"

pass=0; fail=0
report() {  # report <PASS|FAIL> <name> [detail]
  case "$1" in
    PASS) pass=$((pass + 1)); echo "  [PASS] $2" ;;
    FAIL) fail=$((fail + 1)); echo "  [FAIL] $2${3:+ -- $3}" >&2 ;;
  esac
}
same() {  # same <name> <wanted> <actual>
  if [ "$2" = "$3" ]; then report PASS "$1"; else report FAIL "$1" "wanted '$2', got '$3'"; fi
}
has() {  # has <name> <text> <substring>
  if grep -Fq -- "$3" <<< "$2"; then report PASS "$1"; else report FAIL "$1" "no '$3' in: $2"; fi
}

T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
mkdir -p "$T/stubs" "$T/tools"

for tool in bash env mktemp mkdir cat cp shasum unzip perl; do
  real=$(command -v "$tool") || { echo "this test needs $tool" >&2; exit 2; }
  ln -s "$real" "$T/tools/$tool"
done

# Answers one line of $CASE/answers per call: `ok <file>` delivers the file, a number is an
# HTTP error as `curl --fail` reports it, and 000 is curl's own time limit. The last line
# repeats.
cat > "$T/stubs/curl" <<'STUB'
#!/usr/bin/env bash
echo "$*" >> "$CASE/curl.calls"
n=0
while read -r _; do n=$((n + 1)); done < "$CASE/curl.calls"
i=0; answer=""
while read -r line; do
  i=$((i + 1)); answer="$line"
  [ "$i" -eq "$n" ] && break
done < "$CASE/answers"
out=""
while [ $# -gt 0 ]; do
  [ "$1" = "--output" ] && out="$2"
  shift
done
case "$answer" in
  "ok "*) cp "${answer#ok }" "$out"; printf 200 ;;
  000) printf 000; echo "curl: (28) Operation timed out" >&2; exit 28 ;;
  *) printf '%s' "$answer"; echo "curl: (22) The requested URL returned error: $answer" >&2; exit 22 ;;
esac
STUB
cat > "$T/stubs/brew" <<'STUB'
#!/usr/bin/env bash
echo "brew $*" >> "$CASE/installs"
STUB
cat > "$T/stubs/sudo" <<'STUB'
#!/usr/bin/env bash
echo "sudo $*" >> "$CASE/installs"
STUB
cat > "$T/stubs/sleep" <<'STUB'
#!/usr/bin/env bash
echo "$1" >> "$CASE/pauses"
STUB
cat > "$T/stubs/uname" <<'STUB'
#!/usr/bin/env bash
case "$1" in -s) echo "${SYSTEM%-*}" ;; -m) echo "${SYSTEM#*-}" ;; esac
STUB
cat > "$T/stubs/cmake" <<'STUB'
#!/usr/bin/env bash
echo "cmake version 0.0"
STUB
for stub in $STUBS; do chmod +x "$T/stubs/$stub"; done
# The same stubs but for cmake, as on a runner image that no longer brings it.
mkdir "$T/stubs-without-cmake"
for stub in $STUBS; do
  [ "$stub" = "cmake" ] || cp "$T/stubs/$stub" "$T/stubs-without-cmake/"
done

# A package laid out like protobuf's. Its protoc leaves a mark when it is run.
python3 -I - "$T/package.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    info = zipfile.ZipInfo("bin/protoc")
    info.create_system = 3
    info.external_attr = 0o100755 << 16
    z.writestr(info, '#!/usr/bin/env bash\necho ran >> "$CASE/ran"\necho "libprotoc 0.0"\n')
    z.writestr("include/google/protobuf/any.proto", 'syntax = "proto3";\n')
PY
echo "not the package" > "$T/wrong.zip"
PACKAGE_SUM=$(shasum -a 256 "$T/package.zip"); PACKAGE_SUM="${PACKAGE_SUM%% *}"
WRONG_SUM=$(shasum -a 256 "$T/wrong.zip"); WRONG_SUM="${WRONG_SUM%% *}"

# The checkout each step runs in. `real` has the script as it is. In `fitted` its pinned sum
# is the stand-in package's, since no stand-in can have the real one.
mkdir -p "$T/real/tsuku-llm/ci" "$T/fitted/tsuku-llm/ci"
PINNED=""
if [ -f "$SCRIPT" ]; then
  cp "$SCRIPT" "$T/real/tsuku-llm/ci/"
  PINNED=$(sed -n 's/^SHA256="\([0-9a-f]\{64\}\)"$/\1/p' "$SCRIPT")
  sed "s/^SHA256=.*/SHA256=\"$PACKAGE_SUM\"/" "$SCRIPT" > "$T/fitted/tsuku-llm/ci/install-protoc.sh"
  chmod +x "$T/fitted/tsuku-llm/ci/install-protoc.sh"
fi

for wf in $WORKFLOWS; do
  python3 - "$REPO_ROOT/.github/workflows/$wf.yml" > "$T/$wf.sh" <<'PY' || exit 2
import sys, yaml
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["build-llm"]["steps"]
found = [s["run"] for s in steps if s.get("name") == "Install protobuf compiler"]
if len(found) != 1:
    sys.exit(f"{sys.argv[1]}: {len(found)} steps named 'Install protobuf compiler' in build-llm")
print(found[0])
PY
done

# run_step <workflow> <checkout> <system> <answer>...: runs the step as Actions does, with
# `bash -e`. Sets CASE (its folder), GOT (exit status) and OUT (output). With WITHOUT=cmake
# in front, the runner has no cmake; every other stub must still be there.
cases=0
run_step() {
  local wf="$1" checkout="$2" system="$3" stubs="$T/stubs${WITHOUT:+-without-$WITHOUT}" stub wanted; shift 3
  for stub in $STUBS; do
    wanted="$stubs/$stub"
    [ "$stub" = "${WITHOUT:-}" ] && wanted=""
    if [ "$(PATH="$stubs:$T/tools" command -v "$stub")" != "$wanted" ]; then
      echo "the stub for $stub is missing; not running the step" >&2
      exit 2
    fi
  done
  cases=$((cases + 1))
  CASE="$T/case-$cases"
  mkdir -p "$CASE/tmp"
  : > "$CASE/installs"; : > "$CASE/pauses"; : > "$CASE/github_path"; : > "$CASE/curl.calls"
  printf '%s\n' "$@" > "$CASE/answers"
  GOT=0
  OUT=$(cd "$T/$checkout" && env -i PATH="$stubs:$T/tools" SYSTEM="$system" \
    CASE="$CASE" RUNNER_TEMP="$CASE/tmp" GITHUB_PATH="$CASE/github_path" \
    bash -e "$T/$wf.sh" 2>&1) || GOT=$?
}
calls() { local n=0; while read -r _; do n=$((n + 1)); done < "$CASE/curl.calls"; echo "$n"; }
# Nothing from the package was run, and the job's PATH is as it was.
untouched() {
  if [ -e "$CASE/ran" ] || [ -s "$CASE/github_path" ]; then
    report FAIL "$1" "the package was used"
  else
    report PASS "$1"
  fi
}

echo "Each platform's compiler:"
for wf in $WORKFLOWS; do
  # A step that picks the platform itself, by $OSTYPE say, wouldn't see the uname stub.
  same "$wf.yml: the step is the shared script and nothing else" \
    "tsuku-llm/ci/install-protoc.sh" "$(cat "$T/$wf.sh")"

  run_step "$wf" fitted Darwin-x86_64 "ok $T/package.zip"
  if grep -q '^brew' "$CASE/installs"; then
    report FAIL "$wf.yml, Intel Mac: no Homebrew" \
      "it runs '$(cat "$CASE/installs")', and Homebrew has only formulae that would build from source there"
  else
    report PASS "$wf.yml, Intel Mac: no Homebrew"
  fi
  same "$wf.yml, Intel Mac: the step passes" 0 "$GOT"
  added=$(cat "$CASE/github_path")
  if [ -n "$added" ] && [ -x "$added/protoc" ] && [ -f "$added/../include/google/protobuf/any.proto" ]; then
    report PASS "$wf.yml, Intel Mac: protoc is on the job's PATH, with its include folder"
  else
    report FAIL "$wf.yml, Intel Mac: protoc is on the job's PATH, with its include folder" "added '$added'"
  fi

  has "$wf.yml, Intel Mac: the log shows the image's cmake" "$OUT" "cmake version 0.0"

  run_step "$wf" real Darwin-arm64 "404"
  same "$wf.yml, Apple silicon: Homebrew, as before" "0 brew install protobuf" "$GOT $(cat "$CASE/installs")"
  run_step "$wf" real Linux-x86_64 "404"
  same "$wf.yml, Linux: apt, as before" \
    "0 sudo apt-get update"$'\n'"sudo apt-get install -y protobuf-compiler" "$GOT $(cat "$CASE/installs")"
done

echo "Downloads that fail:"
run_step llm-build fitted Darwin-x86_64 503 503 "ok $T/package.zip"
same "503 twice, then the file: passes" 0 "$GOT"
same "503 twice, then the file: pauses" "10 20" "$(tr '\n' ' ' < "$CASE/pauses" | sed 's/ $//')"
if [ "$(grep -c -e '--max-time 60 ' "$CASE/curl.calls")" = "3" ]; then
  report PASS "each attempt has a time limit"
else
  report FAIL "each attempt has a time limit" "$(cat "$CASE/curl.calls")"
fi

run_step llm-build real Darwin-x86_64 503
same "always 503: ends the job" 1 "$GOT"
same "always 503: five attempts" 5 "$(calls)"
same "always 503: pauses" "10 20 40 80" "$(tr '\n' ' ' < "$CASE/pauses" | sed 's/ $//')"
has "always 503: says so" "$OUT" "::error::Could not download https://github.com/protocolbuffers/protobuf/releases/download/"
has "always 503: names the answer" "$OUT" "after 5 attempts (last: curl exit 22, HTTP 503)"

run_step llm-build real Darwin-x86_64 404
same "404: ends the job at the first attempt" "1 1" "$GOT $(calls)"
has "404: says so" "$OUT" "::error::Could not download https://github.com/protocolbuffers/protobuf/releases/download/"
has "404: names the answer" "$OUT" "-osx-x86_64.zip: HTTP 404."

run_step llm-build real Darwin-x86_64 403
same "403: ends the job at the first attempt" "1 1" "$GOT $(calls)"

run_step llm-build fitted Darwin-x86_64 429 408 000 "ok $T/package.zip"
same "429, 408 and a timeout are tried again" "0 4" "$GOT $(calls)"

echo "Wrong checksums:"
run_step llm-build real Darwin-x86_64 "ok $T/wrong.zip"
same "wrong file: ends the job after a second download" "1 2" "$GOT $(calls)"
has "wrong file: names the file and both sums" "$OUT" "-osx-x86_64.zip has the wrong SHA-256: expected $PINNED, got $WRONG_SUM"
untouched "wrong file: nothing from it is used"

# A sound package that isn't the pinned one: only the sum can stop it.
run_step llm-build real Darwin-x86_64 "ok $T/package.zip"
same "another package: ends the job" 1 "$GOT"
untouched "another package: nothing from it is run"

run_step llm-build fitted Darwin-x86_64 "ok $T/wrong.zip" "ok $T/package.zip"
same "wrong file once, then the right one: passes" "0 2" "$GOT $(calls)"

echo "No cmake on the runner:"
WITHOUT=cmake run_step llm-build fitted Darwin-x86_64 "ok $T/package.zip"
same "Intel Mac without cmake: ends the job" 1 "$GOT"
has "Intel Mac without cmake: says so" "$OUT" "::error::cmake is missing from the runner image, and llama.cpp needs it"
same "Intel Mac without cmake: nothing is added to the job's PATH" "" "$(cat "$CASE/github_path")"

echo "The guard:"
rm "$T/stubs/curl" "$T/stubs-without-cmake/curl"
guard=$( (run_step llm-build real Darwin-x86_64 503; echo "the step ran") 2>&1 )
same "without the curl stub the step isn't run" "the stub for curl is missing; not running the step" "$guard"
guard=$( (WITHOUT=cmake run_step llm-build real Darwin-x86_64 503; echo "the step ran") 2>&1 )
same "without cmake, the curl stub is still required" "the stub for curl is missing; not running the step" "$guard"

echo
echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
