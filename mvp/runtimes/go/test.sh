#!/bin/sh
# Run the user's unit tests on a fully materialized function tree.
#   $1 (or $KALFDA_SRC) = source directory, defaults to /src
# Exposed by the runtime's build Containerfile as the "test" stage -
# `/bin/build` stays pure (materialized tree in, artifact out); running
# the tests is a separate target (see kalfda-plan.md, "Testing").
set -eu

SRC="${1:-${KALFDA_SRC:-/src}}"

cd "$SRC"
go test ./...
echo "Tests passed in $SRC"
