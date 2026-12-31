#!/usr/bin/env bash
# Compact H.264 shared library. No ffmpeg/ffprobe executable, demuxer,
# network protocol or AV device. Use --windows on a Linux cross builder.
set -euo pipefail
cd "$(dirname "$0")/.."
base=$PWD
mkdir -p dist
jobs=${GOMEET_BUILD_JOBS:-6}
cache=${GOMEET_BUILD_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/gomeet}
mkdir -p "$cache"
cache=$(cd "$cache" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work"
fetch() {
    local name=$1 url=$2 sha=$3 file="$cache/$3"
    if ! echo "$sha  $file" | sha256sum -c --status 2>/dev/null; then
        curl -fsSL --retry 3 --max-time 180 "$url" -o download
        echo "$sha  download" | sha256sum -c -
        mv download "$file"
    fi
    mkdir "$name"
    tar -xf "$file" --strip-components=1 -C "$name"
}
fetch ff https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz 8155bdaf6640bfcec206d543a152832d1737a225eb64edf7d9e4f912f0f04bac
fetch oh https://codeload.github.com/cisco/openh264/tar.gz/refs/tags/v2.6.0 558544ad358283a7ab2930d69a9ceddf913f4a51ee9bf1bfb9e377322af81a69
fetch nv https://codeload.github.com/FFmpeg/nv-codec-headers/tar.gz/refs/tags/n13.0.19.0 86d15d1a7c0ac73a0eafdfc57bebfeba7da8264595bf531cf4d8db1c22940116
make -s -C nv install PREFIX="$work/local"
export PKG_CONFIG_PATH="$work/local/lib/pkgconfig:${PKG_CONFIG_PATH:-}"
prefix=
platform=()
target=()
link=(-shared -s -Wl,--gc-sections,--exclude-libs,ALL)
if [[ ${1:-} == --windows || ${OS:-} == Windows_NT || $(uname -s) == MINGW* ]];then
    name=gomeet-media.dll
    if [[ $(uname -s) == Linux ]];then
        prefix=x86_64-w64-mingw32-
        target+=(--cross-prefix="$prefix" --enable-cross-compile --target-os=mingw32 --arch=x86_64 --pkg-config=pkg-config)
    fi
    target+=(--enable-d3d11va --enable-mediafoundation --enable-hwaccel=h264_d3d11va,h264_nvdec --enable-encoder=h264_nvenc,h264_mf)
    platform+=(OS=mingw_nt ARCH=x86_64 CC=${prefix}gcc CXX=${prefix}g++ AR=${prefix}ar)
    link+=(-static -static-libstdc++ -static-libgcc)
else
    name=gomeet-media.so
    target+=(--enable-vaapi --enable-libdrm --enable-hwaccel=h264_vaapi,h264_nvdec --enable-encoder=h264_nvenc,h264_vaapi)
    link+=(-fPIC -fvisibility=hidden -Wl,-z,defs)
fi
make -s -C oh -j"$jobs" "${platform[@]}" libopenh264.a CFLAGS="-fPIC -O2 -fvisibility=hidden"
(
    cd ff
    ./configure --disable-autodetect --disable-everything --disable-programs --disable-doc --disable-avdevice \
       --disable-avformat --disable-avfilter --disable-swresample --disable-debug --enable-decoder=h264 \
       --enable-pic --enable-small --enable-ffnvcodec --enable-nvenc --enable-nvdec \
       --extra-cflags="-ffunction-sections -fdata-sections -fvisibility=hidden" "${target[@]}" || { tail -50 ffbuild/config.log; exit 1; }
    make -s -j"$jobs" libavcodec/libavcodec.a libswscale/libswscale.a libavutil/libavutil.a
)
libs=$(sed -nE 's/^EXTRALIBS-(avcodec|avutil|swscale)=//p' ff/ffbuild/config.mak)
"${prefix}g++" -std=c++17 -O2 -Iff -Ioh/codec/api "${link[@]}" -o "$name" "$base/native/media/codec.cpp" \
    ff/libavcodec/libavcodec.a ff/libswscale/libswscale.a ff/libavutil/libavutil.a oh/libopenh264.a $libs
cp ff/COPYING.LGPLv2.1 "$base/dist/FFmpeg-LICENSE.txt"
cp oh/LICENSE "$base/dist/OpenH264-LICENSE.txt"
sed -n '1,26p' nv/include/ffnvcodec/nvEncodeAPI.h >"$base/dist/NV-headers-LICENSE.txt"
cp "$base/docs/media.md" "$base/dist/Media.md"
stage=$(mktemp "$base/dist/.$name.XXXXXXXX")
cp "$name" "$stage"
chmod 755 "$stage"
mv -f "$stage" "$base/dist/$name"
echo "Built dist/$name"
