#!/bin/sh
# Both executables are generic. Credentials stay in a separate client.json.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
export CGO_ENABLED=0 GOARCH=amd64
GOOS=linux go build -trimpath -ldflags '-s -w' -o dist/gomeet .
GOOS=windows go build -trimpath -ldflags '-s -w -H windowsgui' -o dist/GoMeet.exe .
if [ "$(uname -s)" = Linux ]; then
    if command -v "${CXX:-c++}" >/dev/null && command -v pkg-config >/dev/null && pkg-config --exists mpv; then
        ./scripts/build-present.sh || echo "GPU viewer build failed. FFmpeg playback is available." >&2
    else
        echo "Skipping GPU viewer build (requires C++17, pkg-config and libmpv development files)." >&2
    fi
fi
