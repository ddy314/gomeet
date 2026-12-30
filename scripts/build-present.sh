#!/bin/sh
# Optional libmpv GPU fullscreen surface for Linux.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
flags=$(pkg-config --cflags --libs mpv)
"${CXX:-c++}" -O2 -Wall -Wextra -std=c++17 native/present/main.cpp -o "dist/gomeet-present" $flags
