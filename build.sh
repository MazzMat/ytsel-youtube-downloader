#!/bin/sh
# Cross-compila ytsel per linux e macOS (statico, nessuna dipendenza) usando Docker.
set -e
cd "$(dirname "$0")"
VERSION=${VERSION:-0.2.0}
mkdir -p dist
docker run --rm -v "$PWD":/src -w /src \
  -v ytsel-gomod:/go/pkg/mod -v ytsel-gocache:/root/.cache/go-build \
  golang:1.26 sh -c "
    go mod tidy &&
    for target in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do
      os=\${target%/*}; arch=\${target#*/};
      CGO_ENABLED=0 GOOS=\$os GOARCH=\$arch go build -trimpath \
        -ldflags '-s -w -X main.version=$VERSION' -o dist/ytsel-\$os-\$arch ./cmd/ytsel || exit 1;
    done"
ls -lh dist/
