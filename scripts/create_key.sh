#!/usr/bin/env bash
# Create an API key via the admin endpoint. Prints the JSON response (contains "key": "gw_...").
#   ADMIN_TOKEN=... scripts/create_key.sh [name] [rpm_limit] [tpm_limit]
set -euo pipefail

GATEWAY_URL="${GATEWAY_URL:-http://localhost:8080}"
: "${ADMIN_TOKEN:?ADMIN_TOKEN is required}"
NAME="${1:-dev}"
RPM="${2:-60}"
TPM="${3:-100000}"

curl -fsS -X POST "$GATEWAY_URL/admin/keys" \
  -H "Authorization: Bearer $ADMIN_TOKEN" \
  -H "Content-Type: application/json" \
  -d "{\"name\":\"$NAME\",\"rpm_limit\":$RPM,\"tpm_limit\":$TPM}"
echo
