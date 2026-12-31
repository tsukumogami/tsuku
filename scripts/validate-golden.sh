#!/usr/bin/env bash
# Validate golden files for a single recipe
# Usage: ./scripts/validate-golden.sh <recipe> [--recipe <path>] [--os <linux|darwin>] [--category <embedded|registry>] [--golden-dir <path>] [--base-recipe <path>]
#
# Compares current plan generation output against stored golden files.
# Uses fast hash comparison first, then shows diff on mismatch.
#
# With --base-recipe, a plan that differs from its golden file is also compared with the
# plan the same tsuku makes from that other recipe, normally main's. That tells what the
# recipe change does from what tsuku has changed since the golden file was stored:
#   - fails when a download has the address it has in the golden file but another checksum,
#     whichever recipe it's from: somebody replaced the file, or a checksum is wrong
#   - fails when what is downloaded differs between the two recipes: an address, a
#     checksum, a lock file, or a package named for a package manager
#   - fails when a plan can't be made from one of the two recipes, or for a platform that
#     the change adds
#   - fails when the change drops a platform that has a golden file
#   - otherwise passes, and prints the whole difference (also into $GITHUB_STEP_SUMMARY),
#     even when both recipes give the same plan and only the golden file is out of date
# It is for registry recipes, whose golden files are made anew after the merge.
#
# Golden files are organized by category:
#   - Embedded recipes: <golden-base>/embedded/<recipe>/
#   - Registry recipes: <golden-base>/<letter>/<recipe>/
#
# Examples:
#   ./scripts/validate-golden.sh go                    # auto-detects embedded
#   ./scripts/validate-golden.sh fzf                   # auto-detects registry
#   ./scripts/validate-golden.sh go --category embedded
#   ./scripts/validate-golden.sh fzf --os linux
#   ./scripts/validate-golden.sh build-tools-system --recipe testdata/recipes/build-tools-system.toml
#   ./scripts/validate-golden.sh fzf --golden-dir r2-golden-files/plans
#
# Exit codes:
#   0: All golden files match (with --base-recipe: or their differences are accepted)
#   1: Mismatch detected (with diff output), or a plan could not be generated
#      (with --base-recipe: one of the failures listed above)
#   2: Error (missing files, invalid recipe, etc.)
#   3: Nothing compared: no supported platform applies (e.g. --os filters them all out),
#      or those that do are excluded and have no golden file

set -euo pipefail

# Auto-detect GitHub token if not set (for local development)
if [[ -z "${GITHUB_TOKEN:-}" ]] && command -v gh &>/dev/null; then
    GITHUB_TOKEN="$(gh auth token 2>/dev/null)" || true
    export GITHUB_TOKEN
fi

# Fail fast if no token available
if [[ -z "${GITHUB_TOKEN:-}" ]]; then
    echo "Error: GITHUB_TOKEN is not set and could not be detected from 'gh auth token'" >&2
    echo "Please set GITHUB_TOKEN or run 'gh auth login' first." >&2
    exit 2
fi

# Script location for relative paths
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# shellcheck source=lib/r2-layout.sh
source "$SCRIPT_DIR/lib/r2-layout.sh"

# Paths
RECIPE_BASE="$REPO_ROOT/internal/recipe/recipes"
TSUKU="$REPO_ROOT/tsuku"

# Golden base - use custom dir if specified (set after argument parsing)

# TSUKU_GOLDEN_SOURCE: git (default), r2, or both
# - git: Use git-based golden files (testdata/golden/plans)
# - r2: Download from R2 and validate against those
# - both: Validate against both sources and compare results
GOLDEN_SOURCE="${TSUKU_GOLDEN_SOURCE:-git}"

# Parse arguments
RECIPE=""
CUSTOM_RECIPE_PATH=""
FILTER_OS=""
CATEGORY=""
CUSTOM_GOLDEN_DIR=""
BASE_RECIPE=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --recipe)     CUSTOM_RECIPE_PATH="$2"; shift 2 ;;
        --os)         FILTER_OS="$2"; shift 2 ;;
        --category)   CATEGORY="$2"; shift 2 ;;
        --golden-dir) CUSTOM_GOLDEN_DIR="$2"; shift 2 ;;
        --base-recipe) BASE_RECIPE="$2"; shift 2 ;;
        -h|--help)
            echo "Usage: $0 <recipe> [--recipe <path>] [--os <linux|darwin>] [--category <embedded|registry>] [--golden-dir <path>] [--base-recipe <path>]"
            echo ""
            echo "Validate golden files for a recipe."
            echo ""
            echo "Options:"
            echo "  --recipe <path>       Use custom recipe path (e.g., testdata/recipes/foo.toml)"
            echo "  --os <os>             Only validate golden files for the specified OS (linux or darwin)"
            echo "  --category <cat>      Force category (embedded or registry). Auto-detected if not specified."
            echo "  --golden-dir <dir>    Use custom golden files directory"
            echo "  --base-recipe <path>  Accept a difference that comes from changing this recipe, if no download changes"
            exit 0
            ;;
        -*)        echo "Unknown flag: $1" >&2; exit 2 ;;
        *)         RECIPE="$1"; shift ;;
    esac
done

# Validate arguments
if [[ -z "$RECIPE" ]]; then
    echo "Usage: $0 <recipe> [--recipe <path>] [--os <linux|darwin>]" >&2
    exit 2
fi

if [[ -n "$BASE_RECIPE" && ! -f "$BASE_RECIPE" ]]; then
    echo "Base recipe not found: $BASE_RECIPE" >&2
    exit 2
fi

