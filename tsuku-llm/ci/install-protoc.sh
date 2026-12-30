#!/usr/bin/env bash
set -euo pipefail

# Installs protoc, the protobuf compiler that tsuku-llm's build.rs runs, on a CI runner.
# The build-llm jobs of llm-build.yml and release.yml both call it. It lives under tsuku-llm/
# because that folder is in both jobs' sparse checkout and in llm-build.yml's paths.
#
# Intel Macs get the ready-made binary from protobuf's own release. Homebrew has no Intel
# bottles for new versions any more, so `brew install protobuf` compiled protobuf, abseil and
# cmake there, for 28 to 52 minutes (#2878). The build needs only the binary: nothing links
# protobuf's libraries, and the cmake that llama.cpp needs comes with the runner image.
#
# macOS's /bin/bash is 3.2, so keep to what it understands.

# 37.0 is the version Homebrew was compiling here. The build needs nothing newer.
# To change the version, download the new zip, measure it with `shasum -a 256`, and compare
# the sum with the digest GitHub shows for that release file. No pull request builds
# darwin-amd64, so also start llm-build.yml by hand on the branch that changes the version.
VERSION="37.0"
SHA256="2ae4e1a0ca71e5739b744671869cce9fde774191d49da2fe88a945c2f8429cea"
FILE="protoc-${VERSION}-osx-x86_64.zip"
URL="https://github.com/protocolbuffers/protobuf/releases/download/v${VERSION}/${FILE}"

# Seconds to wait after each failed attempt but the last. GitHub answers 503 now and then,
# for longer than a few seconds. The zip is about 3 MB, so an attempt that takes a minute is
# stuck. All five attempts fit in 8 minutes, or 15 with the second download after a wrong
# checksum, well inside the job's timeout.
PAUSES="10 20 40 80"
ATTEMPT_LIMIT=60

# download <target>: fetches URL, or ends the job.
download() {
  local target="$1" attempt=0 status code pause
  for pause in $PAUSES last; do
    attempt=$((attempt + 1))
    status=0
    code=$(curl --fail --silent --show-error --location \
      --connect-timeout 15 --max-time "$ATTEMPT_LIMIT" \
      --output "$target" --write-out '%{http_code}' "$URL") || status=$?
    if [ "$status" -eq 0 ]; then
      return 0
    fi
    echo "Attempt $attempt to download $FILE failed (curl exit $status, HTTP ${code:-none})." >&2
    # GitHub refused the request itself, a 404 above all, so asking again can't help. 408
    # (timeout) and 429 (too many requests) do pass.
    case "$code" in
      408 | 429) ;;
      4??)
        echo "::error::Could not download $URL: HTTP $code." >&2
        exit 1
        ;;
    esac
    if [ "$pause" != "last" ]; then
      echo "Trying again in $pause seconds." >&2
      sleep "$pause"
    fi
  done
  echo "::error::Could not download $URL after $attempt attempts (last: curl exit $status, HTTP ${code:-none})." >&2
  exit 1
}

install_release_binary() {
  local work dir try sum=""
  work=$(mktemp -d "${RUNNER_TEMP:?}/protoc.XXXXXX")
  dir="$work/protoc-$VERSION"

  # A damaged download gets one more try. Nothing is unpacked before the sum matches.
  for try in 1 2; do
    download "$work/$FILE"
    sum=$(shasum -a 256 "$work/$FILE")
    sum="${sum%% *}"
    if [ "$sum" = "$SHA256" ]; then
      break
    fi
    echo "Download $try of $FILE has the wrong SHA-256: $sum" >&2
  done
  if [ "$sum" != "$SHA256" ]; then
    echo "::error::$FILE has the wrong SHA-256: expected $SHA256, got $sum. Nothing from it was run." >&2
    exit 1
  fi

  unzip -q "$work/$FILE" -d "$dir"
  "$dir/bin/protoc" --version
  # llama.cpp is built with the image's cmake. Show which one, and stop here if it's gone.
  if ! command -v cmake; then
    echo "::error::cmake is missing from the runner image, and llama.cpp needs it to build." >&2
    exit 1
  fi
  cmake --version
  echo "$dir/bin" >> "${GITHUB_PATH:?}"
}

case "$(uname -s)-$(uname -m)" in
  Darwin-x86_64)
    install_release_binary
    ;;
  Darwin-*)
    brew install protobuf
    ;;
  *)
    sudo apt-get update
    sudo apt-get install -y protobuf-compiler
    ;;
esac
