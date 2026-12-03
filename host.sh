#!/usr/bin/env bash
# Host the game from this machine over a public Cloudflare quick tunnel.
# Usage: ./host.sh        (Ctrl+C stops the server and the tunnel)
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
PORT="${PORT:-8080}"
LOG_DIR="$ROOT/server/data"
TUNNEL_LOG="$LOG_DIR/cloudflared.log"

die() { echo "error: $*" >&2; exit 1; }

command -v go >/dev/null || die "Go is not installed (brew install go)"
command -v npm >/dev/null || die "Node/npm is not installed (brew install node)"
if ! command -v cloudflared >/dev/null; then
  command -v brew >/dev/null || die "cloudflared is not installed: https://developers.cloudflare.com/cloudflare-one/connections/connect-networks/downloads/"
  echo "Installing cloudflared..."
  brew install cloudflared
fi

[[ -f "$ROOT/.env" ]] || die "no .env file. Run: cp .env.example .env, then set ANTHROPIC_API_KEY and ROOM_PASSWORD"

env_value() { grep -E "^$1=" "$ROOT/.env" | tail -1 | cut -d= -f2- | tr -d '"'"'"' ' || true; }
if [[ -z "${ROOM_PASSWORD:-}" && -z "$(env_value ROOM_PASSWORD)" ]]; then
  die "ROOM_PASSWORD is empty in .env. Set it: the tunnel URL is public, and anyone could create rooms and spend your AI credits"
fi
[[ -n "${ANTHROPIC_API_KEY:-}" || -n "$(env_value ANTHROPIC_API_KEY)" ]] \
  || echo "note: ANTHROPIC_API_KEY is empty, so only the test deck and cached topics will work"

if lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  die "port $PORT is already in use (another server still running?). Stop it or run PORT=8081 ./host.sh"
fi

echo "Building frontend..."
(cd "$ROOT/web" && npm install --silent && npm run build --silent)

echo "Building server..."
(cd "$ROOT/server" && go build -o guesswho .)

mkdir -p "$LOG_DIR"
SERVER_PID=""
TUNNEL_PID=""
cleanup() {
  trap - EXIT INT TERM
  echo
  echo "Shutting down..."
  [[ -n "$TUNNEL_PID" ]] && kill "$TUNNEL_PID" 2>/dev/null || true
  [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null || true
  wait 2>/dev/null || true
}
trap cleanup EXIT INT TERM

echo "Starting server on :$PORT..."
(cd "$ROOT/server" && ADDR=":$PORT" TRUST_PROXY=1 exec ./guesswho) &
SERVER_PID=$!

for _ in $(seq 1 50); do
  curl -fs "http://localhost:$PORT/api/health" >/dev/null 2>&1 && break
  kill -0 "$SERVER_PID" 2>/dev/null || die "server exited during startup (see output above)"
  sleep 0.2
done
curl -fs "http://localhost:$PORT/api/health" >/dev/null 2>&1 || die "server did not respond on :$PORT"

# Quick tunnels are rate-limited (status 429) if several are created within a
# few minutes, so wait and retry instead of giving up.
URL=""
for attempt in 1 2 3 4 5 6; do
  echo "Opening Cloudflare tunnel..."
  : > "$TUNNEL_LOG"
  cloudflared tunnel --no-autoupdate --url "http://localhost:$PORT" >"$TUNNEL_LOG" 2>&1 &
  TUNNEL_PID=$!

  for _ in $(seq 1 100); do
    URL="$(grep -oE 'https://[a-z0-9-]+\.trycloudflare\.com' "$TUNNEL_LOG" | head -1 || true)"
    [[ -n "$URL" ]] && break
    kill -0 "$TUNNEL_PID" 2>/dev/null || break
    sleep 0.3
  done
  [[ -n "$URL" ]] && break

  kill "$TUNNEL_PID" 2>/dev/null || true
  wait "$TUNNEL_PID" 2>/dev/null || true
  TUNNEL_PID=""
  if grep -q 'status 429' "$TUNNEL_LOG" && [[ $attempt -lt 6 ]]; then
    wait_s=$((attempt * 30))
    echo "Cloudflare is rate-limiting new quick tunnels; retrying in ${wait_s}s (attempt $attempt/6)..."
    sleep "$wait_s"
    continue
  fi
  cat "$TUNNEL_LOG" >&2
  die "could not open a tunnel"
done
[[ -n "$URL" ]] || die "Cloudflare kept rate-limiting; wait 10-15 minutes and run ./host.sh again"

# A new trycloudflare hostname takes a little while to appear in DNS, and if
# anything looks it up too early, macOS caches "not found" and the browser
# can't reach it. So check through public DNS (1.1.1.1), not the system
# resolver, and only print the link once the game answers through the tunnel.
HOST="${URL#https://}"
echo "Waiting for $HOST to become reachable..."
READY=""
for _ in $(seq 1 60); do
  IP="$(dig +short A "$HOST" @1.1.1.1 2>/dev/null | grep -E '^[0-9.]+$' | head -1 || true)"
  if [[ -n "$IP" ]] && curl -fs -m 5 --resolve "$HOST:443:$IP" "$URL/api/health" >/dev/null 2>&1; then
    READY=1
    break
  fi
  kill -0 "$TUNNEL_PID" 2>/dev/null || { cat "$TUNNEL_LOG" >&2; die "cloudflared exited"; }
  sleep 2
done
[[ -n "$READY" ]] || echo "warning: tunnel not confirmed reachable after 2 minutes; the link may still start working shortly" >&2
# Drop any "not found" this machine cached while the hostname was new.
dscacheutil -flushcache 2>/dev/null || true

printf '%s\n' "$URL" | pbcopy 2>/dev/null || true
cat <<EOF

  ============================================================
    Game is live:  $URL
    (copied to clipboard)

    Create a room there with your ROOM_PASSWORD, then send
    friends the room link. Press Ctrl+C to stop.
  ============================================================

EOF

# Stop everything if either process dies.
while kill -0 "$SERVER_PID" 2>/dev/null && kill -0 "$TUNNEL_PID" 2>/dev/null; do
  sleep 1
done
echo "A process exited unexpectedly. Tunnel log: $TUNNEL_LOG" >&2
exit 1
