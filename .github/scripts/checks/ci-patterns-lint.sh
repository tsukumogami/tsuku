#!/usr/bin/env bash
set -euo pipefail

# Checks workflow files for CI anti-patterns that the consolidation patterns
# are designed to prevent. See docs/ci-patterns.md for the standard patterns.
#
# What this checks:
#   1. Any for/while loop that runs tsuku install should have ::group:: markers
#   2. Such loops should collect failures (FAILED+=, file-based, or equivalent)
#   3. A workflow that runs tsuku validate should point it at the checkout's recipes. This
#      looks at the file as a whole, not at each step, and finds only the plain command in
#      a .yml file, not a script that runs it.
#   4. An address of recipes on GitHub should name the repository a pull request comes from,
#      which is a fork's for a pull request from a fork (#3061). RECIPES_REPO holds it, and
#      is empty when the fork was deleted, so each job that uses the address first has a step
#      that stops it then.
#   5. The names a pull request's author chooses for branch and repository should not be
#      written into a run block, where the shell would read them as code.
#
# What this intentionally ignores:
#   - Loops that don't run tsuku install (validation, file processing, etc.)
#   - Loops inside docker run commands (container manages its own output)
#   - strategy.matrix usage (legitimate for genuinely different runner types)
#   - Loops in non-workflow scripts (only scans .github/workflows/*.yml)
#
# The heuristic is deliberately narrow: it only fires on loops that directly
# contain a tsuku install command. Other loops have their own error handling
# conventions and aren't test serialization.
#
# Every match reads a file or a here-string, never `echo "$x" | grep -q`. grep -q stops at its first
# match, a writer still going then dies of SIGPIPE, and pipefail reports the match as a
# miss (#2803).

WORKFLOW_DIR=".github/workflows"
FAILED=0

if [ ! -d "$WORKFLOW_DIR" ]; then
  echo "::error::Workflow directory not found: $WORKFLOW_DIR"
  exit 2
fi

# Extract multi-line run: blocks from workflow files and check them.
check_loops_have_groups() {
  local file="$1"
  local in_run_block=0
  local run_indent=0
  local run_block=""
  local run_start_line=0
  local line_num=0

  while IFS= read -r line; do
    line_num=$((line_num + 1))

    # Detect start of a run: | block
    if grep -qE '^\s+run:\s*\|' <<< "$line"; then
      in_run_block=1
      run_indent=$(echo "$line" | sed 's/[^ ].*//' | wc -c)
      run_block=""
      run_start_line=$line_num
      continue
    fi

    if [ "$in_run_block" -eq 1 ]; then
      local stripped_len
      stripped_len=$(echo "$line" | sed 's/[^ ].*//' | wc -c)

      if [ -z "$(echo "$line" | tr -d '[:space:]')" ] || [ "$stripped_len" -gt "$run_indent" ]; then
        run_block="${run_block}${line}"$'\n'
      else
        if [ -n "$run_block" ]; then
          check_run_block "$file" "$run_start_line" "$run_block"
        fi
        in_run_block=0
        run_block=""
      fi
    fi
  done < "$file"

  # Check final block if file ends inside a run: block
  if [ "$in_run_block" -eq 1 ] && [ -n "$run_block" ]; then
    check_run_block "$file" "$run_start_line" "$run_block"
  fi
}

check_run_block() {
  local file="$1"
  local start_line="$2"
  local block="$3"

  # Does this block contain a for or while loop?
  if ! grep -qE '^\s*(for |while )' <<< "$block"; then
    return
  fi

  # Only flag loops that directly run tsuku install -- the specific pattern
  # that should use the consolidation approach.
  if ! grep -qE '\./tsuku install|tsuku install' <<< "$block"; then
    return
  fi

  # Skip blocks where tsuku install runs inside docker run -- the container
  # manages its own output and failure reporting.
  if grep -qE 'docker run' <<< "$block"; then
    return
  fi

  # Check 1: Loop should have ::group:: markers
  if ! grep -q '::group::' <<< "$block"; then
    echo "::error file=${file},line=${start_line}::Loop with 'tsuku install' lacks ::group::/::endgroup:: markers. See docs/ci-patterns.md"
    FAILED=1
  fi

  # Check 2: Loop should have failure collection.
  # Accept multiple patterns:
  #   - Bash array:  FAILED+=
  #   - File-based:  >> "$FAIL_FILE"  or  >> /tmp/fail
  #   - String:      FAILED="$FAILED
  local has_failure_collection=0
  if grep -qEi '(FAILED|FAILURES|FAIL)\+=' <<< "$block"; then
    has_failure_collection=1
  elif grep -qE '>>\s*"\$FAIL' <<< "$block"; then
    has_failure_collection=1
  elif grep -qE '>>\s*/tmp/fail' <<< "$block"; then
    has_failure_collection=1
  elif grep -qE '>>\s*"\$\{' <<< "$block"; then
    # >> "${runner.temp}/failed-..." pattern
    has_failure_collection=1
  fi

  if [ "$has_failure_collection" -eq 0 ]; then
    echo "::error file=${file},line=${start_line}::Loop with 'tsuku install' lacks failure collection (FAILED+= or file-based). See docs/ci-patterns.md"
    FAILED=1
  fi
}

