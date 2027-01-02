#!/bin/sh
# End-to-end test for scripts/install.sh. It uses a temporary HOME, a temporary
# local HTTP server, and fake claude/codex commands; it never touches real
# user-level agent files.
set -eu

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
cd "$REPO_ROOT"

TMP_ROOT="$(mktemp -d 2>/dev/null)"
HOME_DIR="$(mktemp -d 2>/dev/null)"
ASSET=""
STUB_BIN="$TMP_ROOT/stub-bin"
RELEASE_ROOT="$TMP_ROOT/release"
RELEASE_DIR="$RELEASE_ROOT/download/v0.4.0"
SERVER_PID=""

cleanup() {
  if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" 2>/dev/null || :
    wait "$SERVER_PID" 2>/dev/null || :
  fi
  rm -f "$STUB_BIN/claude" "$STUB_BIN/codex"
  rm -f "$RELEASE_DIR/SHA256SUMS.txt"
  rm -f "$RELEASE_DIR/$ASSET"
  rm -f "$HOME_DIR/.mockit/bin/mockit"
  rm -f "$HOME_DIR/.claude/skills/mockit/SKILL.md"
  rm -f "$HOME_DIR/.agents/skills/mockit/SKILL.md"
  rm -f "$TMP_ROOT/server.py" "$TMP_ROOT/server.log" "$TMP_ROOT/release-$ASSET"
  rmdir "$STUB_BIN" 2>/dev/null || :
  rmdir "$RELEASE_DIR" "$RELEASE_ROOT/download" "$RELEASE_ROOT" 2>/dev/null || :
  rmdir "$HOME_DIR/.mockit/bin" "$HOME_DIR/.mockit" 2>/dev/null || :
  rmdir "$HOME_DIR/.claude/skills/mockit" "$HOME_DIR/.claude/skills" "$HOME_DIR/.claude" 2>/dev/null || :
  rmdir "$HOME_DIR/.agents/skills/mockit" "$HOME_DIR/.agents/skills" "$HOME_DIR/.agents" 2>/dev/null || :
  rmdir "$HOME_DIR" "$TMP_ROOT" 2>/dev/null || :
}
trap cleanup EXIT HUP INT TERM

OS="$(uname -s)"
ARCH="$(uname -m)"
case "$OS:$ARCH" in
  Darwin:arm64) ASSET="mockit-darwin-arm64" ;;
  Darwin:x86_64) ASSET="mockit-darwin-amd64" ;;
  Linux:x86_64) ASSET="mockit-linux-amd64" ;;
  *) echo "unsupported local platform: $OS $ARCH" >&2; exit 1 ;;
esac

mkdir -p "$STUB_BIN" "$RELEASE_DIR"
cat >"$STUB_BIN/claude" <<'EOF'
#!/bin/sh
exit 0
EOF
cat >"$STUB_BIN/codex" <<'EOF'
#!/bin/sh
[ "$1" = mcp ] && [ "$2" = get ] && exit 1
exit 0
EOF
chmod +x "$STUB_BIN/claude" "$STUB_BIN/codex"

BINARY="${MOCKIT_TEST_BINARY:-}"
if [ -z "$BINARY" ]; then
  BINARY="$TMP_ROOT/release-$ASSET"
  go build -o "$BINARY" .
fi
cp "$BINARY" "$RELEASE_DIR/$ASSET"
chmod +x "$RELEASE_DIR/$ASSET"
if command -v sha256sum >/dev/null 2>&1; then
  SUM="$(sha256sum "$RELEASE_DIR/$ASSET" | awk '{print $1}')"
else
  SUM="$(shasum -a 256 "$RELEASE_DIR/$ASSET" | awk '{print $1}')"
fi
printf '%s  %s\n' "$SUM" "$ASSET" > "$RELEASE_DIR/SHA256SUMS.txt"

cat >"$TMP_ROOT/server.py" <<'PY'
import http.server
import sys
from pathlib import Path

root = Path(sys.argv[1]).resolve()

class Handler(http.server.SimpleHTTPRequestHandler):
    def translate_path(self, path):
        return str(root / path.lstrip("/"))

    def log_message(self, fmt, *args):
        return

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
print(server.server_address[1], flush=True)
server.serve_forever()
PY
python3 "$TMP_ROOT/server.py" "$RELEASE_ROOT" >"$TMP_ROOT/server.log" 2>&1 &
SERVER_PID=$!
PORT=""
i=0
while [ "$i" -lt 50 ]; do
  PORT="$(head -n 1 "$TMP_ROOT/server.log" 2>/dev/null || true)"
  [ -n "$PORT" ] && break
  sleep 0.1
  i=$((i + 1))
done
[ -n "$PORT" ] || { echo "local HTTP server did not start" >&2; exit 1; }

HOME="$HOME_DIR" \
PATH="$STUB_BIN:/bin:/usr/bin" \
MOCKIT_BASE_URL="http://127.0.0.1:$PORT" \
MOCKIT_VERSION=v0.4.0 \
  sh "$REPO_ROOT/scripts/install.sh"

[ -x "$HOME_DIR/.mockit/bin/mockit" ] || { echo "installed binary is missing" >&2; exit 1; }
[ -f "$HOME_DIR/.claude/skills/mockit/SKILL.md" ] || { echo "Claude skill is missing" >&2; exit 1; }
[ -f "$HOME_DIR/.agents/skills/mockit/SKILL.md" ] || { echo "Codex skill is missing" >&2; exit 1; }
VERSION_OUTPUT="$(PATH="$STUB_BIN:/bin:/usr/bin" "$HOME_DIR/.mockit/bin/mockit" version)"
[ -n "$VERSION_OUTPUT" ] || { echo "installed binary does not run" >&2; exit 1; }
echo "install.sh end-to-end test passed: $VERSION_OUTPUT"
