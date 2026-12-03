#!/bin/sh
# Build a materialized function source tree.
#   $1 (or $KALFDA_SRC) = source directory, defaults to /src
set -eu

SRC="${1:-${KALFDA_SRC:-/src}}"

cd "$SRC"
go mod tidy
CGO_ENABLED=0 go build -o bin/function ./...
echo "Built $SRC/bin/function"
