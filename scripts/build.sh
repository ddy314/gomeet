#!/bin/sh
# Credentials stay in a separate client.json. A Go-only build can use
# compatible components from the matching release.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
export CGO_ENABLED=0 GOARCH=amd64
GOOS=linux go build -trimpath -ldflags '-s -w' -o dist/gomeet .
GOOS=windows go build -trimpath -ldflags '-s -w -H windowsgui' -o dist/GoMeet.exe .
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
