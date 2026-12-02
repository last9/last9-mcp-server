#!/usr/bin/env bash
set -euo pipefail

: "${LAST9_MCP_URL:?set LAST9_MCP_URL to the staging MCP endpoint}"
cursor=null
while true; do
  body=$(printf '{"jsonrpc":"2.0","id":1,"method":"events/poll","params":{"name":"last9.alert.state_changed","arguments":{"state":"firing"},"cursor":%s}}' "$cursor")
  response=$(curl --fail --silent --show-error -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' --data "$body" "$LAST9_MCP_URL")
  printf '%s\n' "$response"
  cursor=$(printf '%s' "$response" | jq -c '.result.cursor // null')
  sleep 30
done