# Without a registry address, tsuku validate looks up dependencies in main's recipes over
# the network.
check_validate_reads_checkout() {
  local file="$1"
  if grep -qE '^[^#]*tsuku validate ' "$file" &&
    ! grep -qE '^\s+TSUKU_REGISTRY_URL: \$\{\{ github\.workspace \}\}$' "$file"; then
    echo "::error file=${file}::'tsuku validate' needs 'TSUKU_REGISTRY_URL: \${{ github.workspace }}' in the step's env"
    FAILED=1
  fi
}

# Reads the lines by their indentation, not as YAML: `env:` and `jobs:` at the margin, jobs
# two spaces in, and a run block for as long as its lines are indented deeper than `run:`.
RECIPES_REPO_LINE="  RECIPES_REPO: \${{ github.event_name != 'pull_request' && github.repository || github.event.pull_request.head.repo.full_name }}"
RECIPES_ADDRESS="https://raw.githubusercontent.com/\${{ env.RECIPES_REPO }}/\${{ github.head_ref || github.ref_name }}"

check_recipe_address() {
  local file="$1" findings
  findings=$(definition="$RECIPES_REPO_LINE" address="$RECIPES_ADDRESS" awk -v file="$file" '
    function report(text) { printf "::error file=%s,line=%d::%s\n", file, NR, text }

    {
      match($0, /^ */); indent = RLENGTH
      if (in_run && NF && indent <= run_indent) in_run = 0
    }
    !in_run && /^ *#/ { next }
    !in_run && /^[^ ]/ { section = $1 }
    !in_run && section == "jobs:" && /^  [A-Za-z0-9_-]+:/ { stops = 0 }
    !in_run && /^ *- / { deleted_step = 0 }
    !in_run && match($0, /^ *(- +)?run:/) { in_run = 1; run_indent = RLENGTH - 4 }

    in_run && /\$\{\{[^}]*(github\.head_ref|github\.event\.pull_request\.head|env\.RECIPES_REPO)/ {
      report("A name the author of a pull request chooses is written into a run block. Pass it through env and quote it")
    }

    !in_run && /^ *(- +)?if: env\.RECIPES_REPO == '\'''\''$/ { deleted_step = 1 }
    in_run && deleted_step && /^ *((- +)?run: *)?exit 1$/ { stops = 1 }

    !in_run && /^ *RECIPES_REPO:/ {
      if (section == "env:" && $0 == ENVIRON["definition"]) defined = 1
      else report("RECIPES_REPO should only be set at the top of the workflow, as: " ENVIRON["definition"])
    }

    /raw\.githubusercontent\.com\/["'\'']?\$/ {
      if (in_run || !index($0, ENVIRON["address"])) {
        report("The address of the recipes should be set in env, as: " ENVIRON["address"])
        next
      }
      if (!defined) report("The address needs RECIPES_REPO in the env at the top of the workflow")
      if (!stops) report("The address needs a step before it, in the same job, that runs exit 1 if: env.RECIPES_REPO == '\'''\''")
    }
  ' "$file")
  if [ -n "$findings" ]; then
    echo "$findings"
    FAILED=1
  fi
}

for workflow in "$WORKFLOW_DIR"/*.yml; do
  [ -e "$workflow" ] || continue
  check_loops_have_groups "$workflow"
  check_validate_reads_checkout "$workflow"
done

for workflow in "$WORKFLOW_DIR"/*.yml "$WORKFLOW_DIR"/*.yaml; do
  [ -e "$workflow" ] || continue
  check_recipe_address "$workflow"
done

if [ "$FAILED" -eq 0 ]; then
  echo "All workflow files follow CI consolidation patterns."
fi

exit $FAILED
