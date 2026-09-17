#!/usr/bin/env bash
# End-to-end demo against `make dev`: create a key, stream a request through the gateway to the mock,
# show the gateway's response headers (provider, upstream ms, request id) and the SSE frames.
set -euo pipefail
cd "$(dirname "$0")/.."

export GATEWAY_URL="${GATEWAY_URL:-http://localhost:8080}"
export ADMIN_TOKEN="${ADMIN_TOKEN:-dev-admin-token}"
MODEL="${MODEL:-claude-sonnet-5-5}"

echo "==> creating key"
KEY=$(scripts/create_key.sh demo 600 1000000 | sed -n 's/.*"key":"\([^"]*\)".*/\1/p')
[ -n "$KEY" ] || { echo "no key in response"; exit 1; }
echo "key: ${KEY:0:8}..."

echo
echo "==> streaming POST /v1/messages (headers then SSE)"
curl -sS -N -D - "$GATEWAY_URL/v1/messages" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d "{\"model\":\"$MODEL\",\"max_tokens\":64,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"Say hi\"}]}"

echo
echo "==> non-streaming POST /v1/chat/completions with Idempotency-Key (second call replays)"
for i in 1 2; do
  curl -sS -o /dev/null -D - "$GATEWAY_URL/v1/chat/completions" \
    -H "Authorization: Bearer $KEY" \
    -H "Idempotency-Key: demo-$$" \
    -H "Content-Type: application/json" \
    -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"Say hi\"}]}" \
    | grep -iE '^(HTTP|X-Gateway-)'
  echo
done

echo "==> metrics sample"
curl -sS "$GATEWAY_URL/metrics" | grep -E '^gateway_(requests_total|overhead_seconds_count)' | head
