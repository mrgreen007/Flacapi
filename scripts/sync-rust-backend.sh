#!/usr/bin/env bash
set -euo pipefail

echo "Syncing rust_backend from upstream..."

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
VENDORED_DIR="$REPO_ROOT/internal/rust_backend"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

# Upstream repository (Mornye)
UPSTREAM_REPO="https://github.com/mornyeapp/Mornye.git"

# Clone upstream (depth 1 for speed)
git clone --depth 1 "$UPSTREAM_REPO" "$TMP_DIR"

# Replace vendored rust_backend cleanly
rm -rf "$VENDORED_DIR"
mkdir -p "$VENDORED_DIR"
cp -R "$TMP_DIR/rust_backend/." "$VENDORED_DIR/"

echo "rust_backend sync completed."
