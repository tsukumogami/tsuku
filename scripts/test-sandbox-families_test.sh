#!/usr/bin/env bash
# Tests for the cleanup in scripts/test-sandbox-families.sh.
#
# After a failed family the script lists leftover containers with `podman ps` and
# removes them with `podman rm`. A helper that either call leaves behind must not hold
# the script up: every family still runs and is reported, and the output closes.
#
# Hermetic: `podman` and `tsuku` are stand-ins. The script's output is read through a
# pipe, as a CI runner does, since a pipe stays open as long as any process holds it.
#
# Usage: scripts/test-sandbox-families_test.sh
# Exit:  0 all cases passed, 1 a case failed.
set -uo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/test-sandbox-families.sh"
LIMIT=10   # Seconds a case may take. With nothing holding the output it takes under one.
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
FAILED=0

mkdir "$T/bin"
cat > "$T/bin/podman" <<'STUB'
#!/usr/bin/env bash
# A helper that outlives this call and keeps its output open.
leave_helper() { sleep 60 & echo $! >> helpers; }
case "$1" in
  build) cat > /dev/null; [ "$FAMILY" = rhel ] || exit 7 ;;
  ps) echo "container-1"; if [ "$CASE" = ps ]; then leave_helper; fi ;;
  rm) echo "$*" >> removed; if [ "$CASE" = rm ]; then leave_helper; fi ;;
esac
STUB
cat > "$T/tsuku" <<'STUB'
#!/usr/bin/env bash
case "$1" in
  eval) echo "${*: -2:1}" ;;   # the plan is just the family's name
  install)
    FAMILY=$(cat plan.json)
    export FAMILY
    echo "FROM base" | podman build -t image -f - . && podman run image ;;
esac
STUB
chmod +x "$T/bin/podman" "$T/tsuku"
export PATH="$T/bin:$PATH" CASE

cat > "$T/want" <<'EOF'
::group::Sandbox tool on debian
::error::Sandbox tool on debian failed in the image build with exit 7
::group::Sandbox tool on rhel
::group::Sandbox tool on arch
::error::Sandbox tool on arch failed in the image build with exit 7
::error::Failed families: debian arch
exit 1
EOF

for CASE in ps rm; do
  name="podman $CASE leaves a helper behind"
  mkdir "$T/$CASE"
  cd "$T/$CASE" || exit 1
  cp "$T/tsuku" .
  touch helpers removed
  {
    timeout --kill-after=1 $((LIMIT + 5)) "$SCRIPT" tool debian rhel arch &
    echo $! > pid
    wait $!
    echo $? > code
  } 2>&1 | cat > log &
  reader=$!
  for ((i = 0; i < LIMIT * 10; i++)); do
    kill -0 "$reader" 2> /dev/null || break
    sleep 0.1
  done
  problem=""
  if kill -0 "$reader" 2> /dev/null; then
    problem="the script's output was still open after ${LIMIT}s"
  else
    { grep -E '^::(group|error)::' log; echo "exit $(cat code)"; } > got
    # Without a live helper and a removal for each failed family, the case shows nothing.
    if ! diff "$T/want" got > changes; then
      problem="the families or the exit code are not as expected (< expected, > got)"
    elif [ "$(grep -c 'container-1' removed)" -ne 2 ]; then
      problem="the leftover container was not removed after each failed family"
    elif ! xargs kill -0 < helpers 2> /dev/null; then
      problem="the stand-in left no helper running, so the case shows nothing"
    fi
  fi
  # The script first, so that it can't go on once its helper is gone.
  kill "$(cat pid)" 2> /dev/null
  xargs -r kill < helpers 2> /dev/null
  kill "$reader" 2> /dev/null
  wait "$reader" 2> /dev/null
  if [ -z "$problem" ]; then
    echo "ok   $name"
  else
    echo "::error::$name: $problem"
    [ ! -s changes ] || cat changes
    sed 's/^/  | /; s/::/: :/g' log
    FAILED=1
  fi
done
exit "$FAILED"