# Set golden base directory
if [[ -n "$CUSTOM_GOLDEN_DIR" ]]; then
    # Convert to absolute path if relative
    if [[ "$CUSTOM_GOLDEN_DIR" = /* ]]; then
        GOLDEN_BASE="$CUSTOM_GOLDEN_DIR"
    else
        GOLDEN_BASE="$REPO_ROOT/$CUSTOM_GOLDEN_DIR"
    fi
else
    GOLDEN_BASE="$REPO_ROOT/testdata/golden/plans"
fi

# Validate TSUKU_GOLDEN_SOURCE
if [[ "$GOLDEN_SOURCE" != "git" && "$GOLDEN_SOURCE" != "r2" && "$GOLDEN_SOURCE" != "both" ]]; then
    echo "Invalid TSUKU_GOLDEN_SOURCE: $GOLDEN_SOURCE (must be git, r2, or both)" >&2
    exit 2
fi

# For R2 sources, validate credentials are available
if [[ "$GOLDEN_SOURCE" == "r2" || "$GOLDEN_SOURCE" == "both" ]]; then
    if [[ -z "${R2_BUCKET_URL:-}" ]] || [[ -z "${R2_ACCESS_KEY_ID:-}" ]] || [[ -z "${R2_SECRET_ACCESS_KEY:-}" ]]; then
        echo "Error: R2 credentials required for TSUKU_GOLDEN_SOURCE=$GOLDEN_SOURCE" >&2
        echo "Required: R2_BUCKET_URL, R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY" >&2
        exit 2
    fi
fi

# Build tsuku if not present
if [[ ! -x "$TSUKU" ]]; then
    echo "Building tsuku..."
    (cd "$REPO_ROOT" && go build -o tsuku ./cmd/tsuku)
fi

# Download golden files from R2 for a recipe
# Creates directory structure compatible with git golden files
# Returns path to the downloaded golden directory
download_r2_golden_files() {
    local recipe="$1"
    local category="$2"
    local target_base="$3"
    local first_letter="${recipe:0:1}"

    # Create target directory
    local target_dir
    if [[ "$category" == "embedded" ]]; then
        target_dir="$target_base/embedded/$recipe"
    else
        target_dir="$target_base/$first_letter/$recipe"
    fi
    mkdir -p "$target_dir"

    # Export AWS credentials for aws cli
    export AWS_ACCESS_KEY_ID="$R2_ACCESS_KEY_ID"
    export AWS_SECRET_ACCESS_KEY="$R2_SECRET_ACCESS_KEY"
    export AWS_ENDPOINT_URL="$R2_BUCKET_URL"

    local bucket_name="${R2_BUCKET_NAME:-tsuku-golden-registry}"
    local prefix
    prefix=$(r2_plan_prefix "$recipe" "$category") || return 1

    # List all objects for this recipe and download them
    local objects
    objects=$(aws s3api list-objects-v2 \
        --bucket "$bucket_name" \
        --prefix "$prefix" \
        --query 'Contents[].Key' \
        --output text 2>/dev/null) || {
        echo "Warning: Could not list R2 objects for $recipe" >&2
        return 1
    }

    if [[ -z "$objects" || "$objects" == "None" ]]; then
        echo "Warning: No golden files found in R2 for $recipe" >&2
        return 1
    fi

    local count=0
    for key in $objects; do
        # Skip if not a .json file
        [[ "$key" == *.json ]] || continue

        # Parse key: plans/{category}/{recipe}/v{version}/{platform}.json
        # Extract version and platform
        local filename
        filename=$(basename "$key")
        local version_dir
        version_dir=$(basename "$(dirname "$key")")

        # Convert R2 structure to git structure
        # R2: plans/f/fzf/v0.60.0/linux-amd64.json
        # Git: testdata/golden/plans/f/fzf/v0.60.0-linux-amd64.json
        local version="${version_dir#v}"
        local platform="${filename%.json}"
        local git_filename="${version_dir}-${platform}.json"

        # Download file
        aws s3 cp "s3://${bucket_name}/${key}" "$target_dir/$git_filename" --quiet 2>/dev/null || {
            echo "Warning: Failed to download $key" >&2
            return 1  # without it, the comparison could pass with this plan left out
        }
        ((count++))
    done

    if [[ $count -eq 0 ]]; then
        echo "Warning: No golden files downloaded from R2 for $recipe" >&2
        return 1
    fi

    echo "$target_dir"
    return 0
}

# Detect recipe category (embedded or registry)
# Embedded recipes are in internal/recipe/recipes/<name>.toml (flat)
# Registry recipes are in recipes/<letter>/<name>.toml
detect_category() {
    local recipe="$1"
    local embedded_path="$REPO_ROOT/internal/recipe/recipes/$recipe.toml"
    local first_letter="${recipe:0:1}"
    local registry_path="$REPO_ROOT/recipes/$first_letter/$recipe.toml"

    if [[ -f "$embedded_path" ]]; then
        echo "embedded"
    elif [[ -f "$registry_path" ]]; then
        echo "registry"
    else
        # Default to registry for unknown recipes (testdata, etc.)
        echo "registry"
    fi
}

# Get golden directory path based on category
# Embedded: testdata/golden/plans/embedded/<recipe>/
# Registry: testdata/golden/plans/<letter>/<recipe>/
get_golden_dir() {
    local recipe="$1"
    local category="$2"
    local first_letter="${recipe:0:1}"

    if [[ "$category" == "embedded" ]]; then
        echo "$GOLDEN_BASE/embedded/$recipe"
    else
        echo "$GOLDEN_BASE/$first_letter/$recipe"
    fi
}

# Compute paths
FIRST_LETTER="${RECIPE:0:1}"
if [[ -n "$CUSTOM_RECIPE_PATH" ]]; then
    # Use custom recipe path (convert to absolute if relative)
    if [[ "$CUSTOM_RECIPE_PATH" = /* ]]; then
        RECIPE_PATH="$CUSTOM_RECIPE_PATH"
    else
        RECIPE_PATH="$REPO_ROOT/$CUSTOM_RECIPE_PATH"
    fi
else
    # Try embedded first (flat), then registry (letter-based)
    EMBEDDED_PATH="$REPO_ROOT/internal/recipe/recipes/$RECIPE.toml"
    REGISTRY_PATH="$REPO_ROOT/recipes/$FIRST_LETTER/$RECIPE.toml"
    if [[ -f "$EMBEDDED_PATH" ]]; then
        RECIPE_PATH="$EMBEDDED_PATH"
    else
        RECIPE_PATH="$REGISTRY_PATH"
    fi
fi

# Auto-detect category if not specified
if [[ -z "$CATEGORY" ]]; then
    CATEGORY=$(detect_category "$RECIPE")
fi

GOLDEN_DIR=$(get_golden_dir "$RECIPE" "$CATEGORY")

# Coverage receipt (#2608). When COVERAGE_RECEIPT names a file, this script appends one
# line per golden file it is responsible for -- the files for --os in the recipe's golden
# directory -- saying what happened to that file:
#
#   match, mismatch, eval-failed        compared, or tried to be
#   excluded                            skipped by rule (code-validation exclusion)
#   missing-platforms                   not compared: the recipe lacks golden files for
#                                       platforms it supports, which stops the run first
#   no-recipe                           not compared: no recipe file for these golden files
#   unsupported-platform                not compared: the recipe no longer lists the platform
#
# The line is written where the file is handled, never inferred from this script's exit
# status or its log. A file this script never reached gets no line, and the assertion
# (.github/scripts/checks/assert-coverage.py) counts that as not validated.
if [[ -n "${COVERAGE_RECEIPT:-}" && -z "$FILTER_OS" ]]; then
    echo "COVERAGE_RECEIPT needs --os: a receipt line is per golden file per OS" >&2
    exit 2
fi

receipt() {  # receipt <golden filename> <outcome>
    [[ -n "${COVERAGE_RECEIPT:-}" ]] || return 0
    printf '{"item":"%s/%s","outcome":"%s"}\n' "$RECIPE" "${1%.json}" "$2" >> "$COVERAGE_RECEIPT"
}

os_golden_files() {  # the golden filenames for FILTER_OS in GOLDEN_DIR, one per line
    local f
    for f in "$GOLDEN_DIR"/*-"$FILTER_OS"-*.json; do
        [[ -f "$f" ]] && basename "$f"
    done
    return 0
}

receipt_all() {  # receipt_all <outcome>: one line for every golden file for FILTER_OS
    [[ -n "${COVERAGE_RECEIPT:-}" ]] || return 0
    local name
    while IFS= read -r name; do
        [[ -n "$name" ]] && receipt "$name" "$1"
    done <<< "$(os_golden_files)"
}

# Validate recipe exists
if [[ ! -f "$RECIPE_PATH" ]]; then
    echo "Recipe not found: $RECIPE_PATH" >&2
    receipt_all no-recipe
    exit 2
fi

# Create temp directory for generated files (and R2 downloads if needed)
TEMP_DIR=$(mktemp -d)
# A failed clean-up is reported but never decides the result: under set -e a failing
# command in an EXIT trap would replace the exit status of the validation itself.
cleanup() {
    rm -rf -- "$TEMP_DIR" || echo "WARNING: could not remove temporary folder $TEMP_DIR" >&2
}
trap cleanup EXIT

# Handle R2 golden source
R2_GOLDEN_DIR=""
GIT_GOLDEN_DIR="$GOLDEN_DIR"

if [[ "$GOLDEN_SOURCE" == "r2" || "$GOLDEN_SOURCE" == "both" ]]; then
    R2_TEMP_BASE="$TEMP_DIR/r2-golden"
    mkdir -p "$R2_TEMP_BASE"

    echo "Downloading golden files from R2 for $RECIPE..."
    R2_GOLDEN_DIR=$(download_r2_golden_files "$RECIPE" "$CATEGORY" "$R2_TEMP_BASE") || {
        if [[ "$GOLDEN_SOURCE" == "r2" ]]; then
            echo "Error: Failed to download golden files from R2" >&2
            exit 2
        else
            echo "Warning: R2 download failed, will only validate against git" >&2
            R2_GOLDEN_DIR=""
        fi
    }
fi

# Set GOLDEN_DIR based on source
if [[ "$GOLDEN_SOURCE" == "r2" ]]; then
    if [[ -z "$R2_GOLDEN_DIR" ]]; then
        echo "Error: R2 golden files required but not available" >&2
        exit 2
    fi
    GOLDEN_DIR="$R2_GOLDEN_DIR"
elif [[ "$GOLDEN_SOURCE" == "git" ]]; then
    # Validate git golden directory exists
    if [[ ! -d "$GOLDEN_DIR" ]]; then
        echo "No golden files found for $RECIPE" >&2
        exit 2
    fi
fi
# For "both" mode, we validate against git first, then compare with R2 later

# Validate golden directory exists (for git and both modes)
if [[ "$GOLDEN_SOURCE" != "r2" && ! -d "$GOLDEN_DIR" ]]; then
    echo "No golden files found for $RECIPE" >&2
    exit 2
fi

# Get supported platforms as JSON objects (preserving linux_family if present)
PLATFORMS_JSON=$("$TSUKU" info --recipe "$RECIPE_PATH" --metadata-only --json | \
    jq -c '.supported_platforms[]')

# Build platform descriptors (os:arch:family) and platform strings for file matching
PLATFORMS=""
while IFS= read -r platform_json; do
    os=$(echo "$platform_json" | jq -r '.os')
    arch=$(echo "$platform_json" | jq -r '.arch')
    family=$(echo "$platform_json" | jq -r '.linux_family // empty')

    # Skip linux-arm64 (no CI runner)
    if [[ "$os" == "linux" && "$arch" == "arm64" ]]; then
        continue
    fi

    # Add to platforms list (format: os:arch:family)
    PLATFORMS="$PLATFORMS $os:$arch:$family"
done <<< "$PLATFORMS_JSON"

PLATFORMS=$(echo "$PLATFORMS" | xargs)

# Extract versions from existing golden files
# For family-aware files: v1.0.0-linux-debian-amd64.json -> version is before last 3 components
# For family-agnostic files: v0.60.0-linux-amd64.json -> version is before last 2 components
# Detection: check if second-from-last component is a known family (e.g., debian in linux-debian-amd64)
VERSIONS=$(for f in "$GOLDEN_DIR"/*.json; do
    filename=$(basename "$f" .json)
    num_parts=$(echo "$filename" | tr '-' '\n' | wc -l)
    if [[ $num_parts -ge 4 ]]; then
        # Check second-from-last: in linux-debian-amd64, that's "debian"
        second_from_last=$(echo "$filename" | rev | cut -d'-' -f2 | rev)
        if [[ "$second_from_last" =~ ^(debian|rhel|arch|alpine|suse)$ ]]; then
            # Family-aware: version is everything before last 3 components (os-family-arch)
            echo "$filename" | rev | cut -d'-' -f4- | rev
        else
            # Family-agnostic: version is everything before last 2 components (os-arch)
            echo "$filename" | rev | cut -d'-' -f3- | rev
        fi
    else
        echo "$filename" | rev | cut -d'-' -f3- | rev
    fi
done 2>/dev/null | sort -u || true)

if [[ -z "$VERSIONS" ]]; then
    echo "No golden files found in $GOLDEN_DIR" >&2
    exit 2
fi

# Load exclusions files
EXCLUSIONS_FILE="$REPO_ROOT/testdata/golden/exclusions.json"
CODE_VALIDATION_EXCLUSIONS_FILE="$REPO_ROOT/testdata/golden/code-validation-exclusions.json"

# Helper function to check if a recipe is excluded from code validation
# (used for mismatch comparison, not for missing file checks)
is_recipe_excluded_from_code_validation() {
    local recipe="$1"

    if [[ ! -f "$CODE_VALIDATION_EXCLUSIONS_FILE" ]]; then
        return 1
    fi

    jq -e --arg r "$recipe" \
        '.exclusions[] | select(.recipe == $r)' \
        "$CODE_VALIDATION_EXCLUSIONS_FILE" > /dev/null 2>&1
}

# Helper function to check if a platform is excluded
is_platform_excluded() {
    local recipe="$1"
    local os="$2"
    local arch="$3"
    local family="$4"

    if [[ ! -f "$EXCLUSIONS_FILE" ]]; then
        return 1
    fi

    # Build jq query based on whether family is present
    if [[ -n "$family" ]]; then
        jq -e --arg r "$recipe" --arg o "$os" --arg a "$arch" --arg f "$family" \
            '.exclusions[] | select(.recipe == $r and .platform.os == $o and .platform.arch == $a and .platform.linux_family == $f)' \
            "$EXCLUSIONS_FILE" > /dev/null 2>&1
    else
        jq -e --arg r "$recipe" --arg o "$os" --arg a "$arch" \
            '.exclusions[] | select(.recipe == $r and .platform.os == $o and .platform.arch == $a and (.platform.linux_family == null or .platform.linux_family == ""))' \
            "$EXCLUSIONS_FILE" > /dev/null 2>&1
    fi
}

has_platform() {  # has_platform <golden filename> <supported platforms as JSON lines>
    jq -se --arg f "$1" 'any(.[];
        . as $p | $f | endswith("-" + ([$p.os, $p.linux_family // empty, $p.arch] | join("-")) + ".json"))' \
        <<< "$2" > /dev/null
}

BASE_PLATFORMS_JSON=""
if [[ -n "$BASE_RECIPE" ]]; then
    BASE_PLATFORMS_JSON=$("$TSUKU" info --recipe "$BASE_RECIPE" --metadata-only --json | \
        jq -c '.supported_platforms[]') || BASE_PLATFORMS_JSON=""
fi
BASE_FAILURES=()  # with --base-recipe: why the change can't pass
BASE_NOTES=()     # with --base-recipe: what is worth knowing but doesn't stop it
BASE_MOVED=()     # with --base-recipe: addresses that differ from the stored plan

# Check that all supported platforms have golden files
MISSING_PLATFORMS=()
EXCLUDED_PLATFORMS=()
for VERSION in $VERSIONS; do
    for platform_desc in $PLATFORMS; do
        # Parse platform descriptor (os:arch:family)
        os="${platform_desc%%:*}"
        rest="${platform_desc#*:}"
        arch="${rest%%:*}"
        family="${rest#*:}"

        # Skip platforms that don't match the filter OS (if specified)
        if [[ -n "$FILTER_OS" && "$os" != "$FILTER_OS" ]]; then
            continue
        fi

        # Build expected filename
        if [[ -n "$family" ]]; then
            expected_file="${VERSION}-${os}-${family}-${arch}.json"
        else
            expected_file="${VERSION}-${os}-${arch}.json"
        fi

        GOLDEN="$GOLDEN_DIR/$expected_file"
        if [[ ! -f "$GOLDEN" ]]; then
            # Check if platform is excluded
            if is_platform_excluded "$RECIPE" "$os" "$arch" "$family"; then
                EXCLUDED_PLATFORMS+=("$expected_file")
            elif [[ -n "$BASE_PLATFORMS_JSON" ]] && ! has_platform "$expected_file" "$BASE_PLATFORMS_JSON"; then
                : # the change adds this platform, see plan_added_platform
            else
                MISSING_PLATFORMS+=("$expected_file")
            fi
        fi
    done
done

# Report excluded platforms
if [[ ${#EXCLUDED_PLATFORMS[@]} -gt 0 ]]; then
    echo "Excluded platforms (see testdata/golden/exclusions.json):"
    for excluded in "${EXCLUDED_PLATFORMS[@]}"; do
        echo "  - $excluded"
    done
fi

if [[ ${#MISSING_PLATFORMS[@]} -gt 0 ]]; then
    echo "ERROR: Missing golden files for supported platforms:" >&2
    for missing in "${MISSING_PLATFORMS[@]}"; do
        echo "  - $GOLDEN_DIR/${missing}" >&2
    done
    echo "" >&2
    echo "To fix, either:" >&2
    echo "" >&2
    echo "  1. Generate locally (if you have the required toolchain):" >&2
    echo "     ./scripts/regenerate-golden.sh $RECIPE" >&2
    echo "" >&2
    echo "  2. Generate via CI (for cross-platform generation):" >&2
    echo "     gh workflow run generate-golden-files.yml -f recipe=$RECIPE -f commit_back=true -f branch=\$(git branch --show-current)" >&2
    echo "" >&2
    echo "  3. Add an exclusion with a tracking issue:" >&2
    echo "     Edit testdata/golden/exclusions.json" >&2
    receipt_all missing-platforms
    exit 1
fi

# Check if recipe is excluded from code validation (toolchain drift, etc.)
if is_recipe_excluded_from_code_validation "$RECIPE"; then
    reason=$(jq -r --arg r "$RECIPE" '.exclusions[] | select(.recipe == $r) | .reason' "$CODE_VALIDATION_EXCLUSIONS_FILE" | head -1)
    issue=$(jq -r --arg r "$RECIPE" '.exclusions[] | select(.recipe == $r) | .issue' "$CODE_VALIDATION_EXCLUSIONS_FILE" | head -1)
    echo "SKIPPED: $RECIPE is excluded from code validation"
    echo "  Reason: $reason"
    echo "  Tracking: $issue"
    receipt_all excluded
    exit 0
fi

# Generate a plan, constrained by a golden file, without the fields that change every time
# and without what it needs only at run time, which no golden file has
make_plan() {  # make_plan <recipe path> <golden file> <version> <os> <arch> <family>
    local args=(--recipe "$1" --os "$4" --arch "$5" --version "$3" --install-deps --no-runtime-deps --pin-from "$2")
    if [[ -n "$6" ]]; then
        args+=(--linux-family "$6")
    fi
    "$TSUKU" eval "${args[@]}" 2>/dev/null | jq 'del(.generated_at, .recipe_source, .storage_version)'
}

# What a plan downloads, one line per step: addresses, checksums and lock files, the names
# given to package managers with the action they're given to, and every text that holds a
# web address, whole, since a checksum may stand beside it.
downloads() {  # downloads <plan>
    jq -cS '
        def pinned: with_entries(select(.key | IN(
            "url", "fallback_urls", "mirror", "checksum", "sha256", "checksum_url",
            "signature_url", "signature_key_url", "signature_key_fingerprint",
            "key_url", "key_sha256", "ppa", "repo", "tap", "package", "packages", "version",
            "distribution", "module", "install_module", "crate", "gem", "go_sum", "lock_data",
            "lock_checksum", "requirements", "locked_requirements", "cpanfile", "package_lock",
            "flake_ref", "locks")));
        [.. | objects | select(has("action")) |
            {step: pinned,
             params: (.params // {} | pinned),
             texts: [.params // {} | .. | strings | select(test("https?://"))]} as $d |
            select($d.step != {} or $d.params != {} or $d.texts != []) |
            $d + {action}] | unique | .[]' "$1"
}

# The checksum a plan has for each address, as lines of address, tab, checksum. A fallback
# address has to give the same file, so the step's checksum counts for it too.
checksums() {  # checksums <plan>
    jq -r '
        [.. | objects | (.params? | objects) as $p | ., {
            url: (.url // $p.url), fallback_urls: (.fallback_urls // $p.fallback_urls),
            checksum: (.checksum // $p.checksum // .sha256 // $p.sha256)}, $p] +
        [.. | objects] | .[] |
        [.url, (.checksum // .sha256)], [.key_url, .key_sha256],
        ((.fallback_urls | arrays | .[]) as $url | [$url, (.checksum // .sha256)]) |
        select(all(.[]; type == "string" and . != "")) |
        .[1] |= (ascii_downcase | ltrimstr("sha256:")) | @tsv' "$1" | sort -u
}

# Every address in a plan, as lines of tool, tab, address, in the plan's order
addresses() {  # addresses <plan>
    jq -r '.. | objects | select(has("steps")) | .tool as $tool | del(.dependencies) |
        .. | strings | scan("https?://[^\\s\"\u0027\\\\<>]+") | [$tool, .] | @tsv' "$1" | awk '!seen[$0]++'
}

add_moved() {  # add_moved <line>: once, however many plans it's true for
    local line
    for line in "${BASE_MOVED[@]+"${BASE_MOVED[@]}"}"; do
        [[ "$line" != "$1" ]] || return 0
    done
    BASE_MOVED+=("$1")
}

# Fail for each file whose address is as stored and whose checksum isn't
check_replaced_files() {  # check_replaced_files <name> <stored plan> <new plan>
    local address sum old
    if ! checksums "$2" > "$TEMP_DIR/sums-stored" || ! checksums "$3" > "$TEMP_DIR/sums-new"; then
        BASE_FAILURES+=("\`$1\`: couldn't read the checksums of the stored plan and the new one")
        return 0
    fi
    while IFS=$'\t' read -r address sum; do
        old=$(ADDRESS="$address" awk -F'\t' '$1 == ENVIRON["ADDRESS"] { print $2 }' "$TEMP_DIR/sums-stored" | paste -sd' ')
        if [[ -n "$old" && " $old " != *" $sum "* ]]; then
            BASE_FAILURES+=("\`$1\`: \`$address\` has another checksum than in the stored plan. Stored: \`$old\`, now: \`$sum\`. Either the file behind the address was replaced or a checksum is wrong, so look at that first")
        fi
    done < "$TEMP_DIR/sums-new"

    addresses "$3" | cut -f2 > "$TEMP_DIR/addresses-new"
    while IFS= read -r address; do
        if grep -Fxq -- "$address" "$TEMP_DIR/addresses-new"; then
            add_moved "\`$address\` has a checksum in the stored plan and none now"
        fi
    done < <(comm -23 <(cut -f1 "$TEMP_DIR/sums-stored" | sort -u) <(cut -f1 "$TEMP_DIR/sums-new" | sort -u))
}

# Name the addresses that are different in the stored plan and in the one from main's recipe.
# An old and a new one belong together only if they're the one change within a tool.
note_moved_addresses() {  # note_moved_addresses <stored plan> <plan from the base recipe>
    local kind tool old new
    addresses "$1" > "$TEMP_DIR/addresses-stored"
    addresses "$2" > "$TEMP_DIR/addresses-base"
    while IFS=$'\t' read -r kind tool old new; do
        case "$kind" in
            moved) add_moved "an address had changed before this pull request (\`$tool\`): old \`$old\`, new \`$new\`" ;;
            gone) add_moved "an address was gone before this pull request (\`$tool\`): \`$old\`" ;;
            new) add_moved "an address was new before this pull request (\`$tool\`): \`$old\`" ;;
        esac
    done < <(awk -F'\t' '
        file == 1 { stored[$2]; next }
        file == 2 { base[$2]; next }
        file == 3 && !($2 in base) { gone[$1]++; old[$1] = $2; order[++n] = "gone\t" $0; next }
        file == 4 && !($2 in stored) { came[$1]++; new[$1] = $2; order[++n] = "new\t" $0 }
        END {
            for (i = 1; i <= n; i++) {
                split(order[i], f, "\t")
                if (gone[f[2]] == 1 && came[f[2]] == 1) {
                    if (f[1] == "gone") print "moved\t" f[2] "\t" old[f[2]] "\t" new[f[2]]
                } else print order[i]
            }
        }' file=1 "$TEMP_DIR/addresses-stored" file=2 "$TEMP_DIR/addresses-base" \
           file=3 "$TEMP_DIR/addresses-stored" file=4 "$TEMP_DIR/addresses-base")
}

# With --base-recipe: write to the log and to the job's summary. GitHub drops a summary
# over 1 MiB whole, so beyond a margin the rest stays in the log.
SUMMARY_LIMIT="${SUMMARY_LIMIT:-900000}"
note() {  # note <file>
    cat "$1"
    [[ -n "${GITHUB_STEP_SUMMARY:-}" ]] || return 0
    local size=0
    if [[ -f "$GITHUB_STEP_SUMMARY" ]]; then
        size=$(wc -c < "$GITHUB_STEP_SUMMARY")
    fi
    if (( size + $(wc -c < "$1") > SUMMARY_LIMIT )); then
        echo "- \`$RECIPE\`: more in the job's log, there's no room for it here" >> "$GITHUB_STEP_SUMMARY"
    else
        cat "$1" >> "$GITHUB_STEP_SUMMARY"
    fi
}

# Keep a difference for the report, once for all the plans it's the same in
keep_difference() {  # keep_difference <kind> <golden filename> <from> <to>
    local kept="$TEMP_DIR/difference" key
    diff -u "$3" "$4" | tail -n +3 > "$kept" || true
    [[ -s "$kept" ]] || return 0
    key=$(sha256sum "$kept" | cut -d' ' -f1)
    mkdir -p "$TEMP_DIR/$1"
    mv "$kept" "$TEMP_DIR/$1/$key.diff"
    echo "${2%.json}" >> "$TEMP_DIR/$1/$key.plans"
}

report_differences() {  # report_differences <kind> <heading>
    local file
    for file in "$TEMP_DIR/$1"/*.diff; do
        [[ -f "$file" ]] || continue
        {
            echo ""
            echo "<details><summary>$2 ($(paste -sd' ' "${file%.diff}.plans"))</summary>"
            echo ""
            echo "~~~~diff"
            cat "$file"
            echo "~~~~"
            echo "</details>"
        } > "$TEMP_DIR/note"
        note "$TEMP_DIR/note"
    done
}

# Decide about a plan that differs from its golden file by the plan of the base recipe
compare_with_base() {  # compare_with_base <golden filename> <version> <os> <arch> <family>
    local name="${1%.json}" plan="$TEMP_DIR/base-$1" stored="$TEMP_DIR/golden-$1" new="$TEMP_DIR/$1"
    check_replaced_files "$name" "$stored" "$new"
    if ! make_plan "$BASE_RECIPE" "$GOLDEN_DIR/$1" "$2" "$3" "$4" "$5" > "$plan"; then
        BASE_FAILURES+=("\`$name\`: the stored plan differs, and main's recipe gives no plan to compare with")
        keep_difference unexplained "$1" "$stored" "$new"
        return 1
    fi
    keep_difference since "$1" "$stored" "$plan"
    note_moved_addresses "$stored" "$plan"
    if cmp -s "$plan" "$new"; then
        BASE_NOTES+=("\`$name\`: this change doesn't alter the plan; the stored plan was out of date before it")
        return 0
    fi
    keep_difference change "$1" "$plan" "$new"
    if ! downloads "$plan" > "$TEMP_DIR/downloads-base" || ! downloads "$new" > "$TEMP_DIR/downloads-new"; then
        BASE_FAILURES+=("\`$name\`: couldn't tell what the two plans download")
        return 1
    fi
    if ! cmp -s "$TEMP_DIR/downloads-base" "$TEMP_DIR/downloads-new"; then
        BASE_FAILURES+=("\`$name\`: the change alters what is downloaded")
        return 1
    fi
    BASE_NOTES+=("\`$name\`: the plan changes, the downloads stay the same")
}

# A platform the change adds has no golden file to compare with. Show what it downloads.
# Its plan is constrained by another platform's golden file of the same version. An older
# version may not have the platform, so it's enough that one version gives a plan.
ADDED_PLATFORMS=""   # those tried, newline-separated
ADDED_WITH_PLAN=""   # those with a plan for some version
plan_added_platform() {  # plan_added_platform <golden filename> <version> <os> <arch> <family>
    local name="${1%.json}" platform="$3${5:+-$5}-$4" pin plan="$TEMP_DIR/$1"
    ADDED_PLATFORMS="$ADDED_PLATFORMS$platform"$'\n'
    pin=$(compgen -G "$GOLDEN_DIR/${name%-"$platform"}-linux-*.json" || compgen -G "$GOLDEN_DIR/${name%-"$platform"}-darwin-*.json")
    if ! make_plan "$RECIPE_PATH" "${pin%%$'\n'*}" "$2" "$3" "$4" "$5" > "$plan"; then
        BASE_NOTES+=("\`$name\`: the change adds this platform, and the recipe gives no plan for this version")
        return 0
    fi
    ADDED_WITH_PLAN="$ADDED_WITH_PLAN$platform"$'\n'
    if ! downloads "$plan" > "$TEMP_DIR/difference"; then
        BASE_FAILURES+=("\`$name\`: couldn't tell what the added platform downloads")
        return 0
    fi
    COMPARED=$((COMPARED + 1))
    BASE_NOTES+=("\`$name\`: not compared, the change adds this platform and no plan is stored yet")
    mkdir -p "$TEMP_DIR/added"
    mv "$TEMP_DIR/difference" "$TEMP_DIR/added/$name.diff"
    echo "$name" > "$TEMP_DIR/added/$name.plans"
}

check_added_platforms() {
    local platform
    while IFS= read -r platform; do
        if [[ -n "$platform" ]] && ! grep -Fxq -- "$platform" <<< "$ADDED_WITH_PLAN"; then
            BASE_FAILURES+=("\`$platform\`: the change adds this platform, and the recipe gives no plan for it")
        fi
    done <<< "$(sort -u <<< "$ADDED_PLATFORMS")"
}

# Golden files of a platform the recipe doesn't list are never reached by the loop below.
# Whether that stops the change depends on whether the change is what dropped it.
check_dropped_platforms() {
    local file name
    for file in "$GOLDEN_DIR"/*.json; do
        name=$(basename "$file")
        if [[ -n "$FILTER_OS" && "$name" != *-"$FILTER_OS"-* ]] || has_platform "$name" "$PLATFORMS_JSON"; then
            continue
        fi
        if [[ -z "$BASE_PLATFORMS_JSON" ]]; then
            BASE_FAILURES+=("\`${name%.json}\`: the recipe doesn't support this platform, and main's recipe couldn't be read to compare")
        elif has_platform "$name" "$BASE_PLATFORMS_JSON"; then
            BASE_FAILURES+=("\`${name%.json}\`: the change drops this platform, which has a stored plan (one plan for all of Linux and one per Linux family count as different platforms)")
        else
            BASE_NOTES+=("\`${name%.json}\`: not compared, main's recipe doesn't support this platform any more either")
        fi
    done
}

MISMATCH=0
GENERATION_FAILED=0
COMPARED=0
HANDLED=""  # golden filenames given a receipt line by the loop below, newline-separated

for VERSION in $VERSIONS; do
    VERSION_NO_V="${VERSION#v}"

    for platform_desc in $PLATFORMS; do
        # Parse platform descriptor (os:arch:family)
        os="${platform_desc%%:*}"
        rest="${platform_desc#*:}"
        arch="${rest%%:*}"
        family="${rest#*:}"

        # Skip platforms that don't match the filter OS (if specified)
        if [[ -n "$FILTER_OS" && "$os" != "$FILTER_OS" ]]; then
            continue
        fi

        # Build expected filename and actual filename
        if [[ -n "$family" ]]; then
            filename="${VERSION}-${os}-${family}-${arch}.json"
        else
            filename="${VERSION}-${os}-${arch}.json"
        fi

        GOLDEN="$GOLDEN_DIR/$filename"
        ACTUAL="$TEMP_DIR/$filename"

        # A platform the change adds: nothing to compare
        if [[ -n "$BASE_PLATFORMS_JSON" && ! -f "$GOLDEN" ]] && ! has_platform "$filename" "$BASE_PLATFORMS_JSON"; then
            is_platform_excluded "$RECIPE" "$os" "$arch" "$family" || \
                plan_added_platform "$filename" "$VERSION_NO_V" "$os" "$arch" "$family"
            continue
        fi

        # An excluded platform: for any other, the check for missing files has ended the run
        if [[ ! -f "$GOLDEN" ]]; then
            continue
        fi

        # Generate current plan with constrained evaluation (stripping non-deterministic fields)
        # The --pin-from flag extracts constraints from the golden file (pip versions,
        # go.sum, cargo.lock, etc.) to produce deterministic output.
        # storage_version is stripped for the same reason as generated_at and
        # recipe_source: it describes the writer, not the installation. Golden
        # files on disk predate it and regenerated ones carry it, and both must
        # compare equal -- stripping from both sides is what makes a future
        # PlanStorageVersion bump cost no regeneration.
        if ! make_plan "$RECIPE_PATH" "$GOLDEN" "$VERSION_NO_V" "$os" "$arch" "$family" > "$ACTUAL"; then
            # A plan that cannot be generated is not a plan that matched. Counting it as
            # neither would let a recipe whose every eval fails pass having compared nothing.
            echo "FAILED: could not generate plan for $RECIPE@$VERSION ($filename)" >&2
            receipt "$filename" eval-failed
            HANDLED="$HANDLED$filename"$'\n'
            GENERATION_FAILED=1
            BASE_NOTES+=("failed: \`${filename%.json}\`: the changed recipe gives no plan")
            continue
        fi
        COMPARED=$((COMPARED + 1))

        # Fast hash comparison
        GOLDEN_NORMALIZED="$TEMP_DIR/golden-$filename"
        jq 'del(.generated_at, .recipe_source, .storage_version)' "$GOLDEN" > "$GOLDEN_NORMALIZED"
        GOLDEN_HASH=$(sha256sum "$GOLDEN_NORMALIZED" | cut -d' ' -f1)
        ACTUAL_HASH=$(sha256sum "$ACTUAL" | cut -d' ' -f1)

        if [[ "$GOLDEN_HASH" != "$ACTUAL_HASH" && -n "$BASE_RECIPE" ]]; then
            compare_with_base "$filename" "$VERSION_NO_V" "$os" "$arch" "$family" || true
            receipt "$filename" mismatch
        elif [[ "$GOLDEN_HASH" != "$ACTUAL_HASH" ]]; then
            MISMATCH=1
            echo "MISMATCH: $GOLDEN"
            echo "--- Expected (golden)"
            echo "+++ Actual (generated)"
            diff -u "$GOLDEN_NORMALIZED" "$ACTUAL" || true
            echo ""
            receipt "$filename" mismatch
        else
            receipt "$filename" match
        fi
        HANDLED="$HANDLED$filename"$'\n'
    done
done

# Golden files for this OS that the loop never reached: their platform is not one the
# recipe lists any more, so nothing compared them. Named here rather than left silent.
# Written before any exit below, so every file has its receipt line.
if [[ -n "${COVERAGE_RECEIPT:-}" ]]; then
    while IFS= read -r name; do
        [[ -z "$name" ]] && continue
        if ! grep -Fxq -- "$name" <<< "$HANDLED"; then
            receipt "$name" unsupported-platform
        fi
    done <<< "$(os_golden_files)"
fi

if [[ -n "$BASE_RECIPE" ]]; then
    check_dropped_platforms
    check_added_platforms
    if [[ ${#BASE_FAILURES[@]} -gt 0 || ${#BASE_NOTES[@]} -gt 0 ]]; then
        {
            echo ""
            echo "### \`$RECIPE\`: stored plans compared with main's recipe and the changed one"
            echo ""
            for line in "${BASE_FAILURES[@]+"${BASE_FAILURES[@]}"}"; do echo "- failed: $line"; done
            for line in "${BASE_MOVED[@]+"${BASE_MOVED[@]}"}"; do echo "- $line"; done
            for line in "${BASE_NOTES[@]+"${BASE_NOTES[@]}"}"; do echo "- $line"; done
        } > "$TEMP_DIR/note"
        note "$TEMP_DIR/note"
        report_differences change "What this change does to the plan"
        report_differences since "What changed since the plan was stored, not by this change"
        report_differences added "What the added platform downloads"
        report_differences unexplained "How the plan differs from the stored one"
    fi
    if [[ ${#BASE_FAILURES[@]} -gt 0 ]]; then
        echo ""
        echo "If the reason is clear and wanted: add $RECIPE to testdata/golden/code-validation-exclusions.json, with an"
        echo "open issue that stays open until the entry is out again. The plans are made anew after the"
        echo "merge; the entry comes out after that."
        exit 1
    fi
fi

if [[ $GENERATION_FAILED -eq 1 && $MISMATCH -eq 0 ]]; then
    echo "Golden file validation failed: plan generation failed for $RECIPE (see FAILED lines above)" >&2
    exit 1
fi

# Nothing generated and nothing failed: no supported platform applies (for example a
# linux-only recipe under --os darwin) or all are excluded. That is not a pass, so it gets its own exit code
# and callers count it separately from recipes that were actually compared.
if [[ $MISMATCH -eq 0 && $COMPARED -eq 0 ]]; then
    echo "NOT COMPARED: $RECIPE has no golden-checked platform${FILTER_OS:+ for --os $FILTER_OS}, or only excluded ones"
    exit 3
fi

if [[ $MISMATCH -eq 1 ]]; then
    echo ""
    echo "Golden file validation failed. To fix, either:"
    echo ""
    echo "  1. Generate locally (if you have the required toolchain):"
    echo "     ./scripts/regenerate-golden.sh $RECIPE"
    echo ""
    echo "  2. Generate via CI (for cross-platform generation):"
    echo "     gh workflow run generate-golden-files.yml -f recipe=$RECIPE -f commit_back=true -f branch=\$(git branch --show-current)"
    exit 1
fi

# For "both" mode, compare git and R2 golden files for consistency
if [[ "$GOLDEN_SOURCE" == "both" && -n "$R2_GOLDEN_DIR" && -d "$GIT_GOLDEN_DIR" ]]; then
    echo ""
    echo "Comparing git vs R2 golden files for $RECIPE..."
    CONSISTENCY_MISMATCH=0

    # Compare all files that exist in both sources
    for git_file in "$GIT_GOLDEN_DIR"/*.json; do
        [[ -f "$git_file" ]] || continue
        filename=$(basename "$git_file")
        r2_file="$R2_GOLDEN_DIR/$filename"

        if [[ ! -f "$r2_file" ]]; then
            echo "  GIT_ONLY: $filename"
            continue
        fi

        git_hash=$(sha256sum "$git_file" | cut -d' ' -f1)
        r2_hash=$(sha256sum "$r2_file" | cut -d' ' -f1)

        if [[ "$git_hash" != "$r2_hash" ]]; then
            CONSISTENCY_MISMATCH=1
            echo "  MISMATCH: $filename"
            echo "    Git:  $git_hash"
            echo "    R2:   $r2_hash"
        else
            echo "  MATCH: $filename"
        fi
    done

    # Check for files only in R2
    for r2_file in "$R2_GOLDEN_DIR"/*.json; do
        [[ -f "$r2_file" ]] || continue
        filename=$(basename "$r2_file")
        git_file="$GIT_GOLDEN_DIR/$filename"

        if [[ ! -f "$git_file" ]]; then
            echo "  R2_ONLY: $filename"
        fi
    done

    if [[ $CONSISTENCY_MISMATCH -eq 1 ]]; then
        echo ""
        echo "Warning: Git and R2 golden files differ for $RECIPE"
        echo "This may be expected if R2 has newer generated versions."
    fi
fi

if [[ ${#BASE_NOTES[@]} -gt 0 ]]; then
    echo "Nothing stops the change to $RECIPE. See the notes above."
else
    echo "Golden files for $RECIPE are up to date."
fi
exit 0
