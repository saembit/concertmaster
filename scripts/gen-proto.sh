#!/usr/bin/env bash
# Generate Go and Connect code from proto/ into gen/ using plugins pinned in tools/go.mod
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
bin="$root/.bin"
mkdir -p "$bin"
(cd "$root/tools" && go build -o "$bin/protoc-gen-go" google.golang.org/protobuf/cmd/protoc-gen-go \
  && go build -o "$bin/protoc-gen-connect-go" connectrpc.com/connect/cmd/protoc-gen-connect-go)
rm -rf "$root/gen"
mkdir -p "$root/gen"
cd "$root/proto"
protoc \
  --plugin=protoc-gen-go="$bin/protoc-gen-go" \
  --plugin=protoc-gen-connect-go="$bin/protoc-gen-connect-go" \
  --go_out="$root/gen" --go_opt=paths=source_relative \
  --connect-go_out="$root/gen" --connect-go_opt=paths=source_relative \
  concertmaster/v1/*.proto
