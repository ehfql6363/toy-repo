#!/bin/sh
# Builds release zips for Windows, macOS and Linux into dist/.
# Usage: ./build.sh [version]
set -eu
cd "$(dirname "$0")"
VERSION=${1:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}
rm -rf dist
mkdir dist
for target in windows/amd64 darwin/arm64 darwin/amd64 linux/amd64; do
  os=${target%/*}
  arch=${target#*/}
  name=log-analyzer-$VERSION-$os-$arch
  ext=
  [ "$os" = windows ] && ext=.exe
  mkdir "dist/$name"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION" -o "dist/$name/log-analyzer$ext" .
  cp README.md "dist/$name/"
  if [ "$os" = windows ]; then
    cp packaging/start.bat packaging/start-with-ai.bat "dist/$name/"
  else
    cp packaging/start.sh packaging/start-with-ai.sh "dist/$name/"
    chmod +x "dist/$name/"*.sh
  fi
  (cd dist && zip -qr "$name.zip" "$name" && rm -r "$name")
  echo "dist/$name.zip"
done
