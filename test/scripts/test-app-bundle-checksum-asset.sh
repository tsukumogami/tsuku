#!/bin/bash
# End-to-end test of app_bundle's checksum_asset on macOS.
#
# Serves a fixture zip holding a minimal .app, a checksums.txt and a version
# manifest from a local HTTPS server, then installs a recipe that reads the
# zip's SHA-256 from checksums.txt:
#   1. With a checksums.txt whose entry for the zip differs by one hex digit,
#      `tsuku install` must fail at download verification and leave nothing
#      under $TSUKU_HOME/apps or ~/Applications.
#   2. With the matching checksums.txt, `tsuku eval` must put the zip's SHA-256
#      in the plan and `tsuku install` must install the app.
#
# tsuku verifies TLS against the system trust store, which on macOS is the
# keychain, so the script adds its throwaway certificate to the System
# keychain with sudo and removes it on exit. It only does that on a CI runner
# (GITHUB_ACTIONS=true) unless TSUKU_E2E_TRUST_KEYCHAIN=1 is set.
#
# Usage: ./test/scripts/test-app-bundle-checksum-asset.sh [tsuku-binary]
#   tsuku-binary: Path to tsuku binary (default: ./tsuku)
#
# Exit codes:
#   0 - both cases behaved as expected
#   1 - a case failed or the environment is unsuitable

set -euo pipefail

TSUKU="${1:-./tsuku}"
CERT_CN="tsuku-e2e-app-bundle-$$"

if [ "$(uname -s)" != "Darwin" ]; then
    echo "ERROR: this test needs macOS (app_bundle installs only on darwin)"
    exit 1
fi
if [ "${GITHUB_ACTIONS:-}" != "true" ] && [ "${TSUKU_E2E_TRUST_KEYCHAIN:-}" != "1" ]; then
    echo "ERROR: this test adds a certificate to the System keychain; run it on CI or set TSUKU_E2E_TRUST_KEYCHAIN=1"
    exit 1
fi
if [ ! -x "$TSUKU" ]; then
    echo "ERROR: tsuku binary not found or not executable: $TSUKU"
    exit 1
fi
TSUKU="$(cd "$(dirname "$TSUKU")" && pwd)/$(basename "$TSUKU")"

WORK="$(mktemp -d)"
SERVER_PID=""
TRUSTED=""

cleanup() {
    if [ -n "$SERVER_PID" ]; then
        kill "$SERVER_PID" 2>/dev/null || true
    fi
    if [ -n "$TRUSTED" ]; then
        # Deleting the certificate is enough to stop it being trusted.
        # `security remove-trusted-cert -d` is avoided on purpose: it can wait
        # for an authorization prompt, which hangs a CI runner.
        sudo -n security delete-certificate -c "$CERT_CN" /Library/Keychains/System.keychain </dev/null >/dev/null 2>&1 || true
    fi
    # A failed clean-up is reported but never decides the result: under set -e a failing
    # command in an EXIT trap would replace the exit status of the test itself.
    rm -rf -- "$WORK" || echo "WARNING: could not remove temporary folder $WORK" >&2
}
trap cleanup EXIT

fail() {
    echo "FAIL: $*"
    exit 1
}

VERSION="1.0.0"
case "$(uname -m)" in
    arm64) ASSET_ARCH="arm64" ;;
    x86_64) ASSET_ARCH="x64" ;;
    *) fail "unsupported architecture $(uname -m)" ;;
esac
ZIP_NAME="demo-${VERSION}-macos-${ASSET_ARCH}.zip"
SRV="$WORK/srv"
REL="$SRV/releases/download/v${VERSION}"
mkdir -p "$REL" "$WORK/build/Demo.app/Contents/MacOS"

echo "=== Building fixture zip $ZIP_NAME ==="
cat > "$WORK/build/Demo.app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleExecutable</key><string>demo</string>
  <key>CFBundleIdentifier</key><string>dev.tsuku.e2e.demo</string>
  <key>CFBundleName</key><string>Demo</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>1.0.0</string>
</dict>
</plist>
PLIST
printf '#!/bin/sh\necho demo\n' > "$WORK/build/Demo.app/Contents/MacOS/demo"
chmod 755 "$WORK/build/Demo.app/Contents/MacOS/demo"
(cd "$WORK/build" && zip -qry "$REL/$ZIP_NAME" Demo.app)

SHA="$(shasum -a 256 "$REL/$ZIP_NAME" | awk '{print $1}')"
# The same SHA-256 with its first hex digit changed.
FIRST="${SHA:0:1}"
if [ "$FIRST" = "0" ]; then NEW_FIRST="1"; else NEW_FIRST="0"; fi
BAD_SHA="${NEW_FIRST}${SHA:1}"
[ "${#BAD_SHA}" -eq 64 ] && [ "$BAD_SHA" != "$SHA" ] || fail "could not build the mismatching checksum"
OTHER_SHA="$(printf 'other' | shasum -a 256 | awk '{print $1}')"
printf '{"version": "%s"}\n' "$VERSION" > "$SRV/version.json"

write_checksums() {
    printf '%s  demo-%s-linux-x64.tar.gz\n%s  %s\n' "$OTHER_SHA" "$VERSION" "$1" "$ZIP_NAME" > "$REL/checksums.txt"
}

