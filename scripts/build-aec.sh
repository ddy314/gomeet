#!/usr/bin/env bash
# Native WebRTC AEC3 bridge. Linux uses the system APM unless a portable
# release build requests a private, statically linked copy of APM 1.3.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p dist
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
pkg=webrtc-audio-processing-1
if [[ ${GOMEET_AEC_SOURCE:-0} == 1 && $(uname -s) == Linux ]]; then
    curl --fail --location --silent --show-error --retry 2 --max-time 120 \
        https://deb.debian.org/debian/pool/main/w/webrtc-audio-processing/webrtc-audio-processing_1.3.orig.tar.gz \
        -o "$work/webrtc.tar.gz"
    echo "95552fc17faa0202133707bbb3727e8c2cf64d4266fe31bfdb2298d769c1db75  $work/webrtc.tar.gz" | sha256sum -c -
    tar xzf "$work/webrtc.tar.gz" -C "$work"
    meson setup "$work/build" "$work/webrtc-audio-processing-1.3" \
        --prefix="$work/local" --libdir=lib --buildtype=release --default-library=static \
        --wrap-mode=nodownload -Dcpp_args='-include cstdint -include algorithm -include limits -include cstring'
    ninja -C "$work/build" -j "${GOMEET_BUILD_JOBS:-4}" install
    export PKG_CONFIG_PATH="$work/local/lib/pkgconfig:${PKG_CONFIG_PATH:-}"
fi
pkg-config --atleast-version=1.0 "$pkg" || {
    pkg-config --print-errors --cflags "$pkg" >&2 || true
    echo "Install WebRTC Audio Processing 1.x and Abseil development files." >&2
    exit 1
}
flags=(-std=c++17 -O2 -shared -s)
case $(uname -s) in
    Linux)
        name=gomeet-aec.so
        flags+=(-fPIC -fvisibility=hidden -Wl,-z,defs,--as-needed,--exclude-libs,ALL)
        ;;
    MINGW*|MSYS*)
        name=gomeet-aec.dll
        flags+=(-Wl,--as-needed)
        ;;
    *) exit 1 ;;
esac
# shellcheck disable=SC2046
"${CXX:-g++}" "${flags[@]}" native/aec/aec.cpp $(pkg-config --cflags --libs "$pkg") -o "$work/$name"
if [[ $name == *.dll ]]; then
    # Resolve only imports in the selected MinGW prefix. Do not copy system
    # DLLs. Walk dependencies recursively to include the GCC runtime.
    declare -A seen
    bundle() {
        local file=$1 dep
        while read -r dep; do
            [[ -f "$MINGW_PREFIX/bin/$dep" && -z ${seen[$dep]:-} ]] || continue
            seen[$dep]=1
            cp "$MINGW_PREFIX/bin/$dep" "dist/$dep"
            bundle "$MINGW_PREFIX/bin/$dep"
        done < <(objdump -p "$file" | awk '/DLL Name:/{print $3}' | tr -d '\r')
    }
    bundle "$work/$name"
fi
cp native/aec/COPYING dist/WebRTC-Audio-Processing-LICENSE.txt
stage=$(mktemp "dist/.$name.XXXXXXXX")
cp "$work/$name" "$stage"
chmod 755 "$stage"
mv -f "$stage" "dist/$name"
echo "Built dist/$name"
