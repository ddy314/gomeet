#!/bin/sh
# Credentials stay in a separate client.json. A Go-only build can use
# compatible components from the matching release.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
export CGO_ENABLED=0 GOARCH=amd64
build_client() {
    platform=$1
    output=$2
    ldflags="-s -w $3"
    tags=
    if [ -n "${GOMEET_VERSION:-}" ]; then
        tags=mygo_updates
        pkg=github.com/egoist/mygo
        feed=https://github.com/ddy314/gomeet/releases/latest/download/update-$platform-amd64.json
        ldflags="$ldflags -X $pkg.production=1 -X $pkg.packageIdentifier=io.github.ddy314.gomeet -X $pkg.packageVersion=$GOMEET_VERSION"
        ldflags="$ldflags -X $pkg.packageUpdateKey=$(cat scripts/update.pub) -X $pkg.packageUpdateFeed=$feed"
    fi
    GOOS="$platform" go build -trimpath -tags "$tags" -ldflags "$ldflags" -o "$output" .
}
build_client linux dist/gomeet ''
build_client windows dist/GoMeet.exe '-H windowsgui'
if [ "$(uname -s)" = Linux ] && [ "${GOMEET_PREBUILT:-0}" != 1 ]; then
    if command -v nasm >/dev/null && command -v g++ >/dev/null && pkg-config --exists libva-drm libdrm; then
        ./scripts/build-media.sh || echo 'Could not build the native H.264 engine.' >&2
    fi
    if command -v cc >/dev/null; then
        ./scripts/build-pipewire.sh || echo 'Some native capture components are unavailable.' >&2
    fi
    if pkg-config --exists webrtc-audio-processing-1 || [ "${GOMEET_AEC_SOURCE:-0}" = 1 ]; then
        ./scripts/build-aec.sh || echo 'Could not build AEC3.' >&2
    fi
fi
for lib in gomeet-media gomeet-aec libgomeet-pw libgomeet-gst libgomeet-v4l2; do
    [ -f "dist/$lib.so" ] || echo "Missing $lib.so. See docs/media.md for setup." >&2
done
