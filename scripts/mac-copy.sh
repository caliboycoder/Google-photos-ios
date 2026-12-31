#!/bin/bash
# Builds and starts the Mac tool that copies a Google Photos library to other accounts.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $(uname -s) == Darwin ]] || { echo "This tool runs on a Mac." >&2; exit 1; }
for tool in go clang python3 exiftool; do
  command -v "$tool" >/dev/null || { echo "Missing: $tool (brew install $tool)" >&2; exit 1; }
done
git submodule update --init GotohpCore/upstream >/dev/null 2>&1 || true
python3 scripts/prepare-core.py >/dev/null
mkdir -p .build/mac
echo "Preparing…"
go build -tags cli -o .build/mac/gpcopy ./cmd/gpcopy
clang -fobjc-arc -Wall -framework Cocoa -framework WebKit tools/mac/signin.m -o .build/mac/gpcopy-signin
exec .build/mac/gpcopy
