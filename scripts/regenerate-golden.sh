#!/usr/bin/env bash
# Regenerate golden files for a single recipe
# Usage: ./scripts/regenerate-golden.sh <recipe> [--version <ver>] [--os <os>] [--arch <arch>] [--recipe <path>] [--category <embedded|registry>]
#
# Golden files are organized by category:
#   - Embedded recipes: testdata/golden/plans/embedded/<recipe>/
#   - Registry recipes: testdata/golden/plans/<letter>/<recipe>/
#
# Examples:
#   ./scripts/regenerate-golden.sh go                    # auto-detects embedded
#   ./scripts/regenerate-golden.sh fzf                   # auto-detects registry
#   ./scripts/regenerate-golden.sh fzf --version 0.60.0
#   ./scripts/regenerate-golden.sh fzf --os linux --arch amd64
#   ./scripts/regenerate-golden.sh build-tools-system --recipe testdata/recipes/build-tools-system.toml
#
# Exit codes:
#   0: Success: every requested file was generated
#   1: Invalid arguments, recipe not found, or at least one file failed to generate
#   2: No platforms match filters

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
    exit 1
fi

# Script location for relative paths
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

# Paths
RECIPE_BASE="$REPO_ROOT/internal/recipe/recipes"
GOLDEN_BASE="$REPO_ROOT/testdata/golden/plans"
TSUKU="$REPO_ROOT/tsuku"

# Take every recipe tsuku looks up by name, dependencies included, from this checkout.
# The published recipes can lag behind it: right after a merge, or on a branch.
export TSUKU_REGISTRY_URL="$REPO_ROOT"

# The background updater inherits that address and would update the tools installed on
# this machine from this checkout's recipes. The first setting stops it from looking for
# updates, the other two from installing one it found earlier.
export TSUKU_NO_UPDATE_CHECK=1 CI=true TSUKU_AUTO_UPDATE=0

# What the last tsuku command wrote to stderr
TSUKU_ERR=$(mktemp)
# The plan that told which version an install picks, and the platform it's for
PICKED_PLAN=$(mktemp)
PICKED_FOR=""
trap 'rm -f "$TSUKU_ERR" "$PICKED_PLAN"' EXIT

# Parse arguments
RECIPE=""
FILTER_VERSION=""
FILTER_OS=""
FILTER_ARCH=""
CUSTOM_RECIPE_PATH=""
CATEGORY=""

while [[ $# -gt 0 ]]; do
    case "$1" in
        --version)   FILTER_VERSION="$2"; shift 2 ;;
        --os)        FILTER_OS="$2"; shift 2 ;;
        --arch)      FILTER_ARCH="$2"; shift 2 ;;
        --recipe)    CUSTOM_RECIPE_PATH="$2"; shift 2 ;;
        --category)  CATEGORY="$2"; shift 2 ;;
        -h|--help)
            echo "Usage: $0 <recipe> [--version <ver>] [--os <os>] [--arch <arch>] [--recipe <path>] [--category <embedded|registry>]"
            echo ""
            echo "Regenerate golden files for a recipe."
            echo ""
            echo "Options:"
            echo "  --version <ver>   Only regenerate for specific version"
            echo "  --os <os>         Only regenerate for specific OS (linux, darwin)"
            echo "  --arch <arch>     Only regenerate for specific arch (amd64, arm64)"
            echo "  --recipe <path>   Use custom recipe path (e.g., testdata/recipes/foo.toml)"
            echo "  --category <cat>  Force category (embedded or registry). Auto-detected if not specified."
            exit 0
            ;;
        -*)        echo "Unknown flag: $1" >&2; exit 1 ;;
        *)         RECIPE="$1"; shift ;;
    esac
done

# Validate arguments
if [[ -z "$RECIPE" ]]; then
    echo "Usage: $0 <recipe> [--version <ver>] [--os <os>] [--arch <arch>]" >&2
    exit 1
fi

# Build tsuku if not present
if [[ ! -x "$TSUKU" ]]; then
    echo "Building tsuku..."
    (cd "$REPO_ROOT" && go build -o tsuku ./cmd/tsuku)
fi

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

# Validate recipe exists
if [[ ! -f "$RECIPE_PATH" ]]; then
    echo "Recipe not found: $RECIPE_PATH" >&2
    exit 1
fi

# Create golden directory
mkdir -p "$GOLDEN_DIR"

# Get supported platforms as JSON objects (preserving linux_family if present)
# Format: {"os":"linux","arch":"amd64"} or {"os":"linux","arch":"amd64","linux_family":"debian"}
PLATFORMS_JSON=$("$TSUKU" info --recipe "$RECIPE_PATH" --metadata-only --json | \
    jq -c '.supported_platforms[]')

