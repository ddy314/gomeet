#!/bin/sh
# Both executables are generic. Credentials stay in a separate client.json.
set -eu
cd "$(dirname "$0")/.."
mkdir -p dist
export CGO_ENABLED=0 GOARCH=amd64
GOOS=linux go build -trimpath -ldflags '-s -w' -o dist/gomeet .
GOOS=windows go build -trimpath -ldflags '-s -w -H windowsgui' -o dist/GoMeet.exe .
