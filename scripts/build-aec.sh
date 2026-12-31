#!/usr/bin/env bash
# Native WebRTC AEC3 bridge. Linux uses the system APM unless a portable
# release build requests a private, statically linked copy of APM 1.3.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p dist
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
pkg=webrtc-audio-processing-1
link_mode=()
if [[ ${GOMEET_AEC_SOURCE:-0} == 1 && $(uname -s) == Linux ]]; then
    curl --fail --location --silent --show-error --retry 2 --max-time 120 \
        https://deb.debian.org/debian/pool/main/w/webrtc-audio-processing/webrtc-audio-processing_1.3.orig.tar.gz \
        -o "$work/webrtc.tar.gz"
    echo "95552fc17faa0202133707bbb3727e8c2cf64d4266fe31bfdb2298d769c1db75  $work/webrtc.tar.gz" | sha256sum -c -
    tar xzf "$work/webrtc.tar.gz" -C "$work"
    # Ubuntu's shared Abseil has a release-specific SONAME. Build the
    # static PIC version pinned in APM's subprojects/abseil-cpp.wrap so
    # the same bridge also loads on non-Ubuntu desktops.
    curl --fail --location --silent --show-error --retry 2 --max-time 120 \
        https://codeload.github.com/abseil/abseil-cpp/tar.gz/refs/tags/20230125.1 \
        -o "$work/abseil.tar.gz"
    echo "81311c17599b3712069ded20cca09a62ab0bf2a89dfa16993786c8782b7ed145  $work/abseil.tar.gz" | sha256sum -c -
    tar xzf "$work/abseil.tar.gz" -C "$work"
    cmake -S "$work/abseil-cpp-20230125.1" -B "$work/absl" -G Ninja \
        -DCMAKE_POLICY_VERSION_MINIMUM=3.5 -DCMAKE_CXX_STANDARD=17 -DCMAKE_BUILD_TYPE=Release \
        -DCMAKE_POSITION_INDEPENDENT_CODE=ON -DBUILD_SHARED_LIBS=OFF -DABSL_ENABLE_INSTALL=ON \
        -DABSL_PROPAGATE_CXX_STD=ON -DCMAKE_INSTALL_PREFIX="$work/local" -DCMAKE_INSTALL_LIBDIR=lib \
        -DCMAKE_CXX_FLAGS="-include cstdint -include limits -include algorithm"
    ninja -C "$work/absl" -j "${GOMEET_BUILD_JOBS:-4}" install
    cp "$work/abseil-cpp-20230125.1/LICENSE" dist/Abseil-LICENSE.txt
    export PKG_CONFIG_PATH="$work/local/lib/pkgconfig:${PKG_CONFIG_PATH:-}"
    link_mode=(--static)
    meson setup "$work/build" "$work/webrtc-audio-processing-1.3" \
        --prefix="$work/local" --libdir=lib --buildtype=release --default-library=static \
        --wrap-mode=nodownload -Dcpp_args='-include cstdint -include algorithm -include limits -include cstring'
    ninja -C "$work/build" -j "${GOMEET_BUILD_JOBS:-4}" install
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
"${CXX:-g++}" "${flags[@]}" native/aec/aec.cpp $(pkg-config "${link_mode[@]}" --cflags --libs "$pkg") -o "$work/$name"
if [[ ${#link_mode[@]} -gt 0 ]] && readelf -d "$work/$name" | grep -E 'NEEDED.*(libabsl|libwebrtc)'; then
    echo "Nonportable audio library dependency" >&2
    exit 1
fi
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
    cp "$MINGW_PREFIX/share/licenses/abseil-cpp/LICENSE" dist/Abseil-LICENSE.txt
fi
cp native/aec/COPYING dist/WebRTC-Audio-Processing-LICENSE.txt
stage=$(mktemp "dist/.$name.XXXXXXXX")
cp "$work/$name" "$stage"
chmod 755 "$stage"
mv -f "$stage" "dist/$name"
echo "Built dist/$name"
