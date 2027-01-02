#!/bin/sh
# mockit one-command installer. POSIX sh only; the entire work happens in
# main() so nothing executes before the script is fully parsed.
set -eu

fail() {
  echo "mockit install: ERROR: $*" >&2
  echo "Next: check the message above, fix it, and rerun the same install command." >&2
  exit 1
}

TMP_DIR=""
TMP_BIN=""
cleanup() {
  if [ -n "$TMP_BIN" ]; then
    rm -f "$TMP_BIN"
  fi
  if [ -n "$TMP_DIR" ]; then
    rm -f "$TMP_DIR/SHA256SUMS.txt"
    rmdir "$TMP_DIR" 2>/dev/null || :
  fi
}
trap cleanup EXIT HUP INT TERM

fetch() {
  if [ -n "$CURL" ]; then
    "$CURL" -fsSL "$1" -o "$2"
  else
    "$WGET" -q -O "$2" "$1"
  fi
}

hash_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    fail "neither sha256sum nor shasum is available; cannot verify the download"
  fi
}

main() {
  OS="$(uname -s)"
  ARCH="$(uname -m)"
  case "$OS:$ARCH" in
    Darwin:arm64) ASSET="mockit-darwin-arm64" ;;
    Darwin:x86_64) ASSET="mockit-darwin-amd64" ;;
    Linux:x86_64) ASSET="mockit-linux-amd64" ;;
    Linux:aarch64|Linux:arm64) ASSET="mockit-linux-arm64" ;;
    *)
      fail "unsupported platform: $OS $ARCH (supported: darwin amd64/arm64, linux amd64/arm64)"
      ;;
  esac

  VERSION="${MOCKIT_VERSION:-latest}"
  case "$VERSION" in
    latest) ;;
    *)
      printf '%s\n' "$VERSION" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' ||
        fail "MOCKIT_VERSION must be 'latest' or look like v0.5.0 (got: $VERSION)"
      ;;
  esac
  BASE="${MOCKIT_BASE_URL:-https://github.com/allanpk716/mockit/releases}"
  BASE="${BASE%/}"
  if [ "$VERSION" = latest ]; then
    ROOT="$BASE/latest/download"
  else
    ROOT="$BASE/download/$VERSION"
  fi

  CURL=""
  WGET=""
  if command -v curl >/dev/null 2>&1; then
    CURL="curl"
  elif command -v wget >/dev/null 2>&1; then
    WGET="wget"
  else
    fail "neither curl nor wget is available; download mockit manually from $BASE"
  fi

  TMP_DIR="$(mktemp -d 2>/dev/null)" || fail "cannot create a temporary directory"
  INSTALL_DIR="${MOCKIT_INSTALL_DIR:-$HOME/.mockit/bin}"
  mkdir -p "$INSTALL_DIR" || fail "cannot create install directory: $INSTALL_DIR"
  TARGET="$INSTALL_DIR/mockit"
  TMP_BIN="$INSTALL_DIR/.mockit-install.$$"

  echo "mockit install: downloading $ASSET from $ROOT"
  fetch "$ROOT/$ASSET" "$TMP_BIN" || fail "download failed for $ROOT/$ASSET"
  fetch "$ROOT/SHA256SUMS.txt" "$TMP_DIR/SHA256SUMS.txt" || fail "download failed for $ROOT/SHA256SUMS.txt"

  EXPECTED="$(awk -v asset="$ASSET" '$2 == asset || $2 == "*"asset {print $1}' "$TMP_DIR/SHA256SUMS.txt")"
  case "$EXPECTED" in
    ""|*[!0-9a-fA-F]*) fail "SHA256SUMS.txt has no valid entry for $ASSET" ;;
  esac
  ACTUAL="$(hash_file "$TMP_BIN")"
  if [ "$ACTUAL" != "$EXPECTED" ]; then
    rm -f "$TMP_BIN"
    fail "SHA256 mismatch for $ASSET (want $EXPECTED, got $ACTUAL); the temporary download was removed"
  fi

  chmod +x "$TMP_BIN" || fail "cannot make $TMP_BIN executable"
  # mv is a rename in the target directory. A running old binary can be
  # replaced this way on Unix; we never overwrite bytes in place.
  mv -f "$TMP_BIN" "$TARGET" || fail "cannot replace $TARGET"
  TMP_BIN=""

  echo "mockit install: binary installed at $TARGET"
  if ! "$TARGET" setup "$@"; then
    fail "mockit setup failed; the binary is installed, fix the setup error and rerun: $TARGET setup"
  fi

  echo ""
  echo "Optional: add mockit to PATH only if you want to run it directly in a terminal:"
  echo "  export PATH=\"$INSTALL_DIR:\$PATH\""
}

main "$@"