if [[ -z "$PLATFORMS_JSON" ]]; then
    echo "No supported platforms found for $RECIPE"
    exit 0
fi

# Apply platform filters and build list of platform descriptors
# Each descriptor is: os:arch:family (family may be empty)
PLATFORMS=""
ALL_PLATFORMS=""  # For cleanup logic later
while IFS= read -r platform_json; do
    os=$(echo "$platform_json" | jq -r '.os')
    arch=$(echo "$platform_json" | jq -r '.arch')
    family=$(echo "$platform_json" | jq -r '.linux_family // empty')

    # Skip linux-arm64 (no CI runner)
    if [[ "$os" == "linux" && "$arch" == "arm64" ]]; then
        continue
    fi

    # Build platform string for cleanup check (family-aware uses os-family-arch, agnostic uses os-arch)
    if [[ -n "$family" ]]; then
        ALL_PLATFORMS="$ALL_PLATFORMS $os-$family-$arch"
    else
        ALL_PLATFORMS="$ALL_PLATFORMS $os-$arch"
    fi

    # Apply filters
    if [[ -n "$FILTER_OS" && "$os" != "$FILTER_OS" ]]; then
        continue
    fi
    if [[ -n "$FILTER_ARCH" && "$arch" != "$FILTER_ARCH" ]]; then
        continue
    fi

    # Add to filtered platforms list (format: os:arch:family)
    PLATFORMS="$PLATFORMS $os:$arch:$family"
done <<< "$PLATFORMS_JSON"

PLATFORMS=$(echo "$PLATFORMS" | xargs)
ALL_PLATFORMS=$(echo "$ALL_PLATFORMS" | xargs)

if [[ -z "$PLATFORMS" ]]; then
    echo "No platforms match filters (--os=$FILTER_OS, --arch=$FILTER_ARCH)" >&2
    exit 2
fi

# make_plan <os:arch:family> [<tsuku eval argument>...]: the recipe's plan for that platform,
# without what it needs only at run time, which no golden file has
make_plan() {
    local os arch family
    IFS=: read -r os arch family <<< "$1"
    shift
    local args=(--recipe "$RECIPE_PATH" --os "$os" --arch "$arch" --install-deps --no-runtime-deps "$@")
    if [[ -n "$family" ]]; then
        args+=(--linux-family "$family")
    fi
    "$TSUKU" eval "${args[@]}" 2>"$TSUKU_ERR"
}

# Determine versions to regenerate
if [[ -n "$FILTER_VERSION" ]]; then
    # Normalize version (add v prefix if missing for filename)
    if [[ "$FILTER_VERSION" != v* ]]; then
        VERSION_FOR_FILE="v$FILTER_VERSION"
    else
        VERSION_FOR_FILE="$FILTER_VERSION"
    fi
    VERSIONS="$VERSION_FOR_FILE"
