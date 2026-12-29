#!/bin/sh
# Build the Linux and Windows clients for one private deployment.
set -eu
profile=${1:-${GOMEET_PROFILE:-}}
if [ ! -r "$profile" ]; then
  echo "Usage: $0 /path/to/client.json" >&2
  exit 1
fi
umask 077
build=$(mktemp -d /tmp/gomeet-build.XXXXXXXX)
trap 'rm -f "$build/profile.go" "$build/overlay.json"; rmdir "$build"' EXIT
(
  cd "$(dirname "$0")/.."
  go run ./scripts/profile.go
) < "$profile" > "$build/profile.go"
cd "$(dirname "$0")/.."
printf '{"Replace":{"internal/desktop/profile.go":"%s/profile.go"}}' "$build" > "$build/overlay.json"
mkdir -p dist
export CGO_ENABLED=0 GOARCH=amd64
GOOS=linux go build -overlay "$build/overlay.json" -trimpath -ldflags '-s -w' -o dist/gomeet .
GOOS=windows go build -overlay "$build/overlay.json" -trimpath -ldflags '-s -w -H windowsgui' -o dist/GoMeet.exe .
