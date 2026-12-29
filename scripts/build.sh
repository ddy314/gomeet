#!/bin/sh
# Build standalone x64 clients. The optional address is public in the binaries.
set -eu
cd "$(dirname "$0")/.."
server=${GOMEET_SIGNAL:-}
case "$server" in
  "" ) flags="-s -w" ;;
  wss://*|https://*)
    case "$server" in
      *[!a-zA-Z0-9./:-]*) echo "Expected a Worker origin" >&2; exit 1 ;;
    esac
    flags="-s -w -X main.defaultServer=$server" ;;
  *) echo "Expected a wss:// or https:// Worker origin" >&2; exit 1 ;;
esac
mkdir -p dist
export CGO_ENABLED=0 GOARCH=amd64
GOOS=linux go build -trimpath -ldflags "$flags" -o dist/gomeet .
GOOS=windows go build -trimpath -ldflags "$flags -H windowsgui" -o dist/GoMeet.exe .