elif [[ -d "$GOLDEN_DIR" ]] && ls "$GOLDEN_DIR"/*.json >/dev/null 2>&1; then
    # Extract versions from existing files (with v prefix)
    # For family-aware files: v1.0.0-linux-debian-amd64.json -> version is before last 3 components
    # For family-agnostic files: v0.60.0-linux-amd64.json -> version is before last 2 components
    # Detection: check if second-from-last component is a known family (e.g., debian in linux-debian-amd64)
    VERSIONS=$(for f in "$GOLDEN_DIR"/*.json; do
        filename=$(basename "$f" .json)
        # Count components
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
            # Family-agnostic: version is everything before last 2 components
            echo "$filename" | rev | cut -d'-' -f3- | rev
        fi
    done | sort -u)
else
    # Take the version an install picks. `tsuku versions` can't tell: it lists prereleases
    # too, and the newest of them comes first. Making a plan downloads the recipe's files,
    # so this one is kept and used below.
    PICKED_FOR="${PLATFORMS%% *}"
    if ! make_plan "$PICKED_FOR" > "$PICKED_PLAN"; then
        echo "Could not resolve latest version for $RECIPE: tsuku eval failed" >&2
        grep -v '^[[:space:]]*$' "$TSUKU_ERR" | tail -3 | sed 's/^/    /' >&2 || true
        exit 1
    fi
    LATEST=$(jq -r '.version // empty' "$PICKED_PLAN" || true)
    if [[ -z "$LATEST" ]]; then
        echo "Could not resolve latest version for $RECIPE: the plan names no version" >&2
        exit 1
    fi
    # What tsuku calls the version of a recipe without a version source. A plan stored
    # under it would never change with the program, so it would check nothing.
    if [[ "$LATEST" == dev ]]; then
        echo "The recipe $RECIPE names no version to store a plan for" >&2
        exit 1
    fi
    # Ensure version has v prefix for filename consistency
    if [[ "$LATEST" != v* ]]; then
        LATEST="v$LATEST"
    fi
    VERSIONS="$LATEST"
fi

# Regenerate for each version/platform combination. A file that fails to generate is
# counted and fails the script at the end, after the rest have been attempted; it used to
# print "Failed" and exit 0, so callers published less than they asked for without knowing.
GENERATED=0
FAILED=()
for VERSION in $VERSIONS; do
    # Remove v prefix for tsuku eval (it expects version without v)
    VERSION_NO_V="${VERSION#v}"

    echo "Regenerating $RECIPE@$VERSION..."

    for platform_desc in $PLATFORMS; do
        # Parse platform descriptor (os:arch:family)
        os="${platform_desc%%:*}"
        rest="${platform_desc#*:}"
        arch="${rest%%:*}"
        family="${rest#*:}"

        # Determine output filename based on whether family is present
        if [[ -n "$family" ]]; then
            OUTPUT="$GOLDEN_DIR/${VERSION}-${os}-${family}-${arch}.json"
        else
            OUTPUT="$GOLDEN_DIR/${VERSION}-${os}-${arch}.json"
        fi

        if [[ "$platform_desc" == "$PICKED_FOR" ]]; then
            plan=(cat "$PICKED_PLAN")
        else
            plan=(make_plan "$platform_desc" --version "$VERSION_NO_V")
            # Use --pin-from when an existing golden file exists so dependency
            # versions stay pinned (matches validate-golden.sh behavior).
            if [[ -f "$OUTPUT" ]]; then
                plan+=(--pin-from "$OUTPUT")
            fi
        fi

        if "${plan[@]}" | jq 'del(.generated_at, .recipe_source)' > "$OUTPUT.tmp"; then
            mv "$OUTPUT.tmp" "$OUTPUT"
            echo "  Generated: $OUTPUT"
            GENERATED=$((GENERATED + 1))
        else
            rm -f "$OUTPUT.tmp"
            echo "  Failed: $OUTPUT" >&2
            # The reason, which used to be discarded with eval's stderr.
            grep -v '^[[:space:]]*$' "$TSUKU_ERR" | tail -3 | sed 's/^/    /' >&2
            FAILED+=("$(basename "$OUTPUT")")
        fi
    done
done

# Clean up files for unsupported platforms (only when no filters applied)
if [[ -z "$FILTER_OS" && -z "$FILTER_ARCH" && -z "$FILTER_VERSION" ]]; then
    if [[ -d "$GOLDEN_DIR" ]]; then
        find "$GOLDEN_DIR" -name "*.json" | while read -r file; do
            # Extract platform from filename
            # Family-aware: v1.0.0-linux-debian-amd64.json -> linux-debian-amd64
            # Family-agnostic: v0.60.0-linux-amd64.json -> linux-amd64
            # Detection: check if second-from-last component is a known family
            filename=$(basename "$file" .json)
            num_parts=$(echo "$filename" | tr '-' '\n' | wc -l)

            if [[ $num_parts -ge 4 ]]; then
                # Check second-from-last: in linux-debian-amd64, that's "debian"
                second_from_last=$(echo "$filename" | rev | cut -d'-' -f2 | rev)
                if [[ "$second_from_last" =~ ^(debian|rhel|arch|alpine|suse)$ ]]; then
                    # Family-aware: platform is last 3 components (os-family-arch)
                    platform=$(echo "$filename" | rev | cut -d'-' -f1,2,3 | rev)
                else
                    # Family-agnostic: platform is last 2 components (os-arch)
                    platform=$(echo "$filename" | rev | cut -d'-' -f1,2 | rev)
                fi
            else
                # Family-agnostic: platform is last 2 components
                platform=$(echo "$filename" | rev | cut -d'-' -f1,2 | rev)
            fi

            if ! grep -qw "$platform" <<< "$ALL_PLATFORMS"; then
                echo "  Removing unsupported: $file"
                rm -f "$file"
            fi
        done
    fi
fi

if [[ ${#FAILED[@]} -gt 0 ]]; then
    echo "Generated $GENERATED file(s); ${#FAILED[@]} failed: ${FAILED[*]}" >&2
    exit 1
fi
echo "Done: generated $GENERATED file(s)."
