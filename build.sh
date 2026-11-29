#!/bin/sh
# Builds a release: ./build.sh 1.1.0 owner/repo
# Produces dist/ArenaRecorder.exe and dist/ArenaRecorder.exe.sha256 to attach
# to a GitHub release tagged v<version> (the updater looks for those two names).
set -e
VERSION="${1:?version, e.g. 1.1.0}"
REPO="${2:-}"
mkdir -p dist
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath \
  -ldflags "-H=windowsgui -s -w -X main.version=$VERSION -X main.updateRepo=$REPO" \
  -o dist/ArenaRecorder.exe .
(cd dist && sha256sum ArenaRecorder.exe > ArenaRecorder.exe.sha256)
echo "Built version $VERSION (updates from: ${REPO:-nowhere})"
