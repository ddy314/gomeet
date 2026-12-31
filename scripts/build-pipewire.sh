#!/bin/sh
# The audio and video libraries are independent. Missing drivers at runtime
# leave the other half functional.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
tmp=dist/.gomeet-pw.$$
trap 'rm -f "$tmp"' EXIT
build() {
    pkg=$1
    name=$2
    flags=$(pkg-config --cflags --libs $pkg) || return 1
    "${CC:-cc}" -std=gnu11 -O2 -Wall -Wextra -fPIC -shared -Wl,-z,defs -o "$tmp" "native/pipewire/$name.c" $flags || return 1
    mv -f "$tmp" "dist/libgomeet-$name.so"
}
result=0
if "${CC:-cc}" -std=gnu11 -O2 -Wall -Wextra -fPIC -shared -Wl,-z,defs -o "$tmp" native/pipewire/v4l2.c; then
    mv -f "$tmp" dist/libgomeet-v4l2.so
else
    result=1
fi
build libpipewire-0.3 pw || result=1
build 'gstreamer-app-1.0 gstreamer-video-1.0' gst || result=1
exit "$result"
