#!/bin/sh
# Optional libmpv GPU fullscreen surface for Linux.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
tmp="dist/.gomeet-present.$$"
trap 'rm -f "$tmp"' EXIT
flags=$(pkg-config --cflags --libs mpv)
"${CXX:-c++}" -O2 -Wall -Wextra -std=c++17 native/present/main.cpp -o "$tmp" $flags
mv -f "$tmp" dist/gomeet-present
echo "Built dist/gomeet-present."