echo "=== Creating and trusting a throwaway TLS certificate ==="
cat > "$WORK/openssl.cnf" <<CNF
[req]
distinguished_name = dn
x509_extensions = v3
prompt = no
[dn]
CN = $CERT_CN
[v3]
subjectAltName = IP:127.0.0.1,DNS:localhost
extendedKeyUsage = serverAuth
keyUsage = critical, digitalSignature, keyEncipherment
basicConstraints = critical, CA:FALSE
CNF
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
    -config "$WORK/openssl.cnf" -keyout "$WORK/key.pem" -out "$WORK/cert.pem" 2>/dev/null
sudo security add-trusted-cert -d -r trustRoot -p ssl -k /Library/Keychains/System.keychain "$WORK/cert.pem"
TRUSTED=1

echo "=== Starting local HTTPS server ==="
python3 -c '
import functools, http.server, ssl, sys
root, cert, key, portfile = sys.argv[1:5]
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=root)
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
server.socket = ctx.wrap_socket(server.socket, server_side=True)
with open(portfile + ".tmp", "w") as f:
    f.write(str(server.server_address[1]))
import os
os.rename(portfile + ".tmp", portfile)
server.serve_forever()
' "$SRV" "$WORK/cert.pem" "$WORK/key.pem" "$WORK/port" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 50); do
    [ -s "$WORK/port" ] && break
    sleep 0.1
done
[ -s "$WORK/port" ] || { cat "$WORK/server.log"; fail "HTTPS server did not start"; }
BASE="https://127.0.0.1:$(cat "$WORK/port")"
curl -fsS "$BASE/version.json" >/dev/null || fail "certificate is not trusted by the system (curl could not fetch $BASE/version.json)"

RECIPE="$WORK/demo-app.toml"
cat > "$RECIPE" <<TOML
[metadata]
name = "demo-app"
description = "Fixture app for the app_bundle checksum_asset end-to-end test"
homepage = "https://tsuku.dev"
supported_os = ["darwin"]

[version]
source = "http_json"
url = "$BASE/version.json"
version_path = "version"

[[steps]]
action = "app_bundle"
url = "$BASE/releases/download/v{version}/demo-{version}-macos-{arch}.zip"
checksum_asset = "checksums.txt"
app_name = "Demo.app"
arch_mapping = { amd64 = "x64" }

[verify]
command = "test -d \$TSUKU_HOME/apps/demo-app-$VERSION.app"
mode = "output"
reason = "the fixture app has no version flag; verification checks the bundle was installed"
TOML

# run_case <name> runs tsuku with a fresh TSUKU_HOME and HOME under $WORK/<name>.
run_case() {
    local name="$1"; shift
    local root="$WORK/$name"
    mkdir -p "$root/tsuku" "$root/home"
    env TSUKU_HOME="$root/tsuku" HOME="$root/home" TSUKU_NO_TELEMETRY=1 TSUKU_NO_UPDATE_CHECK=1 \
        "$TSUKU" "$@"
}

assert_empty() {
    local dir="$1"
    if [ -d "$dir" ] && [ -n "$(ls -A "$dir")" ]; then
        ls -la "$dir"
        fail "$dir is not empty"
    fi
}

echo ""
echo "=== Case 1: checksums.txt entry differs by one hex digit ==="
write_checksums "$BAD_SHA"
set +e
run_case bad install --recipe "$RECIPE" >"$WORK/bad.out" 2>&1
STATUS=$?
set -e
cat "$WORK/bad.out"
[ "$STATUS" -ne 0 ] || fail "install succeeded with a mismatching checksum"
grep -qi "checksum" "$WORK/bad.out" || fail "install did not fail at checksum verification"
grep -q "$SHA" "$WORK/bad.out" || fail "failure output does not show the downloaded file's SHA-256"
assert_empty "$WORK/bad/tsuku/apps"
assert_empty "$WORK/bad/home/Applications"
echo "PASS: install failed at download verification and left nothing behind"

echo ""
echo "=== Case 2: matching checksums.txt ==="
write_checksums "$SHA"
run_case good eval --recipe "$RECIPE" >"$WORK/plan.json"
grep -q "\"checksum\": \"$SHA\"" "$WORK/plan.json" || { cat "$WORK/plan.json"; fail "plan does not carry the zip's SHA-256"; }
if grep -q "checksum_asset" "$WORK/plan.json"; then
    fail "plan still carries checksum_asset"
fi
echo "PASS: plan carries $SHA"

run_case good install --recipe "$RECIPE"
APP="$WORK/good/tsuku/apps/demo-app-$VERSION.app"
[ -f "$APP/Contents/Info.plist" ] || fail "$APP was not installed"
[ -x "$APP/Contents/MacOS/demo" ] || fail "$APP/Contents/MacOS/demo is not executable"
[ -e "$WORK/good/home/Applications/Demo.app" ] || fail "Applications/Demo.app was not created in the scratch HOME"
echo "PASS: app installed to $APP and linked from ~/Applications"

echo ""
echo "All app_bundle checksum_asset end-to-end checks passed"
