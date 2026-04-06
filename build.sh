#!/usr/bin/env bash
set -euo pipefail

MODULE="fmover"
BUILD="${1:-prod}"

case "$BUILD" in
  prod)
    echo "building prod..."
    go build -ldflags="-s -w" -trimpath -o "$MODULE" .
    ;;
  debug)
    echo "building debug..."
    go build -gcflags="all=-N -l" -o "${MODULE}-debug" .
    ;;
  *)
    echo "usage: $0 [prod|debug]" >&2
    exit 1
    ;;
esac

echo "done"
ls -lh ${MODULE}*
